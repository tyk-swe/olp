package keyauthority

import (
	"github.com/tyk-swe/olp/internal/domain/routeidentity"
)

type RouteLimits map[string]AdmissionLimits

func (policies RouteLimits) Normalized() (RouteLimits, error) {
	if len(policies) > 100 {
		return nil, invalid("route_limits", "Use at most 100 routes.")
	}
	return collectNormalized(policies, func(route string, policy AdmissionLimits) (AdmissionLimits, error) {
		if !routeidentity.ValidSlug(route) {
			return AdmissionLimits{}, invalid("route_limits", "Each entry must name a route slug.")
		}
		return policy.Normalized()
	})
}

func (policies RouteLimits) Limited() bool {
	for _, p := range policies {
		if p.Limited() {
			return true
		}
	}
	return false
}

func (policies RouteLimits) CostBudgeted() bool {
	for _, p := range policies {
		if p.CostBudgeted() {
			return true
		}
	}
	return false
}
