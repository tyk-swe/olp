package code

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net/http"
	"strings"
	"time"

	"github.com/coder/websocket"
	"github.com/tyk-swe/olp/internal/code"
	"github.com/tyk-swe/olp/internal/code/adapter"
	"github.com/tyk-swe/olp/internal/code/cloak"
	"github.com/tyk-swe/olp/internal/code/wire"
	"github.com/tyk-swe/olp/internal/domain/surface"
	"github.com/tyk-swe/olp/internal/gateway/code/internal/requestpolicy"
	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/gateway/ingress"
	keyauthority "github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/release"
	"github.com/tyk-swe/olp/internal/routing"
)

type codeMessage struct {
	kind websocket.MessageType
	body []byte
	err  error
}

func codeRead(ctx context.Context, conn *websocket.Conn) <-chan codeMessage {
	ch := make(chan codeMessage)
	go func() {
		defer close(ch)
		for {
			kind, body, err := conn.Read(ctx)
			select {
			case ch <- codeMessage{kind, body, err}:
			case <-ctx.Done():
				return
			}
			if err != nil {
				return
			}
		}
	}()
	return ch
}

func codeWrite(ctx context.Context, conn *websocket.Conn, kind websocket.MessageType, body []byte) error {
	ctx, cancel := context.WithTimeout(ctx, fault.ResponseWriteTimeout)
	defer cancel()
	return conn.Write(ctx, kind, body)
}

func codeClosePeer(peer *websocket.Conn, err error) {
	if close, ok := errors.AsType[websocket.CloseError](err); ok {
		_ = peer.Close(close.Code, close.Reason)
	}
}

type codeWebSocketHandshake struct {
	identity   code.Identity
	labels     map[string]string
	connection *codeAttempt
	client     *http.Client
	target     string
}

func (f *Forwarder) prepareCodeWebSocket(r *http.Request, release *release.Release, route code.Route, authority keyauthority.Authority, inbound codeIngress) (codeWebSocketHandshake, error) {
	var handshake codeWebSocketHandshake
	identity, err := codeConnectionIdentity(inbound.identity, r.Header)
	if err != nil {
		return handshake, err
	}
	handshake.identity = identity
	model, err := codexWebSocketModel(r.Header)
	if err != nil {
		return handshake, err
	}
	if model != "" {
		resolved, err := route.ResolveModel(code.Operation{Model: model})
		if err != nil {
			return handshake, err
		}
		if _, paid := route.PaidTargets[resolved.Model]; paid {
			return handshake, code.Refuse(400, "code_paid_operation_unsupported")
		}
		if len(release.Snapshot().CodeModelProviders(route, inbound.path, resolved.Model, adapter.WebSocket)) == 0 {
			return handshake, code.Refuse(400, "code_operation_unsupported")
		}
	}
	permit, err := f.ledger.BindConnection(r.Context(), route, authority.ID, identity, model, release.Snapshot().CodeProviders(route, inbound.path, adapter.WebSocket))
	if err != nil {
		return handshake, err
	}
	operation, err := func() (code.Operation, error) {
		if model == "" {
			return code.Operation{}, nil
		}
		return route.ResolvePinnedModel(code.Operation{Model: model}, []code.Pin{permit.Pin})
	}()
	if err != nil {
		return handshake, err
	}
	current, err := requestpolicy.BindWorkload(permit.Authority, authority)
	if err != nil {
		return handshake, err
	}
	permit.Authority = current
	labels, failure := ingress.ParseAttribution(r, permit.Authority)
	if failure != nil {
		return handshake, code.Refuse(failure.Status, "code_"+failure.Code)
	}
	handshake.labels = labels
	if failure := f.gate.CheckKeyAddress(r, permit.Authority); failure != nil {
		return handshake, code.Refuse(failure.Status, "code_ip_not_allowed")
	}
	target, err := resolveCodeTarget(release.Snapshot(), route, permit.Account.ProviderID, permit.Pin.TargetModel, inbound, adapter.WebSocket)
	if err != nil {
		return handshake, err
	}
	auth, err := f.authorizer.AuthorizeCode(r.Context(), target.config, permit.Account, target.dispatchDescriptor())
	if err != nil {
		return handshake, code.Refuse(503, "code_account_unavailable")
	}
	if err := target.adapter.ValidateAuthorization(target.endpoint, auth, permit.Pin.Principal); err != nil {
		// Keep the handshake'f existing principal-refusal envelope.
		if requestpolicy.Refusal(err).Code == "code_principal_mismatch" {
			err = code.Refuse(503, "code_account_unavailable")
		}
		return handshake, err
	}
	client := wire.CodexHeaderClient(r.Header)
	handshake.connection = &codeAttempt{
		attemptSpec: attemptSpec{
			model:              operation.Model,
			cloakProfile:       resolveCloakProfile(target, route, inbound, operation.Model, client),
			nativeClient:       client,
			identityOriginator: target.adapter.CompatibilityOriginator(route),
			adapter:            target.adapter.Adapter,
			forwarder:          f,
			permit:             permit,
			config:             target.config,
			auth:               auth,
			endpoint:           target.endpoint,
			conversationID:     identity.Conversation,
			subagent:           identity.Parent != "",
			upstreamHost:       endpointHost(target.config.Endpoint),
		},
		observer: codeObserver(target.endpoint, 1),
	}
	handshake.client, err = f.codeWebSocketClient(r.Context(), release, handshake.connection)
	if err != nil {
		return handshake, err
	}
	handshake.target, err = f.codeEndpoint(target.config, target.endpoint.UpstreamPath, r.URL.RawQuery)
	if err != nil {
		handshake.client.CloseIdleConnections()
		return handshake, err
	}
	return handshake, nil
}

