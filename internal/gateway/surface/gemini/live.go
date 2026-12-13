package gemini

import (
	"context"
	"net/http"
	"slices"
	"time"

	"github.com/coder/websocket"
	"github.com/tyk-swe/olp/internal/domain/attribution"
	"github.com/tyk-swe/olp/internal/domain/ids"
	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/protocols/gemini"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/domain/surface"
	"github.com/tyk-swe/olp/internal/gateway/duplex"
	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/gateway/ingress"
	"github.com/tyk-swe/olp/internal/gateway/kernel"
	"github.com/tyk-swe/olp/internal/gateway/quota"
	keyauthority "github.com/tyk-swe/olp/internal/identity/authority"
	platformupstream "github.com/tyk-swe/olp/internal/platform/upstream"
	"github.com/tyk-swe/olp/internal/routing"
	"github.com/tyk-swe/olp/internal/usage"
)

const liveSession = time.Hour

const livePing = 30 * time.Second

type liveTurn struct {
	liveSurface
	r         *http.Request
	x         *kernel.Run
	authority keyauthority.Authority
	token     string
	end       *liveEnd
}

type liveEnd struct {
	pin    *kernel.Pin
	status int
	out    *kernel.Outcome
}

func (t liveTurn) recordFailure(e *fault.Error) {
	t.x.Accounting.Failure, t.end.status = e, e.Status
}

func (s liveSurface) live(w http.ResponseWriter, r *http.Request) {
	x := s.kernel.Entry.SessionCall(w, r, wire.GeminiLive, "realtime")
	end := &liveEnd{status: http.StatusInternalServerError}
	defer func() { s.kernel.Settle.Finish(x, end.out, end.status) }()
	fail := func(e *fault.Error) {
		x.Accounting.Failure, end.status = e, e.Status
		fault.WriteSurfaceError(w, e, "gemini")
	}
	handshake := duplex.SessionHandshake{
		OriginForbidden: "This origin is not allowed to open Live sessions.",
		UpgradeRequired: "Gemini Live requires a WebSocket upgrade.",
		UpgradeFailed:   "The Live WebSocket upgrade failed.",
	}
	handshake.ServeSession(r, s.kernel.Entry.Gate, s.kernel.Entry.BrowserOriginAllowed, fail, func() {
		authority, token, e := s.admitLiveCaller(x, r)
		if e != nil {
			fail(e)
			return
		}
		t := liveTurn{liveSurface: s, r: r, x: x, authority: authority, token: token, end: end}
		ctx, cancel := context.WithTimeout(r.Context(), liveSession)
		defer cancel()
		handshake.WithClient(w, r, fail, func(client *websocket.Conn) {
			t.run(ctx, cancel, client)
		})
	})
}

func (t liveTurn) run(ctx context.Context, cancel context.CancelFunc, client *websocket.Conn) {
	setup, _, limit, route, ce := t.readSetup(ctx, client)
	if ce != nil {
		t.recordFailure(duplex.FailClose(client, ce))
		return
	}
	t.x.Input.SessionEstimate()
	if e := t.kernel.Retained.ReserveState(ctx, t.x, t.authority, liveSession); e != nil {
		t.recordFailure(duplex.FailClose(client, duplex.PolicyClose(e, "admission refused")))
		return
	}
	defer func() { t.kernel.Sessions.SettleSession(t.r.Context(), t.x, t.end.pin) }()
	pin, ce := t.pinAndReserve(ctx, route)
	if ce != nil {
		t.recordFailure(duplex.FailClose(client, ce))
		return
	}
	upstream, ce := t.dispatchSetup(ctx, cancel, client, pin, setup, limit)
	if upstream != nil {
		defer t.kernel.Sessions.EndRelay(t.x)
		defer duplex.CloseNormally(upstream)
	}
	if ce != nil {
		t.recordFailure(duplex.FailClose(client, ce))
		return
	}
	usageRecord, complete, relayErr := t.relayLive(ctx, t.x, pin, client, upstream, t.token, int(limit))
	t.finishRelay(usageRecord, complete, relayErr)
}

func (s liveSurface) admitLiveCaller(x *kernel.Run, r *http.Request) (keyauthority.Authority, string, *fault.Error) {
	token, e := ingress.GeminiClientKey(r)
	if e != nil {
		return keyauthority.Authority{}, "", e
	}
	return s.kernel.Entry.AuthenticateSession(r, x, token, r.Header.Values(attribution.Header))
}

