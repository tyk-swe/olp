package authority

import (
	"cmp"
	"maps"
	"regexp"
	"slices"

	"github.com/tyk-swe/olp/internal/domain/attribution"
	"github.com/tyk-swe/olp/internal/domain/ids"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/domain/ptr"
	"github.com/tyk-swe/olp/internal/identity/workload"
)

func invalid(field, detail string) error {
	return problem.Invalid(field, detail)
}

func WorkloadPolicy(m workload.Mapping) KeyPolicy {
	return KeyPolicy{Scopes: m.Scopes, AllowedToolsets: m.AllowedToolsets, AllowedAgents: m.AllowedAgents, AllowedRoutes: []string{}, AllowedAttributionKeys: []string{}, AllowedRouteGroups: m.RouteGroups, LimitTemplate: ptr.NonZero(m.LimitTemplate), AllowProviderState: m.AllowProviderState}
}

func (p KeyPolicy) AttributionPolicy() attribution.Policy {
	return attribution.Policy{Required: p.RequiredAttributionKeys, Defaults: p.AttributionDefaults}
}

func (a Authority) ResolveAttribution(labels map[string]string) (map[string]string, error) {
	return attribution.Resolve(labels, a.ProjectAttributionPolicy, a.Policy.AttributionPolicy())
}

// Established sessions must retain their original accounting labels under current policy.
func (a Authority) AllowsAttribution(labels map[string]string) bool {
	resolved, err := a.ResolveAttribution(labels)
	return err == nil && maps.Equal(labels, resolved)
}

type RouteLimits map[string]AdmissionLimits

func (policies RouteLimits) Normalized() (RouteLimits, error) {
	if len(policies) > 100 {
		return nil, invalid("route_limits", "Use at most 100 routes.")
	}
	return collectNormalized(policies, func(route string, policy AdmissionLimits) (AdmissionLimits, error) {
		if !ids.ValidRouteSlug(route) {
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

var modelIdentifier = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:@/+=-]{0,255}$`)

func ValidModelIdentifier(model string) bool {
	return modelIdentifier.MatchString(model)
}

type ModelLimits map[string]AdmissionLimits

func (policies ModelLimits) Normalized() (ModelLimits, error) {
	if len(policies) > 100 {
		return nil, invalid("model_limits", "Use at most 100 models.")
	}
	return collectNormalized(policies, func(model string, policy AdmissionLimits) (AdmissionLimits, error) {
		if !ValidModelIdentifier(model) {
			return AdmissionLimits{}, invalid("model_limits", "Each entry must name a valid upstream model identifier.")
		}
		return policy.Normalized()
	})
}

func (policies ModelLimits) Limited() bool {
	for _, p := range policies {
		if p.Limited() {
			return true
		}
	}
	return false
}

func (policies ModelLimits) CostBudgeted() bool {
	for _, p := range policies {
		if p.CostBudgeted() {
			return true
		}
	}
	return false
}

const (
	MaxBudgetFallbackModels = 100
	MaxBudgetFallbackRoutes = 4
)

type BudgetFallbacks map[string][]string

func (fallbacks BudgetFallbacks) Normalized() (BudgetFallbacks, error) {
	if len(fallbacks) > MaxBudgetFallbackModels {
		return nil, invalid("budget_fallbacks", "Use at most 100 models.")
	}
	return collectNormalized(fallbacks, func(model string, routes []string) ([]string, error) {
		if !ValidModelIdentifier(model) {
			return nil, invalid("budget_fallbacks", "Each entry must name a valid upstream model identifier.")
		}
		if len(routes) == 0 || len(routes) > MaxBudgetFallbackRoutes {
			return nil, invalid("budget_fallbacks", "Provide 1 to 4 fallback routes per model.")
		}
		seen := make(map[string]bool, len(routes))
		out := make([]string, 0, len(routes))
		for _, route := range routes {
			if !ids.ValidRouteSlug(route) || ids.IsWildcardRouteSlug(route) || seen[route] {
				return nil, invalid("budget_fallbacks", "Use unique valid concrete route slugs.")
			}
			seen[route] = true
			out = append(out, route)
		}
		return out, nil
	})
}

func collectNormalized[K cmp.Ordered, V, W any](values map[K]V, convert func(K, V) (W, error)) (map[K]W, error) {
	if values == nil {
		return nil, nil
	}
	type entry struct {
		key   K
		value W
		err   error
	}
	entries := slices.AppendSeq(make([]entry, 0, len(values)), func(yield func(entry) bool) {
		for _, key := range slices.Sorted(maps.Keys(values)) {
			converted, err := convert(key, values[key])
			if !yield(entry{key: key, value: converted, err: err}) || err != nil {
				return
			}
		}
	})
	if last := len(entries) - 1; last >= 0 && entries[last].err != nil {
		return nil, entries[last].err
	}
	return maps.Collect(func(yield func(K, W) bool) {
		for _, item := range entries {
			if !yield(item.key, item.value) {
				return
			}
		}
	}), nil
}
