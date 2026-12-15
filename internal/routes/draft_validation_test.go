package routes

import (
	"context"
	"errors"
	"net/http/httptest"
	"slices"
	"strings"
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

func TestDraftTargetEdits(t *testing.T) {
	t.Parallel()

	model, id := ids.New(), ids.New()
	target := TargetInput{ProviderModelID: &model, Tags: []string{"west", "fast"}}
	in := DraftInput{Slug: "chat", Operations: []string{"generation", "embeddings", "generation"}, Targets: []TargetInput{target}}
	got, err := ValidateAndNormalizeDraftInput(t.Context(), draftLookup{}, &in, nil, []routing.PublishedTarget{{ID: id, ProviderModelID: model}})
	if err != nil || len(got) != 1 || got[0].ID != id || !slices.Equal(got[0].Tags, []string{"fast", "west"}) ||
		!slices.Equal(in.Operations, []string{"embeddings", "generation"}) {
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
		if _, err := ValidateAndNormalizeDraftInput(t.Context(), draftLookup{}, &bad, nil, nil); err == nil {
			t.Errorf("accepted %+v", targets)
		}
	}
}

func TestTemplateExpansion(t *testing.T) {
	t.Parallel()

	glob := modelGlob("chat.v?+*")
	for name, want := range map[string]bool{
		"CHAT.v1+":     true,
		"chat.v界+test": true,
		"chatXv1+":     false,
		"xchat.v2+":    false,
		"chat.v12+":    false,
	} {
		if glob.MatchString(name) != want {
			t.Errorf("glob %q", name)
		}
	}
	if slug, ok := expandSlug("{vendor}-{model}", "../Chat V2.1_", "_Cloud-"); !ok || slug != "cloud-chat-v2.1" {
		t.Errorf("slug %q %v", slug, ok)
	}
	for _, model := range []string{"///", strings.Repeat("x", 257)} {
		if _, ok := expandSlug("{model}", model, ""); ok {
			t.Errorf("accepted %q", model)
		}
	}
	for _, pattern := range []string{"{vendor}", "{model} {vendor}", "{other}-{model}", "{vendor}-{model}"} {
		in := TemplateInput{
			Name:             "test",
			ProviderSelector: "provider:" + ids.New(),
			ModelFilter:      "*",
			SlugPattern:      pattern,
			OverallTimeoutMS: 1,
			MaxAttempts:      1,
			RoutingPolicy:    &routing.Policy{},
		}
		if err := ValidateTemplateInput(&in); (err == nil) != (pattern == "{vendor}-{model}") || err == nil && in.RoutingPolicy != nil {
			t.Errorf("%q: %v", pattern, err)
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

	d := &draft{DraftPlan: DraftPlan{
		operations: []string{"generation", "embeddings"},
		Targets:    []routing.PublishedTarget{{ProviderModelID: "a"}},
	}}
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
		err := check(d, live)
		if want == "" && err == nil {
			continue
		}
		if p, ok := errors.AsType[*problem.Problem](err); !ok || p.Status != 422 || p.Code != want {
			t.Errorf("want %q got %v", want, err)
		}
	}
}

func TestTemplateValidationBounds(t *testing.T) {
	t.Parallel()

	valid := TemplateInput{
		Name: "chat", ProviderSelector: "provider:" + ids.New(), ModelFilter: strings.Repeat("m", 200),
		SlugPattern: "{model}", OverallTimeoutMS: 3600000, MaxAttempts: 32767,
	}
	if err := ValidateTemplateInput(&valid); err != nil {
		t.Fatal(err)
	}
	name, selector, control, long, timeout, attempts, fidelity := valid, valid, valid, valid, valid, valid, valid
	name.Name = "bad name"
	selector.ProviderSelector = "provider:invalid"
	control.ModelFilter = "chat\n"
	long.ModelFilter = valid.ModelFilter + "x"
	timeout.OverallTimeoutMS++
	attempts.MaxAttempts++
	fidelity.Fidelity = []byte(`{"mode":"unknown"}`)
	for _, bad := range []TemplateInput{name, selector, control, long, timeout, attempts, fidelity} {
		if err := ValidateTemplateInput(&bad); err == nil {
			t.Errorf("accepted invalid template %+v", bad)
		}
	}
}