func (t liveTurn) readSetup(ctx context.Context, client *websocket.Conn) (gemini.LiveSetup, []byte, int64, *routing.Route, *duplex.CloseError) {
	limit := t.kernel.Entry.Config.MaxEventBytes
	if limit <= 0 {
		limit = 1 << 20
	}
	client.SetReadLimit(limit)
	setupCtx, stopSetup := context.WithTimeout(ctx, kernel.RequestBodyTimeout)
	messageType, initial, err := client.Read(setupCtx)
	stopSetup()
	if err != nil || (messageType != websocket.MessageText && messageType != websocket.MessageBinary) {
		return gemini.LiveSetup{}, nil, limit, nil, duplex.PolicyClose(fault.InvalidRequest("invalid_live_setup", "Gemini Live requires a setup message first.", nil), "setup required")
	}
	setup, err := gemini.ParseLiveSetup(initial, int(limit))
	if err != nil || !ids.ValidRouteSlug(setup.Model) {
		return gemini.LiveSetup{}, nil, limit, nil, duplex.PolicyClose(fault.InvalidRequest("invalid_live_setup", "Gemini Live setup is malformed.", nil), "invalid setup")
	}
	route, ok := t.x.Snapshot().FindRoute(setup.Model)
	if !ok || !t.authority.Allows("inference", route.Slug, route.ProjectID, t.kernel.Entry.Now()) || !slices.Contains(route.Operations, "realtime") {
		return gemini.LiveSetup{}, nil, limit, nil, duplex.PolicyClose(fault.ModelNotFound(setup.Model), "route unavailable")
	}
	t.x.Plan.Leg.Route = &route
	if route.MaxBodyBytes != nil && int64(len(initial)) > *route.MaxBodyBytes {
		return gemini.LiveSetup{}, nil, limit, nil, &duplex.CloseError{Fault: ingress.BodyTooLarge(), Code: websocket.StatusMessageTooBig, Reason: "request body limit exceeded"}
	}
	client.SetReadLimit(surface.LowerBodyLimit(limit, route.MaxBodyBytes))
	if e := t.x.GuardrailSurfaceGate(&route); e != nil {
		return gemini.LiveSetup{}, nil, limit, nil, duplex.PolicyClose(e, "policy unavailable")
	}
	if e := t.x.RoutingControls(t.r, t.authority); e != nil {
		return gemini.LiveSetup{}, nil, limit, nil, duplex.PolicyClose(e, "invalid routing")
	}
	if e := quota.UnboundedWorkLimits(t.x.AdmissionAuthority(t.x.Caller.Authority()), nil, nil, &route); e != nil {
		return gemini.LiveSetup{}, nil, limit, nil, duplex.PolicyClose(e, "unbounded work cannot enforce budgets")
	}
	return setup, initial, limit, &route, nil
}

func (t liveTurn) pinAndReserve(ctx context.Context, route *routing.Route) (*kernel.Pin, *duplex.CloseError) {
	p, e := t.kernel.Retained.SelectPinSurface(ctx, t.x, route, "realtime", "gemini", "realtime", func(provider *routing.Provider, model string) bool {
		return provider.ProfileID == "gemini-live" && provider.Connector().Supports("realtime", "gemini", "realtime") && provider.Supports(model, "realtime", "gemini", "realtime")
	})
	t.end.pin = p
	if e != nil {
		return p, duplex.PolicyClose(e, "provider unavailable")
	}
	if e := t.kernel.Limits(t.x.AdmissionAuthority(t.x.Caller.Authority()), p, route); e != nil {
		return p, duplex.PolicyClose(e, "unbounded work cannot enforce budgets")
	}
	if e := t.kernel.Plan.ReserveSessionCost(ctx, t.x, t.x.Caller.Authority(), p, liveSession); e != nil {
		return p, duplex.PolicyClose(e, "admission refused")
	}
	return p, nil
}

func (t liveTurn) dispatchSetup(ctx context.Context, cancel context.CancelFunc, client *websocket.Conn, p *kernel.Pin, setup gemini.LiveSetup, limit int64) (*websocket.Conn, *duplex.CloseError) {
	endpoint, err := p.Provider.Connector().GeminiLiveURL()
	if err != nil {
		return nil, duplex.PolicyClose(fault.ServerError(http.StatusBadGateway, "upstream_error", "The Live profile cannot address this model."), "profile unavailable")
	}
	if err := duplex.ValidateWebSocketEndpoint(t.kernel.Egress, endpoint); err != nil {
		return nil, duplex.PolicyClose(fault.ServerError(http.StatusBadGateway, "upstream_error", "The Live provider address is not permitted."), "provider unavailable")
	}
	bound, err := setup.BindModel(p.Provider.Connector().Model(p.Model))
	if err != nil || int64(len(bound)) > limit {
		return nil, duplex.PolicyClose(fault.InvalidRequest("invalid_live_setup", "Gemini Live setup could not be bound.", nil), "invalid setup")
	}
	dialTimer := time.AfterFunc(p.Timeout(), cancel)
	upstream, e := t.kernel.Sessions.RealtimeDial(ctx, t.x, p, endpoint)
	dialTimer.Stop()
	if e != nil {
		return nil, &duplex.CloseError{Fault: e, Code: websocket.StatusInternalError, Reason: "provider unavailable"}
	}
	upstream.SetReadLimit(limit)
	// A failed setup write may still have reached the provider. This request
	// owns one Attempt and never selects another provider after that boundary.
	t.x.Accounting.MarkDispatched()
	if err := duplex.WriteFrame(ctx, upstream, websocket.MessageText, bound); err != nil {
		t.x.Accounting.MarkLastAttemptUncertain(kernel.ClassAmbiguous)
		return upstream, &duplex.CloseError{Fault: fault.ServerError(http.StatusBadGateway, "upstream_outcome_unknown", "The Live setup outcome is unknown."), Code: websocket.StatusInternalError, Reason: "setup uncertain"}
	}
	if ce := t.awaitAck(ctx, client, upstream, p, limit); ce != nil {
		return upstream, ce
	}
	return upstream, nil
}

