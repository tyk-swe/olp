package authority

import (
	"encoding/json"
	"maps"
	"math/big"

	"github.com/tyk-swe/olp/internal/domain/ids"
	"github.com/tyk-swe/olp/internal/limits"
)

// LimitTemplates supplies independent ceilings at each referencing boundary.
// Templates share policy, not counters. Inline settings may only tighten them.
type LimitTemplates map[string]AdmissionLimits

func (t LimitTemplates) Normalized() (LimitTemplates, error) {
	if len(t) > 64 {
		return nil, invalid("templates", "Use at most 64 project limit templates.")
	}
	return collectNormalized(t, func(name string, limits AdmissionLimits) (AdmissionLimits, error) {
		if !ids.ValidRouteSlug(name) {
			return AdmissionLimits{}, invalid("templates", "Use valid route-style names for templates.")
		}
		return limits.Normalized()
	})
}

func (t LimitTemplates) JSON() ([]byte, error) {
	if t == nil {
		return []byte("{}"), nil
	}
	return json.Marshal(t)
}

func ValidateTemplateName(name *string) error {
	if name != nil && !ids.ValidRouteSlug(*name) {
		return invalid("limit_template", "Use a valid template name or null.")
	}
	return nil
}

func (t LimitTemplates) Resolve(name *string, local AdmissionLimits) (AdmissionLimits, error) {
	if name == nil {
		return local, nil
	}
	base, ok := t[*name]
	if !ok {
		return AdmissionLimits{}, invalid("limit_template", "The referenced template must exist in the same project.")
	}
	local, err := local.Normalized()
	if err != nil {
		return AdmissionLimits{}, err
	}
	base, err = base.Normalized()
	if err != nil {
		return AdmissionLimits{}, err
	}
	return intersectLimits(local, base), nil
}

func intersectLimits(a, b AdmissionLimits) AdmissionLimits {
	if a.CostBasis == "" {
		a.CostBasis = b.CostBasis
	}
	if a.EnforcementMode == "" {
		a.EnforcementMode = b.EnforcementMode
	}
	if !a.IsThrottle() {
		// An explicit local mode overrides a template's throttle mode.
		a.ThrottlePercent, a.ThrottleRequestsPerMinute, a.ThrottleTokensPerMinute = nil, nil, nil
		b.ThrottleRequestsPerMinute, b.ThrottleTokensPerMinute = nil, nil
	} else if a.ThrottlePercent == nil || (b.ThrottlePercent != nil && *b.ThrottlePercent < *a.ThrottlePercent) {
		a.ThrottlePercent = b.ThrottlePercent
	}
	minimum := func(a, b *int64) *int64 {
		if a == nil || (b != nil && *b < *a) {
			return b
		}
		return a
	}
	money := func(a, b *string) *string {
		if a == nil {
			return b
		}
		if b == nil {
			return a
		}
		x, _ := new(big.Rat).SetString(*a)
		y, _ := new(big.Rat).SetString(*b)
		if y.Cmp(x) < 0 {
			return b
		}
		return a
	}
	totalLimit := money(a.TotalCostLimit, b.TotalCostLimit)
	// A faster reset would let the member exceed a shared ceiling. Use
	// the longer interval when both limits apply. Lifetime has no reset.
	budgetDuration := a.BudgetDuration
	switch {
	case a.TotalCostLimit == nil:
		budgetDuration = b.BudgetDuration
	case b.TotalCostLimit != nil:
		if a.BudgetDuration == nil || b.BudgetDuration == nil {
			budgetDuration = nil
		} else {
			local, _ := limits.ParseBudgetDuration(*a.BudgetDuration)
			template, _ := limits.ParseBudgetDuration(*b.BudgetDuration)
			if template > local {
				budgetDuration = b.BudgetDuration
			}
		}
	}
	return AdmissionLimits{
		RequestsPerMinute:         minimum(a.RequestsPerMinute, b.RequestsPerMinute),
		TokensPerMinute:           minimum(a.TokensPerMinute, b.TokensPerMinute),
		MaxConcurrency:            minimum(a.MaxConcurrency, b.MaxConcurrency),
		DailyCostLimit:            money(a.DailyCostLimit, b.DailyCostLimit),
		MonthlyCostLimit:          money(a.MonthlyCostLimit, b.MonthlyCostLimit),
		WeeklyCostLimit:           money(a.WeeklyCostLimit, b.WeeklyCostLimit),
		TotalCostLimit:            totalLimit,
		BudgetDuration:            budgetDuration,
		CostBasis:                 a.CostBasis,
		EnforcementMode:           a.EnforcementMode,
		ThrottlePercent:           a.ThrottlePercent,
		ThrottleRequestsPerMinute: minimum(a.ThrottleRequestsPerMinute, b.ThrottleRequestsPerMinute),
		ThrottleTokensPerMinute:   minimum(a.ThrottleTokensPerMinute, b.ThrottleTokensPerMinute),
		RolloverOverspend:         a.RolloverOverspend || b.RolloverOverspend,
		RolloverUnusedCap:         money(a.RolloverUnusedCap, b.RolloverUnusedCap),
	}
}