func codexWebSocketModel(headers http.Header) (string, error) {
	explicit := headers.Values("X-OLP-Code-Model")
	if len(explicit) > 1 || len(explicit) == 1 && strings.TrimSpace(explicit[0]) == "" {
		return "", code.Refuse(400, "code_model_invalid")
	}
	if meta := strings.TrimSpace(headers.Get("X-Codex-Turn-Metadata")); meta != "" && len(meta) <= 64<<10 {
		var parsed struct {
			Model string `json:"model"`
		}
		if json.Unmarshal([]byte(meta), &parsed) == nil {
			if model := strings.TrimSpace(parsed.Model); model != "" && code.ValidateModels([]string{model}) == nil {
				return model, nil
			}
		}
	}
	if len(explicit) == 1 {
		return explicit[0], nil
	}
	return "", nil
}

func (f *Forwarder) codeWebSocket(w http.ResponseWriter, r *http.Request, release *release.Release, route code.Route, authority keyauthority.Authority, inbound codeIngress) {
	reject := func(err error) { f.codeRefuse(w, r, route, authority.ID, authority.EndUserDigest, err) }
	handshake, err := f.prepareCodeWebSocket(r, release, route, authority, inbound)
	if err != nil {
		reject(err)
		return
	}
	defer handshake.client.CloseIdleConnections()
	upstream, client, ok := f.connectCodeWebSocket(w, r, route, handshake, reject)
	if !ok {
		return
	}
	defer func() { _ = upstream.CloseNow() }()
	defer func() { _ = client.CloseNow() }()
	ctx, cancel := context.WithTimeout(r.Context(), time.Hour)
	defer cancel()
	loop := &codeWSLoop{
		f: f, r: r, release: release, route: route, authority: authority, inbound: inbound,
		handshake: handshake, client: client, upstream: upstream,
		identity: handshake.identity, account: handshake.connection.permit.Account.ID,
	}
	defer loop.cleanup(ctx)
	loop.run(ctx)
}

