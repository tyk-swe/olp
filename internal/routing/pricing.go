package routing

import (
	"cmp"
	"time"

	"github.com/tyk-swe/olp/internal/domain/operations/registry"
	"github.com/tyk-swe/olp/internal/domain/operations/tokenization/estimate"
	"github.com/tyk-swe/olp/internal/domain/retained"
	"github.com/tyk-swe/olp/internal/domain/vendors"
	"github.com/tyk-swe/olp/internal/usage"
	"github.com/tyk-swe/olp/internal/usage/rates"
)

type PricingInput struct {
	input, output int64
	tokens        bool
	fixed         *usage.AttemptUsage
}

func TokenExposure(input, output int64) PricingInput {
	return PricingInput{input: input, output: output, tokens: true}
}

func FixedUsage(fixed usage.AttemptUsage) PricingInput {
	return PricingInput{fixed: &fixed}
}

func MediaUsage(seconds string, known bool) PricingInput {
	if !known {
		return PricingInput{}
	}
	return FixedUsage(usage.AttemptUsage{
		Evidence:        usage.EvidenceUnobservedComplete,
		UsageQuantities: usage.UsageQuantities{MediaUnits: &seconds},
	})
}

func (p PricingInput) Known() bool { return p.tokens || p.fixed != nil }

func (p PricingInput) Tokens() (int64, int64, bool) { return p.input, p.output, p.tokens }

func (p PricingInput) Fixed() *usage.AttemptUsage { return p.fixed }

func (p PricingInput) ForOperation(operation string) PricingInput {
	switch {
	case !registry.PolicyFor(operation).BoundedWork || p.fixed == nil && vendors.IsMediaOperation(operation):
		return PricingInput{}
	case operation == "search" || operation == PassthroughOperation || retained.Operation(operation):
		return FixedUsage(usage.AttemptUsage{Evidence: usage.EvidenceUnobservedComplete})
	default:
		return p
	}
}

func (p PricingInput) CostBound(price *rates.RoutingPrice, at time.Time, discount *rates.RoutingDiscount) (rates.Cost, bool) {
	if p.fixed != nil {
		return price.Cost(*p.fixed, at, true, discount)
	}
	if p.tokens {
		return price.CostBound(p.input, p.output, p.output > 0, at, discount)
	}
	return rates.Cost{}, false
}

func (d *TokenDemand) exposure(operation string) PricingInput {
	if d == nil {
		return PricingInput{}
	}
	if d.pricing.Known() {
		return d.pricing
	}
	if d.MaxOutputTokens != nil {
		return TokenExposure(d.EstimatedInputTokens, *d.MaxOutputTokens)
	}
	if operation == "generation" {
		return TokenExposure(d.EstimatedInputTokens, estimate.DefaultOutputTokens)
	}
	return TokenExposure(d.EstimatedInputTokens, 0)
}

func (e candidateEvaluator) price(row *rankedCandidate, eligible bool) string {
	needsBound := e.options.WorkLimits.Costs || e.options.WorkLimits.NamedBudget != nil || e.policy.MaxCost != nil || e.policy.Strategy == strategyBoundedCost && e.operation == "generation"
	if !e.options.EstimateCost && !(eligible && needsBound) {
		return ""
	}
	a := &row.attempt
	pricedAt := cmp.Or(e.options.StartedAt, e.now)
	committed := e.source.commitmentAt(a.ProviderID, e.now) != nil
	cost, known := rates.Cost{}, committed && a.Price != nil
	if !committed && (!e.options.CallerCostExempt || e.options.EstimateCost) {
		cost, known = a.Pricing.CostBound(a.Price, pricedAt, a.Discount)
	}
	if known && e.options.EstimateCost && a.Price != nil {
		row.decision.EstimatedCost = row.estimate(cost, committed, pricedAt)
	}
	if known && !e.options.CallerCostExempt {
		a.CostBound, a.Committed = &cost, committed
	}
	if !eligible || committed {
		return ""
	}
	if e.policy.MaxCost != nil && (a.CostBound == nil || !e.policy.withinCeiling(cost.String())) {
		return "cost_limit_exceeded"
	}
	if e.allowsUncataloged(row) && a.CostBound == nil && ((e.options.WorkLimits.Costs && !e.options.CallerCostExempt) || e.options.WorkLimits.NamedBudget != nil) {
		return "cost_limit_exceeded"
	}
	return ""
}

func (p EffectivePolicy) withinCeiling(amount string) bool {
	if p.maxCostRat.set {
		return lessOrEqualRat(&amount, p.maxCostRat)
	}
	return lessOrEqual(&amount, p.MaxCost)
}

func (row *rankedCandidate) estimate(cost rates.Cost, committed bool, at time.Time) *EstimatedCost {
	a := &row.attempt
	if !a.Pricing.Known() {
		return nil
	}
	amount := cost.String()
	estimate := &EstimatedCost{Minimum: amount, Maximum: amount, Currency: a.Price.Currency}
	if committed || !a.Pricing.tokens {
		return estimate
	}
	input := row.floorInput
	if row.decision.EstimatedInputTokens == nil {
		input = a.Pricing.input
	}
	floor, ok := a.Price.CostFloor(input, at, a.Discount)
	if !ok {
		return nil
	}
	estimate.Minimum = floor.String()
	estimate.PricedInputTokens, estimate.ReservedOutputTokens = new(a.Pricing.input), new(a.Pricing.output)
	return estimate
}
