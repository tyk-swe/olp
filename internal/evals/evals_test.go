package evals

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/domain/agent"
	"github.com/tyk-swe/olp/internal/domain/ids"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/domain/prompts"
	"github.com/tyk-swe/olp/internal/routing"
)

func TestEvaluateGraders(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	caseInsensitive := false

	graders := []GraderConfig{
		{Name: "exact", Type: GraderExactMatch, CaseSensitive: &caseInsensitive},
		{Name: "sub", Type: GraderSubstring, Value: "world"},
		{Name: "rx", Type: GraderRegex, Pattern: `(?i)hello, \w+!`},
	}
	results, passed := compileGraders(graders).evaluate(ctx, "route-1", "", "  hello, world!  ", "Hello, World!", nil)
	if !passed {
		t.Fatalf("expected all deterministic graders to pass, got: %+v", results)
	}
	if len(results) != 3 {
		t.Fatalf("expected 3 grader results, got %d", len(results))
	}

	// JSON schema grader
	schema := json.RawMessage(`{"type":"object","properties":{"answer":{"type":"string"},"confidence":{"type":"number"}},"required":["answer"]}`)
	schemaGraders := []GraderConfig{{Name: "schema", Type: GraderJSONSchema, Schema: schema}}
	resOK, ok := compileGraders(schemaGraders).evaluate(ctx, "route-1", "", "```json\n{\"answer\":\"yes\",\"confidence\":0.9}\n```", "", nil)
	if !ok {
		t.Fatalf("expected valid JSON schema output to pass, got: %+v", resOK)
	}
	resBad, ok := compileGraders(schemaGraders).evaluate(ctx, "route-1", "", `{"confidence":0.9}`, "", nil)
	if ok || resBad[0].Passed {
		t.Fatalf("expected missing required field to fail JSON schema grader, got: %+v", resBad)
	}

	// LLM rubric grader
	rubricGraders := []GraderConfig{{Name: "politeness", Type: GraderLLMRubric, Rubric: "Must be polite"}}
	judge := func(_ context.Context, _, _, _ string) (string, error) {
		return `{"pass": true, "score": 0.95, "reason": "Very polite tone."}`, nil
	}
	resRubric, ok := compileGraders(rubricGraders).evaluate(ctx, "route-1", "hi", "Hello, how can I help?", "", judge)
	if !ok || resRubric[0].Score != 0.95 {
		t.Fatalf("expected rubric grader to pass with score 0.95, got: %+v", resRubric)
	}
}

type fakeExecutor struct {
	costPerCall float64
	replyFunc   func(in ExecutionInput) (ExecutionOutput, error)
	judged      func()
}

func (f fakeExecutor) ExecutePrompt(_ context.Context, in ExecutionInput) (ExecutionOutput, error) {
	if f.replyFunc != nil {
		return f.replyFunc(in)
	}
	return ExecutionOutput{Text: "ok", LatencyMS: 25, EstimatedCostUSD: f.costPerCall}, nil
}

func (f fakeExecutor) ExecuteText(_ context.Context, _, _, _, _, _ string) (ExecutionOutput, error) {
	if f.judged != nil {
		f.judged()
	}
	return ExecutionOutput{Text: `{"pass":true,"score":1,"reason":"good"}`, LatencyMS: 10, EstimatedCostUSD: 0.001}, nil
}

type memoryStore struct {
	mu        sync.Mutex
	results   []EvalRunResult
	lastRun   EvalRun
	cancelled bool // another replica cancelled the run
}

func (m *memoryStore) InsertResult(_ context.Context, res EvalRunResult) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.results = append(m.results, res)
	return nil
}

func (m *memoryStore) UpdateProgress(_ context.Context, run EvalRun) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.cancelled {
		run.Status = "cancelled"
	}
	m.lastRun = run
	return run.Status, nil
}

func TestRunnerStopsWhenTheStoreReportsCancellation(t *testing.T) {
	t.Parallel()
	store := &memoryStore{}
	judged := 0
	runner := NewRunner(fakeExecutor{replyFunc: func(ExecutionInput) (ExecutionOutput, error) {
		store.mu.Lock()
		defer store.mu.Unlock()
		store.cancelled = true
		return ExecutionOutput{}, nil
	}, judged: func() { judged++ }}, store, nil)
	limit := 1.0 // a capped run executes one item at a time
	items := []DatasetItem{{ID: ids.New()}, {ID: ids.New()}, {ID: ids.New()}}
	run := EvalRun{ID: ids.New(), RouteSlug: "test-route", MaxItems: len(items), MaxCostUSD: &limit,
		Graders: []GraderConfig{{Name: "rubric", Type: GraderLLMRubric, Rubric: "polite"}}}
	final := runner.ExecuteRun(t.Context(), run, ids.New(), agent.Revision{}, items)
	if final.Status != "cancelled" || len(store.results) != 1 || judged != 0 {
		t.Fatalf("status = %q after %d items and %d judge calls, want cancelled after 1 item and no judge call", final.Status, len(store.results), judged)
	}
}

