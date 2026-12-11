package quota

import (
	"slices"
	"time"

	"github.com/tyk-swe/olp/internal/domain/operations/registry"
	"github.com/tyk-swe/olp/internal/domain/operations/tokenization/estimate"
	"github.com/tyk-swe/olp/internal/domain/retained"
	"github.com/tyk-swe/olp/internal/routing"
	"github.com/tyk-swe/olp/internal/usage"
	"github.com/tyk-swe/olp/internal/usage/rates"
)

const ResourceEstimate = 100

type FixedUsageBound struct {
	Usage   usage.AttemptUsage
	Bounded bool
}

type Pricing struct {
	Operation string
	StartedAt time.Time
	Exempt    bool
	Committed bool
	Tokenless bool
	Fixed     *FixedUsageBound
	Estimate  int64
	Tokens    func(*routing.Provider, string, string) (int64, int64, bool)
}

type Bounds struct {
	Cost, Charge rates.Cost
}

func (b Bounds) Add(other Bounds) Bounds {
	return Bounds{Cost: b.Cost.Add(other.Cost), Charge: b.Charge.Add(other.Charge)}
}

func (b Bounds) Reservation(requestID string) CostReservation {
	if b.Cost.IsZero() && b.Charge.IsZero() {
		return CostReservation{}
	}
	return CostReservation{Amount: b.Cost.String(), Charge: b.Charge.String(), RequestID: requestID}
}

func (p Pricing) fixedUsage() *FixedUsageBound {
	if p.Fixed != nil {
		return p.Fixed
	}
	if p.Tokenless || p.Operation == "search" || p.Operation == routing.PassthroughOperation || retained.Operation(p.Operation) {
		return &FixedUsageBound{Bounded: true, Usage: usage.AttemptUsage{Evidence: usage.EvidenceUnobservedComplete}}
	}
	return nil
}

func (p Pricing) tokens(provider *routing.Provider, targetID, model string) (int64, int64, bool) {
	if p.Tokens != nil {
		return p.Tokens(provider, targetID, model)
	}
	if p.Operation == "generation" || p.Operation == "realtime" {
		return max(ResourceEstimate, p.Estimate), estimate.DefaultOutputTokens, true
	}
	return max(ResourceEstimate, p.Estimate), 0, true
}

func (p Pricing) Target(provider routing.Provider, target routing.Target, price *rates.RoutingPrice, discount *rates.RoutingDiscount) (routing.CostBound, bool) {
	if p.Exempt || price == nil || !registry.PolicyFor(p.Operation).BoundedWork {
		return routing.CostBound{}, false
	}
	if p.Committed {
		return routing.CostBound{}, true
	}
	if fixed := p.fixedUsage(); fixed != nil {
		if !fixed.Bounded {
			return routing.CostBound{}, false
		}
		cost, priced := price.Cost(fixed.Usage, p.StartedAt, true, discount)
		return routing.CostBound{Cost: cost}, priced
	}
	input, reply, ok := p.tokens(&provider, target.ID, target.ProviderModel)
	if !ok {
		return routing.CostBound{}, false
	}
	cost, priced := price.CostBound(input, reply, reply > 0, p.StartedAt, discount)
	return routing.CostBound{Cost: cost, InputTokens: &input, OutputTokens: &reply}, priced
}

func (p Pricing) Attempt(provider routing.Provider, attempt routing.Attempt, card *rates.RoutingCardRevision) Bounds {
	if p.Exempt {
		return Bounds{}
	}
	target := routing.Target{ID: attempt.TargetID, ProviderID: attempt.ProviderID, ProviderModel: attempt.UpstreamModel}
	bound, priced := p.Target(provider, target, attempt.Price, attempt.Discount)
	if card == nil {
		return Bounds{Cost: bound.Cost, Charge: bound.Cost}
	}
	if fixed := p.fixedUsage(); fixed != nil {
		if !fixed.Bounded {
			return Bounds{Cost: bound.Cost, Charge: bound.Cost}
		}
		var cost *rates.Cost
		if attempt.Price != nil && (p.Committed || !registry.PolicyFor(p.Operation).BoundedWork) {
			_, priced = attempt.Price.Cost(fixed.Usage, p.StartedAt, true, attempt.Discount)
		}
		if priced {
			cost = &bound.Cost
		}
		charge, _ := card.Charge(fixed.Usage, p.StartedAt, true, cost, string(provider.Kind), provider.VendorID, attempt.UpstreamModel, p.Operation)
		return Bounds{Cost: bound.Cost, Charge: charge}
	}
	input, reply, ok := func() (int64, int64, bool) {
		if bound.InputTokens != nil && bound.OutputTokens != nil {
			return *bound.InputTokens, *bound.OutputTokens, true
		}
		return p.tokens(&provider, attempt.TargetID, attempt.UpstreamModel)
	}()
	if !ok {
		return Bounds{Cost: bound.Cost}
	}
	charge, _ := card.ChargeBound(input, reply, reply > 0, p.StartedAt, bound.Cost, string(provider.Kind), provider.VendorID, attempt.UpstreamModel, p.Operation)
	return Bounds{Cost: bound.Cost, Charge: charge}
}

func RouteBounds(attempts []routing.Attempt, remaining int, count func(routing.Attempt) int, price func(routing.Attempt) Bounds) Bounds {
	if remaining <= 0 {
		return Bounds{}
	}
	type candidate struct {
		bounds Bounds
		count  int
	}
	targets := make([]candidate, 0, len(attempts))
	for _, attempt := range attempts {
		if n := count(attempt); n > 0 {
			targets = append(targets, candidate{price(attempt), n})
		}
	}
	maximum := func(amount func(Bounds) rates.Cost) rates.Cost {
		slices.SortFunc(targets, func(a, b candidate) int { return amount(b.bounds).Cmp(amount(a.bounds)) })
		var total rates.Cost
		left := remaining
		for _, target := range targets {
			n := min(left, target.count)
			for range n {
				total = total.Add(amount(target.bounds))
			}
			left -= n
			if left == 0 {
				break
			}
		}
		return total
	}
	return Bounds{
		Cost:   maximum(func(b Bounds) rates.Cost { return b.Cost }),
		Charge: maximum(func(b Bounds) rates.Cost { return b.Charge }),
	}
}
