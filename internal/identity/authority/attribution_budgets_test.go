package authority

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/tyk-swe/olp/internal/limits"
)

func TestAttributionBudgetsStandaloneRateLimits(t *testing.T) {
	t.Parallel()

	t.Run("rate-only attribution entries normalize and omit nil fields in JSON", func(t *testing.T) {
		t.Parallel()
		in := AttributionBudgets{
			"tenant": {
				"acme": {
					RequestsPerMinute: new(int64(60)),
					TokensPerMinute:   new(int64(100000)),
					MaxConcurrency:    new(int64(5)),
				},
			},
		}
		got, err := in.Normalized()
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		policy := got["tenant"]["acme"]
		if !policy.Limited() || !policy.RateLimited() || policy.CostBudgeted() {
			t.Fatalf("unexpected flags: Limited=%v RateLimited=%v CostBudgeted=%v", policy.Limited(), policy.RateLimited(), policy.CostBudgeted())
		}
		if policy.RequestsPerMinute == nil || *policy.RequestsPerMinute != 60 ||
			policy.TokensPerMinute == nil || *policy.TokensPerMinute != 100000 ||
			policy.MaxConcurrency == nil || *policy.MaxConcurrency != 5 {
			t.Fatalf("unexpected rate fields: %+v", policy)
		}

		// Cost-only entry omits nil rate fields for backward compatibility.
		costOnly, err := AttributionBudgets{"team": {"core": {DailyCostLimit: new("25")}}}.Normalized()
		if err != nil {
			t.Fatalf("unexpected cost-only error: %v", err)
		}
		encoded, err := json.Marshal(costOnly)
		if err != nil {
			t.Fatalf("marshal failed: %v", err)
		}
		for _, field := range []string{"requests_per_minute", "tokens_per_minute", "max_concurrency"} {
			if strings.Contains(string(encoded), field) {
				t.Fatalf("expected %q to be omitted for cost-only entry, got %s", field, string(encoded))
			}
		}
	})

	t.Run("combined cost and base rate with throttle mode normalizes without fallback", func(t *testing.T) {
		t.Parallel()
		in := AttributionBudgets{
			"feature": {
				"batch": {
					DailyCostLimit:    new("50"),
					RequestsPerMinute: new(int64(120)),
					EnforcementMode:   "throttle",
					ThrottlePercent:   new(25),
				},
			},
		}
		got, err := in.Normalized()
		if err != nil {
			t.Fatalf("expected combined throttle attribution policy to normalize, got: %v", err)
		}
		p := got["feature"]["batch"]
		if !p.CostBudgeted() || !p.RateLimited() || !p.IsThrottle() {
			t.Fatalf("unexpected combined policy: %+v", p)
		}
	})

	t.Run("rejects empty attribution entry and invalid rate limits", func(t *testing.T) {
		t.Parallel()
		if _, err := (AttributionBudgets{"tenant": {"empty": {}}}).Normalized(); err == nil {
			t.Fatal("expected empty attribution entry to be rejected")
		}
		if _, err := (AttributionBudgets{"tenant": {"zero-rpm": {RequestsPerMinute: new(int64(0))}}}).Normalized(); err == nil {
			t.Fatal("expected 0 requests_per_minute to be rejected")
		}
		if _, err := (AttributionBudgets{"tenant": {"neg-tpm": {TokensPerMinute: new(int64(-1))}}}).Normalized(); err == nil {
			t.Fatal("expected negative tokens_per_minute to be rejected")
		}
		if _, err := (AttributionBudgets{"tenant": {"zero-conc": {MaxConcurrency: new(int64(0))}}}).Normalized(); err == nil {
			t.Fatal("expected 0 max_concurrency to be rejected")
		}
		if _, err := (AttributionBudgets{"tenant": {"huge-tpm": {TokensPerMinute: new(limits.MaxCounter + 1)}}}).Normalized(); err == nil {
			t.Fatal("expected tokens_per_minute above MaxCounter to be rejected")
		}
	})

	t.Run("rejects soft and throttle enforcement modes on rate-only attribution entries", func(t *testing.T) {
		t.Parallel()
		if _, err := (AttributionBudgets{
			"tenant": {
				"acme": {
					RequestsPerMinute: new(int64(60)),
					EnforcementMode:   "soft",
				},
			},
		}).Normalized(); err == nil {
			t.Fatal("expected soft mode on rate-only attribution entry to be rejected")
		}
		if _, err := (AttributionBudgets{
			"tenant": {
				"acme": {
					RequestsPerMinute: new(int64(60)),
					EnforcementMode:   "throttle",
					ThrottlePercent:   new(25),
				},
			},
		}).Normalized(); err == nil {
			t.Fatal("expected throttle mode on rate-only attribution entry to be rejected")
		}
	})

	t.Run("keeps aggregate BudgetPolicy.Normalized cost-only", func(t *testing.T) {
		t.Parallel()
		if _, err := (&BudgetPolicy{RequestsPerMinute: new(int64(60))}).Normalized(); err == nil {
			t.Fatal("expected requests_per_minute on non-attribution BudgetPolicy.Normalized to fail")
		}
		if _, err := (&BudgetPolicy{TokensPerMinute: new(int64(1000))}).Normalized(); err == nil {
			t.Fatal("expected tokens_per_minute on non-attribution BudgetPolicy.Normalized to fail")
		}
		if _, err := (&BudgetPolicy{MaxConcurrency: new(int64(4))}).Normalized(); err == nil {
			t.Fatal("expected max_concurrency on non-attribution BudgetPolicy.Normalized to fail")
		}
	})
}