func TestRunnerBoundsAndScoring(t *testing.T) {
	t.Parallel()
	store := &memoryStore{}
	exec := fakeExecutor{
		replyFunc: func(in ExecutionInput) (ExecutionOutput, error) {
			if in.ExtraInput == "fail-case" {
				return ExecutionOutput{Text: "wrong", LatencyMS: 30, EstimatedCostUSD: 0.01}, nil
			}
			return ExecutionOutput{Text: "expected", LatencyMS: 20, EstimatedCostUSD: 0.01}, nil
		},
	}
	runner := NewRunner(exec, store, nil)

	projID := ids.New()
	pubID := ids.New()
	revID := ids.New()
	revision := agent.Revision{
		ID: revID, PublicationID: pubID, ProjectID: projID, Kind: "prompt",
		Definition: agent.Draft{
			ProjectID: projID, Name: "test",
			Prompt: &prompts.Definition{
				Messages:       []prompts.Message{{Role: "user", Content: "Answer:"}},
				VariableSchema: &prompts.VariableSchema{Type: "object", Properties: map[string]prompts.VariableProperty{}, Required: []string{}},
			},
		},
	}

	items := []DatasetItem{
		{ID: ids.New(), Input: "pass-case", ExpectedOutput: "expected"},
		{ID: ids.New(), Input: "fail-case", ExpectedOutput: "expected"},
		{ID: ids.New(), Input: "third-case", ExpectedOutput: "expected"},
	}

	// Test max_items bound (caps at 2 items)
	run := EvalRun{
		ID: ids.New(), ProjectID: projID, DatasetID: ids.New(), PromptID: pubID, RevisionID: revID,
		RouteSlug: "test-route",
		Graders:   []GraderConfig{{Name: "exact", Type: GraderExactMatch}},
		MaxItems:  2,
		Status:    "queued",
		CreatedAt: time.Now().UTC(),
	}
	final := runner.ExecuteRun(context.Background(), run, ids.New(), revision, items)
	if final.Status != "completed" {
		t.Fatalf("status = %q, want completed", final.Status)
	}
	if final.TotalItems != 2 || final.CompletedItems != 2 || final.PassedItems != 1 || final.FailedItems != 1 {
		t.Fatalf("unexpected run counters: %+v", final)
	}

	// Test max_cost_usd bound (stops early and marks remaining items skipped)
	store2 := &memoryStore{}
	costCap := 0.005
	runner2 := NewRunner(fakeExecutor{costPerCall: 0.01}, store2, nil)
	run2 := EvalRun{
		ID: ids.New(), ProjectID: projID, DatasetID: ids.New(), PromptID: pubID, RevisionID: revID,
		RouteSlug:  "test-route",
		Graders:    []GraderConfig{{Name: "exact", Type: GraderExactMatch}},
		MaxItems:   10,
		MaxCostUSD: &costCap,
		Status:     "queued",
		CreatedAt:  time.Now().UTC(),
	}
	// The first request reaches the cap. All later items must be skipped.
	manyItems := make([]DatasetItem, 12)
	for i := range manyItems {
		manyItems[i] = DatasetItem{ID: ids.New(), ExpectedOutput: "ok"}
	}
	final2 := runner2.ExecuteRun(context.Background(), run2, ids.New(), revision, manyItems)
	if final2.Status != "completed" {
		t.Fatalf("status = %q, want completed", final2.Status)
	}
	skipped := 0
	for _, res := range store2.results {
		if res.Status == "skipped" {
			skipped++
		}
	}
	if skipped != run2.MaxItems-1 || final2.EstimatedCostUSD != 0.01 {
		t.Fatalf("expected only one billed prompt, got %d skipped and %v cost", skipped, final2.EstimatedCostUSD)
	}
}

