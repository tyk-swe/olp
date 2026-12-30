package kernel

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/gateway/pinned"
	"github.com/tyk-swe/olp/internal/gateway/quota"
	"github.com/tyk-swe/olp/internal/gateway/refs"
	keyauthority "github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/providers/invoke"
	"github.com/tyk-swe/olp/internal/resources"
	"github.com/tyk-swe/olp/internal/routing"
	"github.com/tyk-swe/olp/internal/usage"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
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

func (s *Retained) SelectPin(ctx context.Context, x *Run, route *routing.Route, operation, mode string) (*Pin, *fault.Error) {
	return s.SelectPinSurface(ctx, x, route, operation, "openai", mode, func(p *routing.Provider, model string) bool {
		return stateQualified(p, model, operation, mode)
	})
}

func (s *Retained) SelectPinSurface(ctx context.Context, x *Run, route *routing.Route, operation, surface, mode string, qualified func(*routing.Provider, string) bool) (*Pin, *fault.Error) {
	return s.SelectBoundPinSurface(ctx, x, PinQuery{Route: route, Operation: operation, Surface: surface, Mode: mode, Demand: ResourceDemand(x), Qualified: qualified})
}

func (s *Retained) SelectGenerationPin(ctx context.Context, x *Run, route *routing.Route, surface, mode string, replyBound int64, qualified func(*routing.Provider, string) bool) (*Pin, *fault.Error) {
	return s.SelectBoundPinSurface(ctx, x, PinQuery{Route: route, Operation: "generation", Surface: surface, Mode: mode, Demand: quota.GenerationDemand(x.Input.estimate, replyBound, 1), Qualified: qualified})
}

func ResourceDemand(x *Run) quota.TokenDemand {
	return quota.CombinedDemand(max(quota.ResourceEstimate, x.Input.estimate))
}

type RetainedSlotQualifier func(*routing.Provider, *routing.Slot, string) bool

type PinQuery struct {
	Route          *routing.Route
	Operation      string
	Surface        string
	Mode           string
	Demand         quota.TokenDemand
	Bound          *resources.Resource
	Qualified      func(*routing.Provider, string) bool
	SlotQualifiers []RetainedSlotQualifier
}

type pinQuery struct {
	retained *Retained
	x        *Run
	PinQuery
}

func (s *Retained) SelectBoundPinSurface(ctx context.Context, x *Run, query PinQuery) (*Pin, *fault.Error) {
	if e := s.plan.CheckRouteFidelity(ctx, query.Route); e != nil {
		return nil, e
	}
	if e := x.CheckBody(query.Route); e != nil {
		return nil, e
	}
	// Pinned work must select a target on this route rather than delegate.
	x.Plan.Budget.fixed = true
	q := pinQuery{retained: s, x: x, PinQuery: query}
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
	plan, err := routing.Select(q.x.Snapshot(), q.Route.Slug, q.Operation, q.Surface, q.Mode, q.x.Plan.Leg.affinity, options)
	if err != nil {
		return routing.Plan{}, fault.Request(err)
	}
	if len(plan.Attempts) > 0 {
		return plan, nil
	}
	if q.Operation == "generation" {
		session := planningSession{kind: surfacePlanning, operation: q.Operation, surface: q.Surface, mode: q.Mode}
		if failure := session.unsupportedRequest(plan.Decisions); failure != nil {
			return routing.Plan{}, failure
		}
	}
	return routing.Plan{}, q.x.Plan.noEligibleTargets(plan, q.Route.Slug)
}

