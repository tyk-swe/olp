package kernel

import (
	"cmp"
	"context"
	"time"

	"github.com/tyk-swe/olp/internal/domain/operations/tokenization/estimate"
	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/gateway/quota"
	keyauthority "github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/routing"
	"github.com/tyk-swe/olp/internal/usage"
	"github.com/tyk-swe/olp/internal/usage/rates"
)

func (x *Run) costBudgeted(authority keyauthority.Authority) bool {
	return x.admissionLimits(authority).CostBudgeted()
}

func (x *Run) attemptCostReservation(applicable keyauthority.ApplicableLimits, attempt routing.Attempt) quota.CostReservation {
	if !applicable.CostBudgeted() {
		return quota.CostReservation{}
	}
	return x.attemptBounds(attempt).Reservation(x.Identity.accountingID())
}

func (s *Planner) refreshCommitments(x *Run) {
	if s.Now != nil {
		x.Pricing.commitmentsAt = s.Now()
	}
	if s.Runtime != nil {
		if release := s.Runtime.Release(); release != nil {
			x.Pricing.currentCommitments = release.Snapshot()
		}
	}
}

func (s *Planner) costReservation(x *Run, applicable keyauthority.ApplicableLimits) quota.CostReservation {
	if x.model.workflow != nil {
		return quota.CostReservation{}
	}
	s.refreshCommitments(x)
	if !applicable.CostBudgeted() {
		return quota.CostReservation{}
	}
	if x.Pricing.routingInputs == nil && s.Runtime != nil {
		x.Pricing.routingInputs = s.Runtime.RoutingInputs()
	}
	return s.routeBounds(x).Reservation(x.Identity.accountingID())
}

func (s *Planner) routeBounds(x *Run) quota.Bounds {
	remaining := x.Plan.Leg.budget - x.Plan.Budget.spent
	return quota.RouteBounds(x.Plan.Leg.attempts, remaining, func(attempt routing.Attempt) int {
		return s.dispatchCount(x, attempt, remaining)
	}, x.attemptBounds)
}

func (s *Planner) ReserveFallbackCost(ctx context.Context, x *Run) *fault.Error {
	if x.model.workflow != nil {
		return nil
	}
	s.refreshCommitments(x)
	if x.Accounting.lease == nil || !x.costBudgeted(x.Caller.authority) {
		return nil
	}
	hold := x.Accounting.holds.Including(s.routeBounds(x)).Reservation(x.Identity.accountingID())
	if hold.Amount == "" {
		return nil
	}
	deadline, _ := ctx.Deadline()
	return s.Admission.GrowCost(ctx, x.Accounting.lease, hold, max(time.Until(deadline), time.Second))
}

func (s *Planner) ReserveSessionCost(ctx context.Context, x *Run, authority keyauthority.Authority, p *Pin, ttl time.Duration) *fault.Error {
	return s.reserveSessionCost(ctx, x, authority, p.Attempt, ttl)
}

func (s *Planner) reserveSessionCost(ctx context.Context, x *Run, authority keyauthority.Authority, attempt routing.Attempt, ttl time.Duration) *fault.Error {
	s.refreshCommitments(x)
	if x.Pricing.routingInputs == nil && s.Runtime != nil {
		x.Pricing.routingInputs = s.Runtime.RoutingInputs()
	}
	hold := x.attemptCostReservation(x.admissionLimits(authority), attempt)
	if x.Accounting.lease == nil || hold.Amount == "" || x.Accounting.sessionDebit != nil {
		return nil
	}
	return s.Admission.GrowCost(ctx, x.Accounting.lease, hold, ttl)
}

func (x *Run) pricingInput() routing.PricingInput {
	if x.Pricing.fixedUsage != nil {
		return *x.Pricing.fixedUsage
	}
	if x.Bindings.retained.Tokenless {
		return routing.FixedUsage(usage.AttemptUsage{Evidence: usage.EvidenceUnobservedComplete})
	}
	if x.model.generation.parsed != nil || x.model.unary != nil {
		return routing.PricingInput{}
	}
	input := max(quota.ResourceEstimate, x.Input.estimate)
	if x.OperationName() == "generation" || x.OperationName() == "realtime" {
		return routing.TokenExposure(input, estimate.DefaultOutputTokens)
	}
	return routing.TokenExposure(input, 0)
}

