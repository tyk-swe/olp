package authority

import (
	"github.com/tyk-swe/olp/internal/domain/ptr"
	"github.com/tyk-swe/olp/internal/limits"
)

// BudgetPolicy caps aggregate invoiced inference spend and, for attribution entries,
// optional standalone request, token, and concurrency rates. Nil dimensions are unlimited.
type BudgetPolicy struct {
	RequestsPerMinute *int64  `json:"requests_per_minute,omitempty"`
	TokensPerMinute   *int64  `json:"tokens_per_minute,omitempty"`
	MaxConcurrency    *int64  `json:"max_concurrency,omitempty"`
	DailyCostLimit    *string `json:"daily_cost_limit"`
	MonthlyCostLimit  *string `json:"monthly_cost_limit"`
	WeeklyCostLimit   *string `json:"weekly_cost_limit"`
	TotalCostLimit    *string `json:"total_cost_limit,omitempty"`
	BudgetDuration    *string `json:"budget_duration,omitempty"`
	// CostBasis is "cost" (the default) or "charge".
	CostBasis string `json:"cost_basis,omitempty"`
	// EnforcementMode is "hard" (the default), "soft" (alert-only), or "throttle".
	EnforcementMode           string  `json:"enforcement_mode,omitempty"`
	ThrottlePercent           *int    `json:"throttle_percent,omitempty"`
	ThrottleRequestsPerMinute *int64  `json:"throttle_requests_per_minute,omitempty"`
	ThrottleTokensPerMinute   *int64  `json:"throttle_tokens_per_minute,omitempty"`
	RolloverOverspend         bool    `json:"rollover_overspend,omitempty"`
	RolloverUnusedCap         *string `json:"rollover_unused_cap,omitempty"`
}

func (p *BudgetPolicy) Basis() limits.Basis {
	if p != nil && p.CostBasis == "charge" {
		return limits.BasisCharge
	}
	return limits.BasisCost
}

func (p *BudgetPolicy) IsSoft() bool {
	return p != nil && p.EnforcementMode == "soft"
}

func (p *BudgetPolicy) IsThrottle() bool {
	return p != nil && p.EnforcementMode == "throttle"
}

func (p *BudgetPolicy) CostBudgeted() bool {
	return p != nil && (p.DailyCostLimit != nil || p.MonthlyCostLimit != nil || p.WeeklyCostLimit != nil || p.TotalCostLimit != nil)
}

func (p *BudgetPolicy) RateLimited() bool {
	return p != nil && (p.RequestsPerMinute != nil || p.TokensPerMinute != nil || p.MaxConcurrency != nil)
}

func (p *BudgetPolicy) Limited() bool {
	return p.CostBudgeted() || p.RateLimited()
}

func (p *BudgetPolicy) Normalized() (*BudgetPolicy, error) {
	return p.normalized(false)
}

func (p *BudgetPolicy) NormalizedAttribution() (*BudgetPolicy, error) {
	return p.normalized(true)
}

func (p BudgetPolicy) admissionLimits() AdmissionLimits {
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

func (p *BudgetPolicy) normalized(allowRates bool) (*BudgetPolicy, error) {
	if p == nil {
		return nil, nil
	}
	if !allowRates {
		if p.RequestsPerMinute != nil {
			return nil, invalid("requests_per_minute", "Aggregate budgets do not support standalone rate limits.")
		}
		if p.TokensPerMinute != nil {
			return nil, invalid("tokens_per_minute", "Aggregate budgets do not support standalone rate limits.")
		}
		if p.MaxConcurrency != nil {
			return nil, invalid("max_concurrency", "Aggregate budgets do not support standalone concurrency limits.")
		}
	}
	normalized, err := p.admissionLimits().Normalized()
	if err != nil {
		return nil, err
	}
	result := &BudgetPolicy{
		RequestsPerMinute:         ptr.Clone(normalized.RequestsPerMinute),
		TokensPerMinute:           ptr.Clone(normalized.TokensPerMinute),
		MaxConcurrency:            ptr.Clone(normalized.MaxConcurrency),
		DailyCostLimit:            normalized.DailyCostLimit,
		MonthlyCostLimit:          normalized.MonthlyCostLimit,
		WeeklyCostLimit:           normalized.WeeklyCostLimit,
		TotalCostLimit:            normalized.TotalCostLimit,
		BudgetDuration:            normalized.BudgetDuration,
		CostBasis:                 p.CostBasis,
		EnforcementMode:           normalized.EnforcementMode,
		ThrottlePercent:           normalized.ThrottlePercent,
		ThrottleRequestsPerMinute: normalized.ThrottleRequestsPerMinute,
		ThrottleTokensPerMinute:   normalized.ThrottleTokensPerMinute,
		RolloverOverspend:         normalized.RolloverOverspend,
		RolloverUnusedCap:         normalized.RolloverUnusedCap,
	}
	if allowRates && !result.CostBudgeted() && (result.IsSoft() || result.IsThrottle()) {
		return nil, invalid("enforcement_mode", `enforcement_mode "soft" and "throttle" require at least one cost cap.`)
	}
	return result, nil
}
