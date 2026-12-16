package native

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/coder/websocket"
	"github.com/tyk-swe/olp/internal/connectors/contracts/duplex"
	"github.com/tyk-swe/olp/internal/domain/attribution"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	domainsurface "github.com/tyk-swe/olp/internal/domain/surface"
	duplexrelay "github.com/tyk-swe/olp/internal/gateway/duplex"
	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/gateway/ingress"
	"github.com/tyk-swe/olp/internal/gateway/kernel"
	"github.com/tyk-swe/olp/internal/gateway/quota"
	"github.com/tyk-swe/olp/internal/gateway/workflow"
	keyauthority "github.com/tyk-swe/olp/internal/identity/authority"
	platformupstream "github.com/tyk-swe/olp/internal/platform/upstream"
	"github.com/tyk-swe/olp/internal/routing"
	"github.com/tyk-swe/olp/internal/usage"
)

type turn struct {
	surface
	r          *http.Request
	x          *kernel.Run
	authority  keyauthority.Authority
	token      string
	descriptor duplex.Profile
	end        *turnEnd
}

type turnEnd struct {
	pin    *kernel.Pin
	status int
	out    *kernel.Outcome
}

func (t turn) recordFailure(e *fault.Error) {
	t.x.Accounting.Failure, t.end.status = e, e.Status
}

// Native duplex sessions are connection scoped. The gateway mints no session
// identifier and exposes no follow-up call that could address one, so owner
// scoping is the authenticated connection itself, opened under one key
// against one published route. Provider session identifiers inside relayed
// frames stay opaque payload and mean nothing at the gateway boundary.
func (s surface) duplex(w http.ResponseWriter, r *http.Request) {
	dialect, routeSlug := r.PathValue("dialect"), r.PathValue("route")
	x := s.kernel.Entry.SessionCall(w, r, wire.NativeDuplex, "realtime")
	end := &turnEnd{status: http.StatusInternalServerError}
	defer func() { s.kernel.Settle.Finish(x, end.out, end.status) }()
	fail := func(e *fault.Error) {
		x.Accounting.Failure, end.status = e, e.Status
		fault.WriteSurfaceError(w, e, fault.RequestSurface(r))
	}
	descriptor, known := duplex.Lookup(dialect)
	if !known {
		fail(fault.NotFoundError("not_found", "Unknown native duplex dialect."))
		return
	}
	handshake := duplexrelay.SessionHandshake{
		OriginForbidden: "This origin is not allowed to open duplex sessions.",
		UpgradeRequired: "Native duplex sessions require a WebSocket upgrade.",
		UpgradeFailed:   "The duplex WebSocket upgrade failed.",
	}
	handshake.ServeSession(r, s.kernel.Entry.Gate, s.kernel.Entry.BrowserOriginAllowed, fail, func() {
		authority, token, e := s.admitDuplexCaller(x, r)
		if e != nil {
			fail(e)
			return
		}
		t := turn{surface: s, r: r, x: x, authority: authority, token: token, descriptor: descriptor, end: end}
		route, e := t.routeFor(routeSlug)
		if e != nil {
			fail(e)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), workflow.SessionExposureWindow)
		defer cancel()
		handshake.WithClient(w, r, fail, func(client *websocket.Conn) {
			t.run(ctx, client, route)
		})
	})
}

