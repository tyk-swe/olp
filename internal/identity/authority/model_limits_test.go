package authority

import (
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
	if _, err := (LimitTemplates{"project": total}).Normalized(); err == nil {
		t.Fatal("accepted a total budget on a template shared by non-key accounts")
	}
	if _, err := (&EndUserPolicy{Defaults: total}).Normalized(); err == nil {
		t.Fatal("accepted a total budget without an end-user ledger window")
	}
	templates := LimitTemplates{"project": {DailyCostLimit: new("5")}}
	got, err := templates.Resolve(new("project"), total)
	if err != nil || got.TotalCostLimit == nil || *got.TotalCostLimit != "20" || got.BudgetDuration == nil || *got.BudgetDuration != "7d" || got.DailyCostLimit == nil || *got.DailyCostLimit != "5" {
		t.Fatalf("binding a daily template changed the key's total budget: %+v, %v", got, err)
	}
}
