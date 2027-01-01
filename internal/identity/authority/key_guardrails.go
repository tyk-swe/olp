package authority

import (
	"fmt"
	"regexp"
	"slices"

	"github.com/tyk-swe/olp/internal/domain/attribution"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/limits"
)

const (
	maxKeyGuardrailsNamePatternLen      = 256
	maxKeyGuardrailsAttributionKeyCount = 8
)

// KeyGuardrailsPolicy configures organization-wide guardrails enforced on
// admin API key creation, updates, and budget rotations across all projects
// in the organization.
type KeyGuardrailsPolicy struct {
	DailyCostLimit          *string  `json:"daily_cost_limit,omitempty"`
	WeeklyCostLimit         *string  `json:"weekly_cost_limit,omitempty"`
	MonthlyCostLimit        *string  `json:"monthly_cost_limit,omitempty"`
	TotalCostLimit          *string  `json:"total_cost_limit,omitempty"`
	DefaultDailyCostLimit   *string  `json:"default_daily_cost_limit,omitempty"`
	DefaultWeeklyCostLimit  *string  `json:"default_weekly_cost_limit,omitempty"`
	DefaultMonthlyCostLimit *string  `json:"default_monthly_cost_limit,omitempty"`
	DefaultTotalCostLimit   *string  `json:"default_total_cost_limit,omitempty"`
	MaxRequestsPerMinute    *int64   `json:"max_requests_per_minute,omitempty"`
	MaxTokensPerMinute      *int64   `json:"max_tokens_per_minute,omitempty"`
	MaxConcurrency          *int64   `json:"max_concurrency,omitempty"`
	MaxExpiryDays           *int     `json:"max_expiry_days,omitempty"`
	RequireExpiry           bool     `json:"require_expiry"`
	MaxRotationIntervalDays *int     `json:"max_rotation_interval_days,omitempty"`
	ForbidAllowAllRoutes    bool     `json:"forbid_allow_all_routes"`
	RequiredAttributionKeys []string `json:"required_attribution_keys,omitempty"`
	NamePattern             *string  `json:"name_pattern,omitempty"`
}

// Normalized validates and canonicalizes an organization's API key guardrails policy.
func (p *KeyGuardrailsPolicy) Normalized() (*KeyGuardrailsPolicy, error) {
	if p == nil {
		return nil, nil
	}
	dailyMax, err := normalizeCostLimit("daily_cost_limit", p.DailyCostLimit)
	if err != nil {
		return nil, err
	}
	weeklyMax, err := normalizeCostLimit("weekly_cost_limit", p.WeeklyCostLimit)
	if err != nil {
		return nil, err
	}
	monthlyMax, err := normalizeCostLimit("monthly_cost_limit", p.MonthlyCostLimit)
	if err != nil {
		return nil, err
	}
	totalMax, err := normalizeCostLimit("total_cost_limit", p.TotalCostLimit)
	if err != nil {
		return nil, err
	}

	dailyDef, err := normalizeCostLimit("default_daily_cost_limit", p.DefaultDailyCostLimit)
	if err != nil {
		return nil, err
	}
	weeklyDef, err := normalizeCostLimit("default_weekly_cost_limit", p.DefaultWeeklyCostLimit)
	if err != nil {
		return nil, err
	}
	monthlyDef, err := normalizeCostLimit("default_monthly_cost_limit", p.DefaultMonthlyCostLimit)
	if err != nil {
		return nil, err
	}
	totalDef, err := normalizeCostLimit("default_total_cost_limit", p.DefaultTotalCostLimit)
	if err != nil {
		return nil, err
	}

	for _, check := range []struct {
		field      string
		def, limit *string
	}{
		{"default_daily_cost_limit", dailyDef, dailyMax},
		{"default_weekly_cost_limit", weeklyDef, weeklyMax},
		{"default_monthly_cost_limit", monthlyDef, monthlyMax},
		{"default_total_cost_limit", totalDef, totalMax},
	} {
		if check.def != nil && check.limit != nil && CompareMoney(*check.def, *check.limit) > 0 {
			return nil, problem.Invalid(check.field, "Default cost limit cannot exceed the maximum cost limit.")
		}
	}

	if !limits.ValidRequestLimit(p.MaxRequestsPerMinute) {
		return nil, problem.Invalid("max_requests_per_minute", "Use a positive integer of at most 2147483647.")
	}
	if !limits.ValidTokenLimit(p.MaxTokensPerMinute) {
		return nil, problem.Invalid("max_tokens_per_minute", "Use a positive integer of at most 9007199254740991.")
	}
	if !limits.ValidRequestLimit(p.MaxConcurrency) {
		return nil, problem.Invalid("max_concurrency", "Use a positive integer of at most 2147483647.")
	}

	if p.MaxExpiryDays != nil && (*p.MaxExpiryDays < 1 || *p.MaxExpiryDays > 3650) {
		return nil, problem.Invalid("max_expiry_days", "Use a maximum expiry between 1 and 3650 days, or null.")
	}
	if p.MaxRotationIntervalDays != nil && (*p.MaxRotationIntervalDays < 1 || *p.MaxRotationIntervalDays > 3650) {
		return nil, problem.Invalid("max_rotation_interval_days", "Use a maximum rotation interval between 1 and 3650 days, or null.")
	}

	if len(p.RequiredAttributionKeys) > maxKeyGuardrailsAttributionKeyCount {
		return nil, problem.Invalid("required_attribution_keys", "Use at most 8 attribution keys.")
	}
	seenAttr := make(map[string]bool, len(p.RequiredAttributionKeys))
	for _, key := range p.RequiredAttributionKeys {
		if key == attribution.DelegationPairKey || !attribution.ValidKey(key) || seenAttr[key] {
			return nil, problem.Invalid("required_attribution_keys", "Use unique valid attribution keys.")
		}
		seenAttr[key] = true
	}

	var namePattern *string
	if p.NamePattern != nil {
		pattern := *p.NamePattern
		if pattern == "" || len(pattern) > maxKeyGuardrailsNamePatternLen {
			return nil, problem.Invalid("name_pattern", "Use a non-empty regular expression of at most 256 characters, or null.")
		}
		if _, err := regexp.Compile(pattern); err != nil {
			return nil, problem.Invalid("name_pattern", "Use a valid RE2 regular expression.")
		}
		namePattern = &pattern
	}

	var requiredAttr []string
	if len(p.RequiredAttributionKeys) > 0 {
		requiredAttr = slices.Clone(p.RequiredAttributionKeys)
	}

	return &KeyGuardrailsPolicy{
		DailyCostLimit:          dailyMax,
		WeeklyCostLimit:         weeklyMax,
		MonthlyCostLimit:        monthlyMax,
		TotalCostLimit:          totalMax,
		DefaultDailyCostLimit:   dailyDef,
		DefaultWeeklyCostLimit:  weeklyDef,
		DefaultMonthlyCostLimit: monthlyDef,
		DefaultTotalCostLimit:   totalDef,
		MaxRequestsPerMinute:    p.MaxRequestsPerMinute,
		MaxTokensPerMinute:      p.MaxTokensPerMinute,
		MaxConcurrency:          p.MaxConcurrency,
		MaxExpiryDays:           p.MaxExpiryDays,
		RequireExpiry:           p.RequireExpiry,
		MaxRotationIntervalDays: p.MaxRotationIntervalDays,
		ForbidAllowAllRoutes:    p.ForbidAllowAllRoutes,
		RequiredAttributionKeys: requiredAttr,
		NamePattern:             namePattern,
	}, nil
}

