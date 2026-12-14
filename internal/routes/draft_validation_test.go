package routes

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/tyk-swe/olp/internal/domain/ids"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/platform/database"
)

type draftLookup struct {
	database.Queryer
	project *string
}

func (q draftLookup) QueryRow(context.Context, string, ...any) pgx.Row { return q }

func (q draftLookup) Scan(dest ...any) error {
	switch len(dest) {
	case 1:
		*dest[0].(*bool) = false
	case 4:
		*dest[0].(*string) = ids.New()
		*dest[1].(*string) = "provider"
		*dest[2].(*string) = "model"
		*dest[3].(**string) = q.project
	default:
		return pgx.ErrNoRows
	}
	return nil
}

func TestDraftDefaultsAndProviderScope(t *testing.T) {
	t.Parallel()
	project := new(ids.New())
	input := DraftInput{Slug: "chat", Targets: []TargetInput{{ProviderModelID: new(ids.New())}}}
	targets, err := ValidateAndNormalizeDraftInput(t.Context(), draftLookup{}, &input, project, nil)
	if err != nil {
		t.Fatal(err)
	}
	if input.OverallTimeoutMS != 60000 || input.MaxAttempts != 2 || len(targets) != 1 || targets[0].Weight != 100 || targets[0].TimeoutMS != 60000 {
		t.Fatalf("unexpected draft defaults %+v, targets %+v", input, targets)
	}
	for _, scope := range []*string{nil, new(ids.New())} {
		_, err := ValidateAndNormalizeDraftInput(t.Context(), draftLookup{project: project}, &input, scope, nil)
		if refusal, ok := errors.AsType[*problem.Problem](err); !ok || refusal.Code != "target_project_mismatch" {
			t.Fatalf("out-of-scope provider returned %v", err)
		}
	}
}

func TestDraftCanReferenceFutureRoutes(t *testing.T) {
	t.Parallel()
	d := &draft{DraftPlan: DraftPlan{behavior: []byte(`{"fallbacks":[{"route":"backup","on":["timeout"]}],"selectors":[{"id":"choose","route":"future"}]}`)}}
	if err := checkReferences(t.Context(), draftLookup{}, d); err != nil {
		t.Fatal(err)
	}
}

func TestTemplateNormalizesProviderForDestinationLookup(t *testing.T) {
	t.Parallel()
	id := ids.New()
	input := TemplateInput{
		Name: "chat", ProviderSelector: "provider:" + strings.ToUpper(strings.ReplaceAll(id, "-", "")),
		ModelFilter: "*", SlugPattern: "{model}", OverallTimeoutMS: 1000, MaxAttempts: 1,
	}
	if err := ValidateTemplateInput(&input); err != nil {
		t.Fatal(err)
	}
	if input.ProviderSelector != "provider:"+id {
		t.Fatalf("template selector %q does not name destination provider %q", input.ProviderSelector, id)
	}
}
