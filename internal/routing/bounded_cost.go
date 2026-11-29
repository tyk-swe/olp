package routing

type costTier struct {
	unhealthy, shadow                     bool
	priority, locality, order, preference int
}

type costTierCounts struct {
	eligible, bounded int
}

func (row rankedCandidate) costTier() costTier {
	return costTier{row.decision.Unhealthy, row.shadow, row.attempt.Priority, row.locality, row.order, row.preference}
}

func applyBoundedCost(rows []rankedCandidate, strategy, operation string, callerCostExempt bool) []rankedCandidate {
	if strategy != strategyBoundedCost || len(rows) < 2 {
		return rows
	}
	tiers := map[costTier]costTierCounts{}
	for i := range rows {
		row := &rows[i]
		if !row.decision.Eligible {
			continue
		}
		key := row.costTier()
		counts := tiers[key]
		counts.eligible++
		if row.bound != nil {
			counts.bounded++
		}
		tiers[key] = counts
	}
	ranked := make([]rankedCandidate, len(rows))
	for i, row := range rows {
		ranked[i] = boundedCostRow(row, tiers[row.costTier()], operation, callerCostExempt)
	}
	return ranked
}

func boundedCostRow(row rankedCandidate, tier costTierCounts, operation string, callerCostExempt bool) rankedCandidate {
	if !row.decision.Eligible || tier.eligible < 2 {
		return row
	}
	ranked := row
	switch {
	case operation != "generation":
		ranked.decision.BoundedCostFallbackReason = strptr("operation_not_generation")
	case callerCostExempt || tier.bounded < 2:
		ranked.decision.BoundedCostFallbackReason = strptr("insufficient_cost_bounds")
	case row.bound == nil:
		ranked.decision.BoundedCostFallbackReason = strptr("cost_bound_unknown")
	default:
		ranked.costRanked = true
	}
	return ranked
}

func compareBoundedCost(a, b rankedCandidate) int {
	if a.costRanked != b.costRanked {
		if a.costRanked {
			return -1
		}
		return 1
	}
	if !a.costRanked {
		return 0
	}
	return a.bound.Cost.Cmp(b.bound.Cost)
}
