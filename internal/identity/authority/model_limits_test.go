package authority

import (
	"fmt"
	"testing"

	"github.com/google/uuid"
	"github.com/tyk-swe/olp/internal/limits"
)

func TestValidModelIdentifier(t *testing.T) {
	t.Parallel()

	for _, valid := range []string{"gpt-4o", "claude-3-5-sonnet-20241022", "meta-llama/Llama-3.3-70B-Instruct", "anthropic.claude-3-5-sonnet-20241022-v2:0"} {
		if !ValidModelIdentifier(valid) {
			t.Errorf("ValidModelIdentifier(%q) = false, want true", valid)
		}
	}
	for _, invalid := range []string{"", "   ", "gpt 4o", "gpt-4o\n", "model\tname"} {
		if ValidModelIdentifier(invalid) {
			t.Errorf("ValidModelIdentifier(%q) = true, want false", invalid)
		}
	}
}

func TestLimitsForModelAndCostBoundaries(t *testing.T) {
	t.Parallel()

	rpm := int64(10)
	total := "50.00"
	dur := "10d"
	keyID := uuid.NewString()

	auth := Authority{
		ID: keyID,
		Policy: KeyPolicy{
			TotalCostLimit: &total,
			BudgetDuration: &dur,
			ModelLimits: ModelLimits{
				"gpt-4o": {
					RequestsPerMinute: &rpm,
					TotalCostLimit:    &total,
					BudgetDuration:    &dur,
				},
			},
		},
	}

	capped := auth.LimitsForModel("default", "gpt-4o")
	if capped.Model() != "gpt-4o" {
		t.Fatalf("Model() = %q, want gpt-4o", capped.Model())
	}
	if p := capped.Policy(Model); !p.Limited() || p.RequestsPerMinute == nil || *p.RequestsPerMinute != rpm {
		t.Fatalf("unexpected model policy: %+v", p)
	}
	cb := capped.CostBoundaries()
	if !cb.CostBudgeted() {
		t.Fatalf("expected CostBoundaries to be cost budgeted")
	}
	modelBudgetID := limits.KeyModelBudgetID(keyID, "gpt-4o")
	var foundModel bool
	for _, b := range cb.Boundaries {
		if b.Owner.ID == modelBudgetID && b.Budget != nil && b.Budget.Total != nil && *b.Budget.Total == total && b.Budget.BudgetDuration != nil && *b.Budget.BudgetDuration == dur {
			foundModel = true
		}
	}
	if !foundModel {
		t.Fatalf("expected model cost boundary for %s with total=%q dur=%q, got %+v", modelBudgetID, total, dur, cb.Boundaries)
	}

	uncapped := auth.LimitsForModel("default", "gpt-4o-mini")
	if p := uncapped.Policy(Model); p.Limited() {
		t.Fatalf("expected uncapped model to have no limits, got %+v", p)
	}
}

