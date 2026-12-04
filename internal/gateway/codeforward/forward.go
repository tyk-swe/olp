package codeforward

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/tyk-swe/olp/internal/codemode"
	"github.com/tyk-swe/olp/internal/codemode/codeadapter"
	"github.com/tyk-swe/olp/internal/codemode/codecloak"
	"github.com/tyk-swe/olp/internal/codemode/codewire"
	"github.com/tyk-swe/olp/internal/codesessions"
	"github.com/tyk-swe/olp/internal/domain/bodylimit"
	"github.com/tyk-swe/olp/internal/gateway/ingress"
	"github.com/tyk-swe/olp/internal/release"
)

const (
	maxInPlaceRetries = 2
	minInPlaceBackoff = 200 * time.Millisecond
	maxInPlaceBackoff = 2 * time.Second
)

func (f *Forwarder) Register(mux *http.ServeMux) {
	mux.HandleFunc("GET /code/{slug}/models", f.codeModels)
	mux.HandleFunc("GET /code/{slug}/v1/models", f.codeModels)
	mux.HandleFunc("GET /code/{slug}/status", f.codeThreadStatus)
	mux.HandleFunc("GET /code/{slug}/v1/status", f.codeThreadStatus)
	mux.HandleFunc("/code/{slug}/mcp/{service}", f.serveCodeResearch)
	mux.HandleFunc("/code/{slug}/{operation...}", f.serveCode)
}

func (f *Forwarder) serveCode(w http.ResponseWriter, r *http.Request) {
	if !f.gate.Admit(r.Context()) {
		codeWriteError(w, r, codemode.Refuse(503, "code_overloaded"))
		return
	}
	defer f.gate.Release(r.Context())
	authority, failure := f.gate.Authenticate(r, "inference")
	if failure != nil {
		codeWriteError(w, r, codemode.Refuse(failure.Status, "code_authentication_refused"))
		return
	}
	rel := f.runtime.Release()
	if rel == nil || rel.Snapshot() == nil {
		codeWriteError(w, r, codemode.Refuse(503, "code_runtime_unavailable"))
		return
	}
	route, ok := rel.Snapshot().FindCodeRoute(r.PathValue("slug"))
	if !ok {
		codeWriteError(w, r, codemode.Refuse(404, "code_route_unavailable"))
		return
	}
	refuse := func(err error) { f.codeRefuse(w, r, route, authority.ID, authority.EndUserDigest, err) }
	if !route.Enabled || !authority.Allows("inference", route.Slug, &route.ProjectID, f.clock()) {
		refuse(codemode.Refuse(404, "code_route_unavailable"))
		return
	}
	if _, failure = ingress.ParseAttribution(r, authority); failure != nil {
		refuse(codemode.Refuse(failure.Status, "code_"+failure.Code))
		return
	}
	path := r.PathValue("operation")
	if r.URL.RawPath != "" {
		refuse(codemode.Refuse(400, "code_operation_unsupported"))
		return
	}
	if !rel.Snapshot().HasCodeAdapters(route) && len(route.PaidTargets)+len(route.PaidFallbackTargets) == 0 {
		refuse(codemode.Refuse(503, "code_adapter_unavailable"))
		return
	}
	inbound, ok := codeIngressFor(path)
	if ok && r.Method == http.MethodGet && strings.EqualFold(r.Header.Get("Upgrade"), "websocket") && rel.Snapshot().HasCodeProviders(route, path, codeadapter.WebSocket) {
		f.codeWebSocket(w, r, rel, route, authority, inbound)
		return
	}
	if r.Method != http.MethodPost || !ok || !rel.Snapshot().HasCodeProviders(route, path, codeadapter.HTTP) && len(route.PaidTargets)+len(route.PaidFallbackTargets) == 0 {
		if codeProbe(r.Method, path) && rel.Snapshot().HasCodeProviders(route, "v1/messages", codeadapter.HTTP) {
			codeWriteError(w, r, codemode.Refuse(404, "code_operation_unsupported"))
			return
		}
		refuse(codemode.Refuse(400, "code_operation_unsupported"))
		return
	}
	raw, body, err := f.readCodeBody(w, r, route)
	if err != nil {
		refuse(err)
		return
	}
	observation, err := classifyCode(inbound, body, r.Header, false)
	if err != nil {
		refuse(err)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), codeGenerationTimeout)
	defer cancel()
	observation.Recoverable = route.InitialRecoveryAttempts > 0 && codewire.PortableInitialRequest(body, r.Header, observation)
	f.forwardCode(w, codeRequest{
		r: r.WithContext(ctx), release: rel, route: route, observation: observation,
		inbound: inbound, transport: codeadapter.HTTP, raw: raw, body: body,
	}, nil, refuse)
}

