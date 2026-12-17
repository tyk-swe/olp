package kernel

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"time"

	"github.com/tyk-swe/olp/internal/connectors"
	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/gateway/pinned"
	"github.com/tyk-swe/olp/internal/gateway/quota"
	"github.com/tyk-swe/olp/internal/gateway/refs"
	keyauthority "github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/providers/invoke"
	"github.com/tyk-swe/olp/internal/resources"
	"github.com/tyk-swe/olp/internal/routing"
)

const StateRouteHeader = "X-OLP-Route"

const maxResourceList = 100

func (p *Pin) Timeout() time.Duration { return p.Attempt.Timeout }

func (p *Pin) WithModel(model string) *Pin {
	cp := *p
	cp.Model = model
	cp.Attempt.UpstreamModel = model
	return &cp
}

type Pin struct {
	pinned.Binding
	Hold *dispatchHold
}

func ReadBounded(r io.Reader, limit int64) ([]byte, error) {
	body, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(body)) > limit {
		return nil, invoke.ErrResponseTooLarge
	}
	return body, nil
}

func stateQualified(p *routing.Provider, model, operation, mode string) bool {
	if !p.Connector().Supports(operation, "openai", mode) {
		return false
	}
	if !p.Supports(model, operation, "openai", mode) {
		return false
	}
	return p.Connector().SupportsFilesBatches()
}

func ResourceURL(cfg connectors.Config, model, path string, query url.Values) (string, error) {
	return cfg.ResourceURL(model, path, query)
}

func (s *Retained) SelectPin(ctx context.Context, x *Run, route *routing.Route, operation, mode string) (*Pin, *fault.Error) {
	return s.SelectPinSurface(ctx, x, route, operation, "openai", mode, func(p *routing.Provider, model string) bool {
		return stateQualified(p, model, operation, mode)
	})
}

func (s *Retained) SelectPinSurface(ctx context.Context, x *Run, route *routing.Route, operation, surface, mode string, qualified func(*routing.Provider, string) bool) (*Pin, *fault.Error) {
	return s.SelectBoundPinSurface(ctx, x, route, operation, surface, mode, ResourceDemand(x), nil, qualified)
}

func (s *Retained) SelectGenerationPin(ctx context.Context, x *Run, route *routing.Route, surface, mode string, replyBound int64, qualified func(*routing.Provider, string) bool) (*Pin, *fault.Error) {
	return s.SelectBoundPinSurface(ctx, x, route, "generation", surface, mode, quota.GenerationDemand(x.Input.estimate, replyBound, 1), nil, qualified)
}

func ResourceDemand(x *Run) quota.TokenDemand {
	return quota.CombinedDemand(max(quota.ResourceEstimate, x.Input.estimate))
}

type RetainedSlotQualifier func(*routing.Provider, *routing.Slot, string) bool

type pinQuery struct {
	retained       *Retained
	x              *Run
	route          *routing.Route
	operation      string
	surface        string
	mode           string
	demand         quota.TokenDemand
	bound          *resources.Resource
	qualified      func(*routing.Provider, string) bool
	slotQualifiers []RetainedSlotQualifier
}

func (s *Retained) SelectBoundPinSurface(ctx context.Context, x *Run, route *routing.Route, operation, surface, mode string, demand quota.TokenDemand, bound *resources.Resource, qualified func(*routing.Provider, string) bool, slotQualifiers ...RetainedSlotQualifier) (*Pin, *fault.Error) {
	if e := s.plan.CheckRouteFidelity(ctx, route); e != nil {
		return nil, e
	}
	if e := x.CheckBody(route); e != nil {
		return nil, e
	}
	// Pinned work must select a target on this route rather than delegate.
	x.Plan.Budget.fixed = true
	q := pinQuery{
		retained:       s,
		x:              x,
		route:          route,
		operation:      operation,
		surface:        surface,
		mode:           mode,
		demand:         demand,
		bound:          bound,
		qualified:      qualified,
		slotQualifiers: slotQualifiers,
	}
	plan, e := q.selectPlan(ctx)
	if e != nil {
		return nil, e
	}
	attempt, provider, target, e := q.resolveSelectedTarget(plan)
	if e != nil {
		return nil, e
	}
	x.Plan.Leg.decisions, x.Plan.Leg.policy = plan.Decisions, plan.Policy
	x.Plan.Leg.budget = 1
	x.Plan.Leg.attempts = plan.Attempts[:1]
	deadline, e := q.pinDeadline(ctx)
	if e != nil {
		return nil, e
	}
	return q.admitPinnedSlot(ctx, attempt, provider, target, deadline)
}