func (t turn) run(ctx context.Context, client *websocket.Conn, route *routing.Route) {
	initial, limit, ce := t.readSetup(ctx, client, route)
	if ce != nil {
		t.recordFailure(duplexrelay.FailClose(client, ce))
		return
	}
	if ce := t.checkExposure(ctx); ce != nil {
		t.recordFailure(duplexrelay.FailClose(client, ce))
		return
	}
	t.x.Input.SessionEstimate()
	if e := t.kernel.Retained.ReserveState(ctx, t.x, t.authority, workflow.SessionExposureWindow); e != nil {
		t.recordFailure(duplexrelay.FailClose(client, duplexrelay.PolicyClose(e, "admission refused")))
		return
	}
	defer func() { t.kernel.Sessions.SettleSession(t.r.Context(), t.x, t.end.pin) }()
	pin, template, ce := t.pinAndDebit(ctx, route)
	if ce != nil {
		t.recordFailure(duplexrelay.FailClose(client, ce))
		return
	}
	upstream, observer, ce := t.dispatchSetup(ctx, client, pin, template, initial, limit)
	if upstream != nil {
		defer t.kernel.Sessions.EndRelay(t.x)
		defer duplexrelay.CloseNormally(upstream)
	}
	if ce != nil {
		t.recordFailure(duplexrelay.FailClose(client, ce))
		return
	}
	usageRecord, complete, relayErr := t.relayNativeDuplex(ctx, t.x, pin, client, upstream, t.token, observer, template.Transport(), int(limit))
	t.finishRelay(usageRecord, complete, relayErr)
}

func (s surface) admitDuplexCaller(x *kernel.Run, r *http.Request) (keyauthority.Authority, string, *fault.Error) {
	if len(r.Header.Values("Authorization")) > 1 {
		return keyauthority.Authority{}, "", fault.AuthenticationError("invalid_api_key", "Provide one API key.")
	}
	token := ingress.BearerToken(r)
	if token == "" {
		token = strings.TrimSpace(r.Header.Get("X-Api-Key"))
	}
	if token == "" {
		token = strings.TrimSpace(r.Header.Get("X-Goog-Api-Key"))
	}
	if token == "" {
		return keyauthority.Authority{}, "", fault.AuthenticationError("invalid_api_key", "Provide one API key.")
	}
	return s.kernel.Entry.AuthenticateSession(r, x, token, r.Header.Values(attribution.Header))
}

func (t turn) routeFor(slug string) (*routing.Route, *fault.Error) {
	route, ok := t.x.Snapshot().FindRoute(slug)
	if !ok || !t.x.Caller.Authority().Allows("inference", route.Slug, route.ProjectID, t.kernel.Entry.Now()) || !slices.Contains(route.Operations, "realtime") {
		return nil, fault.ModelNotFound(slug)
	}
	t.x.Plan.Leg.Route = &route
	if e := t.x.GuardrailSurfaceGate(&route); e != nil {
		return nil, e
	}
	if e := t.x.RoutingControls(t.r, t.x.Caller.Authority()); e != nil {
		return nil, e
	}
	if e := quota.UnboundedWorkLimits(t.x.AdmissionAuthority(t.x.Caller.Authority()), &route, nil, "", nil); e != nil {
		return nil, e
	}
	return &route, nil
}

func (t turn) readSetup(ctx context.Context, client *websocket.Conn, route *routing.Route) ([]byte, int64, *duplexrelay.CloseError) {
	limit := t.kernel.Entry.Config.MaxEventBytes
	if limit <= 0 {
		limit = 1 << 20
	}
	client.SetReadLimit(limit)
	setupCtx, stopSetup := context.WithTimeout(ctx, kernel.RequestBodyTimeout)
	messageType, initial, err := client.Read(setupCtx)
	stopSetup()
	if err != nil || (messageType != websocket.MessageText && messageType != websocket.MessageBinary) {
		return nil, limit, duplexrelay.PolicyClose(fault.InvalidRequest("invalid_duplex_setup", "A native duplex session requires a setup frame first.", nil), "setup required")
	}
	setup, inspectErr := duplex.InspectProfileSetup(t.descriptor, initial, int(limit))
	if inspectErr == nil && setup.Model != "" && setup.Model != route.Slug {
		inspectErr = duplexrelay.ErrClientProtocol
	}
	if inspectErr == nil {
		inspectErr = duplex.AdmitProfileSetup(t.descriptor, setup)
	}
	if inspectErr != nil {
		return nil, limit, duplexrelay.PolicyClose(fault.InvalidRequest("invalid_duplex_setup", "The native duplex setup is not admitted by the compiled profile.", nil), "setup refused")
	}
	if route.MaxBodyBytes != nil && int64(len(initial)) > *route.MaxBodyBytes {
		return nil, limit, &duplexrelay.CloseError{Fault: ingress.BodyTooLarge(), Code: websocket.StatusMessageTooBig, Reason: "request body limit exceeded"}
	}
	client.SetReadLimit(domainsurface.LowerBodyLimit(limit, route.MaxBodyBytes))
	return initial, limit, nil
}