func (q pinQuery) prepareCandidate(ctx context.Context, p routing.Provider, t routing.Target) (*routing.CandidatePreparation, error) {
	if q.Bound != nil && (q.Bound.ProviderID != p.ID || q.Bound.ProviderRevisionID != p.RevisionID || q.Bound.TargetID != t.ID) {
		return nil, errors.New("resource affinity unavailable")
	}
	if !q.Qualified(&p, t.ProviderModel) {
		if q.Operation == "generation" {
			return nil, uncertifiedCapability()
		}
		return nil, errors.New("provider capability unavailable")
	}
	if len(q.SlotQualifiers) == 0 {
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
		return routing.Attempt{}, routing.Provider{}, routing.Target{}, selectionError(&routing.SelectionError{Code: routing.NoEligibleTargets}, q.Route.Slug)
	}
	if e := q.x.CheckCallerTarget(&provider, attempt.UpstreamModel); e != nil {
		return routing.Attempt{}, routing.Provider{}, routing.Target{}, e
	}
	target, found := routeTarget(q.Route, attempt.TargetID)
	if !found {
		return routing.Attempt{}, routing.Provider{}, routing.Target{}, selectionError(&routing.SelectionError{Code: routing.NoEligibleTargets}, q.Route.Slug)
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
	if q.Mode == "realtime" || q.Mode == "webrtc" {
		deadline, ok := ctx.Deadline()
		if !ok {
			return time.Time{}, fault.ServerError(http.StatusInternalServerError, "internal_error", "Realtime admission requires a session deadline.")
		}
		return deadline, nil
	}
	return q.retained.Now().Add(time.Duration(q.Route.OverallTimeout) * time.Millisecond), nil
}

func (q pinQuery) admitPinnedSlot(ctx context.Context, attempt routing.Attempt, provider routing.Provider, target routing.Target, deadline time.Time) (*Pin, *fault.Error) {
	for i := range provider.Slots {
		slot := &provider.Slots[i]
		if !q.slotMatches(ctx, attempt, &provider, slot) {
			continue
		}
		gate := q.retained.executor.gateAttempt(ctx, q.x, attempt, &provider, slot, q.Demand, deadline)
		switch gate.verdict {
		case gateAdmitted:
			return &Pin{Binding: pinned.Binding{Target: target, Provider: provider, Attempt: attempt, Slot: *slot, Model: attempt.UpstreamModel}, Hold: gate.hold}, nil
		case gateRejected:
			return nil, gate.rejection.Fault()
		case gateExpired:
			return nil, (&AttemptFailure{class: ClassTimeout}).Fault()
		}
	}
	return nil, fault.ServerError(http.StatusServiceUnavailable, "upstream_unavailable", "No credential slot is currently able to serve `"+q.Route.Slug+"`.")
}

func (q pinQuery) slotMatches(ctx context.Context, attempt routing.Attempt, provider *routing.Provider, slot *routing.Slot) bool {
	if q.Bound != nil && (q.Bound.SlotID != slot.ID || !refs.SameCredential(q.Bound.CredentialID, slot.CredentialID)) {
		return false
	}
	if !q.qualifiesSlot(provider, slot, attempt.UpstreamModel) {
		return false
	}
	return q.retained.plan.slotAvailable(q.x, attempt, provider, slot) && !q.retained.health.Cooling(ctx, provider.ID, slot)
}

func (q pinQuery) qualifiesSlot(provider *routing.Provider, slot *routing.Slot, model string) bool {
	for _, qualify := range q.SlotQualifiers {
		if qualify != nil && !qualify(provider, slot, model) {
			return false
		}
	}
	return true
}

func UpstreamError(f *AttemptFailure) *fault.Error {
	if f == nil {
		return fault.ServerError(http.StatusBadGateway, "upstream_error", "The provider could not complete the request.")
	}
	err := f.Fault()
	if err == nil {
		return fault.ServerError(http.StatusBadGateway, "upstream_error", "The provider could not complete the request.")
	}
	out := *err
	if out.Status == 0 {
		out.Status = http.StatusBadGateway
		if out.Type == "" {
			out.Type = "server_error"
		}
	}
	if f.upstream != nil && f.faultErr == nil && f.contractCode == "" && f.policyCode == "" && !f.aggregateTooLarge && f.quota == "" {
		if (f.class == ClassUpstreamClient || f.class == classContentFilter || f.class == classContextWindow) && forwardable(f.Status) {
			if f.upstream.Type != "" {
				out.Type = f.upstream.Type
			}
			if f.upstream.Code != "" {
				out.Code = f.upstream.Code
			}
			if f.upstream.Message != "" {
				out.Message = f.upstream.Message
			}
			if f.upstream.Param != "" {
				param := f.upstream.Param
				out.Param = &param
			}
		} else if f.class != ClassCredential && f.Status != fault.StatusOverloaded && isCanonicalBedrockException(f.upstream.Code) {
			out.Code = f.upstream.Code
			if f.upstream.Message != "" {
				out.Message = f.upstream.Message
			}
		}
	}
	return &out
}

func isCanonicalBedrockException(code string) bool {
	if code == "" || code[0] < 'A' || code[0] > 'Z' {
		return false
	}
	hasLower := false
	for i := 1; i < len(code); i++ {
		c := code[i]
		switch {
		case c >= 'a' && c <= 'z':
			hasLower = true
		case (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9'):
		default:
			return false
		}
	}
	return hasLower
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

func gateError(gate gateResult) *fault.Error {
	switch gate.verdict {
	case gateRejected:
		return gate.rejection.Fault()
	case gateExpired:
		return (&AttemptFailure{class: ClassTimeout}).Fault()
	}
	return fault.ServerError(http.StatusServiceUnavailable, "upstream_unavailable", "The pinned credential cannot currently serve this object.")
}

func (s *Settlement) WriteStateJSON(w http.ResponseWriter, x *Run, body []byte, exchanges ...*PinnedExchange) {
	s.WriteStateJSONStatus(w, x, body, http.StatusOK, exchanges...)
}

func (s *Settlement) WriteStateJSONStatus(w http.ResponseWriter, x *Run, body []byte, status int, exchanges ...*PinnedExchange) {
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(fault.ResponseWriteTimeout))
	if body != nil {
		w.Header().Set("Content-Type", "application/json")
	}
	x.ResponseHeaders(w.Header(), false)
	w.WriteHeader(status)
	n, err := w.Write(body)
	if err == nil && n == len(body) {
		err = http.NewResponseController(w).Flush()
	}
	if err != nil || n != len(body) {
		x.Accounting.Failure = fault.ServerError(http.StatusBadGateway, "client_delivery_failed", "The resource result could not be delivered.")
		for _, exchange := range exchanges {
			exchange.Delivery(DeliveryState(n))
		}
		s.Finish(x, &Outcome{Err: x.Accounting.Failure, Committed: true, Cancelled: true}, 0)
		return
	}
	if n > 0 {
		x.Delivered(s.Now())
	}
	for _, exchange := range exchanges {
		exchange.Delivery(usage.ClientTerminal)
	}
	s.Finish(x, &Outcome{Committed: true}, status)
}

func ListArgs(r *http.Request) (int, string, *fault.Error) {
	limit := 20
	if raw := r.URL.Query().Get("limit"); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err != nil || parsed < 1 || parsed > maxResourceList {
			param := "limit"
			return 0, "", fault.InvalidRequest("invalid_value", "limit must be an integer between 1 and 100.", &param)
		}
		limit = parsed
	}
	after := r.URL.Query().Get("after")
	if after != "" && !strings.Contains(after, "_") {
		param := "after"
		return 0, "", fault.InvalidRequest("invalid_value", "after must be a gateway object identifier.", &param)
	}
	return limit, after, nil
}

func (e *PinnedExchange) CompleteRetainedControl() {
	if e.request.Bindings.retainedAdmission != nil {
		e.ObserveTokenlessUsage()
	}
	e.Complete(ClassSuccess)
}

func (s *Settlement) DeliverResourceContent(ctx context.Context, w http.ResponseWriter, x *Run, exchange *PinnedExchange, reader io.Reader, expected int64, failureMessage string) {
	x.ResponseHeaders(w.Header(), false)
	w.WriteHeader(http.StatusOK)
	written, err := io.Copy(w, reader)
	if err != nil || written != expected || http.NewResponseController(w).Flush() != nil {
		exchange.Delivery(DeliveryState(written))
		x.Accounting.Failure = fault.ServerError(http.StatusBadGateway, "client_delivery_failed", failureMessage)
		s.finishContext(ctx, x, &Outcome{Err: x.Accounting.Failure, Committed: true, Cancelled: true}, x.Accounting.Failure.Status)
		return
	}
	if written > 0 {
		x.Delivered(s.Now())
	}
	exchange.Delivery(usage.ClientTerminal)
	s.finishContext(ctx, x, &Outcome{Committed: true}, http.StatusOK)
}

func MustJSON(value any) []byte {
	out, _ := json.Marshal(value)
	return out
}
