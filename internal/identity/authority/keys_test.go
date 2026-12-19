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
