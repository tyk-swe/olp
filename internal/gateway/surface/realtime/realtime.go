package realtime

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"time"

	"github.com/coder/websocket"
	"github.com/tyk-swe/olp/internal/domain/attribution"
	"github.com/tyk-swe/olp/internal/domain/ids"
	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	domainsurface "github.com/tyk-swe/olp/internal/domain/surface"
	"github.com/tyk-swe/olp/internal/gateway/duplex"
	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/gateway/ingress"
	"github.com/tyk-swe/olp/internal/gateway/kernel"
	keyauthority "github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/platform/upstream"
	"github.com/tyk-swe/olp/internal/routing"
	"github.com/tyk-swe/olp/internal/usage"
)

const realtimeSession = time.Hour

const realtimePing = 30 * time.Second

var errRealtimeAuthorityRevoked = errors.New("realtime authority revoked")
var errRealtimeClientClosed = errors.New("realtime client disconnected")
var errRealtimeResponseIncomplete = errors.New("realtime response ended before its terminal event")

// realtimeCredentialError ends a realtime session whose provider credential
// is no longer eligible; the session's failure names why.
type realtimeCredentialError struct{ eligibility routing.Eligibility }

func (e *realtimeCredentialError) Error() string {
	return "realtime provider credential " + string(e.eligibility)
}

type sessionTurn struct {
	surface
	r         *http.Request
	x         *kernel.Run
	authority keyauthority.Authority
	token     string
	end       *sessionEnd
}

type sessionEnd struct {
	pin *kernel.Pin
}

func (s surface) realtime(w http.ResponseWriter, r *http.Request) {
	x := s.kernel.Entry.SessionCall(w, r, wire.Realtime, "realtime")
	refuse := func(e *fault.Error) { s.kernel.Entry.Refuse(x, w, e) }
	handshake := duplex.SessionHandshake{
		OriginForbidden: "This origin is not allowed to open realtime sessions.",
		UpgradeRequired: "This endpoint requires a WebSocket upgrade request.",
		UpgradeFailed:   "The WebSocket upgrade could not be completed.",
	}
	handshake.ServeSession(r, s.kernel.Entry.Gate, s.kernel.Entry.BrowserOriginAllowed, refuse, func() {
		authority, token, e := s.admitRealtimeCaller(x, r)
		if e != nil {
			refuse(e)
			return
		}
		t := sessionTurn{surface: s, r: r, x: x, authority: authority, token: token, end: &sessionEnd{}}
		route, e := t.route()
		if e != nil {
			refuse(e)
			return
		}
		subprotocols, err := routing.ParseRealtimeSubprotocols(r.Header.Values("Sec-WebSocket-Protocol"))
		if err != nil {
			refuse(fault.InvalidRequest("invalid_websocket_subprotocol", err.Error(), new("Sec-WebSocket-Protocol")))
			return
		}
		openAIBeta, err := routing.ParseRealtimeOpenAIBeta(r.Header.Values("OpenAI-Beta"))
		if err != nil {
			refuse(fault.InvalidRequest("invalid_openai_beta", err.Error(), new("OpenAI-Beta")))
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), realtimeSession)
		defer cancel()
		x.Input.SessionEstimate()
		defer func() { s.kernel.Sessions.SettleSession(r.Context(), x, t.end.pin) }()
		pin, e := t.pin(ctx, route)
		if e != nil {
			refuse(e)
			return
		}
		if e := t.reserve(ctx, route); e != nil {
			refuse(e)
			return
		}
		dialURL, e := t.dialURL(pin)
		if e != nil {
			refuse(e)
			return
		}
		dialOpts := kernel.RealtimeDialOptions{Subprotocols: subprotocols}
		if openAIBeta != "" {
			dialOpts.Headers = http.Header{"OpenAI-Beta": {openAIBeta}}
		}
		conn, e := s.kernel.Sessions.RealtimeDialWithOptions(ctx, x, pin, dialURL, dialOpts)
		if e != nil {
			refuse(e)
			return
		}
		defer duplex.CloseNormally(conn)
		if selected := conn.Subprotocol(); selected != "" {
			handshake.Subprotocols = []string{selected}
		}
		handshake.WithClient(w, r, refuse, func(client *websocket.Conn) {
			t.relay(ctx, route, pin, client, conn)
		})
	})
}

