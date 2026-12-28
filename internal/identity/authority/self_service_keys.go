package authority

import (
	"math/big"
	"slices"

	"github.com/tyk-swe/olp/internal/domain/ids"
	"github.com/tyk-swe/olp/internal/domain/problem"
)

// SelfServiceKeysPolicy configures project-level guardrails for personal
// self-service API keys created by project members.
type SelfServiceKeysPolicy struct {
	Enabled                 bool     `json:"enabled"`
	DailyCostLimit          *string  `json:"daily_cost_limit,omitempty"`
	WeeklyCostLimit         *string  `json:"weekly_cost_limit,omitempty"`
	MonthlyCostLimit        *string  `json:"monthly_cost_limit,omitempty"`
	DefaultDailyCostLimit   *string  `json:"default_daily_cost_limit,omitempty"`
	DefaultWeeklyCostLimit  *string  `json:"default_weekly_cost_limit,omitempty"`
	DefaultMonthlyCostLimit *string  `json:"default_monthly_cost_limit,omitempty"`
	AllowedRoutes           []string `json:"allowed_routes,omitempty"`
	AllowedRouteGroups      []string `json:"allowed_route_groups,omitempty"`
	AllowAllRoutes          bool     `json:"allow_all_routes"`
	DefaultLimitTemplate    *string  `json:"default_limit_template,omitempty"`
	DefaultBudgetGroupID    *string  `json:"default_budget_group_id,omitempty"`
	MaxExpiryDays           *int     `json:"max_expiry_days,omitempty"`
	MaxActiveKeysPerUser    *int     `json:"max_active_keys_per_user,omitempty"`
}

// Normalized validates and canonicalizes a project's self-service API key guardrails.
func (p *SelfServiceKeysPolicy) Normalized() (*SelfServiceKeysPolicy, error) {
	if p == nil {
		return nil, nil
	}
	maxLimits, err := (AdmissionLimits{
		DailyCostLimit:   p.DailyCostLimit,
		WeeklyCostLimit:  p.WeeklyCostLimit,
		MonthlyCostLimit: p.MonthlyCostLimit,
	}).Normalized()
	if err != nil {
		return nil, err
	}
	defaultLimits, err := (AdmissionLimits{
		DailyCostLimit:   p.DefaultDailyCostLimit,
		WeeklyCostLimit:  p.DefaultWeeklyCostLimit,
		MonthlyCostLimit: p.DefaultMonthlyCostLimit,
	}).Normalized()
	if err != nil {
		return nil, err
	}
	for _, check := range []struct {
		field      string
		def, limit *string
	}{
		{"default_daily_cost_limit", defaultLimits.DailyCostLimit, maxLimits.DailyCostLimit},
		{"default_weekly_cost_limit", defaultLimits.WeeklyCostLimit, maxLimits.WeeklyCostLimit},
		{"default_monthly_cost_limit", defaultLimits.MonthlyCostLimit, maxLimits.MonthlyCostLimit},
	} {
		if check.def != nil && check.limit != nil && CompareMoney(*check.def, *check.limit) > 0 {
			return nil, problem.Invalid(check.field, "Default cost limit cannot exceed the maximum cost limit.")
		}
	}
	if len(p.AllowedRoutes) > 100 {
		return nil, problem.Invalid("allowed_routes", "Use at most 100 route slugs.")
	}
	seenRoutes := make(map[string]bool, len(p.AllowedRoutes))
	for _, route := range p.AllowedRoutes {
		if !ids.ValidRouteSlug(route) || seenRoutes[route] {
			return nil, problem.Invalid("allowed_routes", "Use unique valid route slugs.")
		}
		seenRoutes[route] = true
	}
	if len(p.AllowedRouteGroups) > 64 {
		return nil, problem.Invalid("allowed_route_groups", "Use at most 64 route groups.")
	}
	seenGroups := make(map[string]bool, len(p.AllowedRouteGroups))
	for _, group := range p.AllowedRouteGroups {
		if !ids.ValidRouteSlug(group) || seenGroups[group] {
			return nil, problem.Invalid("allowed_route_groups", "Use unique valid group names.")
		}
		seenGroups[group] = true
	}
	if err := ValidateTemplateName(p.DefaultLimitTemplate); err != nil {
		return nil, problem.Invalid("default_limit_template", "Use a valid template name or null.")
	}
	var budgetGroup *string
	if p.DefaultBudgetGroupID != nil {
		parsed, err := ids.Parse(*p.DefaultBudgetGroupID)
		if err != nil {
			return nil, problem.Invalid("default_budget_group_id", "Use a budget group UUID or null.")
		}
		budgetGroup = &parsed
	}
	if p.MaxExpiryDays != nil && (*p.MaxExpiryDays < 1 || *p.MaxExpiryDays > 3650) {
		return nil, problem.Invalid("max_expiry_days", "Use a maximum expiry between 1 and 3650 days, or null.")
	}
	if p.MaxActiveKeysPerUser != nil && (*p.MaxActiveKeysPerUser < 1 || *p.MaxActiveKeysPerUser > 1000) {
		return nil, problem.Invalid("max_active_keys_per_user", "Use a maximum active key cap between 1 and 1000, or null.")
	}
	if p.Enabled && !p.AllowAllRoutes && len(p.AllowedRoutes) == 0 && len(p.AllowedRouteGroups) == 0 {
		return nil, problem.Invalid("allowed_routes", "Specify at least one allowed route or route group, or set allow_all_routes to true.")
	}
	return &SelfServiceKeysPolicy{
		Enabled:                 p.Enabled,
		DailyCostLimit:          maxLimits.DailyCostLimit,
		WeeklyCostLimit:         maxLimits.WeeklyCostLimit,
		MonthlyCostLimit:        maxLimits.MonthlyCostLimit,
		DefaultDailyCostLimit:   defaultLimits.DailyCostLimit,
		DefaultWeeklyCostLimit:  defaultLimits.WeeklyCostLimit,
		DefaultMonthlyCostLimit: defaultLimits.MonthlyCostLimit,
		AllowedRoutes:           slices.Clone(p.AllowedRoutes),
		AllowedRouteGroups:      slices.Clone(p.AllowedRouteGroups),
		AllowAllRoutes:          p.AllowAllRoutes,
		DefaultLimitTemplate:    p.DefaultLimitTemplate,
		DefaultBudgetGroupID:    budgetGroup,
		MaxExpiryDays:           p.MaxExpiryDays,
		MaxActiveKeysPerUser:    p.MaxActiveKeysPerUser,
	}, nil
}

// CompareMoney compares two normalized decimal money strings.
// Returns -1 if a < b, 0 if a == b, and 1 if a > b.
func CompareMoney(a, b string) int {
	x, _ := new(big.Rat).SetString(a)
	y, _ := new(big.Rat).SetString(b)
	return x.Cmp(y)
}