func (t turn) checkExposure(ctx context.Context) *duplexrelay.CloseError {
	held, exposureErr := t.kernel.Sessions.SessionExposureHeld(ctx, t.x.Caller.Authority().ID)
	if exposureErr != nil {
		return duplexrelay.PolicyClose(exposureErr, "exposure check unavailable")
	}
	if held {
		return duplexrelay.PolicyClose(fault.ServerError(http.StatusConflict, "session_exposure_unresolved", "An earlier session for this key is still billing-uncertain; new sessions are refused until that exposure resolves."), "unresolved session exposure")
	}
	return nil
}

func (t turn) pinAndDebit(ctx context.Context, route *routing.Route) (*kernel.Pin, *duplex.Template, *duplexrelay.CloseError) {
	p, e := t.kernel.Retained.SelectPinSurface(ctx, t.x, route, "realtime", "native", "realtime", func(provider *routing.Provider, model string) bool {
		return provider.ProfileID == t.descriptor.ProfileID && provider.Connector().Supports("realtime", "native", "realtime") && provider.Supports(model, "realtime", "native", "realtime")
	})
	t.end.pin = p
	if e != nil {
		return p, nil, duplexrelay.PolicyClose(e, "provider unavailable")
	}
	template, compiled := t.x.Snapshot().DuplexTemplate(route.Slug, p.Target.ID)
	if !compiled || template.Dialect() != t.descriptor.Dialect {
		return p, nil, duplexrelay.PolicyClose(fault.ServerError(http.StatusBadGateway, "upstream_error", "The selected target has no compiled native duplex contract."), "profile unavailable")
	}
	if e := t.kernel.Limits(t.x.AdmissionAuthority(t.x.Caller.Authority()), p, route); e != nil {
		return p, nil, duplexrelay.PolicyClose(e, "unbounded work cannot enforce budgets")
	}
	if e := t.kernel.Sessions.ReservePinSessionDebit(ctx, t.x, t.x.Caller.Authority(), p, nil); e != nil {
		return p, nil, duplexrelay.PolicyClose(e, "admission refused")
	}
	if e := t.kernel.Plan.ReserveSessionCost(ctx, t.x, t.x.Caller.Authority(), p, workflow.SessionExposureWindow); e != nil {
		return p, nil, duplexrelay.PolicyClose(e, "admission refused")
	}
	if e := t.kernel.Sessions.MarkSessionDispatched(ctx, t.x); e != nil {
		return p, nil, duplexrelay.PolicyClose(e, "admission refused")
	}
	return p, template, nil
}