func TestRunnerChecksCostBeforeEachRubric(t *testing.T) {
	t.Parallel()
	for _, budget := range []float64{0.001, 0.002} {
		store := &memoryStore{}
		runner := NewRunner(fakeExecutor{costPerCall: 0.001}, store, nil)
		grade := GraderConfig{Name: "rubric", Type: GraderLLMRubric, Rubric: "Be polite."}
		run := EvalRun{
			ID: ids.New(), RouteSlug: "test-route", MaxItems: 1, MaxCostUSD: &budget,
			Graders: []GraderConfig{grade, grade},
		}
		final := runner.ExecuteRun(t.Context(), run, ids.New(), agent.Revision{}, []DatasetItem{{ID: ids.New()}})
		if final.EstimatedCostUSD != budget || len(store.results) != 1 || store.results[0].Status != "skipped" || *store.results[0].EstimatedCostUSD != budget {
			t.Fatalf("budget %v did not stop before another judge call: run=%+v, results=%+v", budget, final, store.results)
		}
	}
}

func TestEvaluationRouteRequiresDatasetProject(t *testing.T) {
	t.Parallel()
	project, other := ids.New(), ids.New()
	admit := evaluationRoute(project)
	if err := admit(&routing.Route{Slug: "owned", ProjectID: &project}); err != nil {
		t.Fatalf("expected a route in the dataset project: %v", err)
	}
	for _, id := range []*string{nil, &other} {
		if err := admit(&routing.Route{Slug: "unavailable", ProjectID: id}); err == nil {
			t.Fatal("evaluation route outside the dataset project was admitted")
		}
	}
}

func TestProjectFilterParam(t *testing.T) {
	t.Parallel()
	allowedProject := ids.New()
	otherProject := ids.New()
	member := authz.Principal{Projects: map[string]string{allowedProject: "viewer"}}
	admin := authz.Principal{AllProjects: true}

	t.Run("empty query parameter", func(t *testing.T) {
		t.Parallel()
		req := httptest.NewRequest(http.MethodGet, "/api/v1/evals/datasets", nil)
		got, err := projectFilterParam(req, member)
		if err != nil || got != "" {
			t.Fatalf("got (%q, %v), want (\"\", nil)", got, err)
		}
	})

	t.Run("invalid UUID", func(t *testing.T) {
		t.Parallel()
		req := httptest.NewRequest(http.MethodGet, "/api/v1/evals/datasets?project_id=not-a-uuid", nil)
		_, err := projectFilterParam(req, admin)
		prob, ok := errors.AsType[*problem.Problem](err)
		if !ok || prob.Status != http.StatusUnprocessableEntity || prob.Field != "project_id" {
			t.Fatalf("got err %v, want 422 problem on field project_id", err)
		}
	})

	t.Run("authorized project", func(t *testing.T) {
		t.Parallel()
		req := httptest.NewRequest(http.MethodGet, "/api/v1/evals/datasets?project_id="+allowedProject, nil)
		got, err := projectFilterParam(req, member)
		if err != nil || got != allowedProject {
			t.Fatalf("got (%q, %v), want (%q, nil)", got, err, allowedProject)
		}
	})

	t.Run("unauthorized project", func(t *testing.T) {
		t.Parallel()
		req := httptest.NewRequest(http.MethodGet, "/api/v1/evals/datasets?project_id="+otherProject, nil)
		_, err := projectFilterParam(req, member)
		prob, ok := errors.AsType[*problem.Problem](err)
		if !ok || prob.Status != http.StatusNotFound {
			t.Fatalf("got err %v, want 404 problem", err)
		}
	})
}

