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
	if e := quota.UnboundedWorkLimits(authority, route, &p.Provider, p.Model, []routing.Slot{p.Slot}); e != nil {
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
	provider, slots := p.currentSupply(snapshot)
	return quota.UnboundedWorkLimits(authority, currentRoute, provider, p.Model, slots)
}

func (p *Binding) currentSupply(view *routing.View) (*routing.Provider, []routing.Slot) {
	provider, ok := view.FindProvider(p.Provider.ID)
	if !ok {
		return nil, nil
	}
	for i, slot := range provider.Slots {
		if slot.ID == p.Slot.ID {
			return &provider, provider.Slots[i : i+1]
		}
	}
	return &provider, nil
}

func (p *Binding) DeferredLimits(authority keyauthority.Authority, route *routing.Route, current *routing.View, operation string) *fault.Error {
	if route == nil {
		return fault.ServerError(http.StatusServiceUnavailable, "provider_state_unavailable", "A retained operation requires a pinned route.")
	}
	if operation == "fine_tuning" || operation == "eval" {
		return p.UnboundedLimits(authority, route, current)
	}
	if authority.LimitsFor(route.Slug).CostBudgeted() || routing.SupplyCostLimited(route, &p.Provider, []routing.Slot{p.Slot}) || p.currentMonetary(current, route.Slug) {
		return fault.InvalidRequest("unbounded_work_budget", "This retained operation cannot bound future monetary usage under an applicable budget.", nil)
	}
	return nil
}

func (p *Binding) currentMonetary(view *routing.View, slug string) bool {
	if view == nil {
		return false
	}
	route, _ := view.FindRoute(slug)
	provider, slots := p.currentSupply(view)
	return routing.SupplyCostLimited(&route, provider, slots)
}