func (f *Forwarder) connectCodeWebSocket(w http.ResponseWriter, r *http.Request, route code.Route, handshake codeWebSocketHandshake, reject func(error)) (*websocket.Conn, *websocket.Conn, bool) {
	connection, httpClient := handshake.connection, handshake.client
	cloaked, cloakErr := connection.cloakRequest(r, codePayload{query: r.URL.RawQuery}, true, false)
	if cloakErr != nil {
		reject(code.Refuse(422, "code_translation_unsupported_semantics"))
		return nil, nil, false
	}
	connection.isolatedSession = cloaked.SessionID
	headers := cloaked.Headers
	for _, name := range []string{"Sec-Websocket-Key", "Sec-Websocket-Version", "Sec-Websocket-Extensions", "Sec-Websocket-Protocol", "Content-Length"} {
		headers.Del(name)
	}
	if ua := headers.Get("User-Agent"); ua == "" || strings.HasPrefix(strings.ToLower(ua), "go-http-client") {
		headers["User-Agent"] = []string{""}
	}
	forwarded := false
	httpClient.Transport = &codeHandshakeTransport{base: httpClient.Transport, reject: func(response *http.Response) {
		forwarded = true
		forwardCodeHandshakeRejection(r.Context(), w, connection, response)
	}}
	if err := f.paceCodex(r.Context(), connection); err != nil {
		reject(err)
		return nil, nil, false
	}
	dialCtx, dialCancel := context.WithTimeout(r.Context(), 30*time.Second)
	upstream, response, err := websocket.Dial(dialCtx, handshake.target, &websocket.DialOptions{HTTPClient: httpClient, HTTPHeader: headers, CompressionMode: websocket.CompressionDisabled})
	dialCancel()
	if response != nil && !forwarded {
		if connection.adapter == code.AdapterCodex && f.cloak != nil {
			sessionID := cloaked.SessionID
			if sessionID == "" {
				sessionID = connection.sessionID(r.Header)
			}
			f.cloak.CaptureTurnState(connection.permit.Account.ID, sessionID, response.Header)
		}
		connection.response(r.Context(), response.StatusCode, response.Header)
	}
	if err != nil {
		connection.flushPendingHealth(r.Context())
		if !forwarded {
			reject(code.Refuse(502, "code_upstream_unavailable"))
		}
		return nil, nil, false
	}
	responseHeaders := wire.ForwardHeaders(response.Header, false)
	for _, name := range []string{"Sec-Websocket-Accept", "Sec-Websocket-Extensions", "Sec-Websocket-Protocol", "Content-Length"} {
		responseHeaders.Del(name)
	}
	maps.Copy(w.Header(), responseHeaders)
	client, err := websocket.Accept(w, r, &websocket.AcceptOptions{CompressionMode: websocket.CompressionDisabled})
	if err != nil {
		_ = upstream.CloseNow()
		return nil, nil, false
	}
	client.SetReadLimit(surface.LowerBodyLimit(f.codeBodyLimit(), route.MaxBodyBytes))
	upstream.SetReadLimit(wire.MaxBody)
	return upstream, client, true
}

type codeWSLoop struct {
	f              *Forwarder
	r              *http.Request
	release        *release.Release
	route          code.Route
	authority      keyauthority.Authority
	inbound        codeIngress
	handshake      codeWebSocketHandshake
	client         *websocket.Conn
	upstream       *websocket.Conn
	stopGeneration context.CancelFunc
	active         *codeAttempt
	identity       code.Identity
	account        string
}

func (l *codeWSLoop) cleanup(ctx context.Context) {
	if l.stopGeneration != nil {
		l.stopGeneration()
		l.stopGeneration = nil
	}
	if l.active != nil {
		_ = l.upstream.CloseNow()
		l.active.finish(ctx)
	}
}

func (l *codeWSLoop) refuse(ctx context.Context, err error) {
	if l.active != nil {
		l.active.outcome(ctx, code.Outcome{Origin: "gateway", Kind: "rejected"})
	}
	refusal := requestpolicy.Refusal(err)
	l.f.recordCodeRefusal(ctx, l.route, l.authority.ID, l.authority.EndUserDigest, refusal.Code)
	if refusal.Code == "code_account_busy" {
		_ = l.client.Close(websocket.StatusTryAgainLater, refusal.Code)
		return
	}
	_ = l.client.Close(websocket.StatusPolicyViolation, refusal.Code)
}

