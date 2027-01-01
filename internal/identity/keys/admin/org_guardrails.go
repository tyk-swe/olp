package admin

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/platform/database"
)

func loadOrgKeyGuardrails(ctx context.Context, q database.Queryer, projectID *string) (*authority.KeyGuardrailsPolicy, error) {
	if projectID == nil {
		return nil, nil
	}
	var policy *authority.KeyGuardrailsPolicy
	err := q.QueryRow(
		ctx,
		`SELECT o.key_guardrails_policy
		 FROM olp.projects p
		 JOIN olp.organizations o ON o.id = p.organization_id
		 WHERE p.id = $1`,
		*projectID,
	).Scan(&policy)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	return policy, err
}

// applyOrgKeyDefaults fills omitted creation fields before the key is validated,
// so settings that depend on them (budget_duration, rollover) see the defaults.
func applyOrgKeyDefaults(input keyInput, policy *authority.KeyGuardrailsPolicy, now time.Time) keyInput {
	if policy == nil {
		return input
	}
	if input.ExpiresAt == nil && policy.MaxExpiryDays != nil {
		expiry := now.Add(time.Duration(*policy.MaxExpiryDays) * 24 * time.Hour)
		input.ExpiresAt = &expiry
	}
	input.RotationIntervalDays = cmp.Or(input.RotationIntervalDays, policy.MaxRotationIntervalDays)
	input.DailyCostLimit = cmp.Or(input.DailyCostLimit, policy.DefaultDailyCostLimit, policy.DailyCostLimit)
	input.WeeklyCostLimit = cmp.Or(input.WeeklyCostLimit, policy.DefaultWeeklyCostLimit, policy.WeeklyCostLimit)
	input.MonthlyCostLimit = cmp.Or(input.MonthlyCostLimit, policy.DefaultMonthlyCostLimit, policy.MonthlyCostLimit)
	input.TotalCostLimit = cmp.Or(input.TotalCostLimit, policy.DefaultTotalCostLimit, policy.TotalCostLimit)
	input.RequestsPerMinute = cmp.Or(input.RequestsPerMinute, policy.MaxRequestsPerMinute)
	input.TokensPerMinute = cmp.Or(input.TokensPerMinute, policy.MaxTokensPerMinute)
	input.MaxConcurrency = cmp.Or(input.MaxConcurrency, policy.MaxConcurrency)
	return input
}

func checkOrgCostLimit(field string, value, maxLimit *string) error {
	if maxLimit == nil {
		return nil
	}
	if value == nil {
		return problem.Invalid(field, fmt.Sprintf("Must specify a limit up to the organization cap of %s.", *maxLimit))
	}
	if authority.CompareMoney(*value, *maxLimit) > 0 {
		return problem.Invalid(field, fmt.Sprintf("Exceeds the organization maximum of %s.", *maxLimit))
	}
	return nil
}

func checkOrgRateLimit(field string, value, maxLimit *int64) error {
	if maxLimit == nil {
		return nil
	}
	if value == nil {
		return problem.Invalid(field, fmt.Sprintf("Must specify a limit up to the organization cap of %d.", *maxLimit))
	}
	if *value > *maxLimit {
		return problem.Invalid(field, fmt.Sprintf("Exceeds the organization maximum of %d.", *maxLimit))
	}
	return nil
}

// requireHardOrgBudgets rejects soft and throttled spending under an
// organization cost ceiling. It pins an inherited hard mode on the key so a later
// template edit cannot loosen it.
func requireHardOrgBudgets(ctx context.Context, q database.Queryer, project *string, policy *authority.KeyPolicy, org *authority.KeyGuardrailsPolicy) error {
	if org.DailyCostLimit == nil && org.WeeklyCostLimit == nil && org.MonthlyCostLimit == nil && org.TotalCostLimit == nil {
		return nil
	}
	mode := policy.EnforcementMode
	if mode == "" && policy.LimitTemplate != nil {
		var templates authority.LimitTemplates
		if err := q.QueryRow(ctx, "SELECT limit_templates FROM olp.projects WHERE id=$1", *project).Scan(&templates); err != nil {
			return err
		}
		mode = templates[*policy.LimitTemplate].EnforcementMode
	}
	if mode != "" && mode != "hard" {
		return problem.Invalid("enforcement_mode", "Organization cost ceilings require hard enforcement.")
	}
	policy.EnforcementMode = "hard"
	// Carryover is added on top of the limit in the next window. A lifetime
	// budget has no next window.
	if org.DailyCostLimit == nil && org.WeeklyCostLimit == nil && org.MonthlyCostLimit == nil && policy.BudgetDuration == nil {
		return nil
	}
	if policy.RolloverUnusedCap != nil && authority.CompareMoney(*policy.RolloverUnusedCap, "0") > 0 {
		return problem.Invalid("rollover_unused_cap", "Organization cost ceilings do not allow unused budget to carry over.")
	}
	if policy.LimitTemplate != nil {
		// The lower cap wins, so zero also overrides later template edits.
		zero := "0"
		policy.RolloverUnusedCap = &zero
	}
	return nil
}

