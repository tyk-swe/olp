package quota

import (
	"slices"
	"time"

	"github.com/tyk-swe/olp/internal/routing"
	"github.com/tyk-swe/olp/internal/usage/rates"
)

const ResourceEstimate = 100

type Pricing struct {
	Operation string
	StartedAt time.Time
	Committed bool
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

func (p Pricing) Attempt(provider routing.Provider, attempt routing.Attempt, card *rates.RoutingCardRevision) Bounds {
	cost, priced := p.providerCost(attempt)
	if card == nil {
		return Bounds{Cost: cost, Charge: cost}
	}
	if fixed := attempt.Pricing.Fixed(); fixed != nil {
		var base *rates.Cost
		if priced {
			base = &cost
		}
		charge, _ := card.Charge(*fixed, p.StartedAt, true, base, string(provider.Kind), provider.VendorID, attempt.UpstreamModel, p.Operation)
		return Bounds{Cost: cost, Charge: charge}
	}
	input, reply, ok := attempt.Pricing.Tokens()
	if !ok {
		return Bounds{Cost: cost}
	}
	charge, _ := card.ChargeBound(input, reply, reply > 0, p.StartedAt, cost, string(provider.Kind), provider.VendorID, attempt.UpstreamModel, p.Operation)
	return Bounds{Cost: cost, Charge: charge}
}

func (p Pricing) providerCost(attempt routing.Attempt) (rates.Cost, bool) {
	if p.Committed {
		return rates.Cost{}, attempt.Price != nil
	}
	if attempt.CostBound != nil && !attempt.Committed {
		return *attempt.CostBound, true
	}
	return attempt.Pricing.CostBound(attempt.Price, p.StartedAt, attempt.Discount)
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