func (f *Forwarder) readCodeBody(w http.ResponseWriter, r *http.Request, route codemode.Route) ([]byte, []byte, error) {
	limit := bodylimit.Lower(f.codeBodyLimit(), route.MaxBodyBytes)
	_ = http.NewResponseController(w).SetReadDeadline(time.Now().Add(30 * time.Second))
	raw, err := io.ReadAll(io.LimitReader(r.Body, limit+1))
	if err != nil {
		return nil, nil, codemode.Refuse(400, "code_body_invalid")
	}
	_ = http.NewResponseController(w).SetReadDeadline(time.Time{})
	if len(r.Header.Values("Content-Encoding")) > 1 {
		return nil, nil, codemode.Refuse(415, "code_encoding_unsupported")
	}
	body, err := codewire.Decode(raw, r.Header.Get("Content-Encoding"), limit)
	if err != nil {
		return nil, nil, err
	}
	return raw, body, nil
}

type codeRequest struct {
	r           *http.Request
	release     *release.Release
	route       codemode.Route
	observation codemode.Request
	inbound     codeIngress
	transport   codeadapter.Transport
	raw         []byte
	body        []byte
}

func (req codeRequest) initialRateEstimate() int64 {
	if req.route.MessagesToCodex && req.inbound.protocol == codemode.ProtocolMessages || req.route.ChatToCodex && req.inbound.protocol == codemode.ProtocolChat {
		return req.observation.Estimate - req.observation.OutputCap
	}
	return req.observation.Estimate
}

func (f *Forwarder) forwardCode(w http.ResponseWriter, req codeRequest, recovery *codesessions.Recovery, refuse func(error)) {
	ctx := req.r.Context()
	attempt, err := f.prepareCode(req, recovery)
	if err != nil {
		refuse(err)
		return
	}
	defer attempt.finish(ctx)
	payload, err := buildCodePayload(attempt, req.r, req.inbound, req.raw, req.body)
	if err != nil {
		refuse(err)
		return
	}
	compressZstd := attempt.cloakProfile == codecloak.ProfileCodexCLI && attempt.endpoint.Protocol == codemode.ProtocolResponses
	cloaked, err := attempt.cloakRequest(req.r, payload, false, compressZstd)
	if err != nil {
		refuse(codemode.Refuse(422, "code_translation_unsupported_semantics"))
		return
	}
	needsTransform := attempt.model != attempt.publicModel || cloaked.Uncloaker != nil || payload.translated || payload.target != ""
	fp := fingerprintConfig(attempt.cloakProfile, cloaked.HeaderOrder, !needsTransform)
	client, pooled, err := f.codePooledClient(ctx, req.release, attempt, fp)
	if err != nil {
		refuse(err)
		return
	}
	if !pooled {
		defer client.CloseIdleConnections()
	}
	if err := attempt.dispatch(ctx); err != nil {
		refuse(err)
		return
	}
	upstreamResponse, err := f.dispatchCodeHTTP(ctx, req.r, client, attempt, payload, cloaked, needsTransform, pooled)
	if err != nil {
		refuse(err)
		return
	}
	defer func() { _ = upstreamResponse.Body.Close() }()
	attempt.response(ctx, upstreamResponse.StatusCode, upstreamResponse.Header)
	response, safetyErr := attempt.safePaidResponse(upstreamResponse)
	if safetyErr != nil {
		refuse(safetyErr)
		return
	}
	defer func() { _ = response.Body.Close() }()
	next, recoveryErr := attempt.recover(ctx, response, req.route, recovery, payload.translated)
	if recoveryErr != nil {
		refuse(recoveryErr)
		return
	}
	if next != nil {
		f.forwardCode(w, req, next, refuse)
		return
	}
	deliverCodeResponse(ctx, w, req.r, attempt, response, req.observation, req.inbound, payload, cloaked.Uncloaker)
}

