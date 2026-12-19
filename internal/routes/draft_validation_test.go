package routes

import (
	"context"
	"errors"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/domain/ids"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/platform/database"
	"github.com/tyk-swe/olp/internal/routing"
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
	content, err := PrepareDraft(t.Context(), draftLookup{}, input, project, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if input.OverallTimeoutMS != 0 || input.MaxAttempts != 0 || input.Fidelity != nil || input.Operations != nil {
		t.Fatalf("changed submitted input %+v", input)
	}
	targets := content.Targets
	if !slices.Equal(content.Operations, []string{"generation"}) || string(content.Fidelity) != `{"mode":"transformed"}` || content.OverallTimeoutMS != 60000 || content.MaxAttempts != 2 || len(targets) != 1 || targets[0].Weight != 100 || targets[0].TimeoutMS != 60000 {
		t.Fatalf("unexpected draft defaults %+v, targets %+v", content, targets)
	}
	for _, scope := range []*string{nil, new(ids.New())} {
		_, err := PrepareDraft(t.Context(), draftLookup{project: project}, input, scope, nil, nil)
		if refusal, ok := errors.AsType[*problem.Problem](err); !ok || refusal.Code != "target_project_mismatch" {
			t.Fatalf("out-of-scope provider returned %v", err)
		}
	}
}

func TestDraftPreservesNativeExecution(t *testing.T) {
	t.Parallel()
	for _, input := range []DraftInput{
		{Operations: []string{"embeddings"}},
		{Fidelity: []byte(`{"mode":"strict"}`)},
		{Fidelity: []byte(`null`)},
		{Fidelity: []byte(`{}`)},
	} {
		input.Slug = "native"
		input.Targets = []TargetInput{{ProviderModelID: new(ids.New())}}
		content, err := PrepareDraft(t.Context(), draftLookup{}, input, nil, nil, nil)
		if err != nil || string(content.Fidelity) != `{"mode":"strict"}` {
			t.Fatalf("unexpected fidelity %s for %+v: %v", content.Fidelity, input, err)
		}
	}
}

func TestDraftCanReferenceFutureRoutes(t *testing.T) {
	t.Parallel()
	behavior := routing.Behavior{
		Fallbacks: []routing.Fallback{{Route: "backup", On: []string{"timeout"}}},
		Selectors: []routing.Selector{{ID: "choose", Route: "future"}},
	}
	if err := checkReferences(t.Context(), draftLookup{}, behavior); err != nil {
		t.Fatal(err)
	}
}

func TestDraftTargetEdits(t *testing.T) {
	t.Parallel()

	model, id := ids.New(), ids.New()
	target := TargetInput{ProviderModelID: &model, Tags: []string{"west", "fast"}}
	in := DraftInput{Slug: "chat", Operations: []string{"generation", "embeddings", "generation"}, Targets: []TargetInput{target}}
	got, err := PrepareDraft(t.Context(), draftLookup{}, in, nil, []routing.PublishedTarget{{ID: id, ProviderModelID: model}}, new(true))
	if err != nil || got.ExposeUpstreamModels == nil || !*got.ExposeUpstreamModels || len(got.Targets) != 1 || got.Targets[0].ID != id || !slices.Equal(got.Targets[0].Tags, []string{"fast", "west"}) ||
		!slices.Equal(got.Operations, []string{"embeddings", "generation"}) ||
		!slices.Equal(in.Operations, []string{"generation", "embeddings", "generation"}) || !slices.Equal(in.Targets[0].Tags, []string{"west", "fast"}) {
		t.Fatalf("edit %+v %+v %v", got, in, err)
	}
	for _, targets := range [][]TargetInput{
		nil,
		{target, target},
		{{ProviderModelID: &model, TimeoutMS: 101}},
		{{ProviderModelID: &model, Tags: []string{"a", "a"}}},
		{{ProviderModelID: &model, Priority: -1}},
		{{ProviderID: new(ids.New())}},
	} {
		bad := DraftInput{Slug: "chat", OverallTimeoutMS: 100, Targets: targets}
		if _, err := PrepareDraft(t.Context(), draftLookup{}, bad, nil, nil, nil); err == nil {
			t.Errorf("accepted %+v", targets)
		}
	}
}

func TestPolicyScopeAndDefaults(t *testing.T) {
	t.Parallel()

	id := ids.New()
	for _, tc := range []struct {
		scope, id string
		want      authz.Operation
	}{
		{"installation", uuid.Nil.String(), authz.Settings},
		{"api-key", id, authz.Keys},
		{"route-draft", id, authz.Configure},
		{"installation", id, 0},
		{"other", id, 0},
		{"api-key", "bad", 0},
	} {
		req := httptest.NewRequest("GET", "/", nil)
		req.SetPathValue("scope", tc.scope)
		req.SetPathValue("id", tc.id)
		scope, key, op, err := policyScope(req)
		if (err == nil) != (tc.want != 0) || err == nil && (op != tc.want || scope != tc.scope || key != tc.id) {
			t.Errorf("%+v: %q %q %v %v", tc, scope, key, op, err)
		}
	}
	if !SamePolicy(nil, &routing.Policy{}) || SamePolicy(nil, &routing.Policy{AllowedStrategies: []string{"cost"}}) {
		t.Fatal("incorrect default policy comparison")
	}
}

func TestPublicationRequiresLiveCapabilities(t *testing.T) {
	t.Parallel()

	d := DraftContent{
		Operations: []string{"generation", "embeddings"},
		Targets:    []routing.PublishedTarget{{ProviderModelID: "a"}},
	}
	for want, target := range map[string]*resolved{
		"target_unknown":           nil,
		"provider_not_active":      {ProviderState: "disabled", Published: true},
		"model_not_published":      {ProviderState: "active"},
		"capability_not_published": {ProviderState: "active", Published: true, Operations: map[string]bool{"generation": true}},
		"": {
			ProviderState: "active",
			Published:     true,
			Operations:    map[string]bool{"generation": true, "embeddings": true},
		},
	} {
		live := map[string]*resolved{}
		if target != nil {
			live["a"] = target
		}
		_, err := publicationTargets(d.routingRoute("", "", nil, routing.RouteFidelity{}), d.Targets, live)
		if want == "" && err == nil {
			continue
		}
		if p, ok := errors.AsType[*problem.Problem](err); !ok || p.Status != 422 || p.Code != want {
			t.Errorf("want %q got %v", want, err)
		}
	}
}
