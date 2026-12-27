package evals

import (
	"context"
	"encoding/json"
	"sync"
	"testing"
	"time"

	"github.com/tyk-swe/olp/internal/domain/agent"
	"github.com/tyk-swe/olp/internal/domain/ids"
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
	results, passed := EvaluateGraders(ctx, graders, "route-1", "", "  hello, world!  ", "Hello, World!", nil)
	if !passed {
		t.Fatalf("expected all deterministic graders to pass, got: %+v", results)
	}
	if len(results) != 3 {
		t.Fatalf("expected 3 grader results, got %d", len(results))
	}

	// JSON schema grader
	schema := json.RawMessage(`{"type":"object","properties":{"answer":{"type":"string"},"confidence":{"type":"number"}},"required":["answer"]}`)
	schemaGraders := []GraderConfig{{Name: "schema", Type: GraderJSONSchema, Schema: schema}}
	resOK, ok := EvaluateGraders(ctx, schemaGraders, "route-1", "", "```json\n{\"answer\":\"yes\",\"confidence\":0.9}\n```", "", nil)
	if !ok {
		t.Fatalf("expected valid JSON schema output to pass, got: %+v", resOK)
	}
	resBad, ok := EvaluateGraders(ctx, schemaGraders, "route-1", "", `{"confidence":0.9}`, "", nil)
	if ok || resBad[0].Passed {
		t.Fatalf("expected missing required field to fail JSON schema grader, got: %+v", resBad)
	}

	// LLM rubric grader
	rubricGraders := []GraderConfig{{Name: "politeness", Type: GraderLLMRubric, Rubric: "Must be polite"}}
	judge := func(_ context.Context, _, _, _ string) (string, error) {
		return `{"pass": true, "score": 0.95, "reason": "Very polite tone."}`, nil
	}
	resRubric, ok := EvaluateGraders(ctx, rubricGraders, "route-1", "hi", "Hello, how can I help?", "", judge)
	if !ok || resRubric[0].Score != 0.95 {
		t.Fatalf("expected rubric grader to pass with score 0.95, got: %+v", resRubric)
	}
}

type fakeExecutor struct {
	costPerCall float64
	replyFunc   func(in ExecutionInput) (ExecutionOutput, error)
}

func (f fakeExecutor) ExecutePrompt(_ context.Context, in ExecutionInput) (ExecutionOutput, error) {
	if f.replyFunc != nil {
		return f.replyFunc(in)
	}
	return ExecutionOutput{Text: "ok", LatencyMS: 25, EstimatedCostUSD: f.costPerCall}, nil
}

func (f fakeExecutor) ExecuteText(_ context.Context, _, _, _, _, _ string) (ExecutionOutput, error) {
	return ExecutionOutput{Text: `{"pass":true,"score":1,"reason":"good"}`, LatencyMS: 10, EstimatedCostUSD: 0.001}, nil
}

type memoryStore struct {
	mu      sync.Mutex
	results []EvalRunResult
	lastRun EvalRun
}

func (m *memoryStore) InsertResult(_ context.Context, res EvalRunResult) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.results = append(m.results, res)
	return nil
}

func (m *memoryStore) UpdateProgress(_ context.Context, run EvalRun) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.lastRun = run
	return nil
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
