package evals

import (
	"encoding/json"
	"strings"
	"sync"
	"testing"

	"github.com/tyk-swe/olp/internal/domain/ids"
)

func TestEvalSchemaRequiresSelfContainedDocument(t *testing.T) {
	for _, schema := range []string{
		`{"$ref":"file:///example-local.json"}`,
		`{"$ref":"../example-local.json"}`,
		`{"properties":{"a":{"$ref":"https://example.invalid/schema"}}}`,
		`{"type":"bogus"}`,
		`{`,
		strings.Repeat(" ", 64<<10) + "{}",
	} {
		cfg := GraderConfig{Name: "schema", Type: GraderJSONSchema, Schema: json.RawMessage(schema)}
		req := CreateRunRequest{DatasetID: ids.New(), PromptID: ids.New(), RevisionID: ids.New(), RouteSlug: "route", Graders: []GraderConfig{cfg}}
		if err := req.ValidateAndNormalize(); err == nil || strings.Contains(err.Error(), "example") {
			t.Errorf("expected sanitized validation error, got %v", err)
		}
		res, ok := compileGraders(req.Graders).evaluate(t.Context(), "route", "", "{}", "", nil)
		if ok || res[0].Passed || res[0].Reason == "" || strings.Contains(res[0].Reason, "example") {
			t.Errorf("unsafe stored grader result: %+v", res)
		}
	}
}

func TestCompiledGraders(t *testing.T) {
	cfg := GraderConfig{Name: "schema", Type: GraderJSONSchema, Schema: json.RawMessage(`{"$defs":{"value":{"type":"number"}},"$ref":"#/$defs/value"}`)}
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	graders := compileGraders([]GraderConfig{cfg, {Name: "fixed", Type: GraderRegex, Pattern: `^\d+$`}, {Name: "varying", Type: GraderRegex}})
	var wg sync.WaitGroup
	for _, expected := range []string{"42", "73", "[", ""} {
		wg.Go(func() {
			results, ok := graders.evaluate(t.Context(), "route", "", "42", expected, nil)
			if ok != (expected == "42") || !results[0].Passed || !results[1].Passed || results[2].Passed != ok {
				t.Errorf("unexpected results for %q: %+v", expected, results)
			}
		})
	}
	wg.Wait()
	results, ok := compileGraders([]GraderConfig{{Name: "invalid", Type: GraderRegex, Pattern: "["}}).evaluate(t.Context(), "", "", "ok", "ok", nil)
	if ok || !strings.HasPrefix(results[0].Reason, "Invalid regex pattern:") {
		t.Fatalf("bad stored regex: %+v", results)
	}
}

func BenchmarkEvalGraders(b *testing.B) {
	configs := []GraderConfig{{Name: "fixed", Type: GraderRegex, Pattern: `^\d+$`}, {Name: "schema", Type: GraderJSONSchema, Schema: json.RawMessage(`{"type":"number"}`)}}
	b.Run("per-item", func(b *testing.B) {
		for b.Loop() {
			compileGraders(configs).evaluate(b.Context(), "", "", "42", "", nil)
		}
	})
	b.Run("precompiled", func(b *testing.B) {
		graders := compileGraders(configs)
		for b.Loop() {
			graders.evaluate(b.Context(), "", "", "42", "", nil)
		}
	})
}