func enforceOrgKeyGuardrails(ctx context.Context, q database.Queryer, project *string, input *keyInput, policy *authority.KeyGuardrailsPolicy, now time.Time) error {
	if policy == nil {
		return nil
	}

	if policy.NamePattern != nil && *policy.NamePattern != "" {
		re, err := regexp.Compile(*policy.NamePattern)
		if err != nil {
			return problem.Invalid("name", "Organization key name pattern is invalid.")
		}
		if !re.MatchString(strings.TrimSpace(input.Name)) {
			return problem.Invalid("name", fmt.Sprintf("Key name must match organization pattern %q.", *policy.NamePattern))
		}
	}

	if policy.ForbidAllowAllRoutes {
		if input.AllowAllRoutes || (len(input.AllowedRoutes) == 0 && len(input.AllowedRouteGroups) == 0) {
			return problem.Invalid("allow_all_routes", "API keys in this organization cannot enable access to all routes.")
		}
	}

	for _, reqKey := range policy.RequiredAttributionKeys {
		if !slices.Contains(input.RequiredAttributionKeys, reqKey) {
			return problem.Invalid("required_attribution_keys", fmt.Sprintf("Must require organization attribution key %q.", reqKey))
		}
	}

	if policy.MaxExpiryDays != nil {
		if input.ExpiresAt == nil {
			return problem.Invalid("expires_at", fmt.Sprintf("API keys in this organization require an expiration date within %d days.", *policy.MaxExpiryDays))
		}
		if input.ExpiresAt.After(now.Add(time.Duration(*policy.MaxExpiryDays) * 24 * time.Hour)) {
			return problem.Invalid("expires_at", fmt.Sprintf("Expiration cannot exceed %d days from now.", *policy.MaxExpiryDays))
		}
	} else if policy.RequireExpiry && input.ExpiresAt == nil {
		return problem.Invalid("expires_at", "API keys in this organization require an expiration date.")
	}

	if policy.MaxRotationIntervalDays != nil {
		if input.RotationIntervalDays == nil {
			return problem.Invalid("rotation_interval_days", fmt.Sprintf("Must specify a rotation interval up to %d days.", *policy.MaxRotationIntervalDays))
		}
		if *input.RotationIntervalDays > *policy.MaxRotationIntervalDays {
			return problem.Invalid("rotation_interval_days", fmt.Sprintf("Rotation interval cannot exceed %d days.", *policy.MaxRotationIntervalDays))
		}
	}

	if err := checkOrgCostLimit("daily_cost_limit", input.DailyCostLimit, policy.DailyCostLimit); err != nil {
		return err
	}
	if err := checkOrgCostLimit("weekly_cost_limit", input.WeeklyCostLimit, policy.WeeklyCostLimit); err != nil {
		return err
	}
	if err := checkOrgCostLimit("monthly_cost_limit", input.MonthlyCostLimit, policy.MonthlyCostLimit); err != nil {
		return err
	}
	if err := checkOrgCostLimit("total_cost_limit", input.TotalCostLimit, policy.TotalCostLimit); err != nil {
		return err
	}
	if err := checkOrgRateLimit("requests_per_minute", input.RequestsPerMinute, policy.MaxRequestsPerMinute); err != nil {
		return err
	}
	if err := checkOrgRateLimit("tokens_per_minute", input.TokensPerMinute, policy.MaxTokensPerMinute); err != nil {
		return err
	}
	if err := checkOrgRateLimit("max_concurrency", input.MaxConcurrency, policy.MaxConcurrency); err != nil {
		return err
	}
	return requireHardOrgBudgets(ctx, q, project, &input.KeyPolicy, policy)
}

// enforceOrgRotationGuardrails applies cost ceilings to rotations that change
// the key's budget.
func enforceOrgRotationGuardrails(ctx context.Context, q database.Queryer, project *string, policy *authority.KeyPolicy, org *authority.KeyGuardrailsPolicy, input map[string]json.RawMessage) error {
	if org == nil {
		return nil
	}
	budgetChanged := false
	for field := range input {
		if field != "budget_group_id" && field != "overlap_seconds" {
			budgetChanged = true
			break
		}
	}
	if !budgetChanged {
		return nil
	}
	for _, check := range []struct {
		field string
		value *string
		cap   *string
	}{
		{"daily_cost_limit", policy.DailyCostLimit, org.DailyCostLimit},
		{"weekly_cost_limit", policy.WeeklyCostLimit, org.WeeklyCostLimit},
		{"monthly_cost_limit", policy.MonthlyCostLimit, org.MonthlyCostLimit},
		{"total_cost_limit", policy.TotalCostLimit, org.TotalCostLimit},
	} {
		if err := checkOrgCostLimit(check.field, check.value, check.cap); err != nil {
			return err
		}
	}
	return requireHardOrgBudgets(ctx, q, project, policy, org)
}