func (f *Forwarder) dispatchCodeHTTP(ctx context.Context, r *http.Request, client *http.Client, attempt *codeAttempt, payload codePayload, cloaked codecloak.CloakedRequest, needsTransform, pooled bool) (*http.Response, error) {
	active := cloaked
	for inPlace := 0; ; inPlace++ {
		request, err := buildCodeHTTPRequest(ctx, r, attempt, payload, active, needsTransform, pooled)
		if err != nil {
			return nil, err
		}
		resp, err := client.Do(request)
		if err != nil {
			attempt.transportFailed(ctx, err)
			return nil, codemode.Refuse(502, "code_upstream_unavailable")
		}
		if active.ContentEncoded == "zstd" && (resp.StatusCode == http.StatusBadRequest || resp.StatusCode == http.StatusUnsupportedMediaType) {
			_ = resp.Body.Close()
			plain, cloakErr := attempt.cloakRequest(r, payload, false, false)
			if cloakErr != nil {
				return nil, codemode.Refuse(422, "code_translation_unsupported_semantics")
			}
			active = plain
			inPlace--
			continue
		}
		if attempt.adapter == codemode.AdapterCodex && f.cloak != nil {
			sessionID := active.SessionID
			if sessionID == "" {
				sessionID = attempt.sessionID(r.Header)
			}
			f.cloak.TurnStates.Capture(attempt.permit.Account.ID, sessionID, resp.Header)
		}
		retry, delay := f.inspectUpstreamStatus(ctx, attempt, resp, inPlace)
		if !retry {
			return resp, nil
		}
		_ = resp.Body.Close()
		if err := f.sleep(ctx, delay); err != nil {
			return nil, codemode.Refuse(502, "code_upstream_unavailable")
		}
	}
}

func (f *Forwarder) inspectUpstreamStatus(ctx context.Context, attempt *codeAttempt, resp *http.Response, inPlace int) (bool, time.Duration) {
	if attempt.paid != nil || (resp.StatusCode != http.StatusTooManyRequests && resp.StatusCode != http.StatusForbidden && resp.StatusCode != http.StatusBadRequest) {
		return false, 0
	}
	peeked, readErr := readTranslatedRejection(ctx, resp.Body, (64<<10)+1)
	resp.Body = codeRejectionBody{Reader: io.MultiReader(bytes.NewReader(peeked), resp.Body), Closer: resp.Body}
	if readErr != nil || len(peeked) > 64<<10 {
		return false, 0
	}
	inspected := peeked
	if encoding := resp.Header.Get("Content-Encoding"); encoding != "" {
		if decoded, err := codewire.Decode(peeked, encoding, 64<<10); err == nil {
			inspected = decoded
		}
	}
	if resp.StatusCode == http.StatusBadRequest && attempt.usesAnthropicBetas() && f.cloak != nil {
		f.cloak.BetaGuard.RecordRefusal(attempt.upstreamKey(), resp.StatusCode, inspected)
	}
	adapter, ok := codeadapter.ForConnection(attempt.config.Kind, attempt.config.AuthMode, attempt.config.ProfileID)
	if !ok {
		return false, 0
	}
	now := f.clock().UTC()
	classification, matched := adapter.Classify(attempt.endpoint, resp.StatusCode, inspected, resp.Header, now)
	if !matched {
		return false, 0
	}
	if classification.EvictEdgePool {
		attempt.evictEdgeHost()
	}
	if classification.RetryInPlace && inPlace < maxInPlaceRetries {
		return true, clampInPlaceDelay(classification.RetryAt, now)
	}
	return false, 0
}

func clampInPlaceDelay(retryAt, now time.Time) time.Duration {
	delay := retryAt.Sub(now)
	if delay < minInPlaceBackoff {
		return minInPlaceBackoff
	}
	if delay > maxInPlaceBackoff {
		return maxInPlaceBackoff
	}
	return delay
}