func (x *Run) attemptPricing(provider *routing.Provider, attempt routing.Attempt) routing.PricingInput {
	if attempt.Pricing.Known() && x.model.workflow == nil {
		return attempt.Pricing
	}
	if input := x.pricingInput().ForOperation(x.OperationName()); input.Known() || x.model.generation.parsed == nil && x.model.unary == nil {
		return input
	}
	admitted, err := x.preparation().attemptEstimate(provider, attempt.TargetID, attempt.UpstreamModel)
	if err != nil {
		return routing.PricingInput{}
	}
	return routing.TokenExposure(admitted.Input, admitted.Reply).ForOperation(x.OperationName())
}

func (x *Run) attemptBounds(attempt routing.Attempt) quota.Bounds {
	return x.attemptBoundsForRoute(attempt, x.Plan.Leg.Route)
}

func (x *Run) attemptBoundsForRoute(attempt routing.Attempt, route *routing.Route) quota.Bounds {
	if x.CallerCostExempt() {
		return quota.Bounds{}
	}
	card := x.AttemptCardRevisionForRoute(attempt.ProviderID, route, x.Identity.startedAt)
	if attempt.Price == nil && card == nil {
		return quota.Bounds{}
	}
	provider, ok := x.attemptProvider(attempt)
	if !ok && (x.model.generation.parsed != nil || x.model.unary != nil) {
		return quota.Bounds{}
	}
	if !ok {
		card = nil
	}
	pricing := quota.Pricing{
		Operation: x.OperationName(), StartedAt: x.Identity.startedAt,
		Committed: x.committed(attempt.ProviderID, cmp.Or(x.Pricing.commitmentsAt, x.Identity.startedAt)),
	}
	priced := attempt
	priced.Pricing = x.attemptPricing(&provider, attempt)
	if priced.Pricing != attempt.Pricing {
		priced.CostBound = nil
	}
	return pricing.Attempt(provider, priced, card)
}

func (x *Run) committed(providerID string, at time.Time) bool {
	snapshot := x.Snapshot()
	if snapshot == nil {
		return false
	}
	if x.Pricing.currentCommitments != nil {
		snapshot = x.Pricing.currentCommitments
	}
	return snapshot.CommitmentAt(providerID, at) != nil
}

func (x *Run) evidence() quota.Evidence {
	return quota.Evidence{Operation: x.OperationName(), Attempts: x.Accounting.facts, Snapshot: x.Snapshot(), CacheHit: x.Accounting.cache.Hit()}
}

func (s *Settlement) SettleAdmission(ctx context.Context, x *Run) {
	s.reconcile(ctx, x, x.admittedTokens())
}

func (x *Run) admittedTokens() *int64 {
	switch {
	case x.Accounting.lease == nil:
		return nil
	case x.OperationName() == "guardrail":
		return new(x.Input.estimate)
	case x.Accounting.firstStep != nil:
		first := x.Accounting.firstStep
		return x.Accounting.settledTokensFor(x.Accounting.facts[:first.factEnd], first.estimate)
	default:
		return x.settledTokens()
	}
}

func (s *Settlement) reconcile(ctx context.Context, x *Run, actual *int64) {
	x.Accounting.admissionOnce.Do(func() {
		evidence := x.evidence()
		x.Accounting.modelCosts.settle(ctx, evidence, s.Log)
		x.Accounting.holds.Settle(ctx, quota.Settlement{
			Key: x.Accounting.lease, Dispatched: x.Accounting.dispatched, Tokens: actual, Evidence: evidence, Cache: x.Accounting.cache.Settlement(),
		}, s.Log)
	})
}

func (x *Run) attemptCardRevision(providerID string, at time.Time) *rates.RoutingCardRevision {
	return x.AttemptCardRevisionForRoute(providerID, x.Plan.Leg.Route, at)
}

func (x *Run) AttemptCardRevisionForRoute(providerID string, route *routing.Route, at time.Time) *rates.RoutingCardRevision {
	revision, _ := x.resolveAttemptCardRevision(providerID, route, at)
	return revision
}

func (x *Run) resolveAttemptCardRevision(providerID string, route *routing.Route, at time.Time) (*rates.RoutingCardRevision, bool) {
	return x.Pricing.resolveCardRevision(x.Caller.authority.ProjectID, x.Snapshot(), providerID, route, at)
}

func (p Pricing) resolveCardRevision(keyProject *string, snapshot *routing.View, providerID string, route *routing.Route, at time.Time) (*rates.RoutingCardRevision, bool) {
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