func (l *codeWSLoop) run(ctx context.Context) {
	clientMessages := codeRead(ctx, l.client)
	upstreamMessages := codeRead(ctx, l.upstream)
	var authorityTick <-chan time.Time
	if l.authority.WorkloadIssuerID != nil {
		ticker := time.NewTicker(ingress.ReauthInterval)
		defer ticker.Stop()
		authorityTick = ticker.C
	}
	genCtx := ctx
	var generationDone <-chan struct{}
	for {
		select {
		case <-authorityTick:
			fresh, problem := l.f.gate.Authenticate(l.r, "inference")
			if problem != nil || fresh.ID != l.authority.ID || fresh.EndUserDigest != l.authority.EndUserDigest || !fresh.Allows("inference", l.route.Slug, &l.route.ProjectID, l.f.now()) || !fresh.AllowsAttribution(l.handshake.labels) {
				l.refuse(ctx, code.Refuse(403, "code_authority_revoked"))
				return
			}
		case <-ctx.Done():
			return
		case <-generationDone:
			return
		case message, open := <-clientMessages:
			nextGen, ok := l.handleClient(ctx, message, open)
			if !ok {
				return
			}
			genCtx, generationDone = nextGen, nextGen.Done()
		case message, open := <-upstreamMessages:
			finished, ok := l.handleUpstream(ctx, genCtx, message, open)
			if !ok {
				return
			}
			if finished {
				genCtx, generationDone = ctx, nil
			}
		}
	}
}

func (l *codeWSLoop) handleClient(ctx context.Context, message codeMessage, open bool) (context.Context, bool) {
	if !open || message.err != nil {
		if l.active != nil {
			l.active.outcome(ctx, code.Outcome{Origin: "client", Kind: "canceled"})
		}
		codeClosePeer(l.upstream, message.err)
		return nil, false
	}
	if message.kind != websocket.MessageText && message.kind != websocket.MessageBinary {
		l.refuse(ctx, code.Refuse(400, "code_operation_unsupported"))
		return nil, false
	}
	if l.active != nil {
		l.refuse(ctx, code.Refuse(409, "code_generation_pending"))
		return nil, false
	}
	observation, err := classifyCode(l.inbound, message.body, l.r.Header, true)
	if err != nil {
		l.refuse(ctx, err)
		return nil, false
	}
	if l.identity.Conversation != "" && observation.Operation.Identity != l.identity {
		l.refuse(ctx, code.Refuse(409, "code_identity_changed"))
		return nil, false
	}
	genCtx, stop := context.WithTimeout(ctx, codeGenerationTimeout)
	l.stopGeneration = stop
	l.active, _, err = l.f.prepareCode(codeRequest{
		r: l.r.WithContext(genCtx), release: l.release, route: l.route, observation: observation,
		inbound: l.inbound, transport: adapter.WebSocket, body: message.body,
	}, nil)
	if err != nil {
		l.refuse(ctx, err)
		return nil, false
	}
	if l.account != "" && l.active.permit.Account.ID != l.account {
		l.refuse(ctx, code.Refuse(409, "code_pin_changed"))
		return nil, false
	}
	l.identity, l.account = observation.Operation.Identity, l.active.permit.Account.ID
	connection := l.handshake.connection
	l.active.auth = connection.auth
	if l.f.runtime.Eligibility(connection.auth.CredentialID) != routing.Eligible {
		l.refuse(ctx, code.Refuse(503, "code_account_unavailable"))
		return nil, false
	}
	if network := connection.config.Options.Network; network != nil && network.CredentialID != "" && l.f.runtime.Eligibility(network.CredentialID) != routing.Eligible {
		l.refuse(ctx, code.Refuse(503, "code_network_credential_unavailable"))
		return nil, false
	}
	body, stripped, err := withoutCarrier(message.body, codeFamily(l.inbound.protocol))
	if err != nil {
		l.refuse(ctx, code.Refuse(400, "code_body_invalid"))
		return nil, false
	}
	if stripped {
		l.f.business.ReasoningDropped(l.route.Slug, "incompatible")
	}
	if l.active.model != l.active.publicModel {
		body, err = wire.RewriteRequestModel(body, l.active.publicModel, l.active.model)
		if err != nil {
			l.refuse(ctx, err)
			return nil, false
		}
	}
	if l.active.adapter == code.AdapterCodex {
		body, err = l.codexMessage(body)
		if err != nil {
			l.refuse(ctx, code.Refuse(422, "code_translation_unsupported_semantics"))
			return nil, false
		}
	}
	if err := l.f.paceCodex(genCtx, l.active); err != nil {
		l.refuse(ctx, err)
		return nil, false
	}
	if err := l.active.dispatch(genCtx); err != nil {
		l.refuse(ctx, err)
		return nil, false
	}
	if err := codeWrite(genCtx, l.upstream, message.kind, body); err != nil {
		l.active.transportFailed(ctx, err)
		return nil, false
	}
	return genCtx, true
}

