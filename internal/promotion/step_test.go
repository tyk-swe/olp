package promotion_test

import (
	"errors"
	"testing"

	"github.com/tyk-swe/olp/internal/access/httpkit"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/keyauthority"
	"github.com/tyk-swe/olp/internal/promotion"
)

func TestWithFieldPrefixPrefixesKeyAuthorityProblems(t *testing.T) {
	t.Parallel()
	badCost := "-5"
	err := (&keyauthority.BudgetPolicy{DailyCostLimit: &badCost}).ValidateAndNormalize()
	prefixed := promotion.WithFieldPrefix(err, "projects[0].budget")
	got, known := httpkit.ProblemFor(prefixed)
	if !known || got.Status != 422 || got.Code != "validation_failed" || got.Field != "projects[0].budget.daily_cost_limit" || got.Detail == "" {
		t.Fatalf("ProblemFor(WithFieldPrefix) = (%#v, %v), want 422 validation_failed on projects[0].budget.daily_cost_limit", got, known)
	}

	plain := problem.Fail(409, "conflict", "Already exists.")
	if promotion.WithFieldPrefix(plain, "projects[0]") != plain {
		t.Fatal("WithFieldPrefix modified a problem without a field")
	}
	other := errors.New("boom")
	if !errors.Is(promotion.WithFieldPrefix(other, "projects[0]"), other) {
		t.Fatal("WithFieldPrefix modified a non-problem error")
	}
}
