package routing

import (
	"cmp"
	"math/big"
	"slices"

	"github.com/tyk-swe/olp/internal/usage/rates"
	"github.com/tyk-swe/olp/internal/usage/signals"
)

func orderCandidates(rows []rankedCandidate, strategy, operation string) {
	scalar := priceScalarCache(strategy, operation)
	slices.SortStableFunc(rows, func(a, b rankedCandidate) int {
		return compareCandidates(a, b, strategy, scalar)
	})
}

func priceScalarCache(strategy, operation string) func(*rates.RoutingPrice) *big.Rat {
	if strategy != strategyPrice {
		return nil
	}
	prices := make(map[*rates.RoutingPrice]*big.Rat)
	return func(price *rates.RoutingPrice) *big.Rat {
		if value, ok := prices[price]; ok {
			return value
		}
		value := price.Scalar(operation)
		prices[price] = value
		return value
	}
}

func compareCandidates(a, b rankedCandidate, strategy string, scalar func(*rates.RoutingPrice) *big.Rat) int {
	if order := cmp.Or(
		compareBoolFirst(a.decision.Eligible, b.decision.Eligible),
		compareBoolFirst(!a.decision.Unhealthy, !b.decision.Unhealthy),
		cmp.Compare(a.attempt.Priority, b.attempt.Priority),
		cmp.Compare(a.locality, b.locality),
		cmp.Compare(a.order, b.order),
		cmp.Compare(a.preference, b.preference),
	); order != 0 {
		return order
	}
	if order := compareByStrategy(a, b, strategy, scalar); order != 0 {
		return order
	}
	return cmp.Compare(b.attempt.Score, a.attempt.Score)
}

func compareByStrategy(a, b rankedCandidate, strategy string, scalar func(*rates.RoutingPrice) *big.Rat) int {
	switch strategy {
	case strategyCapacity:
		return compareOptional(a.decision.Headroom, b.decision.Headroom, func(x, y *float64) int {
			return cmp.Compare(*y, *x)
		})
	case strategyBoundedCost:
		return compareBoundedCost(a, b)
	case strategyPrice:
		return compareOptional(scalar(a.decision.Price), scalar(b.decision.Price), (*big.Rat).Cmp)
	case strategyLatency:
		return compareOptional(a.decision.Performance, b.decision.Performance, func(x, y *signals.Performance) int {
			return cmp.Compare(x.LatencyMS, y.LatencyMS)
		})
	case strategyThroughput:
		return compareOptional(throughputOf(a.decision.Performance), throughputOf(b.decision.Performance), func(x, y *float64) int {
			return cmp.Compare(*y, *x)
		})
	default:
		return 0
	}
}

func compareBoolFirst(a, b bool) int {
	switch {
	case a == b:
		return 0
	case a:
		return -1
	default:
		return 1
	}
}

func compareOptional[T any](a, b *T, compare func(*T, *T) int) int {
	switch {
	case a == nil && b == nil:
		return 0
	case a != nil && b == nil:
		return -1
	case a == nil:
		return 1
	default:
		return compare(a, b)
	}
}

func throughputOf(perf *signals.Performance) *float64 {
	if perf == nil {
		return nil
	}
	return perf.Throughput
}

// addCandidates retains every eligible target for execution. Preview ordinals
// account for credential slots; excluded credentials never spend the budget.
func (plan *Plan) addCandidates(rows []rankedCandidate, checkSlots bool) {
	ordinal := 0
	for _, row := range rows {
		if row.shadow {
			if row.decision.Eligible {
				plan.Shadows = append(plan.Shadows, row.attempt)
			}
			plan.Decisions = append(plan.Decisions, row.decision)
			continue
		}
		if !row.decision.Eligible {
			plan.Decisions = append(plan.Decisions, row.decision)
			continue
		}
		plan.Attempts = append(plan.Attempts, row.attempt)
		count := 1
		if checkSlots {
			count = len(row.slots)
		}
		for i := range count {
			ordinal++
			var slotID *string
			if checkSlots {
				slotID = new(row.slots[i].ID)
			}
			plan.Decisions = append(plan.Decisions, slotDecision(row.decision, slotID, ordinal, plan.Budget))
		}
		for _, slot := range row.skipped {
			plan.Decisions = append(plan.Decisions, skippedSlotDecision(row.decision, slot))
		}
	}
}

func slotDecision(base Decision, slotID *string, ordinal, budget int) Decision {
	decision := base
	decision.CredentialSlotID = slotID
	if ordinal <= budget {
		decision.Attempt = new(ordinal)
		return decision
	}
	decision.Eligible = false
	decision.Reason = strptr("attempt_budget_exhausted")
	return decision
}

func skippedSlotDecision(base Decision, slot skippedSlot) Decision {
	decision := base
	decision.Eligible = false
	decision.CredentialSlotID = new(slot.id)
	decision.Reason = new(slot.reason)
	return decision
}