func (s surface) admitRealtimeCaller(x *kernel.Run, r *http.Request) (keyauthority.Authority, string, *fault.Error) {
	token := ingress.BearerToken(r)
	if token == "" {
		return keyauthority.Authority{}, "", fault.AuthenticationError("missing_authorization", "Provide an Authorization bearer API key.")
	}
	values := r.Header.Values(attribution.Header)
	if len(values) == 0 {
		values = r.URL.Query()["attribution"]
	}
	return s.kernel.Entry.AuthenticateSession(r, x, token, values)
}

func (t sessionTurn) route() (*routing.Route, *fault.Error) {
	slug := t.r.URL.Query().Get("model")
	if !ids.ValidRouteSlug(slug) {
		return nil, fault.InvalidRequest("invalid_value", "model must name a published route slug.", new("model"))
	}
	snapshot := t.x.Snapshot()
	route, suffix, ok := snapshot.ResolveBoundRoute(slug)
	if !ok {
		return nil, fault.ModelNotFound(slug)
	}
	t.x.Plan.Leg.BindRoute(&route, suffix)
	if !t.authority.Allows("inference", route.Slug, route.ProjectID, t.kernel.Entry.Now()) {
		return nil, fault.PermissionError("route_forbidden", "This API key is not allowed to use the model `"+route.Slug+"`.")
	}
	if !slices.Contains(route.Operations, "realtime") {
		return nil, fault.InvalidRequest("invalid_request", "The model `"+route.Slug+"` does not allow realtime sessions.", nil)
	}
	if e := t.x.GuardrailSurfaceGate(&route); e != nil {
		return nil, e
	}
	if t.x.Plan.Strict() {
		if e := strictRealtimeHandshake(snapshot, &route, slug, t.r); e != nil {
			return nil, e
		}
	}
	return &route, nil
}

func (t sessionTurn) pin(ctx context.Context, route *routing.Route) (*kernel.Pin, *fault.Error) {
	var p *kernel.Pin
	var e *fault.Error
	if t.x.Plan.Strict() {
		// Realtime has an operation-owned duplex contract. Retained Responses
		// eligibility and the unary codec say nothing about a native session.
		p, e = t.kernel.Retained.SelectPinSurface(ctx, t.x, route, "realtime", "openai", "realtime", func(provider *routing.Provider, model string) bool {
			return provider.Connector().Supports("realtime", "openai", "realtime") && provider.Supports(model, "realtime", "openai", "realtime")
		})
	} else {
		p, e = t.kernel.Retained.SelectPin(ctx, t.x, route, "realtime", "realtime")
	}
	t.end.pin = p
	if e != nil {
		return p, e
	}
	if t.x.Plan.Strict() {
		if _, ok := t.x.Snapshot().RealtimeTemplate(route, p.Target.ID); !ok {
			return p, fault.PolicyUnavailable("realtime_contract_unavailable", "The selected target has no compiled strict realtime contract.")
		}
	}
	return p, nil
}

func (t sessionTurn) reserve(ctx context.Context, route *routing.Route) *fault.Error {
	if e := t.kernel.Retained.ReserveState(ctx, t.x, t.authority, realtimeSession); e != nil {
		return e
	}
	if e := t.kernel.Plan.ReserveSessionCost(ctx, t.x, t.authority, t.end.pin, realtimeSession); e != nil {
		return e
	}
	return nil
}

func (t sessionTurn) dialURL(p *kernel.Pin) (string, *fault.Error) {
	dialURL, e := realtimeURL(p)
	if e != nil {
		return "", e
	}
	if err := duplex.ValidateWebSocketEndpoint(t.kernel.Egress, dialURL); err != nil {
		return "", fault.ServerError(http.StatusBadGateway, "upstream_error", "The provider address is not permitted by egress policy.")
	}
	return dialURL, nil
}

