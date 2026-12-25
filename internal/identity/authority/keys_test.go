package authority

import (
	"errors"
	"testing"

	"github.com/tyk-swe/olp/internal/domain/problem"
)

func TestValidationReturnsInvalidProblem(t *testing.T) {
	t.Parallel()
	badCost := "-1.00"
	_, err := (&BudgetPolicy{DailyCostLimit: &badCost}).Normalized()
	got, ok := errors.AsType[*problem.Problem](err)
	if !ok || got.Status != 422 || got.Code != "validation_failed" || got.Field != "daily_cost_limit" || got.Detail == "" {
		t.Fatalf("Normalized err = %#v, want 422 validation_failed for daily_cost_limit", err)
	}
}

func TestEnforcementModeNormalizationAndDefaults(t *testing.T) {
	t.Parallel()
	cap10 := "10.00"
	if (&BudgetPolicy{DailyCostLimit: &cap10}).IsSoft() {
		t.Fatal("unset enforcement_mode must default to hard")
	}
	if (&BudgetPolicy{DailyCostLimit: &cap10, EnforcementMode: "hard"}).IsSoft() {
		t.Fatal("hard enforcement_mode must not be soft")
	}
	soft, err := (&BudgetPolicy{DailyCostLimit: &cap10, EnforcementMode: "soft"}).Normalized()
	if err != nil || !soft.IsSoft() || soft.EnforcementMode != "soft" {
		t.Fatalf("soft Normalized = (%#v, %v), want soft", soft, err)
	}
	_, err = (&BudgetPolicy{DailyCostLimit: &cap10, EnforcementMode: "warn"}).Normalized()
	got, ok := errors.AsType[*problem.Problem](err)
	if !ok || got.Status != 422 || got.Field != "enforcement_mode" {
		t.Fatalf("invalid enforcement_mode err = %#v, want 422 for enforcement_mode", err)
	}
}

func TestAllowsRouteMatchesWildcardPrefixes(t *testing.T) {
	t.Parallel()
	auth := Authority{
		Policy: KeyPolicy{
			AllowedRoutes: []string{"anthropic/*", "exact-chat"},
		},
	}
	for _, allowed := range []string{"anthropic/*", "anthropic/claude-sonnet-4-6", "anthropic/v1/claude", "exact-chat"} {
		if !auth.allowsRoute(allowed) {
			t.Errorf("allowsRoute(%q) = false, want true", allowed)
		}
	}
	for _, denied := range []string{"openai/gpt-4o", "anthropic-beta/claude", "anthropic/..", "anthropic/", "other"} {
		if auth.allowsRoute(denied) {
			t.Errorf("allowsRoute(%q) = true, want false", denied)
		}
	}
}