func (p KeyPolicy) AdmissionLimits() AdmissionLimits {
	return AdmissionLimits{
		RequestsPerMinute:         p.RequestsPerMinute,
		TokensPerMinute:           p.TokensPerMinute,
		MaxConcurrency:            p.MaxConcurrency,
		DailyCostLimit:            p.DailyCostLimit,
		MonthlyCostLimit:          p.MonthlyCostLimit,
		WeeklyCostLimit:           p.WeeklyCostLimit,
		TotalCostLimit:            p.TotalCostLimit,
		BudgetDuration:            p.BudgetDuration,
		CostBasis:                 p.CostBasis,
		EnforcementMode:           p.EnforcementMode,
		ThrottlePercent:           p.ThrottlePercent,
		ThrottleRequestsPerMinute: p.ThrottleRequestsPerMinute,
		ThrottleTokensPerMinute:   p.ThrottleTokensPerMinute,
		RolloverOverspend:         p.RolloverOverspend,
		RolloverUnusedCap:         p.RolloverUnusedCap,
	}
}

func (t LimitTemplates) EndUser(p *EndUserPolicy) (*EndUserPolicy, error) {
	if p == nil || p.LimitTemplate == nil {
		return p, nil
	}
	copy := *p
	var err error
	if copy.Defaults, err = t.Resolve(p.LimitTemplate, p.Defaults); err != nil {
		return nil, err
	}
	copy.Overrides = maps.Clone(p.Overrides)
	for digest, local := range copy.Overrides {
		copy.Overrides[digest], err = t.Resolve(p.LimitTemplate, local)
		if err != nil {
			return nil, err
		}
	}
	return &copy, nil
}

func (a Authority) UsesLimitTemplates() bool {
	return a.Policy.LimitTemplate != nil || a.BudgetGroup.LimitTemplate != nil || (a.Policy.EndUserPolicy != nil && a.Policy.EndUserPolicy.LimitTemplate != nil) || (a.ProjectEndUserPolicy != nil && a.ProjectEndUserPolicy.LimitTemplate != nil)
}

// BindLimitTemplates compiles immutable effective policies at authority refresh.
func (a *Authority) BindLimitTemplates(t LimitTemplates) error {
	if !a.UsesLimitTemplates() {
		return nil
	}
	if a.ProjectID == nil {
		return invalid("limit_template", "Templates require a project.")
	}
	local, err := t.Resolve(a.Policy.LimitTemplate, a.Policy.AdmissionLimits())
	if err != nil {
		return err
	}
	a.Policy.RequestsPerMinute, a.Policy.TokensPerMinute, a.Policy.MaxConcurrency = local.RequestsPerMinute, local.TokensPerMinute, local.MaxConcurrency
	a.Policy.DailyCostLimit, a.Policy.MonthlyCostLimit = local.DailyCostLimit, local.MonthlyCostLimit
	a.Policy.WeeklyCostLimit = local.WeeklyCostLimit
	a.Policy.TotalCostLimit, a.Policy.BudgetDuration = local.TotalCostLimit, local.BudgetDuration
	a.Policy.CostBasis = local.CostBasis
	a.Policy.EnforcementMode = local.EnforcementMode
	a.Policy.ThrottlePercent = local.ThrottlePercent
	a.Policy.ThrottleRequestsPerMinute = local.ThrottleRequestsPerMinute
	a.Policy.ThrottleTokensPerMinute = local.ThrottleTokensPerMinute
	a.Policy.RolloverOverspend = local.RolloverOverspend
	a.Policy.RolloverUnusedCap = local.RolloverUnusedCap
	if a.Policy.EndUserPolicy, err = t.EndUser(a.Policy.EndUserPolicy); err != nil {
		return err
	}
	if a.ProjectEndUserPolicy, err = t.EndUser(a.ProjectEndUserPolicy); err != nil {
		return err
	}
	group, err := t.Resolve(a.BudgetGroup.LimitTemplate, a.BudgetGroup.Limits)
	if err != nil {
		return err
	}
	a.BudgetGroup.Limits = group
	return nil
}