func (q pinQuery) selectPlan(ctx context.Context) (routing.Plan, *fault.Error) {
	options := q.retained.plan.selectionOptions(ctx, q.x)
	options.Prepare = func(p routing.Provider, t routing.Target) (*routing.CandidatePreparation, error) {
		return q.prepareCandidate(ctx, p, t)
	}
	plan, err := routing.Select(q.x.Snapshot(), q.route.Slug, q.operation, q.surface, q.mode, q.x.Plan.Leg.affinity, options)
	if err != nil {
		return routing.Plan{}, fault.Request(err)
	}
	if len(plan.Attempts) > 0 {
		return plan, nil
	}
	if q.operation == "generation" {
		session := planningSession{kind: surfacePlanning, operation: q.operation, surface: q.surface, mode: q.mode}
		if failure := session.unsupportedRequest(plan.Decisions); failure != nil {
			return routing.Plan{}, failure
		}
	}
	return routing.Plan{}, q.x.Plan.noEligibleTargets(plan, q.route.Slug)
}

func (q pinQuery) prepareCandidate(ctx context.Context, p routing.Provider, t routing.Target) (*routing.CandidatePreparation, error) {
	if q.bound != nil && (q.bound.ProviderID != p.ID || q.bound.ProviderRevisionID != p.RevisionID || q.bound.TargetID != t.ID) {
		return nil, errors.New("resource affinity unavailable")
	}
	if !q.qualified(&p, t.ProviderModel) {
		if q.operation == "generation" {
			return nil, uncertifiedCapability()
		}
		return nil, errors.New("provider capability unavailable")
	}
	if len(q.slotQualifiers) == 0 {
		return nil, nil
	}
	attempt := routing.Attempt{ProviderID: p.ID, UpstreamModel: t.ProviderModel}
	for i := range p.Slots {
		if q.slotMatches(ctx, attempt, &p, &p.Slots[i]) {
			return nil, nil
		}
	}
	return nil, errors.New("credential model authority unavailable")
}

func (q pinQuery) resolveSelectedTarget(plan routing.Plan) (routing.Attempt, routing.Provider, routing.Target, *fault.Error) {
	attempt := plan.Attempts[0]
	provider, ok := q.x.Identity.release.Snapshot().FindProvider(attempt.ProviderID)
	if !ok {
		return routing.Attempt{}, routing.Provider{}, routing.Target{}, selectionError(&routing.SelectionError{Code: routing.NoEligibleTargets}, q.route.Slug)
	}
	if e := q.x.CheckCallerTarget(&provider, attempt.UpstreamModel); e != nil {
		return routing.Attempt{}, routing.Provider{}, routing.Target{}, e
	}
	target, found := routeTarget(q.route, attempt.TargetID)
	if !found {
		return routing.Attempt{}, routing.Provider{}, routing.Target{}, selectionError(&routing.SelectionError{Code: routing.NoEligibleTargets}, q.route.Slug)
	}
	return attempt, provider, target, nil
}

func routeTarget(route *routing.Route, targetID string) (routing.Target, bool) {
	for _, candidate := range route.Targets {
		if candidate.ID == targetID {
			return candidate, true
		}
	}
	return routing.Target{}, false
}

func (q pinQuery) pinDeadline(ctx context.Context) (time.Time, *fault.Error) {
	if q.mode == "realtime" || q.mode == "webrtc" {
		deadline, ok := ctx.Deadline()
		if !ok {
			return time.Time{}, fault.ServerError(http.StatusInternalServerError, "internal_error", "Realtime admission requires a session deadline.")
		}
		return deadline, nil
	}
	return q.retained.Now().Add(time.Duration(q.route.OverallTimeout) * time.Millisecond), nil
}

