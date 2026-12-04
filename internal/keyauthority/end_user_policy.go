package keyauthority

import (
	"regexp"
	"slices"
	"strings"

	"github.com/tyk-swe/olp/internal/domain/attribution"
	"github.com/tyk-swe/olp/internal/domain/pricingpolicy"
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
	// CostBasis is "cost" (the provider-billed amount, the default) or
	// "charge" (what the consumer owes under its rate card).
	CostBasis string `json:"cost_basis,omitempty"`
}

func (p AdmissionLimits) Limited() bool {
	return p.RequestsPerMinute != nil || p.TokensPerMinute != nil || p.MaxConcurrency != nil || p.CostBudgeted()
}

func (p AdmissionLimits) CostBudgeted() bool {
	return p.DailyCostLimit != nil || p.MonthlyCostLimit != nil || p.WeeklyCostLimit != nil
}

// EndUserPolicy applies independently at each boundary. An override replaces
// the complete default set; it never removes a policy on another boundary.
type EndUserPolicy struct {
	LimitTemplate *string                    `json:"limit_template,omitempty"`
	Defaults      AdmissionLimits            `json:"defaults"`
	Overrides     map[string]AdmissionLimits `json:"overrides,omitempty"`
	Blocked       []string                   `json:"blocked,omitempty"`
}

var endUserIdentifier = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:-]{0,127}$`)

// ValidEndUserIdentifier bounds identifiers before hashing or forwarding.
// Whitespace, email addresses and arbitrary text are not machine tokens.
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

// AllowsEndUser rechecks an established session against current authority.
// Enabling a policy also requires previously unidentified sessions to reconnect.
func (a Authority) AllowsEndUser(digest string) bool {
	if a.Policy.EndUserPolicy == nil && a.ProjectEndUserPolicy == nil {
		return true
	}
	return digest != "" && !a.Policy.EndUserPolicy.Blocks(digest) && !a.ProjectEndUserPolicy.Blocks(digest)
}

func normalizeCostLimit(field string, value *string) (*string, error) {
	if value == nil {
		return nil, nil
	}
	amount := strings.TrimSpace(*value)
	if !pricingpolicy.ValidAmount(amount) || !strings.ContainsAny(amount, "123456789") {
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
	return AdmissionLimits{
		RequestsPerMinute: policy.RequestsPerMinute,
		TokensPerMinute:   policy.TokensPerMinute,
		MaxConcurrency:    policy.MaxConcurrency,
		DailyCostLimit:    daily,
		MonthlyCostLimit:  monthly,
		WeeklyCostLimit:   weekly,
		CostBasis:         policy.CostBasis,
	}, nil
}

func (policy AdmissionLimits) ValidateAndNormalize() error {
	normalized, err := policy.Normalized()
	if err != nil {
		return err
	}
	if policy.DailyCostLimit != nil {
		*policy.DailyCostLimit = *normalized.DailyCostLimit
	}
	if policy.MonthlyCostLimit != nil {
		*policy.MonthlyCostLimit = *normalized.MonthlyCostLimit
	}
	if policy.WeeklyCostLimit != nil {
		*policy.WeeklyCostLimit = *normalized.WeeklyCostLimit
	}
	return nil
}

func (p *EndUserPolicy) ValidateAndNormalize() error {
	if p == nil {
		return nil
	}
	if err := ValidateTemplateName(p.LimitTemplate); err != nil {
		return err
	}
	if len(p.Overrides) > 256 || len(p.Blocked) > 256 {
		return invalid("end_user_policy", "At most 256 overrides and 256 blocked digests are supported.")
	}
	defaults, err := p.Defaults.Normalized()
	if err != nil {
		return err
	}
	p.Defaults = defaults
	for digest, policy := range p.Overrides {
		if !attribution.ValidEndUserDigest(digest) {
			return invalid("end_user_policy.overrides", "Use project-scoped SHA-256 digests as override keys.")
		}
		normalized, err := policy.Normalized()
		if err != nil {
			return err
		}
		p.Overrides[digest] = normalized
	}
	seen := make(map[string]bool, len(p.Blocked))
	for _, digest := range p.Blocked {
		if !attribution.ValidEndUserDigest(digest) || seen[digest] {
			return invalid("end_user_policy.blocked", "Use unique project-scoped SHA-256 digests.")
		}
		seen[digest] = true
	}
	return nil
}
