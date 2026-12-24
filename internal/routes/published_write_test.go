package routes

import (
	"errors"
	"strconv"
	"testing"

	"github.com/tyk-swe/olp/internal/domain/ids"
	"github.com/tyk-swe/olp/internal/domain/problem"
)

func TestValidateBatchInput(t *testing.T) {
	t.Parallel()

	t.Run("rejects empty routes", func(t *testing.T) {
		_, err := validateBatchInput(BatchCreateInput{})
		p, ok := errors.AsType[*problem.Problem](err)
		if !ok || p.Status != 422 {
			t.Fatalf("expected 422 problem, got %v", err)
		}
	})

	t.Run("rejects more than maxBatchRoutes", func(t *testing.T) {
		routes := make([]DraftInput, maxBatchRoutes+1)
		for i := range routes {
			routes[i] = DraftInput{Slug: "model-" + strconv.Itoa(i)}
		}
		_, err := validateBatchInput(BatchCreateInput{Routes: routes})
		p, ok := errors.AsType[*problem.Problem](err)
		if !ok || p.Status != 422 {
			t.Fatalf("expected 422 problem for oversized batch, got %v", err)
		}
	})

	t.Run("defaults empty conflict policy to fail", func(t *testing.T) {
		policy, err := validateBatchInput(BatchCreateInput{
			Routes: []DraftInput{{Slug: "openai/gpt-4o"}},
		})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if policy != conflictPolicyFail {
			t.Fatalf("policy = %q, want %q", policy, conflictPolicyFail)
		}
	})

	t.Run("accepts skip_existing conflict policy", func(t *testing.T) {
		policy, err := validateBatchInput(BatchCreateInput{
			ConflictPolicy: conflictPolicySkipExisting,
			Routes:         []DraftInput{{Slug: "openai/gpt-4o"}, {Slug: "openai/gpt-4o-mini"}},
		})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if policy != conflictPolicySkipExisting {
			t.Fatalf("policy = %q, want %q", policy, conflictPolicySkipExisting)
		}
	})

	t.Run("rejects invalid conflict policy", func(t *testing.T) {
		_, err := validateBatchInput(BatchCreateInput{
			ConflictPolicy: "overwrite",
			Routes:         []DraftInput{{Slug: "gpt-4o"}},
		})
		p, ok := errors.AsType[*problem.Problem](err)
		if !ok || p.Status != 422 {
			t.Fatalf("expected 422 problem, got %v", err)
		}
	})

	t.Run("rejects duplicate slugs in the same batch", func(t *testing.T) {
		_, err := validateBatchInput(BatchCreateInput{
			ConflictPolicy: conflictPolicySkipExisting,
			Routes:         []DraftInput{{Slug: "gpt-4o"}, {Slug: "gpt-4o"}},
		})
		p, ok := errors.AsType[*problem.Problem](err)
		if !ok || p.Status != 422 {
			t.Fatalf("expected 422 problem for duplicate slug in batch, got %v", err)
		}
	})

	t.Run("builds combined write plan for batch", func(t *testing.T) {
		project := ids.New()
		plan := batchPublishedPlan([]DraftInput{
			{Slug: "gpt-4o", ProjectID: &project},
			{Slug: "gpt-4o-mini"},
		})
		_ = plan
	})
}