func (q pinQuery) admitPinnedSlot(ctx context.Context, attempt routing.Attempt, provider routing.Provider, target routing.Target, deadline time.Time) (*Pin, *fault.Error) {
	for i := range provider.Slots {
		slot := &provider.Slots[i]
		if !q.slotMatches(ctx, attempt, &provider, slot) {
			continue
		}
		gate := q.retained.executor.gateAttempt(ctx, q.x, attempt, &provider, slot, q.demand, deadline)
		switch gate.verdict {
		case gateAdmitted:
			return &Pin{Binding: pinned.Binding{Target: target, Provider: provider, Attempt: attempt, Slot: *slot, Model: attempt.UpstreamModel}, Hold: gate.hold}, nil
		case gateRejected:
			return nil, gate.rejection.Fault()
		case gateExpired:
			return nil, (&AttemptFailure{class: ClassTimeout}).Fault()
		}
	}
	return nil, fault.ServerError(http.StatusServiceUnavailable, "upstream_unavailable", "No credential slot is currently able to serve `"+q.route.Slug+"`.")
}

func (q pinQuery) slotMatches(ctx context.Context, attempt routing.Attempt, provider *routing.Provider, slot *routing.Slot) bool {
	if q.bound != nil && (q.bound.SlotID != slot.ID || !refs.SameCredential(q.bound.CredentialID, slot.CredentialID)) {
		return false
	}
	if !q.qualifiesSlot(provider, slot, attempt.UpstreamModel) {
		return false
	}
	return q.retained.plan.slotAvailable(q.x, attempt, provider, slot) && !q.retained.health.Cooling(ctx, provider.ID, slot)
}

func (q pinQuery) qualifiesSlot(provider *routing.Provider, slot *routing.Slot, model string) bool {
	for _, qualify := range q.slotQualifiers {
		if qualify != nil && !qualify(provider, slot, model) {
			return false
		}
	}
	return true
}

func UpstreamError(f *AttemptFailure) *fault.Error {
	if f.upstream != nil && f.upstream.Message != "" {
		return &fault.Error{Status: f.Status, Type: f.upstream.Type, Code: f.upstream.Code, Message: f.upstream.Message}
	}
	return fault.ServerError(http.StatusBadGateway, "upstream_error", "The provider could not complete the request.")
}

func (s *Retained) StateDeadline(ctx context.Context, route *routing.Route) (context.Context, context.CancelFunc) {
	return context.WithTimeout(ctx, time.Duration(route.OverallTimeout)*time.Millisecond)
}

func (s *Retained) ReserveState(ctx context.Context, x *Run, authority keyauthority.Authority, overall time.Duration) *fault.Error {
	if e := x.CheckBody(x.Plan.Leg.Route); e != nil {
		return e
	}
	var e *fault.Error
	admitted := x.admissionLimits(authority)
	x.Accounting.lease, e = s.Admission.ReserveKey(ctx, admitted, x.keyRequest(max(quota.ResourceEstimate, x.Input.estimate), overall, quota.CostReservation{}))
	return e
}

func (s *Retained) ReserveStateAndSlot(ctx context.Context, x *Run, authority keyauthority.Authority, p *Pin, route *routing.Route) *fault.Error {
	overall := time.Duration(route.OverallTimeout) * time.Millisecond
	if e := s.ReserveState(ctx, x, authority, overall); e != nil {
		return e
	}
	if p.Hold != nil {
		return nil
	}
	gate := s.executor.gateSlot(ctx, &p.Provider, &p.Slot, quota.CombinedDemand(quota.ResourceEstimate), s.Now().Add(overall), "", "", 0)
	if gate.verdict != gateAdmitted {
		return gateError(gate)
	}
	p.Hold = gate.hold
	return nil
}

func (s *Settlement) ResourceSettle(ctx context.Context, x *Run, p *Pin) {
	if p != nil {
		s.SettlePinnedHold(ctx, p.Hold)
	}
	s.reconcile(ctx, x, nil)
}