func buildCodePayload(attempt *codeAttempt, r *http.Request, inbound codeIngress, raw, body []byte) (codePayload, error) {
	requestBody := body
	if attempt.model != attempt.publicModel {
		rewritten, err := codewire.RewriteRequestModel(body, attempt.publicModel, attempt.model)
		if err != nil {
			return codePayload{}, err
		}
		requestBody = rewritten
	}
	if attempt.endpoint.Target == codeadapter.TargetAntigravity {
		return codeTranslateAntigravity(requestBody, r, attempt.model, attempt.auth.ProjectID)
	}
	if attempt.endpoint.Protocol == inbound.protocol {
		if attempt.model != attempt.publicModel || (attempt.cloakProfile != "" && attempt.cloakProfile != codecloak.ProfileNone) {
			return codePayload{body: requestBody, query: r.URL.RawQuery}, nil
		}
		return codePayload{body: raw, query: r.URL.RawQuery}, nil
	}
	if inbound.protocol == codemode.ProtocolChat {
		return codeTranslateChat(requestBody, r, attempt.model)
	}
	return codeTranslateMessages(requestBody, r, attempt.model)
}

func buildCodeHTTPRequest(ctx context.Context, r *http.Request, attempt *codeAttempt, payload codePayload, cloaked codecloak.CloakedRequest, needsTransform, pooled bool) (*http.Request, error) {
	target, err := attempt.requestURL(cloaked.Query, payload.stream)
	if err != nil {
		return nil, err
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, target, &codeRequestBody{data: cloaked.Body})
	if err != nil {
		return nil, codemode.Refuse(502, "code_connection_invalid")
	}
	request.ContentLength = int64(len(cloaked.Body))
	request.Header = cloaked.Headers.Clone()
	if cloaked.ContentEncoded == "" && (attempt.model != attempt.publicModel || attempt.cloakProfile != "" && attempt.cloakProfile != codecloak.ProfileNone) {
		request.Header.Del("Content-Encoding")
		request.Header.Del("Content-Length")
	}
	if needsTransform {
		request.Header.Del("Content-Length")
		request.Header.Set("Accept-Encoding", "identity")
	}
	if payload.translated || payload.target != "" {
		request.Header.Del("Anthropic-Version")
		request.Header.Del("Anthropic-Beta")
		request.Header.Set("Content-Type", "application/json")
	} else if attempt.cloakProfile == "" || attempt.cloakProfile == codecloak.ProfileNone {
		request.Trailer = codewire.ForwardTrailers(r.Trailer, r.Header, true)
	}
	if len(request.Trailer) != 0 {
		request.ContentLength = -1
		request.Header.Del("Content-Length")
	}
	request.GetBody = nil
	request.Close = !pooled
	if err := attempt.authorizePaid(request, cloaked.Body); err != nil {
		return nil, err
	}
	if ua := request.Header.Get("User-Agent"); ua == "" || strings.HasPrefix(strings.ToLower(ua), "go-http-client") {
		request.Header["User-Agent"] = []string{""}
	}
	codecloak.ApplyWireHeaderCasing(request.Header, cloaked.WireHeaders)
	return request, nil
}

func deliverCodeResponse(ctx context.Context, w http.ResponseWriter, r *http.Request, attempt *codeAttempt, response *http.Response, observation codemode.Request, inbound codeIngress, payload codePayload, uncloaker codecloak.ResponseUncloaker) {
	if payload.target == codeadapter.TargetAntigravity {
		attempt.antigravityResponse(ctx, w, r, response, observation.Operation.Model, payload)
		return
	}
	if payload.translated {
		attempt.translateResponse(ctx, w, r, response, observation.Operation.Model, payload.stream, codeFamily(inbound.protocol), payload.includeUsage)
		return
	}
	attempt.deliverNativeResponse(ctx, w, response, strings.Join(r.Header.Values("Accept-Encoding"), ","), uncloaker)
}

func (f *Forwarder) codeBodyLimit() int64 {
	if f.maxBody > 0 {
		return min(codewire.MaxBody, f.maxBody)
	}
	return codewire.MaxBody
}

type codeRequestBody struct{ data []byte }

func (b *codeRequestBody) Read(p []byte) (int, error) {
	if len(b.data) == 0 {
		b.data = nil
		return 0, io.EOF
	}
	n := copy(p, b.data)
	b.data = b.data[n:]
	return n, nil
}

func (b *codeRequestBody) Close() error { return nil }
