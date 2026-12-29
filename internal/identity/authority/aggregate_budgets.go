package authority

import (
	"github.com/tyk-swe/olp/internal/limits"
)

// BudgetPolicy caps aggregate invoiced inference spend. Nil dimensions are unlimited.
type BudgetPolicy struct {
	DailyCostLimit   *string `json:"daily_cost_limit"`
	MonthlyCostLimit *string `json:"monthly_cost_limit"`
	WeeklyCostLimit  *string `json:"weekly_cost_limit"`
	TotalCostLimit   *string `json:"total_cost_limit,omitempty"`
	BudgetDuration   *string `json:"budget_duration,omitempty"`
	// CostBasis is "cost" (the default) or "charge".
	CostBasis string `json:"cost_basis,omitempty"`
	// EnforcementMode is "hard" (the default) or "soft" (alert-only).
	EnforcementMode string `json:"enforcement_mode,omitempty"`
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

func (p *BudgetPolicy) Limited() bool {
	return p != nil && (p.DailyCostLimit != nil || p.MonthlyCostLimit != nil || p.WeeklyCostLimit != nil || p.TotalCostLimit != nil)
}

func (p *BudgetPolicy) Normalized() (*BudgetPolicy, error) {
	if p == nil {
		return nil, nil
	}
	normalized, err := (AdmissionLimits{
		DailyCostLimit:   p.DailyCostLimit,
		MonthlyCostLimit: p.MonthlyCostLimit,
		WeeklyCostLimit:  p.WeeklyCostLimit,
		TotalCostLimit:   p.TotalCostLimit,
		BudgetDuration:   p.BudgetDuration,
		CostBasis:        p.CostBasis,
		EnforcementMode:  p.EnforcementMode,
	}).Normalized()
	if err != nil {
		return nil, err
	}
	return &BudgetPolicy{
		DailyCostLimit:   normalized.DailyCostLimit,
		MonthlyCostLimit: normalized.MonthlyCostLimit,
		WeeklyCostLimit:  normalized.WeeklyCostLimit,
		TotalCostLimit:   normalized.TotalCostLimit,
		BudgetDuration:   normalized.BudgetDuration,
		CostBasis:        p.CostBasis,
		EnforcementMode:  normalized.EnforcementMode,
	}, nil
}