// ValidateSelfServicePolicy ensures a project's SelfServiceKeysPolicy does not
// exceed this organization's cost, expiry, or route guardrails.
func (p *KeyGuardrailsPolicy) ValidateSelfServicePolicy(ss *SelfServiceKeysPolicy) error {
	if p == nil || ss == nil {
		return nil
	}
	for _, check := range []struct {
		field       string
		projectMax  *string
		projectDef  *string
		orgCeiling  *string
		defaultName string
	}{
		{"daily_cost_limit", ss.DailyCostLimit, ss.DefaultDailyCostLimit, p.DailyCostLimit, "default_daily_cost_limit"},
		{"weekly_cost_limit", ss.WeeklyCostLimit, ss.DefaultWeeklyCostLimit, p.WeeklyCostLimit, "default_weekly_cost_limit"},
		{"monthly_cost_limit", ss.MonthlyCostLimit, ss.DefaultMonthlyCostLimit, p.MonthlyCostLimit, "default_monthly_cost_limit"},
	} {
		if check.orgCeiling == nil {
			continue
		}
		if check.projectMax == nil {
			return problem.Invalid(check.field, fmt.Sprintf("Must specify a limit up to the organization cap of %s.", *check.orgCeiling))
		}
		if CompareMoney(*check.projectMax, *check.orgCeiling) > 0 {
			return problem.Invalid(check.field, fmt.Sprintf("Exceeds the organization maximum of %s.", *check.orgCeiling))
		}
		if check.projectDef != nil && CompareMoney(*check.projectDef, *check.orgCeiling) > 0 {
			return problem.Invalid(check.defaultName, fmt.Sprintf("Exceeds the organization maximum of %s.", *check.orgCeiling))
		}
	}
	if p.MaxExpiryDays != nil {
		if ss.MaxExpiryDays == nil {
			return problem.Invalid("max_expiry_days", fmt.Sprintf("Must specify max_expiry_days up to the organization cap of %d days.", *p.MaxExpiryDays))
		}
		if *ss.MaxExpiryDays > *p.MaxExpiryDays {
			return problem.Invalid("max_expiry_days", fmt.Sprintf("Exceeds the organization maximum of %d days.", *p.MaxExpiryDays))
		}
	} else if p.RequireExpiry && ss.MaxExpiryDays == nil {
		return problem.Invalid("max_expiry_days", "Must specify max_expiry_days because the organization requires API key expiration.")
	}
	if p.ForbidAllowAllRoutes && ss.AllowAllRoutes {
		return problem.Invalid("allow_all_routes", "Cannot enable allow_all_routes because the organization forbids unrestricted route access.")
	}
	return nil
}