func TestParseListQuery(t *testing.T) {
	t.Parallel()
	allowedProject := ids.New()
	otherProject := ids.New()
	member := authz.Principal{Projects: map[string]string{allowedProject: "viewer"}}

	t.Run("valid pagination and authorized project", func(t *testing.T) {
		t.Parallel()
		req := httptest.NewRequest(http.MethodGet, "/api/v1/evals/datasets?limit=25&project_id="+allowedProject, nil)
		page, projectFilter, err := parseListQuery(req, member)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if page.Limit != 25 || projectFilter != allowedProject {
			t.Fatalf("got (limit=%d, project=%q), want (25, %q)", page.Limit, projectFilter, allowedProject)
		}
	})

	t.Run("pagination errors take precedence over project_id errors", func(t *testing.T) {
		t.Parallel()
		req := httptest.NewRequest(http.MethodGet, "/api/v1/evals/datasets?limit=0&project_id=not-a-uuid", nil)
		_, _, err := parseListQuery(req, member)
		prob, ok := errors.AsType[*problem.Problem](err)
		if !ok || prob.Status != http.StatusUnprocessableEntity || prob.Field != "limit" {
			t.Fatalf("got err %v, want 422 problem on field limit", err)
		}
	})

	t.Run("invalid cursor takes precedence over unauthorized project", func(t *testing.T) {
		t.Parallel()
		req := httptest.NewRequest(http.MethodGet, "/api/v1/evals/runs?cursor=!!!&project_id="+otherProject, nil)
		_, _, err := parseListQuery(req, member)
		prob, ok := errors.AsType[*problem.Problem](err)
		if !ok || prob.Status != http.StatusUnprocessableEntity || prob.Field != "cursor" {
			t.Fatalf("got err %v, want 422 problem on field cursor", err)
		}
	})

	t.Run("valid pagination with invalid project_id", func(t *testing.T) {
		t.Parallel()
		req := httptest.NewRequest(http.MethodGet, "/api/v1/evals/runs?limit=10&project_id=not-a-uuid", nil)
		_, _, err := parseListQuery(req, member)
		prob, ok := errors.AsType[*problem.Problem](err)
		if !ok || prob.Status != http.StatusUnprocessableEntity || prob.Field != "project_id" {
			t.Fatalf("got err %v, want 422 problem on field project_id", err)
		}
	})

	t.Run("valid pagination with unauthorized project_id", func(t *testing.T) {
		t.Parallel()
		req := httptest.NewRequest(http.MethodGet, "/api/v1/evals/datasets?limit=10&project_id="+otherProject, nil)
		_, _, err := parseListQuery(req, member)
		prob, ok := errors.AsType[*problem.Problem](err)
		if !ok || prob.Status != http.StatusNotFound {
			t.Fatalf("got err %v, want 404 problem", err)
		}
	})
}

func TestDecodeDatasetWrite(t *testing.T) {
	t.Parallel()
	projectID := ids.New()
	fallbackProjectID := ids.New()

	t.Run("valid payload with explicit project_id", func(t *testing.T) {
		t.Parallel()
		body := `{"project_id":"` + projectID + `","name":"Smoke suite","description":"Core cases"}`
		req := httptest.NewRequest(http.MethodPost, "/api/v1/evals/datasets", strings.NewReader(body))
		got, err := decodeDatasetWrite(req, fallbackProjectID)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if got.ProjectID != projectID || got.Name != "Smoke suite" || got.Description != "Core cases" {
			t.Fatalf("unexpected decoded dataset: %+v", got)
		}
	})

	t.Run("empty project_id falls back to defaultProjectID", func(t *testing.T) {
		t.Parallel()
		body := `{"name":"Updated suite","description":"Refreshed"}`
		req := httptest.NewRequest(http.MethodPut, "/api/v1/evals/datasets/id", strings.NewReader(body))
		got, err := decodeDatasetWrite(req, fallbackProjectID)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if got.ProjectID != fallbackProjectID || got.Name != "Updated suite" {
			t.Fatalf("unexpected decoded dataset: %+v", got)
		}
	})

	t.Run("empty project_id without fallback fails validation", func(t *testing.T) {
		t.Parallel()
		body := `{"name":"Missing project"}`
		req := httptest.NewRequest(http.MethodPost, "/api/v1/evals/datasets", strings.NewReader(body))
		_, err := decodeDatasetWrite(req, "")
		prob, ok := errors.AsType[*problem.Problem](err)
		if !ok || prob.Status != http.StatusUnprocessableEntity || prob.Field != "dataset" {
			t.Fatalf("got err %v, want 422 problem on field dataset", err)
		}
	})

	t.Run("invalid json rejected", func(t *testing.T) {
		t.Parallel()
		req := httptest.NewRequest(http.MethodPost, "/api/v1/evals/datasets", strings.NewReader(`{"name":`))
		_, err := decodeDatasetWrite(req, "")
		prob, ok := errors.AsType[*problem.Problem](err)
		if !ok || prob.Status != http.StatusBadRequest || prob.Code != "invalid_json" {
			t.Fatalf("got err %v, want 400 invalid_json problem", err)
		}
	})

	t.Run("validation failure maps to dataset problem", func(t *testing.T) {
		t.Parallel()
		body := `{"project_id":"` + projectID + `","name":"   "}`
		req := httptest.NewRequest(http.MethodPost, "/api/v1/evals/datasets", strings.NewReader(body))
		_, err := decodeDatasetWrite(req, "")
		prob, ok := errors.AsType[*problem.Problem](err)
		if !ok || prob.Status != http.StatusUnprocessableEntity || prob.Field != "dataset" {
			t.Fatalf("got err %v, want 422 problem on field dataset", err)
		}
	})
}

