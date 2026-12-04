package keyauthority

import (
	"github.com/tyk-swe/olp/internal/domain/routeidentity"
)

type RouteLimits map[string]AdmissionLimits

func (policies RouteLimits) ValidateAndNormalize() error {
	if len(policies) > 100 {
		return invalid("route_limits", "Use at most 100 routes.")
	}
	for route, policy := range policies {
		if !routeidentity.ValidSlug(route) {
			return invalid("route_limits", "Each entry must name a route slug.")
		}
		normalized, err := policy.Normalized()
		if err != nil {
			return err
		}
		policies[route] = normalized
	}
	return nil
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
