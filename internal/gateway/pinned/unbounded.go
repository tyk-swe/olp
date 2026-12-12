package pinned

import (
	"net/http"

	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/gateway/quota"
	keyauthority "github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/routing"
)

// A retained file and an ongoing session also respect consumption budgets added
// after the serving contract was pinned, including current route and slot caps.
func (p *Binding) UnboundedLimits(authority keyauthority.Authority, route *routing.Route, snapshot *routing.View) *fault.Error {
	if _, _, limited := p.Provider.SharedTokenQuotaFor(p.Model); limited {
		return quota.UnboundedWorkBudget()
	}
	if e := quota.UnboundedWorkLimits(authority, &p.Provider, &p.Slot, route); e != nil {
		return e
	}
	if snapshot == nil {
		return nil
	}
	currentRoute := route
	if route != nil {
		if current, ok := snapshot.FindRoute(route.Slug); ok {
			currentRoute = &current
		}
	}
	provider, ok := snapshot.FindProvider(p.Provider.ID)
	if !ok {
		return quota.UnboundedWorkLimits(authority, nil, nil, currentRoute)
	}
	if _, _, limited := provider.SharedTokenQuotaFor(p.Model); limited {
		return quota.UnboundedWorkBudget()
	}
	for _, slot := range provider.Slots {
		if slot.ID == p.Slot.ID {
			return quota.UnboundedWorkLimits(authority, &provider, &slot, currentRoute)
		}
	}
	return quota.UnboundedWorkLimits(authority, &provider, nil, currentRoute)
}

func (p *Binding) DeferredLimits(authority keyauthority.Authority, route *routing.Route, current *routing.View, operation string) *fault.Error {
	if route == nil {
		return fault.ServerError(http.StatusServiceUnavailable, "provider_state_unavailable", "A retained operation requires a pinned route.")
	}
	if operation == "fine_tuning" || operation == "eval" {
		return p.UnboundedLimits(authority, route, current)
	}
	if authority.CostBudgetedForRoute(route.Slug) || monetary(&p.Provider, &p.Slot, route) || p.currentMonetary(current, route.Slug) {
		return fault.InvalidRequest("unbounded_work_budget", "This retained operation cannot bound future monetary usage under an applicable budget.", nil)
	}
	return nil
}

func (p *Binding) currentMonetary(view *routing.View, slug string) bool {
	if view == nil {
		return false
	}
	route, _ := view.FindRoute(slug)
	provider, ok := view.FindProvider(p.Provider.ID)
	if !ok {
		return monetary(nil, nil, &route)
	}
	for i := range provider.Slots {
		slot := &provider.Slots[i]
		if slot.ID == p.Slot.ID {
			return monetary(&provider, slot, &route)
		}
	}
	return monetary(&provider, nil, &route)
}

func monetary(provider *routing.Provider, slot *routing.Slot, route *routing.Route) bool {
	return route.Budget != nil && (route.Budget.DailyCostLimit != nil || route.Budget.MonthlyCostLimit != nil) ||
		provider != nil && provider.Limits != nil && provider.Limits.Costs() != nil || slot != nil && slot.Costs() != nil
}