func TestDecodeDatasetItemWrite(t *testing.T) {
	t.Parallel()

	t.Run("valid payload", func(t *testing.T) {
		t.Parallel()
		body := `{"input":"hello","variables":{"topic":"go"},"expected_output":"world","metadata":{"source":"test"}}`
		req := httptest.NewRequest(http.MethodPost, "/api/v1/evals/datasets/id/items", strings.NewReader(body))
		got, err := decodeDatasetItemWrite(req)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if got.Input != "hello" || got.ExpectedOutput != "world" {
			t.Fatalf("unexpected decoded item: %+v", got)
		}
	})

	t.Run("invalid json rejected", func(t *testing.T) {
		t.Parallel()
		body := `{"input":`
		req := httptest.NewRequest(http.MethodPost, "/api/v1/evals/datasets/id/items", strings.NewReader(body))
		_, err := decodeDatasetItemWrite(req)
		prob, ok := errors.AsType[*problem.Problem](err)
		if !ok || prob.Status != http.StatusBadRequest || prob.Code != "invalid_json" {
			t.Fatalf("got err %v, want 400 invalid_json problem", err)
		}
	})

	t.Run("validation failure maps to item problem", func(t *testing.T) {
		t.Parallel()
		oversized := strings.Repeat("a", 65537)
		body := `{"input":"` + oversized + `"}`
		req := httptest.NewRequest(http.MethodPost, "/api/v1/evals/datasets/id/items", strings.NewReader(body))
		_, err := decodeDatasetItemWrite(req)
		prob, ok := errors.AsType[*problem.Problem](err)
		if !ok || prob.Status != http.StatusUnprocessableEntity || prob.Field != "item" {
			t.Fatalf("got err %v, want 422 problem on field item", err)
		}
	})
}

func TestEncodeDatasetItemMaps(t *testing.T) {
	t.Parallel()

	t.Run("nil maps become empty non-nil maps", func(t *testing.T) {
		t.Parallel()
		vars, meta, varsJSON, metaJSON, err := encodeDatasetItemMaps(DatasetItemWrite{})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if vars == nil || meta == nil {
			t.Fatalf("expected non-nil maps, got vars=%v meta=%v", vars, meta)
		}
		if string(varsJSON) != "{}" || string(metaJSON) != "{}" {
			t.Fatalf("got JSON (%q, %q), want (\"{}\", \"{}\")", string(varsJSON), string(metaJSON))
		}
	})

	t.Run("populated maps are marshaled", func(t *testing.T) {
		t.Parallel()
		in := DatasetItemWrite{
			Variables: map[string]json.RawMessage{"k": json.RawMessage(`"v"`)},
			Metadata:  map[string]any{"tag": "smoke"},
		}
		vars, meta, varsJSON, metaJSON, err := encodeDatasetItemMaps(in)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if string(vars["k"]) != `"v"` || meta["tag"] != "smoke" {
			t.Fatalf("unexpected maps: vars=%v meta=%v", vars, meta)
		}
		if string(varsJSON) != `{"k":"v"}` || string(metaJSON) != `{"tag":"smoke"}` {
			t.Fatalf("unexpected JSON: vars=%s meta=%s", varsJSON, metaJSON)
		}
	})

	t.Run("invalid variables json returns variables problem", func(t *testing.T) {
		t.Parallel()
		in := DatasetItemWrite{
			Variables: map[string]json.RawMessage{"bad": json.RawMessage(`{`)},
		}
		_, _, _, _, err := encodeDatasetItemMaps(in)
		prob, ok := errors.AsType[*problem.Problem](err)
		if !ok || prob.Status != http.StatusUnprocessableEntity || prob.Field != "variables" {
			t.Fatalf("got err %v, want 422 problem on field variables", err)
		}
	})

	t.Run("unmarshalable metadata returns metadata problem", func(t *testing.T) {
		t.Parallel()
		in := DatasetItemWrite{
			Metadata: map[string]any{"bad": func() {}},
		}
		_, _, _, _, err := encodeDatasetItemMaps(in)
		prob, ok := errors.AsType[*problem.Problem](err)
		if !ok || prob.Status != http.StatusUnprocessableEntity || prob.Field != "metadata" {
			t.Fatalf("got err %v, want 422 problem on field metadata", err)
		}
	})
}