func (t liveTurn) awaitAck(ctx context.Context, client, upstream *websocket.Conn, p *kernel.Pin, limit int64) *duplex.CloseError {
	ackCtx, stopAck := context.WithTimeout(ctx, p.Timeout())
	ackType, ack, err := upstream.Read(ackCtx)
	stopAck()
	if err != nil {
		t.x.Accounting.MarkLastAttemptUncertain(kernel.ClassAmbiguous)
		return &duplex.CloseError{Fault: fault.ServerError(http.StatusBadGateway, "upstream_outcome_unknown", "The Live provider did not acknowledge setup."), Code: websocket.StatusInternalError, Reason: "setup uncertain"}
	}
	if (ackType != websocket.MessageText && ackType != websocket.MessageBinary) || gemini.ValidateLiveServerFrame(ack, int(limit)) != nil {
		if fact := t.x.Accounting.LastAttemptFact(); fact != nil {
			fact.Class, fact.BillingUncertain = kernel.ClassProtocol, true
			if fact.Interaction != nil {
				fact.Interaction.UpstreamState = platformupstream.Terminal
			}
		}
		return &duplex.CloseError{Fault: fault.ServerError(http.StatusBadGateway, "provider_protocol_error", "The Live provider sent a malformed setup acknowledgement."), Code: websocket.StatusProtocolError, Reason: "invalid setup acknowledgement"}
	}
	ackDocument, err := oif.ParseJSON(ack, oif.Limits{MaxBytes: int(limit), AllowDuplicateKeys: true})
	if err != nil {
		return &duplex.CloseError{Fault: fault.ServerError(http.StatusBadGateway, "provider_protocol_error", "The Live provider sent an invalid setup acknowledgement."), Code: websocket.StatusProtocolError, Reason: "invalid setup acknowledgement"}
	}
	if _, ok := ackDocument.Root().Lookup("setupComplete"); !ok {
		return &duplex.CloseError{Fault: fault.ServerError(http.StatusBadGateway, "provider_protocol_error", "The Live provider sent content before setup completion."), Code: websocket.StatusProtocolError, Reason: "setup acknowledgement required"}
	}
	if err := duplex.WriteFrame(ctx, client, ackType, ack); err != nil {
		return &duplex.CloseError{Fault: fault.ServerError(http.StatusBadGateway, "client_delivery_failed", "The Live setup acknowledgement could not be delivered.")}
	}
	t.x.Delivered(t.kernel.Entry.Now())
	if fact := t.x.Accounting.LastAttemptFact(); fact != nil && fact.Interaction != nil {
		fact.Interaction.UpstreamState = platformupstream.Accepted
		fact.Interaction.ClientState = usage.ClientPartial
	}
	return nil
}

func (t liveTurn) finishRelay(usageRecord *wire.Usage, usageComplete bool, relayErr error) {
	t.end.status, t.end.out = kernel.FinishDuplexRelay(t.x, usageRecord, usageComplete, relayErr, kernel.DuplexRelayFaults{
		Incomplete:     fault.ServerError(http.StatusBadGateway, "live_incomplete", "The Live session ended without a complete transport contract."),
		ProviderError:  fault.ServerError(http.StatusBadGateway, "live_provider_error", "The Live provider reported an error."),
		Protocol:       fault.ServerError(http.StatusBadGateway, "provider_protocol_error", "The Live provider sent an invalid frame."),
		ClientProtocol: fault.InvalidRequest("invalid_live_frame", "The Live client sent an invalid frame.", nil),
		Authority:      fault.PermissionError("key_revoked", "The Live session no longer has route authority."),
	})
}
