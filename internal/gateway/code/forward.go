package code

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/tyk-swe/olp/internal/code"
	codeadapter "github.com/tyk-swe/olp/internal/code/adapter"
	"github.com/tyk-swe/olp/internal/code/cloak"
	"github.com/tyk-swe/olp/internal/code/plans"
	"github.com/tyk-swe/olp/internal/code/sessions"
	"github.com/tyk-swe/olp/internal/code/wire"
	"github.com/tyk-swe/olp/internal/domain/surface"
	"github.com/tyk-swe/olp/internal/gateway/code/internal/requestpolicy"
	"github.com/tyk-swe/olp/internal/gateway/ingress"
	"github.com/tyk-swe/olp/internal/gateway/reasoning"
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
	mux.Handle("/code/{slug}/mcp/{service}", f.researchHandler)
	mux.HandleFunc("/code/{slug}/{operation...}", f.serveCode)
}

func (f *Forwarder) serveCode(w http.ResponseWriter, r *http.Request) {
	if !f.gate.Admit(r.Context()) {
		requestpolicy.WriteError(w, r, code.Refuse(503, "code_overloaded"))
		return
	}
	defer f.gate.Release(r.Context())
	authority, failure := f.gate.Authenticate(r, "inference")
	if failure != nil {
		requestpolicy.WriteError(w, r, code.Refuse(failure.Status, "code_authentication_refused"))
		return
	}
	rel := f.runtime.Release()
	if rel == nil || rel.Snapshot() == nil {
		requestpolicy.WriteError(w, r, code.Refuse(503, "code_runtime_unavailable"))
		return
	}
	route, ok := rel.Snapshot().FindCodeRoute(r.PathValue("slug"))
	if !ok {
		requestpolicy.WriteError(w, r, code.Refuse(404, "code_route_unavailable"))
		return
	}
	refuse := func(err error) { f.codeRefuse(w, r, route, authority.ID, authority.EndUserDigest, err) }
	if !route.Enabled || !authority.Allows("inference", route.Slug, &route.ProjectID, f.clock()) {
		refuse(code.Refuse(404, "code_route_unavailable"))
		return
	}
	if _, failure = ingress.ParseAttribution(r, authority); failure != nil {
		refuse(code.Refuse(failure.Status, "code_"+failure.Code))
		return
	}
	path := r.PathValue("operation")
	if r.URL.RawPath != "" && hasUnsafeRawPath(r.URL.RawPath) {
		refuse(code.Refuse(400, "code_operation_unsupported"))
		return
	}
	if !rel.Snapshot().HasCodeAdapters(route) && len(route.PaidTargets)+len(route.PaidFallbackTargets) == 0 {
		refuse(code.Refuse(503, "code_adapter_unavailable"))
		return
	}
	inbound, ok := codeIngressFor(path)
	if ok && r.Method == http.MethodGet && strings.EqualFold(r.Header.Get("Upgrade"), "websocket") && rel.Snapshot().HasCodeProviders(route, path, codeadapter.WebSocket) {
		f.codeWebSocket(w, r, rel, route, authority, inbound)
		return
	}
	if r.Method != http.MethodPost || !ok || !rel.Snapshot().HasCodeProviders(route, path, codeadapter.HTTP) && len(route.PaidTargets)+len(route.PaidFallbackTargets) == 0 {
		if codeProbe(r.Method, path) && rel.Snapshot().HasCodeProviders(route, "v1/messages", codeadapter.HTTP) {
			requestpolicy.WriteError(w, r, code.Refuse(404, "code_operation_unsupported"))
			return
		}
		refuse(code.Refuse(400, "code_operation_unsupported"))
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
	observation.Recoverable = route.InitialRecoveryAttempts > 0 && wire.PortableInitialRequest(body, r.Header, observation)
	f.forwardCode(w, codeRequest{
		r: r.WithContext(ctx), release: rel, route: route, observation: observation,
		inbound: inbound, transport: codeadapter.HTTP, raw: raw, body: body,
	}, nil, refuse)
}

func (f *Forwarder) readCodeBody(w http.ResponseWriter, r *http.Request, route code.Route) ([]byte, []byte, error) {
	limit := surface.LowerBodyLimit(f.codeBodyLimit(), route.MaxBodyBytes)
	_ = http.NewResponseController(w).SetReadDeadline(time.Now().Add(30 * time.Second))
	raw, err := io.ReadAll(io.LimitReader(r.Body, limit+1))
	if err != nil {
		return nil, nil, code.Refuse(400, "code_body_invalid")
	}
	_ = http.NewResponseController(w).SetReadDeadline(time.Time{})
	if len(r.Header.Values("Content-Encoding")) > 1 {
		return nil, nil, code.Refuse(415, "code_encoding_unsupported")
	}
	body, err := wire.Decode(raw, r.Header.Get("Content-Encoding"), limit)
	if err != nil {
		return nil, nil, err
	}
	return raw, body, nil
}

type codeRequest struct {
	r           *http.Request
	release     *release.Release
	route       code.Route
	observation code.Request
	inbound     codeIngress
	transport   codeadapter.Transport
	raw         []byte
	body        []byte
}

func (req codeRequest) initialRateEstimate() int64 {
	if req.route.Translates() && req.transport == codeadapter.HTTP && req.inbound.operation != "responses/compact" {
		return req.observation.Estimate - req.observation.OutputCap
	}
	return req.observation.Estimate
}

func (f *Forwarder) forwardCode(w http.ResponseWriter, req codeRequest, recovery *sessions.Recovery, refuse func(error)) {
	ctx := req.r.Context()
	attempt, paid, err := f.prepareCode(req, recovery)
	if err != nil {
		refuse(err)
		return
	}
	if paid != nil {
		defer paid.finish(ctx)
		if err := paid.execute(w, req); err != nil {
			refuse(err)
		}
		return
	}
	defer attempt.finish(ctx)
	payload, err := buildCodePayload(attempt, req.r, req.inbound, req.raw, req.body)
	if err != nil {
		refuse(err)
		return
	}
	if codeadapter.IsRunner(attempt.adapter) {
		if err := attempt.forwardRunner(w, req, payload); err != nil {
			refuse(err)
		}
		return
	}
	compressZstd := attempt.adapter == code.AdapterCodex &&
		attempt.cloakProfile == cloak.ProfileCodexCLI &&
		attempt.endpoint.Operation == "responses" &&
		len(payload.body) >= 1024 &&
		!f.cloakEngine().ZstdSuppressed(attempt.upstreamKey())
	cloaked, err := attempt.cloakRequest(req.r, payload, false, compressZstd)
	if err != nil {
		refuse(code.Refuse(422, "code_translation_unsupported_semantics"))
		return
	}
	needsTransform := attempt.model != attempt.publicModel || cloaked.Uncloaker != nil || payload.translated
	disableCompression := !needsTransform || attempt.adapter == code.AdapterCodex || attempt.adapter == code.AdapterClaude || attempt.cloakProfile == cloak.ProfileNone
	fp := fingerprintConfig(attempt.adapter, attempt.cloakProfile, cloaked.HeaderOrder, disableCompression)
	client, pooled, err := f.codePooledClient(ctx, req.release, attempt, fp)
	if err != nil {
		refuse(err)
		return
	}
	if !pooled {
		defer client.CloseIdleConnections()
	}
	if err := f.paceCodex(ctx, attempt); err != nil {
		refuse(err)
		return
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
	next, recoveryErr := attempt.recover(ctx, upstreamResponse, req.route, recovery, payload.translated)
	if recoveryErr != nil {
		refuse(recoveryErr)
		return
	}
	if next != nil {
		f.forwardCode(w, req, next, refuse)
		return
	}
	deliverCodeResponse(ctx, w, req.r, attempt, upstreamResponse, req.observation, req.inbound, payload, cloaked.Uncloaker)
}

func (f *Forwarder) dispatchCodeHTTP(ctx context.Context, r *http.Request, client *http.Client, attempt *codeAttempt, payload codePayload, cloaked cloak.CloakedRequest, needsTransform, pooled bool) (*http.Response, error) {
	active := cloaked
	for inPlace := 0; ; inPlace++ {
		request, err := buildCodeHTTPRequest(ctx, r, attempt, payload, active, needsTransform, pooled)
		if err != nil {
			return nil, err
		}
		resp, err := client.Do(request)
		if err != nil {
			attempt.transportFailed(ctx, err)
			return nil, code.Refuse(502, "code_upstream_unavailable")
		}
		if active.ContentEncoded == "zstd" && f.isZstdEncodingRefusal(ctx, resp) {
			_ = resp.Body.Close()
			f.cloakEngine().RecordZstdRefusal(attempt.upstreamKey())
			plain, cloakErr := attempt.cloakRequest(r, payload, false, false)
			if cloakErr != nil {
				return nil, code.Refuse(422, "code_translation_unsupported_semantics")
			}
			active = plain
			inPlace--
			continue
		}
		if attempt.adapter == code.AdapterCodex && f.cloak != nil {
			sessionID := active.SessionID
			if sessionID == "" {
				sessionID = attempt.sessionID(r.Header)
			}
			f.cloak.CaptureTurnState(attempt.permit.Account.ID, sessionID, resp.Header)
		}
		retry, delay := f.inspectUpstreamStatus(ctx, attempt, resp, inPlace)
		if !retry {
			return resp, nil
		}
		_ = resp.Body.Close()
		if err := f.sleep(ctx, delay); err != nil {
			return nil, code.Refuse(502, "code_upstream_unavailable")
		}
		if err := f.paceCodex(ctx, attempt); err != nil {
			return nil, err
		}
	}
}

func (f *Forwarder) isZstdEncodingRefusal(ctx context.Context, resp *http.Response) bool {
	if resp.StatusCode == http.StatusUnsupportedMediaType {
		return true
	}
	if resp.StatusCode != http.StatusBadRequest {
		return false
	}
	peeked, readErr := readTranslatedRejection(ctx, resp.Body, (64<<10)+1)
	resp.Body = codeRejectionBody{Reader: io.MultiReader(bytes.NewReader(peeked), resp.Body), Closer: resp.Body}
	if readErr != nil || len(peeked) > 64<<10 {
		return false
	}
	inspected := peeked
	if encoding := resp.Header.Get("Content-Encoding"); encoding != "" {
		if decoded, err := wire.Decode(peeked, encoding, 64<<10); err == nil {
			inspected = decoded
		}
	}
	lower := strings.ToLower(string(inspected))
	for _, marker := range []string{
		"unsupported content-encoding",
		"unknown content-encoding",
		"invalid content-encoding",
		"failed to decompress",
		"error decompressing",
		"cannot decompress",
		"could not decompress",
		"corrupt zstd",
		"zstd decode",
	} {
		if strings.Contains(lower, marker) {
			return true
		}
	}
	return false
}

func (f *Forwarder) inspectUpstreamStatus(ctx context.Context, attempt *codeAttempt, resp *http.Response, inPlace int) (bool, time.Duration) {
	switch resp.StatusCode {
	case http.StatusTooManyRequests, http.StatusForbidden, http.StatusBadRequest, http.StatusUnavailableForLegalReasons:
	default:
		return false, 0
	}
	const maxInspect = 64 << 10
	peeked, readErr := readTranslatedRejection(ctx, resp.Body, maxInspect+1)
	resp.Body = codeRejectionBody{Reader: io.MultiReader(bytes.NewReader(peeked), resp.Body), Closer: resp.Body}
	if readErr != nil {
		return false, 0
	}
	inspected := peeked
	if len(inspected) > maxInspect {
		inspected = inspected[:maxInspect]
	}
	if encoding := resp.Header.Get("Content-Encoding"); encoding != "" {
		if decoded, err := wire.Decode(inspected, encoding, maxInspect); err == nil {
			inspected = decoded
		}
	}
	if resp.StatusCode == http.StatusBadRequest && attempt.usesAnthropicBetas() && f.cloak != nil {
		f.cloak.RecordBetaRefusal(attempt.upstreamKey(), resp.StatusCode, inspected)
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
		delay := clampInPlaceDelay(classification.RetryAt, now)
		f.recordCodexThrottle(attempt, now, now.Add(delay))
		return true, delay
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
		rewritten, err := wire.RewriteRequestModel(body, attempt.publicModel, attempt.model)
		if err != nil {
			return codePayload{}, err
		}
		requestBody = rewritten
	}
	if attempt.endpoint.Target == "" && attempt.endpoint.Protocol == inbound.protocol {
		stripped, changed, err := withoutCarrier(requestBody, codeFamily(inbound.protocol))
		if err != nil {
			return codePayload{}, code.Refuse(400, "code_body_invalid")
		}
		if changed {
			return codePayload{body: stripped, query: r.URL.RawQuery, stripped: true}, nil
		}
		if codeadapter.IsRunner(attempt.adapter) || attempt.model != attempt.publicModel || (attempt.cloakProfile != "" && attempt.cloakProfile != cloak.ProfileNone) {
			return codePayload{body: requestBody, query: r.URL.RawQuery}, nil
		}
		return codePayload{body: raw, query: r.URL.RawQuery, rawBody: true}, nil
	}
	return codeTranslate(attempt, r, codeFamily(inbound.protocol), requestBody)
}

func buildCodeHTTPRequest(ctx context.Context, r *http.Request, attempt *codeAttempt, payload codePayload, cloaked cloak.CloakedRequest, needsTransform, pooled bool) (*http.Request, error) {
	cfg, path := attempt.config, attempt.endpoint.Path(payload.stream)
	// Keep the enrolled plugin address frozen. Go's current inference roots
	// share its approved origin but use protocol-specific paths.
	if attempt.endpoint.AlternateBaseURL != "" && cfg.Endpoint == plans.OpenCodeGoUpstream {
		cfg.Endpoint, path = attempt.endpoint.AlternateBaseURL, attempt.endpoint.AlternateUpstreamPath
	}
	target, err := attempt.forwarder.codeEndpoint(cfg, path, cloaked.Query)
	if err != nil {
		return nil, err
	}
	plain := attempt.cloakProfile == "" || attempt.cloakProfile == cloak.ProfileNone
	rewritten := cloaked.ContentEncoded == "" && (attempt.model != attempt.publicModel || !plain || payload.stripped)
	preserveAcceptEncoding := plain || (attempt.adapter == code.AdapterCodex || attempt.adapter == code.AdapterClaude) && strings.TrimSpace(cloaked.Headers.Get("Accept-Encoding")) != ""
	request, err := newCodeHTTPRequest(ctx, target, cloaked.Body, cloaked.Headers, rewritten, needsTransform, preserveAcceptEncoding)
	if err != nil {
		return nil, err
	}
	if payload.translated {
		request.Header.Set("Content-Type", "application/json")
		if attempt.endpoint.Protocol == code.ProtocolMessages && request.Header.Get("Anthropic-Version") == "" {
			request.Header.Set("Anthropic-Version", anthropicMessagesVersion)
		}
	} else if plain {
		request.Trailer = wire.ForwardTrailers(r.Trailer, r.Header, true)
	}
	frameCodeHTTPRequest(request, pooled)
	normalizeCodeUserAgent(request.Header)
	cloaked.ApplyWireHeaderCasing(request.Header)
	if attempt.adapter == code.AdapterClaude {
		cloak.ApplyClaudeWireHeaderCasing(request.Header)
	}
	return request, nil
}

func newCodeHTTPRequest(ctx context.Context, target string, body []byte, headers http.Header, rewritten, needsTransform, preserveAcceptEncoding bool) (*http.Request, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, target, &codeRequestBody{data: body})
	if err != nil {
		return nil, code.Refuse(502, "code_connection_invalid")
	}
	request.ContentLength = int64(len(body))
	request.Header = headers.Clone()
	if rewritten {
		request.Header.Del("Content-Encoding")
		request.Header.Del("Content-Length")
	}
	if needsTransform {
		request.Header.Del("Content-Length")
		if !preserveAcceptEncoding {
			request.Header.Set("Accept-Encoding", "identity")
		}
	}
	return request, nil
}

func frameCodeHTTPRequest(request *http.Request, pooled bool) {
	if len(request.Trailer) != 0 {
		request.ContentLength = -1
		request.Header.Del("Content-Length")
	}
	request.GetBody = nil
	request.Close = !pooled
}

func normalizeCodeUserAgent(headers http.Header) {
	if ua := headers.Get("User-Agent"); ua == "" || strings.HasPrefix(strings.ToLower(ua), "go-http-client") {
		headers["User-Agent"] = []string{""}
	}
}

func deliverCodeResponse(ctx context.Context, w http.ResponseWriter, r *http.Request, attempt *codeAttempt, response *http.Response, observation code.Request, inbound codeIngress, payload codePayload, uncloaker cloak.ResponseUncloaker) {
	if payload.translated {
		attempt.translateResponse(ctx, w, r, response, observation.Operation.Model, codeFamily(inbound.protocol), payload, uncloaker)
		return
	}
	if payload.stripped {
		w.Header().Set(reasoning.Header, "dropped")
		attempt.forwarder.business.ReasoningDropped(attempt.permit.Binding.RouteID, "incompatible")
	}
	attempt.deliverNativeResponse(ctx, w, response, strings.Join(r.Header.Values("Accept-Encoding"), ","), uncloaker)
}

func hasUnsafeRawPath(raw string) bool {
	lower := strings.ToLower(raw)
	return strings.Contains(lower, "%2f") || strings.Contains(lower, "%5c") ||
		strings.Contains(lower, "%00") || strings.Contains(lower, "%2e") ||
		strings.Contains(raw, "..")
}

func (f *Forwarder) codeBodyLimit() int64 {
	if f.maxBody > 0 {
		return f.maxBody
	}
	return wire.MaxBody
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
