package authority

import (
	"regexp"
	"slices"
	"strings"

	"github.com/tyk-swe/olp/internal/domain/attribution"
	"github.com/tyk-swe/olp/internal/domain/pricing"
	"github.com/tyk-swe/olp/internal/domain/ptr"
	"github.com/tyk-swe/olp/internal/limits"
)

// AdmissionLimits is a complete limit set. Nil dimensions are unlimited.
type AdmissionLimits struct {
	RequestsPerMinute *int64  `json:"requests_per_minute"`
	TokensPerMinute   *int64  `json:"tokens_per_minute"`
	MaxConcurrency    *int64  `json:"max_concurrency"`
	DailyCostLimit    *string `json:"daily_cost_limit"`
	MonthlyCostLimit  *string `json:"monthly_cost_limit"`
	WeeklyCostLimit   *string `json:"weekly_cost_limit"`
	TotalCostLimit    *string `json:"total_cost_limit,omitempty"`
	BudgetDuration    *string `json:"budget_duration,omitempty"`
	// CostBasis is "cost" (the provider-billed amount, the default) or
	// "charge" (what the consumer owes under its rate card).
	CostBasis string `json:"cost_basis,omitempty"`
	// EnforcementMode is "hard" (the default, rejects with HTTP 429) or
	// "soft" (alert-only, accrues spend without blocking).
	EnforcementMode string `json:"enforcement_mode,omitempty"`
}

func (p AdmissionLimits) IsSoft() bool {
	return p.EnforcementMode == "soft"
}

func (p AdmissionLimits) Limited() bool {
	return p.RequestsPerMinute != nil || p.TokensPerMinute != nil || p.MaxConcurrency != nil || p.CostBudgeted()
}

func (p AdmissionLimits) CostBudgeted() bool {
	return p.DailyCostLimit != nil || p.MonthlyCostLimit != nil || p.WeeklyCostLimit != nil || p.TotalCostLimit != nil
}

// EndUserPolicy applies independently at each boundary. An override replaces
// the complete default set; it never removes a policy on another boundary.
type EndUserPolicy struct {
	LimitTemplate *string                    `json:"limit_template,omitempty"`
	Defaults      AdmissionLimits            `json:"defaults"`
	Overrides     map[string]AdmissionLimits `json:"overrides,omitempty"`
	Blocked       []string                   `json:"blocked,omitempty"`
}

