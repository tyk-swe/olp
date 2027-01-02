package authority

import (
	"errors"
	"reflect"
	"testing"
	"time"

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

func TestDelegatedAgentKeepsItsOwnLimitBoundary(t *testing.T) {
	t.Parallel()
	project := "00000000-0000-0000-0000-000000000001"
	agent := Authority{ID: "00000000-0000-0000-0000-0000000000a1", LookupID: "agent_lookup", ProjectID: &project,
		Policy: KeyPolicy{LimitTemplate: new("agent")}}
	if err := agent.BindLimitTemplates(LimitTemplates{"agent": {
		RequestsPerMinute: new(int64(10)), TokensPerMinute: new(int64(1000)), MaxConcurrency: new(int64(2)),
		DailyCostLimit: new("1"), WeeklyCostLimit: new("5"), MonthlyCostLimit: new("10"), TotalCostLimit: new("20"), BudgetDuration: new("30d"),
		CostBasis: "charge", EnforcementMode: "throttle", ThrottlePercent: new(25),
		ThrottleRequestsPerMinute: new(int64(1)), ThrottleTokensPerMinute: new(int64(100)),
		RolloverOverspend: true, RolloverUnusedCap: new("2"),
	}}); err != nil {
		t.Fatal(err)
	}
	key := Authority{ID: "00000000-0000-0000-0000-0000000000b1", LookupID: "key_lookup", ProjectID: &project}
	delegated := key.Delegated(DelegationDerivation{Agent: agent})

	direct, through := agent.LimitsFor(""), delegated.LimitsFor("")
	if want, got := direct.Boundary(Key), through.Boundary(Agent); !reflect.DeepEqual(got, want) {
		t.Fatalf("delegated agent boundary = %+v (budget %+v), want the direct boundary %+v (budget %+v)", got, got.Budget, want, want.Budget)
	}
}

func TestAuthorityAllowsWildcardRouteSlugAndGroups(t *testing.T) {
	t.Parallel()

	now := time.Now()
	projectID := "00000000-0000-0000-0000-000000000001"
	direct := Authority{
		Policy: KeyPolicy{
			Scopes:        []string{"inference"},
			AllowedRoutes: []string{"anthropic/*"},
		},
	}
	if !direct.Allows("inference", "anthropic/*", nil, now) {
		t.Fatal("direct allowed_routes did not allow resolved wildcard route anthropic/*")
	}
	if direct.Allows("inference", "anthropic/claude-sonnet-4-6", nil, now) {
		t.Fatal("direct allowed_routes unexpectedly matched an exact route slug not in the allowlist")
	}
	if direct.Allows("inference", "openai/*", nil, now) {
		t.Fatal("direct allowed_routes unexpectedly matched openai/*")
	}

	grouped := Authority{
		ProjectID: &projectID,
		Policy: KeyPolicy{
			Scopes:             []string{"inference"},
			AllowedRouteGroups: []string{"anthropic-team"},
		},
	}
	groups := RouteGroups{"anthropic-team": []string{"anthropic/*"}}
	if err := grouped.BindRouteGroups(groups); err != nil {
		t.Fatalf("BindRouteGroups error = %v", err)
	}
	if !grouped.Allows("inference", "anthropic/*", &projectID, now) {
		t.Fatal("route group did not allow wildcard route anthropic/*")
	}
	if grouped.Allows("inference", "openai/*", &projectID, now) {
		t.Fatal("route group unexpectedly allowed openai/*")
	}
	if err := (RouteGroups{"bad": []string{"*"}}).Validate(); err == nil {
		t.Fatal("route groups accepted bare * wildcard")
	}
}
