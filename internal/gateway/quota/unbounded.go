package quota

import (
	"github.com/tyk-swe/olp/internal/gateway/fault"
	keyauthority "github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/routing"
)

func UnboundedWorkLimits(authority keyauthority.Authority, route *routing.Route, provider *routing.Provider, model string, slots []routing.Slot) *fault.Error {
	var slug string
	if route != nil {
		slug = route.Slug
	}
	applicable := authority.LimitsForModel(slug, model)
	limits := routing.WorkLimits{Tokens: applicable.TokenBudgeted(), Costs: applicable.CostBudgeted()}
	if limits.CheckUnbounded(route, provider, model, slots, route != nil && route.CallerCostExempt) != nil {
		return UnboundedWorkBudget()
	}
	return nil
}

func UnboundedWorkBudget() *fault.Error {
	return fault.InvalidRequest(routing.UnboundedWorkBudget, "This operation cannot enforce token or cost budgets; use a bounded inference operation.", nil)
}