func TestTotalBudgetScope(t *testing.T) {
	t.Parallel()
	total := AdmissionLimits{TotalCostLimit: new("20"), BudgetDuration: new("7d")}
	if got, err := (LimitTemplates{"project": total}).Normalized(); err != nil || got["project"].TotalCostLimit == nil || *got["project"].TotalCostLimit != "20" || got["project"].BudgetDuration == nil || *got["project"].BudgetDuration != "7d" {
		t.Fatalf("expected template total budget to be accepted: %+v, %v", got, err)
	}
	if got, err := (&EndUserPolicy{Defaults: total}).Normalized(); err != nil || got.Defaults.TotalCostLimit == nil || *got.Defaults.TotalCostLimit != "20" || got.Defaults.BudgetDuration == nil || *got.Defaults.BudgetDuration != "7d" {
		t.Fatalf("expected end-user policy total budget to be accepted: %+v, %v", got, err)
	}

	// Template daily + local total preserves local total.
	templates := LimitTemplates{"project": {DailyCostLimit: new("5")}}
	got, err := templates.Resolve(new("project"), total)
	if err != nil || got.TotalCostLimit == nil || *got.TotalCostLimit != "20" || got.BudgetDuration == nil || *got.BudgetDuration != "30d" || got.DailyCostLimit == nil || *got.DailyCostLimit != "5" {
		t.Fatalf("binding a daily template changed the key's total budget: %+v, %v", got, err)
	}

	// Template total + local total: the tighter cap cannot reset faster than the template.
	tplWithTotal := LimitTemplates{"shared": {TotalCostLimit: new("15"), BudgetDuration: new("30d")}}
	got, err = tplWithTotal.Resolve(new("shared"), AdmissionLimits{TotalCostLimit: new("20"), BudgetDuration: new("7d")})
	if err != nil || got.TotalCostLimit == nil || *got.TotalCostLimit != "15" || got.BudgetDuration == nil || *got.BudgetDuration != "30d" {
		t.Fatalf("expected tighter total=15 and duration=30d, got %+v, %v", got, err)
	}

	// Template total + no local total inherits template total and duration.
	got, err = tplWithTotal.Resolve(new("shared"), AdmissionLimits{})
	if err != nil || got.TotalCostLimit == nil || *got.TotalCostLimit != "15" || got.BudgetDuration == nil || *got.BudgetDuration != "30d" {
		t.Fatalf("expected inherited template total=15 duration=30d, got %+v, %v", got, err)
	}

	// BudgetPolicy validation for total_cost_limit and budget_duration.
	bp, err := (&BudgetPolicy{TotalCostLimit: new("100"), BudgetDuration: new("14d")}).Normalized()
	if err != nil || !bp.Limited() || bp.TotalCostLimit == nil || *bp.TotalCostLimit != "100" || bp.BudgetDuration == nil || *bp.BudgetDuration != "14d" {
		t.Fatalf("expected valid BudgetPolicy with total+duration, got %+v, %v", bp, err)
	}
	if bp, err := (&BudgetPolicy{TotalCostLimit: new("50")}).Normalized(); err != nil || !bp.Limited() || bp.BudgetDuration != nil {
		t.Fatalf("expected valid lifetime BudgetPolicy, got %+v, %v", bp, err)
	}
	if _, err := (&BudgetPolicy{BudgetDuration: new("7d")}).Normalized(); err == nil {
		t.Fatal("expected BudgetPolicy with budget_duration but no total_cost_limit to fail")
	}
	if _, err := (&BudgetPolicy{TotalCostLimit: new("10"), BudgetDuration: new("30s")}).Normalized(); err == nil {
		t.Fatal("expected BudgetPolicy with invalid budget_duration to fail")
	}

	// Aggregate boundaries propagate Total and BudgetDuration into CostBoundaries.
	instID := uuid.NewString()
	orgID := uuid.NewString()
	projID := uuid.NewString()
	groupID := uuid.NewString()
	keyID := uuid.NewString()
	auth := Authority{
		ID:                 keyID,
		InstallationID:     instID,
		OrganizationID:     &orgID,
		ProjectID:          &projID,
		InstallationBudget: &BudgetPolicy{TotalCostLimit: new("1000"), BudgetDuration: new("30d")},
		OrganizationBudget: &BudgetPolicy{TotalCostLimit: new("500")},
		ProjectBudget:      &BudgetPolicy{TotalCostLimit: new("250"), BudgetDuration: new("10d")},
		BudgetGroup: BudgetGroupPolicy{
			ID:     &groupID,
			Limits: AdmissionLimits{TotalCostLimit: new("75"), BudgetDuration: new("7d")},
		},
	}
	cb := auth.LimitsForModel("default", "").CostBoundaries()
	wantByID := map[string]struct{ total, dur string }{
		limits.AggregateBudgetID("installation", instID): {"1000", "30d"},
		limits.AggregateBudgetID("organization", orgID):  {"500", ""},
		limits.AggregateBudgetID("project", projID):      {"250", "10d"},
		groupID: {"75", "7d"},
	}
	seen := map[string]bool{}
	for _, b := range cb.Boundaries {
		want, ok := wantByID[b.Owner.ID]
		if !ok {
			continue
		}
		if b.Budget == nil || b.Budget.Total == nil || *b.Budget.Total != want.total {
			t.Fatalf("boundary %s total = %+v, want %q", b.Owner.ID, b.Budget, want.total)
		}
		gotDur := ""
		if b.Budget.BudgetDuration != nil {
			gotDur = *b.Budget.BudgetDuration
		}
		if gotDur != want.dur {
			t.Fatalf("boundary %s duration = %q, want %q", b.Owner.ID, gotDur, want.dur)
		}
		seen[b.Owner.ID] = true
	}
	if len(seen) != len(wantByID) {
		t.Fatalf("missing expected total boundaries: got %v, want %v", seen, wantByID)
	}
}

func TestBudgetFallbacksNormalized(t *testing.T) {
	t.Parallel()

	if got, err := BudgetFallbacks(nil).Normalized(); err != nil || got != nil {
		t.Fatalf("nil BudgetFallbacks = (%v, %v), want (nil, nil)", got, err)
	}
	valid := BudgetFallbacks{
		"gpt-4o":   {"gpt-4o-mini", "openai/gpt-4o-nano"},
		"claude-3": {"haiku"},
	}
	got, err := valid.Normalized()
	if err != nil {
		t.Fatalf("valid BudgetFallbacks rejected: %v", err)
	}
	if len(got) != 2 || len(got["gpt-4o"]) != 2 || got["gpt-4o"][1] != "openai/gpt-4o-nano" {
		t.Fatalf("unexpected normalized BudgetFallbacks: %+v", got)
	}

	tooManyModels := make(BudgetFallbacks, MaxBudgetFallbackModels+1)
	for i := range MaxBudgetFallbackModels + 1 {
		tooManyModels[fmt.Sprintf("model-%d", i)] = []string{"fallback"}
	}
	for name, bad := range map[string]BudgetFallbacks{
		"too many models":  tooManyModels,
		"invalid model":    {"bad model": {"fallback"}},
		"empty routes":     {"gpt-4o": {}},
		"too many routes":  {"gpt-4o": {"r1", "r2", "r3", "r4", "r5"}},
		"duplicate routes": {"gpt-4o": {"r1", "r1"}},
		"invalid slug":     {"gpt-4o": {"bad slug"}},
		"literal wildcard": {"gpt-4o": {"openai/*"}},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := bad.Normalized(); err == nil {
				t.Fatalf("expected error for %s", name)
			}
		})
	}
}