var endUserIdentifier = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9._:@/+|=-]{0,255}$`)

func ValidEndUserIdentifier(identifier string) bool {
	return endUserIdentifier.MatchString(identifier)
}

func (p *EndUserPolicy) Limits(digest string) AdmissionLimits {
	if p == nil {
		return AdmissionLimits{}
	}
	if override, ok := p.Overrides[digest]; ok {
		return override
	}
	return p.Defaults
}

func (p *EndUserPolicy) Blocks(digest string) bool {
	return p != nil && slices.Contains(p.Blocked, digest)
}

type EndUserStatus uint8

const (
	EndUserAllowed EndUserStatus = iota
	EndUserRequired
	EndUserBlocked
)

func (a *Authority) endUserStatus(digest string) EndUserStatus {
	switch {
	case !a.HasEndUserPolicy():
		return EndUserAllowed
	case digest == "":
		return EndUserRequired
	case a.Policy.EndUserPolicy.Blocks(digest) || a.ProjectEndUserPolicy.Blocks(digest) || a.ProjectEndUsers.Blocks(digest):
		return EndUserBlocked
	default:
		return EndUserAllowed
	}
}

// AllowsEndUser rechecks an established session against current authority.
// Enabling a policy also requires previously unidentified sessions to reconnect.
func (a Authority) AllowsEndUser(digest string) bool {
	return a.endUserStatus(digest) == EndUserAllowed
}

func normalizeCostLimit(field string, value *string) (*string, error) {
	if value == nil {
		return nil, nil
	}
	amount := strings.TrimSpace(*value)
	if !pricing.ValidAmount(amount) || !strings.ContainsAny(amount, "123456789") {
		return nil, invalid(field, "Use a positive decimal amount with at most 12 integer and 12 fractional digits.")
	}
	return &amount, nil
}

func (policy AdmissionLimits) Normalized() (AdmissionLimits, error) {
	if !limits.ValidRequestLimit(policy.RequestsPerMinute) {
		return AdmissionLimits{}, invalid("requests_per_minute", "Use a positive integer of at most 2147483647.")
	}
	if !limits.ValidRequestLimit(policy.MaxConcurrency) {
		return AdmissionLimits{}, invalid("max_concurrency", "Use a positive integer of at most 2147483647.")
	}
	if !limits.ValidTokenLimit(policy.TokensPerMinute) {
		return AdmissionLimits{}, invalid("tokens_per_minute", "Use a positive integer of at most 9007199254740991.")
	}
	if policy.CostBasis != "" && policy.CostBasis != "cost" && policy.CostBasis != "charge" {
		return AdmissionLimits{}, invalid("cost_basis", `The cost basis must be "cost" or "charge".`)
	}
	if policy.EnforcementMode != "" && policy.EnforcementMode != "hard" && policy.EnforcementMode != "soft" {
		return AdmissionLimits{}, invalid("enforcement_mode", `The enforcement mode must be "hard" or "soft".`)
	}
	daily, err := normalizeCostLimit("daily_cost_limit", policy.DailyCostLimit)
	if err != nil {
		return AdmissionLimits{}, err
	}
	monthly, err := normalizeCostLimit("monthly_cost_limit", policy.MonthlyCostLimit)
	if err != nil {
		return AdmissionLimits{}, err
	}
	weekly, err := normalizeCostLimit("weekly_cost_limit", policy.WeeklyCostLimit)
	if err != nil {
		return AdmissionLimits{}, err
	}
	total, err := normalizeCostLimit("total_cost_limit", policy.TotalCostLimit)
	if err != nil {
		return AdmissionLimits{}, err
	}
	var duration *string
	if policy.BudgetDuration != nil {
		trimmed := strings.TrimSpace(*policy.BudgetDuration)
		if trimmed != "" {
			if !limits.ValidBudgetDuration(trimmed) {
				return AdmissionLimits{}, invalid("budget_duration", "Use a positive duration like 1h, 10d, or 30d (units m, h, d, w; between 1m and 3650d).")
			}
			if total == nil {
				return AdmissionLimits{}, invalid("budget_duration", "budget_duration requires total_cost_limit to be set.")
			}
			duration = &trimmed
		}
	}
	return AdmissionLimits{
		RequestsPerMinute: policy.RequestsPerMinute,
		TokensPerMinute:   policy.TokensPerMinute,
		MaxConcurrency:    policy.MaxConcurrency,
		DailyCostLimit:    daily,
		MonthlyCostLimit:  monthly,
		WeeklyCostLimit:   weekly,
		TotalCostLimit:    total,
		BudgetDuration:    duration,
		CostBasis:         policy.CostBasis,
		EnforcementMode:   policy.EnforcementMode,
	}, nil
}

// NormalizedShared validates and normalizes limits for accounts whose ledgers
// have calendar windows only (no total_cost_limit or budget_duration).
func (policy AdmissionLimits) NormalizedShared() (AdmissionLimits, error) {
	if policy.TotalCostLimit != nil || policy.BudgetDuration != nil {
		return AdmissionLimits{}, invalid("total_cost_limit", "Total budgets require an API key, route, or upstream model.")
	}
	return policy.Normalized()
}

// Shared policies also apply to accounts whose ledgers have calendar windows only.
func (policy AdmissionLimits) normalizedShared() (AdmissionLimits, error) {
	return policy.NormalizedShared()
}

func (p *EndUserPolicy) Normalized() (*EndUserPolicy, error) {
	if p == nil {
		return nil, nil
	}
	if err := ValidateTemplateName(p.LimitTemplate); err != nil {
		return nil, err
	}
	if len(p.Overrides) > 256 || len(p.Blocked) > 256 {
		return nil, invalid("end_user_policy", "At most 256 overrides and 256 blocked digests are supported.")
	}
	defaults, err := p.Defaults.normalizedShared()
	if err != nil {
		return nil, err
	}
	overrides, err := collectNormalized(p.Overrides, func(digest string, policy AdmissionLimits) (AdmissionLimits, error) {
		if !attribution.ValidEndUserDigest(digest) {
			return AdmissionLimits{}, invalid("end_user_policy.overrides", "Use project-scoped SHA-256 digests as override keys.")
		}
		return policy.normalizedShared()
	})
	if err != nil {
		return nil, err
	}
	for i, digest := range p.Blocked {
		if !attribution.ValidEndUserDigest(digest) || slices.Contains(p.Blocked[:i], digest) {
			return nil, invalid("end_user_policy.blocked", "Use unique project-scoped SHA-256 digests.")
		}
	}
	return &EndUserPolicy{
		LimitTemplate: ptr.Clone(p.LimitTemplate),
		Defaults:      defaults,
		Overrides:     overrides,
		Blocked:       slices.Clone(p.Blocked),
	}, nil
}
