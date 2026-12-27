package observability

import (
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/tyk-swe/olp/management"
)

type openAPIDocument struct {
	Paths map[string]struct {
		Get *struct {
			Parameters []openAPIParameter `json:"parameters"`
		} `json:"get"`
	} `json:"paths"`
	Components struct {
		Parameters map[string]openAPIParameter `json:"parameters"`
		Schemas    map[string]openAPISchema    `json:"schemas"`
	} `json:"components"`
}

type openAPIParameter struct {
	Ref    string `json:"$ref"`
	In     string `json:"in"`
	Name   string `json:"name"`
	Schema struct {
		Enum []any `json:"enum"`
	} `json:"schema"`
}

type openAPISchema struct {
	Properties map[string]json.RawMessage `json:"properties"`
	Required   []string                   `json:"required"`
	AllOf      []openAPISchema            `json:"allOf"`
}

func (doc *openAPIDocument) queryParameters(t *testing.T, path string) map[string]openAPIParameter {
	t.Helper()
	op := doc.Paths[path].Get
	if op == nil {
		t.Fatalf("missing GET %s in the management API", path)
	}
	params := make(map[string]openAPIParameter)
	for _, param := range op.Parameters {
		if param.Ref != "" {
			name := strings.TrimPrefix(param.Ref, "#/components/parameters/")
			resolved, ok := doc.Components.Parameters[name]
			if !ok {
				t.Fatalf("unresolved parameter %q on GET %s", param.Ref, path)
			}
			param = resolved
		}
		if param.In == "query" {
			params[param.Name] = param
		}
	}
	return params
}

func TestObservabilityAndCacheAPIDocsSync(t *testing.T) {
	t.Parallel()
	var doc openAPIDocument
	if err := json.Unmarshal(management.Document, &doc); err != nil {
		t.Fatal(err)
	}
	root := findRepoRoot(t)
	schemas := doc.Components.Schemas

	t.Run("request history, trace waterfall and session summary", func(t *testing.T) {
		guide := readAPIGuide(t, root, "docs/operate/observability.md")
		for _, path := range []string{
			"/api/v1/requests",
			"/api/v1/requests/export.csv",
			"/api/v1/requests/export.jsonl",
			"/api/v1/sessions/{session_id}/summary",
		} {
			params := doc.queryParameters(t, path)
			guide.require(t, path, "cache_result")
			values := params["cache_result"].Schema.Enum
			if len(values) == 0 {
				t.Fatalf("missing cache_result values on GET %s", path)
			}
			for _, value := range values {
				name, ok := value.(string)
				if !ok {
					t.Fatalf("invalid cache_result value %v on GET %s", value, path)
				}
				guide.require(t, name)
			}
			if path == "/api/v1/sessions/{session_id}/summary" {
				guide.require(t, slices.Sorted(maps.Keys(params))...)
			}
		}
		for _, path := range []string{"/api/v1/requests/{request_id}", "/api/v1/traces/{trace_id}"} {
			if doc.Paths[path].Get == nil {
				t.Fatalf("missing GET %s in the management API", path)
			}
			guide.require(t, path)
		}
		for _, name := range []string{"TraceResponse", "SessionSummaryResponse"} {
			guide.requireSchema(t, name, schemas[name])
		}

		list := schemas["RequestListItem"]
		if _, ok := list.Properties["trace_id"]; !ok {
			t.Fatal("missing trace_id on RequestListItem")
		}
		guide.require(t, "RequestListItem", "RequestSummary", "trace_id")
		summary := schemas["RequestSummary"]
		var detailFields []string
		for _, part := range append([]openAPISchema{summary}, summary.AllOf...) {
			for field := range part.Properties {
				if _, inList := list.Properties[field]; !inList {
					detailFields = append(detailFields, field)
				}
			}
		}
		if len(detailFields) == 0 {
			t.Fatal("missing detail-only fields on RequestSummary")
		}
		guide.require(t, detailFields...)
	})

	t.Run("cache statistics", func(t *testing.T) {
		guide := readAPIGuide(t, root, "docs/use/caching.md")
		const path = "/api/v1/cache/statistics"
		params := doc.queryParameters(t, path)
		if len(params) == 0 {
			t.Fatalf("missing query parameters on GET %s", path)
		}
		guide.require(t, path)
		guide.require(t, slices.Sorted(maps.Keys(params))...)
		guide.requireSchema(t, "CacheStatistics", schemas["CacheStatistics"])
	})
}

type apiGuide struct {
	path  string
	terms map[string]bool
}

func readAPIGuide(t *testing.T, root, path string) apiGuide {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(root, path))
	if err != nil {
		t.Fatal(err)
	}
	// Match whole identifiers so, for example, "semantic-hit" cannot satisfy "hit".
	terms := make(map[string]bool)
	for _, term := range regexp.MustCompile(`[[:alnum:]_/{}.-]+`).FindAllString(string(raw), -1) {
		terms[strings.TrimSuffix(term, ".")] = true
	}
	return apiGuide{path, terms}
}

func (guide apiGuide) require(t *testing.T, terms ...string) {
	t.Helper()
	for _, term := range terms {
		if !guide.terms[term] {
			t.Errorf("%s should document %q", guide.path, term)
		}
	}
}

func (guide apiGuide) requireSchema(t *testing.T, name string, schema openAPISchema) {
	t.Helper()
	if len(schema.Required) == 0 {
		t.Fatalf("missing required fields on %s", name)
	}
	guide.require(t, name)
	guide.require(t, schema.Required...)
}