func (l *codeWSLoop) codexMessage(body []byte) ([]byte, error) {
	connection := l.handshake.connection
	session := l.active.sessionID(l.r.Header)
	if l.active.cloakProfile != cloak.ProfileNone || connection.cloakProfile != cloak.ProfileNone {
		return l.f.cloakEngine().ShapeCodexWebSocketMessage(l.account, session, body, l.active.nativeClient == adapter.ClientCodex)
	}
	if connection.isolatedSession != "" && connection.isolatedSession != session {
		rewritten, _, err := cloak.RewriteCodexPromptCacheKey(body, connection.isolatedSession)
		return rewritten, err
	}
	return body, nil
}

func (l *codeWSLoop) handleUpstream(ctx, genCtx context.Context, message codeMessage, open bool) (finished bool, ok bool) {
	if !open {
		return false, false
	}
	if message.err != nil {
		if l.active != nil {
			l.active.transportFailed(ctx, message.err)
		}
		codeClosePeer(l.client, message.err)
		return false, false
	}
	observer := l.handshake.connection.observer
	if l.active != nil {
		observer = l.active.observer
	}
	observation := observer.Event(message.body)
	if l.active != nil {
		l.active.observe(ctx, observation)
	} else if observation.Allowance != nil {
		l.handshake.connection.observeAllowance(ctx, *observation.Allowance)
	}
	body := message.body
	if l.active != nil && l.active.model != l.active.publicModel {
		body = codeModelEvent(message.body, l.active.endpoint.Protocol, l.active.model, l.active.publicModel)
	}
	if err := codeWrite(genCtx, l.client, message.kind, body); err != nil {
		if l.active != nil {
			l.active.outcome(ctx, code.Outcome{Origin: "client", Kind: "canceled"})
		}
		return false, false
	}
	if observation.Terminal && l.active != nil {
		l.active.finish(ctx)
		l.active = nil
		l.stopGeneration()
		l.stopGeneration = nil
		return true, true
	}
	return false, true
}

func forwardCodeHandshakeRejection(ctx context.Context, w http.ResponseWriter, attempt *codeAttempt, response *http.Response) {
	attempt.response(ctx, response.StatusCode, response.Header)
	maps.Copy(w.Header(), wire.ForwardHeaders(response.Header, false))
	for name := range wire.ForwardTrailers(response.Trailer, response.Header, false) {
		w.Header().Add("Trailer", name)
	}
	w.WriteHeader(response.StatusCode)
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(fault.ResponseWriteTimeout))
	writer := flushingHandshakeWriter{w}
	body, readErr := io.ReadAll(io.TeeReader(io.LimitReader(response.Body, wire.MaxBody+1), writer))
	if readErr == nil {
		if _, err := io.Copy(writer, response.Body); err == nil && response.StatusCode >= 400 {
			attempt.observeEncodedUnary(ctx, body, response.Header.Get("Content-Encoding"))
		}
	}
	for name, values := range wire.ForwardTrailers(response.Trailer, response.Header, false) {
		w.Header()[http.TrailerPrefix+name] = values
	}
}

type flushingHandshakeWriter struct {
	http.ResponseWriter
}

func (w flushingHandshakeWriter) Write(body []byte) (int, error) {
	n, err := w.ResponseWriter.Write(body)
	if err == nil {
		_ = http.NewResponseController(w.ResponseWriter).Flush()
	}
	return n, err
}

type codeHandshakeTransport struct {
	base   http.RoundTripper
	reject func(*http.Response)
}

func (t *codeHandshakeTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	response, err := t.base.RoundTrip(request)
	if err == nil && response.StatusCode != http.StatusSwitchingProtocols {
		t.reject(response)
		_ = response.Body.Close()
		response.Body = io.NopCloser(strings.NewReader(""))
	}
	return response, err
}
