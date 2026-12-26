package pinned

import (
	"math/big"
	"slices"

	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/resources"
	"github.com/tyk-swe/olp/internal/routing"
)

// Historical protocol and credential identity do not grant historical authority
// to start fresh inference. Intersect that contract with the installed release.
func restrictRetainedWork(current *routing.View, keyID string, historical resources.ResolvedPin, operation string) (resources.ResolvedPin, *fault.Error) {
	resolved := historical
	provider, route, slot, target := &resolved.Invocation.Provider, &resolved.Route, &resolved.Invocation.Slot, &resolved.Target
	live, ok := current.FindProvider(provider.ID)
	if !ok || !live.Enabled {
		return resources.ResolvedPin{}, PinUnavailable()
	}
	var liveRoute routing.Route
	if historical.PublicModel != "" {
		// Re-resolve the original public name. A more specific route or a
		// remapped prefix must not grant access to the historical model.
		liveRoute, _, ok = current.ResolveBoundRoute(historical.PublicModel)
		if !ok || liveRoute.Slug != route.Slug || operation == "batch" && !live.Supports(target.ProviderModel, operation, "openai", "unary") {
			return resources.ResolvedPin{}, PinUnavailable()
		}
	} else {
		liveRoute, ok = current.FindRoute(route.Slug)
	}
	if !ok || liveRoute.ID != route.ID || !slices.Contains(liveRoute.Operations, operation) {
		return resources.ResolvedPin{}, PinUnavailable()
	}
	foundTarget := false
	for i := range liveRoute.Targets {
		candidate := &liveRoute.Targets[i]
		if candidate.ProviderID == target.ProviderID && candidate.ProviderModel == target.ProviderModel && candidate.Shadow == nil {
			// The current target's timeout bounds the retained attempt; the
			// pinned contract can only tighten it further.
			if candidate.Timeout > 0 && (target.Timeout <= 0 || candidate.Timeout < target.Timeout) {
				target.Timeout = candidate.Timeout
			}
			foundTarget = true
			break
		}
	}
	if !foundTarget {
		return resources.ResolvedPin{}, PinUnavailable()
	}
	var liveSlot *routing.Slot
	for _, candidate := range live.Slots {
		if candidate.ID == slot.ID {
			liveSlot = &candidate
			break
		}
	}
	if liveSlot == nil || !liveSlot.Allows(target.ProviderModel, route.Slug, keyID) || !slot.Allows(target.ProviderModel, route.Slug, keyID) {
		return resources.ResolvedPin{}, PinUnavailable()
	}
	slot.RequestsPerMinute = tighterRetainedLimit(slot.RequestsPerMinute, liveSlot.RequestsPerMinute)
	slot.TokensPerMinute = tighterRetainedLimit(slot.TokensPerMinute, liveSlot.TokensPerMinute)
	slot.InputTokensPerMinute = tighterRetainedLimit(slot.InputTokensPerMinute, liveSlot.InputTokensPerMinute)
	slot.OutputTokensPerMinute = tighterRetainedLimit(slot.OutputTokensPerMinute, liveSlot.OutputTokensPerMinute)
	slot.MaxConcurrency = tighterRetainedLimit(slot.MaxConcurrency, liveSlot.MaxConcurrency)
	slot.Supply = tighterRetainedSupply(slot.Supply, liveSlot.Supply)
	if live.Limits != nil {
		prior := routing.Limits{}
		if provider.Limits != nil {
			prior = *provider.Limits
		}
		provider.Limits = &routing.Limits{
			RequestsPerMinute:     tighterRetainedLimit(prior.RequestsPerMinute, live.Limits.RequestsPerMinute),
			TokensPerMinute:       tighterRetainedLimit(prior.TokensPerMinute, live.Limits.TokensPerMinute),
			InputTokensPerMinute:  tighterRetainedLimit(prior.InputTokensPerMinute, live.Limits.InputTokensPerMinute),
			OutputTokensPerMinute: tighterRetainedLimit(prior.OutputTokensPerMinute, live.Limits.OutputTokensPerMinute),
			MaxConcurrency:        tighterRetainedLimit(prior.MaxConcurrency, live.Limits.MaxConcurrency),
			Supply:                tighterRetainedSupply(prior.Supply, live.Limits.Supply),
		}
	}
	route.Policy = liveRoute.Policy
	route.Budget = tighterRetainedCosts(route.Budget, liveRoute.Budget)
	route.MaxBodyBytes = tighterRetainedLimit(route.MaxBodyBytes, liveRoute.MaxBodyBytes)
	route.CallerCostExempt = route.CallerCostExempt && liveRoute.CallerCostExempt
	route.OverallTimeout = min(route.OverallTimeout, liveRoute.OverallTimeout)
	route.MaxAttempts = min(route.MaxAttempts, liveRoute.MaxAttempts)
	return resolved, nil
}

func tighterRetainedLimit(old, current *int64) *int64 {
	if old == nil || current != nil && *current < *old {
		return current
	}
	return old
}

// Current priority shares govern current capacity allocation. Spend caps stay
// bounded by both the historical and current contracts, like token windows.
func tighterRetainedSupply(old, current routing.Supply) routing.Supply {
	result := current
	result.DailyCostLimit = tighterRetainedCost(old.DailyCostLimit, current.DailyCostLimit)
	result.MonthlyCostLimit = tighterRetainedCost(old.MonthlyCostLimit, current.MonthlyCostLimit)
	return result
}

func tighterRetainedCosts(old, current *routing.CostLimits) *routing.CostLimits {
	if old == nil {
		return current
	}
	if current == nil {
		return old
	}
	return &routing.CostLimits{
		DailyCostLimit:   tighterRetainedCost(old.DailyCostLimit, current.DailyCostLimit),
		MonthlyCostLimit: tighterRetainedCost(old.MonthlyCostLimit, current.MonthlyCostLimit),
	}
}

func tighterRetainedCost(old, current *string) *string {
	if old == nil {
		return current
	}
	if current == nil {
		return old
	}
	before, beforeOK := new(big.Rat).SetString(*old)
	after, afterOK := new(big.Rat).SetString(*current)
	if !afterOK || beforeOK && before.Cmp(after) <= 0 {
		return old
	}
	return current
}