func (t sessionTurn) relay(ctx context.Context, route *routing.Route, p *kernel.Pin, client, conn *websocket.Conn) {
	terminalStatus := http.StatusOK
	if t.x.Plan.Strict() {
		// A strict WebSocket has already committed HTTP 101 at this boundary.
		// Later transport errors are carried by close frames and the Attempt.
		terminalStatus = http.StatusSwitchingProtocols
	}
	limit := t.kernel.Entry.Config.MaxEventBytes
	if limit <= 0 {
		limit = 1 << 20
	}
	client.SetReadLimit(domainsurface.LowerBodyLimit(limit, route.MaxBodyBytes))
	conn.SetReadLimit(limit)
	t.x.Accounting.MarkDispatched()
	result, relayErr := t.surface.relayRealtime(ctx, t.x, p, client, conn, t.token, t.authority.ID)
	t.kernel.Sessions.EndRelay(t.x)
	t.finishRelay(terminalStatus, result, relayErr)
}

func (t sessionTurn) finishRelay(terminalStatus int, result relayResult, relayErr error) {
	x := t.x
	class := kernel.ClassProtocol
	cancelled := false
	var ineligible *realtimeCredentialError
	if relayErr != nil {
		switch {
		case errors.Is(relayErr, errRealtimeAuthorityRevoked), errors.As(relayErr, &ineligible):
			class = kernel.ClassCredential
		case errors.Is(relayErr, errRealtimeClientClosed):
			class, cancelled = kernel.ClassCancelled, true
		case errors.Is(relayErr, context.Canceled):
			class, cancelled = kernel.ClassCancelled, true
		case errors.Is(relayErr, context.DeadlineExceeded):
			class = kernel.ClassTimeout
		}
	}
	if fact := x.Accounting.LastAttemptFact(); fact != nil {
		if fact.Interaction != nil {
			if result.delivered {
				fact.Interaction.ClientState = usage.ClientPartial
			}
			if relayErr == nil {
				fact.Interaction.UpstreamState = upstream.Terminal
				fact.Interaction.ClientState = usage.ClientTerminal
			} else {
				fact.Interaction.UpstreamState = upstream.Unknown
			}
		}
		fact.ObserveUsage(result.usage, result.complete && relayErr == nil)
		fact.RecordEvidence(true)
		if relayErr != nil {
			fact.Class = class
		}
	}
	if relayErr == nil {
		t.kernel.Settle.Finish(x, &kernel.Outcome{Committed: true}, terminalStatus)
		return
	}
	x.Accounting.Failure = fault.ServerError(http.StatusBadGateway, "realtime_incomplete", "The realtime session ended without a complete transport contract.")
	switch {
	case errors.Is(relayErr, errRealtimeAuthorityRevoked):
		x.Accounting.Failure = fault.PermissionError("key_revoked", "The realtime session no longer has route authority.")
	case errors.As(relayErr, &ineligible):
		x.Accounting.Failure = fault.PermissionError("provider_credential_"+string(ineligible.eligibility), "The realtime provider credential is no longer eligible.")
	case class == kernel.ClassCancelled:
		x.Accounting.Failure = kernel.ClassFailure(kernel.ClassCancelled)
	case class == kernel.ClassTimeout:
		x.Accounting.Failure = kernel.ClassFailure(kernel.ClassTimeout)
	}
	status := x.Accounting.Failure.Status
	if x.Plan.Strict() {
		status = terminalStatus
	}
	t.kernel.Settle.Finish(x, &kernel.Outcome{Err: x.Accounting.Failure, Committed: true, Cancelled: cancelled}, status)
}

func strictRealtimeHandshake(snapshot *routing.View, route *routing.Route, slug string, r *http.Request) *fault.Error {
	for _, target := range route.Targets {
		template, ok := snapshot.RealtimeTemplate(route, target.ID)
		if !ok {
			continue
		}
		if err := template.AdmitHandshake(r.URL.RawQuery, r.Header, slug); err != nil {
			if refusal, ok := errors.AsType[*oif.Incompatibility](err); ok {
				parameter := refusal.Field
				return fault.InvalidRequest(refusal.Code, refusal.Message, &parameter)
			}
			return fault.InvalidRequest("realtime_control_unavailable", "The realtime handshake is not qualified by this strict route.", nil)
		}
		return nil
	}
	return fault.PolicyUnavailable("realtime_contract_unavailable", "The route has no compiled strict OpenAI realtime target.")
}

func realtimeURL(p *kernel.Pin) (string, *fault.Error) {
	endpoint, err := p.Provider.Connector().RealtimeURL(p.Model)
	if err != nil {
		return "", fault.ServerError(http.StatusBadGateway, "upstream_error", "The provider profile cannot address this realtime model.")
	}
	return endpoint, nil
}
