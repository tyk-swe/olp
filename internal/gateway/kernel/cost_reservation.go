package kernel

import (
	"cmp"
	"context"
	"time"

	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/gateway/quota"
	keyauthority "github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/routing"
	"github.com/tyk-swe/olp/internal/usage/rates"
)

func (x *Call) costBudgeted(authority keyauthority.Authority) bool {
	authority = x.AdmissionAuthority(authority)
	return callerCostBudgeted(&authority, x.limitRoute())
}

func (x *Call) attemptCostReservation(authority keyauthority.Authority, attempt routing.Attempt) quota.CostReservation {
	if !x.costBudgeted(authority) {
		return quota.CostReservation{}
	}
	return x.attemptBounds(attempt).Reservation(x.request.accountingID())
}

func (s *Server) refreshCommitments(x *Call) {
	if s.Now != nil {
		x.commitmentsAt = s.Now()
	}
	if s.deps.Runtime != nil {
		if release := s.deps.Runtime.Release(); release != nil {
			x.currentCommitments = release.Snapshot()
		}
	}
}

func (s *Server) costReservation(x *Call, authority keyauthority.Authority) quota.CostReservation {
	if x.workflow != nil {
		return quota.CostReservation{}
	}
	s.refreshCommitments(x)
	if !x.costBudgeted(authority) {
		return quota.CostReservation{}
	}
	if x.routingInputs == nil && s.deps.Runtime != nil {
		x.routingInputs = s.deps.Runtime.RoutingInputs()
	}
	return s.routeBounds(x).Reservation(x.request.accountingID())
}

func (s *Server) routeBounds(x *Call) quota.Bounds {
	remaining := x.budget - x.spent
	return quota.RouteBounds(x.attempts, remaining, func(attempt routing.Attempt) int {
		return s.dispatchCount(x, attempt, remaining)
	}, x.attemptBounds)
}

func (s *Server) ReserveFallbackCost(ctx context.Context, x *Call) *fault.Error {
	if x.workflow != nil {
		return nil
	}
	s.refreshCommitments(x)
	if x.lease == nil || !x.costBudgeted(x.authority) {
		return nil
	}
	hold := x.holds.Including(s.routeBounds(x)).Reservation(x.request.accountingID())
	if hold.Amount == "" {
		return nil
	}
	deadline, _ := ctx.Deadline()
	return s.deps.Admission.GrowCost(ctx, x.lease, hold, max(time.Until(deadline), time.Second))
}

func (s *Server) ReserveSessionCost(ctx context.Context, x *Call, authority keyauthority.Authority, p *Pin, ttl time.Duration) *fault.Error {
	return s.reserveSessionCost(ctx, x, authority, p.attempt, ttl)
}

func (s *Server) reserveSessionCost(ctx context.Context, x *Call, authority keyauthority.Authority, attempt routing.Attempt, ttl time.Duration) *fault.Error {
	s.refreshCommitments(x)
	if x.routingInputs == nil && s.deps.Runtime != nil {
		x.routingInputs = s.deps.Runtime.RoutingInputs()
	}
	hold := x.attemptCostReservation(authority, attempt)
	if x.lease == nil || hold.Amount == "" || x.sessionDebit != nil {
		return nil
	}
	return s.deps.Admission.GrowCost(ctx, x.lease, hold, ttl)
}

func (x *Call) pricing(providerID string) quota.Pricing {
	pricing := quota.Pricing{
		Operation: x.OperationName(), StartedAt: x.request.startedAt, Exempt: x.callerCostExempt(),
		Committed: x.committed(providerID, cmp.Or(x.commitmentsAt, x.request.startedAt)),
		Tokenless: x.retained.usage == retainedTokenlessUsage, Fixed: x.fixedUsage, Estimate: x.estimate,
	}
	if x.generation.parsed != nil || x.unary != nil {
		pricing.Tokens = func(provider *routing.Provider, targetID, model string) (int64, int64, bool) {
			admitted, err := x.attemptEstimate(provider, targetID, model)
			return admitted.input, admitted.reply, err == nil
		}
	}
	return pricing
}

func (x *Call) attemptBounds(attempt routing.Attempt) quota.Bounds {
	if x.callerCostExempt() {
		return quota.Bounds{}
	}
	card := x.attemptCardRevision(attempt.ProviderID, x.request.startedAt)
	if attempt.Price == nil && card == nil {
		return quota.Bounds{}
	}
	provider, ok := x.attemptProvider(attempt)
	if !ok && (x.generation.parsed != nil || x.unary != nil) {
		return quota.Bounds{}
	}
	if !ok {
		card = nil
	}
	return x.pricing(attempt.ProviderID).Attempt(provider, attempt, card)
}

func (x *Call) committed(providerID string, at time.Time) bool {
	snapshot := x.Snapshot()
	if snapshot == nil {
		return false
	}
	if x.currentCommitments != nil {
		snapshot = x.currentCommitments
	}
	return snapshot.CommitmentAt(providerID, at) != nil
}

func (x *Call) evidence() quota.Evidence {
	return quota.Evidence{Operation: x.OperationName(), Attempts: x.facts, Snapshot: x.Snapshot(), CacheHit: x.cache.Hit()}
}

func (s *Server) SettleAdmission(ctx context.Context, x *Call) {
	s.settle(ctx, x, x.admittedTokens())
}

func (x *Call) admittedTokens() *int64 {
	switch {
	case x.lease == nil:
		return nil
	case x.operationOverride == "guardrail":
		return new(x.estimate)
	case x.generation.firstStep != nil:
		first := x.generation.firstStep
		return x.settledTokensFor(x.facts[:first.factEnd], first.estimate)
	default:
		return x.settledTokens()
	}
}

func (s *Server) settle(ctx context.Context, x *Call, actual *int64) {
	x.admissionOnce.Do(func() {
		x.holds.Settle(ctx, quota.Settlement{
			Key: x.lease, Dispatched: x.dispatched, Tokens: actual, Evidence: x.evidence(), Cache: x.cache.Settlement(),
		}, s.Log)
	})
}

func (x *Call) attemptCardRevision(providerID string, at time.Time) *rates.RoutingCardRevision {
	return x.AttemptCardRevisionForRoute(providerID, x.Route, at)
}

func (x *Call) AttemptCardRevisionForRoute(providerID string, route *routing.Route, at time.Time) *rates.RoutingCardRevision {
	revision, _ := x.resolveAttemptCardRevision(providerID, route, at)
	return revision
}

func (x *Call) resolveAttemptCardRevision(providerID string, route *routing.Route, at time.Time) (*rates.RoutingCardRevision, bool) {
	return x.callPricing.resolveCardRevision(x.authority.ProjectID, x.Snapshot(), providerID, route, at)
}

func (p callPricing) resolveCardRevision(keyProject *string, snapshot *routing.View, providerID string, route *routing.Route, at time.Time) (*rates.RoutingCardRevision, bool) {
	if p.cardPinned {
		return p.cardRev, true
	}
	inputs := p.routingInputs
	if inputs == nil {
		return nil, false
	}
	project := keyProject
	if project == nil && snapshot != nil {
		if provider, ok := snapshot.LookupProvider(providerID); ok {
			project = provider.ProjectID()
		}
	}
	if project == nil && route != nil {
		project = route.ProjectID
	}
	return inputs.RateCardRevision(project, at)
}