func TestAttributionRateBoundariesAndDebitStatus(t *testing.T) {
	t.Parallel()
	projectID := uuid.NewString()
	auth := Authority{
		ID:          uuid.NewString(),
		LookupID:    "key_attr_rate",
		ProjectID:   &projectID,
		Attribution: map[string]string{"tenant": "acme"},
		ProjectAttributionBudgets: AttributionBudgets{
			"tenant": {
				"acme": {
					RequestsPerMinute: new(int64(60)),
					TokensPerMinute:   new(int64(100000)),
					MaxConcurrency:    new(int64(4)),
				},
			},
		},
	}

	applicable := auth.LimitsFor("")
	budgeted, resolved := applicable.DebitStatus()
	if budgeted || !resolved {
		t.Fatalf("expected rate-only attribution DebitStatus=(false, true), got (%v, %v)", budgeted, resolved)
	}

	cb := applicable.CostBoundaries()
	if !cb.Resolved || cb.CostBudgeted() {
		t.Fatalf("expected rate-only attribution CostBoundaries to be resolved and not cost-budgeted, got %+v", cb)
	}
	for _, b := range cb.Boundaries {
		if b.Aggregate != nil {
			t.Fatalf("expected rate-only attribution boundary to be excluded from CostBoundaries, got %+v", b)
		}
	}

	var agg []CostBoundary
	for b := range applicable.Aggregates {
		agg = append(agg, b)
	}
	if len(agg) != 1 {
		t.Fatalf("expected 1 aggregate boundary, got %d", len(agg))
	}
	b := agg[0]
	if b.Budget != nil {
		t.Fatalf("expected nil CostBudget for rate-only attribution boundary, got %+v", b.Budget)
	}
	if b.RequestsPerMinute == nil || *b.RequestsPerMinute != 60 ||
		b.TokensPerMinute == nil || *b.TokensPerMinute != 100000 ||
		b.MaxConcurrency == nil || *b.MaxConcurrency != 4 {
		t.Fatalf("expected rate fields propagated on CostBoundary, got %+v", b)
	}
	expectedID := limits.AttributionBudgetID(projectID, "tenant", "acme")
	if b.Owner.ID != expectedID || b.Lookup != limits.AggregateBudgetLookup(expectedID) {
		t.Fatalf("unexpected attribution owner/lookup: owner=%q lookup=%q", b.Owner.ID, b.Lookup)
	}
}