func (t turn) dispatchSetup(ctx context.Context, client *websocket.Conn, p *kernel.Pin, template *duplex.Template, initial []byte, limit int64) (kernel.DuplexPeer, *duplex.Observer, *duplexrelay.CloseError) {
	upstream, e := t.surface.duplexDial(ctx, t.x, p, template)
	if e != nil {
		return nil, nil, &duplexrelay.CloseError{Fault: e, Code: websocket.StatusInternalError, Reason: "provider unavailable"}
	}
	boundModel, modelErr := p.Provider.Connector().DuplexBoundModel(p.Model)
	bound, bindErr := template.BindSetup(initial, boundModel)
	if modelErr != nil {
		bindErr = modelErr
	}
	invalidSetup := duplexrelay.PolicyClose(fault.InvalidRequest("invalid_duplex_setup", "The native duplex setup could not be bound.", nil), "invalid setup")
	if bindErr != nil || int64(len(bound)) > limit {
		return upstream, nil, invalidSetup
	}
	observer := template.Observer(int(limit))
	if err := template.ObserveSetupFrame(observer, bound); err != nil {
		return upstream, nil, invalidSetup
	}
	t.x.Accounting.MarkDispatched()
	if err := duplexrelay.WriteFrame(ctx, upstream, websocket.MessageText, bound); err != nil {
		t.x.Accounting.MarkLastAttemptUncertain(kernel.ClassAmbiguous)
		return upstream, nil, &duplexrelay.CloseError{Fault: fault.ServerError(http.StatusBadGateway, "upstream_outcome_unknown", "The duplex setup outcome is unknown."), Code: websocket.StatusInternalError, Reason: "setup uncertain"}
	}
	if template.SetupAck() {
		if ackErr := awaitSetupAck(ctx, upstream, client, observer, p.Timeout()); ackErr != nil {
			if errors.Is(ackErr, duplexrelay.ErrProtocol) {
				t.x.Accounting.MarkLastAttemptUncertain(kernel.ClassProtocol)
				return upstream, nil, &duplexrelay.CloseError{Fault: fault.ServerError(http.StatusBadGateway, "provider_protocol_error", "The duplex provider sent an invalid setup acknowledgement."), Code: websocket.StatusInternalError, Reason: "setup uncertain"}
			}
			t.x.Accounting.MarkLastAttemptUncertain(kernel.ClassAmbiguous)
			return upstream, nil, &duplexrelay.CloseError{Fault: fault.ServerError(http.StatusBadGateway, "upstream_outcome_unknown", "The duplex provider did not acknowledge setup."), Code: websocket.StatusInternalError, Reason: "setup uncertain"}
		}
	}
	t.x.Delivered(t.kernel.Entry.Now())
	if fact := t.x.Accounting.LastAttemptFact(); fact != nil && fact.Interaction != nil {
		fact.Interaction.UpstreamState = platformupstream.Accepted
		fact.Interaction.ClientState = usage.ClientPartial
	}
	return upstream, observer, nil
}

func (t turn) finishRelay(usageRecord *wire.Usage, usageComplete bool, relayErr error) {
	t.end.status, t.end.out = kernel.FinishDuplexRelay(t.x, usageRecord, usageComplete, relayErr, kernel.DuplexRelayFaults{
		Incomplete:     fault.ServerError(http.StatusBadGateway, "duplex_incomplete", "The duplex session ended without a complete transport contract."),
		ProviderError:  fault.ServerError(http.StatusBadGateway, "duplex_provider_error", "The duplex provider reported an error."),
		Protocol:       fault.ServerError(http.StatusBadGateway, "provider_protocol_error", "The duplex provider sent an invalid frame."),
		ClientProtocol: fault.InvalidRequest("invalid_duplex_frame", "The duplex client sent an invalid frame.", nil),
		Authority:      fault.PermissionError("key_revoked", "The duplex session no longer has route authority."),
	})
}

func awaitSetupAck(ctx context.Context, upstream, client kernel.DuplexPeer, observer *duplex.Observer, timeout time.Duration) error {
	ackCtx, stopAck := context.WithTimeout(ctx, timeout)
	kind, ack, err := upstream.Read(ackCtx)
	stopAck()
	if err != nil {
		return err
	}
	if kind != websocket.MessageText && kind != websocket.MessageBinary {
		return duplexrelay.ErrProtocol
	}
	frame, err := observer.ServerFrame(ack)
	if err != nil || !frame.SetupComplete {
		return duplexrelay.ErrProtocol
	}
	return duplexrelay.WriteFrame(ctx, client, kind, ack)
}
