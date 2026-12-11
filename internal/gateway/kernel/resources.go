package kernel

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"time"

	"github.com/tyk-swe/olp/internal/connectors"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/gateway/quota"
	keyauthority "github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/providers/invoke"
	"github.com/tyk-swe/olp/internal/resources"
	"github.com/tyk-swe/olp/internal/routing"
)

const StateRouteHeader = "X-OLP-Route"

const ResourceEstimate = 100

// Once a provider has accepted durable work, its owner mapping must outlive
// a client disconnect. Persistence still has a short independent deadline.
const ResourceCommitTimeout = 5 * time.Second

func ResourceCommitContext(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), ResourceCommitTimeout)
}

const maxResourceList = 100

func (p *Pin) Timeout() time.Duration { return p.attempt.Timeout }

func (p *Pin) WithModel(model string) *Pin {
	cp := *p
	cp.Model = model
	cp.attempt.UpstreamModel = model
	return &cp
}

type Pin struct {
	Target   routing.Target
	Provider routing.Provider
	attempt  routing.Attempt
	Slot     routing.Slot
	Model    string
	Hold     *dispatchHold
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

func ResourceModel(res *resources.Resource) string {
	var meta struct {
		UpstreamModel string `json:"upstream_model"`
	}
	_ = json.Unmarshal(res.Metadata, &meta)
	return meta.UpstreamModel
}

func (s *Server) SelectPin(ctx context.Context, x *Call, route *routing.Route, operation, mode string) (*Pin, *fault.Error) {
	return s.SelectPinSurface(ctx, x, route, operation, "openai", mode, func(p *routing.Provider, model string) bool {
		return stateQualified(p, model, operation, mode)
	})
}

func (s *Server) SelectPinSurface(ctx context.Context, x *Call, route *routing.Route, operation, surface, mode string, qualified func(*routing.Provider, string) bool) (*Pin, *fault.Error) {
	return s.SelectBoundPinSurface(ctx, x, route, operation, surface, mode, ResourceDemand(x), nil, qualified)
}

func (s *Server) SelectGenerationPin(ctx context.Context, x *Call, route *routing.Route, surface, mode string, replyBound int64, qualified func(*routing.Provider, string) bool) (*Pin, *fault.Error) {
	return s.SelectBoundPinSurface(ctx, x, route, "generation", surface, mode, quota.GenerationDemand(x.estimate, replyBound, 1), nil, qualified)
}

func ResourceDemand(x *Call) quota.TokenDemand {
	return quota.CombinedDemand(max(ResourceEstimate, x.estimate))
}

type RetainedSlotQualifier func(*routing.Provider, *routing.Slot, string) bool

func (s *Server) SelectBoundPinSurface(ctx context.Context, x *Call, route *routing.Route, operation, surface, mode string, demand quota.TokenDemand, bound *resources.Resource, qualified func(*routing.Provider, string) bool, slotQualifiers ...RetainedSlotQualifier) (*Pin, *fault.Error) {
	if e := s.CheckRouteFidelity(ctx, route); e != nil {
		return nil, e
	}
	if e := x.CheckBody(route); e != nil {
		return nil, e
	}
	snapshot := x.request.release.Snapshot()
	// Pinned work must select a target on this route rather than delegate.
	x.fixed = true
	qualifiesSlot := func(provider *routing.Provider, slot *routing.Slot, model string) bool {
		for _, qualify := range slotQualifiers {
			if qualify != nil && !qualify(provider, slot, model) {
				return false
			}
		}
		return true
	}
	options := s.selectionOptions(ctx, x)
	options.Prepare = func(p routing.Provider, t routing.Target) (*routing.CandidatePreparation, error) {
		if bound != nil && (bound.ProviderID != p.ID || bound.ProviderRevisionID != p.RevisionID || bound.TargetID != t.ID) {
			return nil, errors.New("resource affinity unavailable")
		}
		if !qualified(&p, t.ProviderModel) {
			return nil, errors.New("provider capability unavailable")
		}
		if len(slotQualifiers) > 0 {
			attempt := routing.Attempt{ProviderID: p.ID, UpstreamModel: t.ProviderModel}
			for i := range p.Slots {
				slot := &p.Slots[i]
				if bound != nil && (bound.SlotID != slot.ID || !SameCredential(bound.CredentialID, slot.CredentialID)) {
					continue
				}
				if qualifiesSlot(&p, slot, t.ProviderModel) && s.slotAvailable(x, attempt, &p, slot) && !s.health.Cooling(ctx, p.ID, slot) {
					return nil, nil
				}
			}
			return nil, errors.New("credential model authority unavailable")
		}
		return nil, nil
	}
	session := s.planning(x, pinnedPlanning, route, operation, surface, mode)
	plan, _, failure := session.selectPlan(ctx, options)
	if failure != nil {
		return nil, failure
	}
	attempt := plan.Attempts[0]
	provider, ok := snapshot.FindProvider(attempt.ProviderID)
	if !ok {
		return nil, selectionError(&routing.SelectionError{Code: routing.NoEligibleTargets}, route.Slug)
	}
	if e := x.checkCallerTarget(&provider, attempt.UpstreamModel); e != nil {
		return nil, e
	}
	var target routing.Target
	for _, candidate := range route.Targets {
		if candidate.ID == attempt.TargetID {
			target = candidate
			break
		}
	}
	if target.ID == "" {
		return nil, selectionError(&routing.SelectionError{Code: routing.NoEligibleTargets}, route.Slug)
	}
	session.adoptPin(plan)
	deadline := s.Now().Add(time.Duration(route.OverallTimeout) * time.Millisecond)
	if mode == "realtime" || mode == "webrtc" {
		var ok bool
		deadline, ok = ctx.Deadline()
		if !ok {
			return nil, fault.ServerError(http.StatusInternalServerError, "internal_error", "Realtime admission requires a session deadline.")
		}
	}
	for i := range provider.Slots {
		slot := &provider.Slots[i]
		if bound != nil && (bound.SlotID != slot.ID || !SameCredential(bound.CredentialID, slot.CredentialID)) {
			continue
		}
		if !qualifiesSlot(&provider, slot, attempt.UpstreamModel) {
			continue
		}
		if !s.slotAvailable(x, attempt, &provider, slot) || s.health.Cooling(ctx, provider.ID, slot) {
			continue
		}
		gate := s.gateAttempt(ctx, x, attempt, &provider, slot, demand, deadline)
		switch gate.verdict {
		case gateAdmitted:
			return &Pin{Target: target, Provider: provider, attempt: attempt, Slot: *slot, Model: attempt.UpstreamModel, Hold: gate.hold}, nil
		case gateRejected:
			return nil, gate.rejection.Fault()
		case gateExpired:
			return nil, (&AttemptFailure{class: ClassTimeout}).Fault()
		}
	}
	return nil, fault.ServerError(http.StatusServiceUnavailable, "upstream_unavailable", "No credential slot is currently able to serve `"+route.Slug+"`.")
}

func UpstreamError(f *AttemptFailure) *fault.Error {
	if f.upstream != nil && f.upstream.Message != "" {
		return &fault.Error{Status: f.Status, Type: f.upstream.Type, Code: f.upstream.Code, Message: f.upstream.Message}
	}
	return fault.ServerError(http.StatusBadGateway, "upstream_error", "The provider could not complete the request.")
}

func (s *Server) StateBegin(w http.ResponseWriter, r *http.Request, family wire.Format, requireProviderState bool) (*Call, keyauthority.Authority, bool) {
	x := newCall(s.begin(w, r), family, callIdentity{actor: "api_key"}, callLineage{}, callWork{})
	authority, ok := s.EnterCall(w, r, x, requireProviderState, s.authenticateInference)
	return x, authority, !ok
}

func (s *Server) StateDeadline(ctx context.Context, route *routing.Route) (context.Context, context.CancelFunc) {
	return context.WithTimeout(ctx, time.Duration(route.OverallTimeout)*time.Millisecond)
}

func (s *Server) ReserveState(ctx context.Context, x *Call, authority keyauthority.Authority, overall time.Duration) *fault.Error {
	if e := x.CheckBody(x.Route); e != nil {
		return e
	}
	var e *fault.Error
	x.lease, e = s.deps.Admission.ReserveKey(ctx, x.AdmissionAuthority(authority), x.clientSurface(), max(ResourceEstimate, x.estimate), overall, x.limitRoute())
	return e
}

func (s *Server) ReserveStateAndSlot(ctx context.Context, x *Call, authority keyauthority.Authority, p *Pin, route *routing.Route) *fault.Error {
	overall := time.Duration(route.OverallTimeout) * time.Millisecond
	if e := s.ReserveState(ctx, x, authority, overall); e != nil {
		return e
	}
	if p.Hold != nil {
		return nil
	}
	gate := s.gateSlot(ctx, &p.Provider, &p.Slot, quota.CombinedDemand(ResourceEstimate), s.Now().Add(overall), "", "", 0)
	if gate.verdict != gateAdmitted {
		return gateError(gate)
	}
	p.Hold = gate.hold
	return nil
}

func (s *Server) ResourceSettle(ctx context.Context, x *Call, p *Pin) {
	if p != nil {
		s.SettlePinnedHold(ctx, p.Hold)
	}
	s.SettleCaps(ctx, x)
	quota.SettleKey(ctx, x.lease, x.dispatched, nil, s.Log)
}
