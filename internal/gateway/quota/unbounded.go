package quota

import (
	"github.com/tyk-swe/olp/internal/gateway/fault"
	keyauthority "github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/routing"
)

// Batch jobs, Live sessions and Decisions cannot bound their future consumption
// before dispatch. Their lifecycle allowance cannot enforce a token or cost budget.
// Request-rate and concurrency limits remain supported by normal admission.
// Caller-paid exempt routes waive cost caps on caller-credential providers only.
// callerRoute retains named-route key limits when a selector changes route.
func UnboundedWorkLimits(authority keyauthority.Authority, provider *routing.Provider, slot *routing.Slot, route *routing.Route, callerRoute ...string) *fault.Error {
	var slug string
	if route != nil {
		slug = route.Slug
	}
	if len(callerRoute) > 0 {
		slug = callerRoute[0]
	}
	costExempt := route != nil && route.CallerCostExempt && (provider == nil || provider.CredentialSource == "caller")
	if authority.UnboundedWorkBudgeted(slug, costExempt) || routing.UnboundedWorkBudgeted(provider, slot, route, costExempt) {
		return UnboundedWorkBudget()
	}
	return nil
}

func UnboundedWorkBudget() *fault.Error {
	return fault.InvalidRequest("unbounded_work_budget", "This operation cannot enforce token or cost budgets; use a bounded inference operation.", nil)
}
