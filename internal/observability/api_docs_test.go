package observability

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

type openAPIDocument struct {
	Paths      map[string]map[string]openAPIOperation `json:"paths"`
	Components openAPIComponents                      `json:"components"`
}

type openAPIComponents struct {
	Parameters map[string]openAPIParameter `json:"parameters"`
	Schemas    map[string]openAPISchema    `json:"schemas"`
}

type openAPIOperation struct {
	Parameters []openAPIParameter `json:"parameters"`
}

type openAPIParameter struct {
	Ref    string        `json:"$ref"`
	In     string        `json:"in"`
	Name   string        `json:"name"`
	Schema openAPISchema `json:"schema"`
}

type openAPISchema struct {
	Ref        string                   `json:"$ref"`
	Properties map[string]openAPISchema `json:"properties"`
	Required   []string                 `json:"required"`
	Enum       []any                    `json:"enum"`
	AllOf      []openAPISchema          `json:"allOf"`
}

func TestObservabilityAndCacheAPIDocsSync(t *testing.T) {
	t.Parallel()

	root := findRepoRoot(t)
	sharedDoc := loadOpenAPIDocument(t, filepath.Join(root, "management", "openapi", "shared.json"))
	requestsDoc := loadOpenAPIDocument(t, filepath.Join(root, "management", "openapi", "requests.json"))
	cacheDoc := loadOpenAPIDocument(t, filepath.Join(root, "management", "openapi", "cache.json"))

	t.Run("docs/operate/observability.md covers requests, trace waterfall, and session summary OpenAPI contracts", func(t *testing.T) {
		t.Parallel()

		obsDoc := readDocFile(t, filepath.Join(root, "docs", "operate", "observability.md"))

		coveredPaths := []string{
			"/api/v1/requests",
			"/api/v1/requests/{request_id}",
			"/api/v1/traces/{trace_id}",
			"/api/v1/sessions/{session_id}/summary",
		}
		for _, path := range coveredPaths {
			if _, ok := requestsDoc.Paths[path]["get"]; !ok {
				t.Fatalf("expected GET %s in management/openapi/requests.json", path)
			}
		}
		assertDocContainsAll(t, "docs/operate/observability.md", obsDoc, "OpenAPI paths", coveredPaths)

		coveredSchemas := []string{
			"RequestListItem",
			"RequestSummary",
			"TraceResponse",
			"SessionSummaryResponse",
		}
		for _, schemaName := range coveredSchemas {
			if _, ok := requestsDoc.Components.Schemas[schemaName]; !ok {
				t.Fatalf("expected schema %s in management/openapi/requests.json", schemaName)
			}
		}
		assertDocContainsAll(t, "docs/operate/observability.md", obsDoc, "OpenAPI schemas", coveredSchemas)

		traceSchema := requestsDoc.Components.Schemas["TraceResponse"]
		if len(traceSchema.Required) == 0 {
			t.Fatal("expected required fields on TraceResponse schema")
		}
		assertDocContainsAll(t, "docs/operate/observability.md", obsDoc, "TraceResponse required fields", traceSchema.Required)

		sessionSchema := requestsDoc.Components.Schemas["SessionSummaryResponse"]
		if len(sessionSchema.Required) == 0 {
			t.Fatal("expected required fields on SessionSummaryResponse schema")
		}
		assertDocContainsAll(t, "docs/operate/observability.md", obsDoc, "SessionSummaryResponse required fields", sessionSchema.Required)

		listSchema := requestsDoc.Components.Schemas["RequestListItem"]
		if _, ok := listSchema.Properties["trace_id"]; !ok {
			t.Fatal("expected trace_id property on RequestListItem schema")
		}
		detailOnlyFields := extractRequestSummaryExtraFields(requestsDoc.Components.Schemas["RequestSummary"], listSchema)
		if len(detailOnlyFields) == 0 {
			t.Fatal("expected RequestSummary to define detail-only fields omitted from RequestListItem")
		}
		assertDocContainsAll(t, "docs/operate/observability.md", obsDoc, "RequestListItem/RequestSummary split fields", append([]string{"trace_id"}, detailOnlyFields...))

		cacheResultEndpoints := []string{
			"/api/v1/requests",
			"/api/v1/requests/export.csv",
			"/api/v1/sessions/{session_id}/summary",
		}
		var cacheResultValues []string
		for _, path := range cacheResultEndpoints {
			op, ok := requestsDoc.Paths[path]["get"]
			if !ok {
				t.Fatalf("expected GET %s in management/openapi/requests.json", path)
			}
			param, found := findQueryParameter(op, "cache_result", sharedDoc)
			if !found {
				t.Fatalf("expected query parameter cache_result on GET %s", path)
			}
			enumValues := stringEnumValues(param.Schema.Enum)
			if len(enumValues) == 0 {
				t.Fatalf("expected enum values for cache_result on GET %s", path)
			}
			if len(cacheResultValues) == 0 {
				cacheResultValues = enumValues
			}
		}
		assertDocContainsAll(t, "docs/operate/observability.md", obsDoc, "cache_result query filter", append([]string{"cache_result"}, cacheResultValues...))
	})

	t.Run("docs/use/caching.md covers GET /api/v1/cache/statistics filters and CacheStatistics fields", func(t *testing.T) {
		t.Parallel()

		cacheGuide := readDocFile(t, filepath.Join(root, "docs", "use", "caching.md"))

		const statsPath = "/api/v1/cache/statistics"
		op, ok := cacheDoc.Paths[statsPath]["get"]
		if !ok {
			t.Fatalf("expected GET %s in management/openapi/cache.json", statsPath)
		}
		assertDocContainsAll(t, "docs/use/caching.md", cacheGuide, "OpenAPI path", []string{statsPath})

		queryParams := collectQueryParameterNames(t, op, sharedDoc)
		if len(queryParams) == 0 {
			t.Fatalf("expected query parameters on GET %s", statsPath)
		}
		assertDocContainsAll(t, "docs/use/caching.md", cacheGuide, "GET /api/v1/cache/statistics query parameters", queryParams)

		statsSchema, ok := cacheDoc.Components.Schemas["CacheStatistics"]
		if !ok {
			t.Fatal("expected CacheStatistics schema in management/openapi/cache.json")
		}
		if len(statsSchema.Required) == 0 {
			t.Fatal("expected required fields on CacheStatistics schema")
		}
		assertDocContainsAll(t, "docs/use/caching.md", cacheGuide, "CacheStatistics required fields", append([]string{"CacheStatistics"}, statsSchema.Required...))
	})
}

func TestAPIDocSyncHelpers(t *testing.T) {
	t.Parallel()

	sampleDoc := "Use `GET /api/v1/traces/{trace_id}` with `TraceResponse` and `requests_truncated`."

	t.Run("passes when all required tokens are present", func(t *testing.T) {
		missing := findMissingDocTokens(sampleDoc, []string{"/api/v1/traces/{trace_id}", "TraceResponse", "requests_truncated"})
		if len(missing) != 0 {
			t.Fatalf("got missing=%v, want none", missing)
		}
	})

	t.Run("detects removed endpoints, schemas, or fields", func(t *testing.T) {
		missing := findMissingDocTokens(sampleDoc, []string{
			"/api/v1/traces/{trace_id}",
			"/api/v1/sessions/{session_id}/summary",
			"SessionSummaryResponse",
			"hit_rate",
		})
		want := []string{"/api/v1/sessions/{session_id}/summary", "SessionSummaryResponse", "hit_rate"}
		if !slices.Equal(missing, want) {
			t.Fatalf("got missing=%v, want %v", missing, want)
		}
	})
}

func loadOpenAPIDocument(t *testing.T, path string) openAPIDocument {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	var doc openAPIDocument
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("parse %s: %v", path, err)
	}
	return doc
}

func readDocFile(t *testing.T, path string) string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return string(raw)
}

func resolveParameter(param openAPIParameter, shared openAPIDocument) (openAPIParameter, error) {
	if param.Ref == "" {
		return param, nil
	}
	const prefix = "./shared.json#/components/parameters/"
	name, ok := strings.CutPrefix(param.Ref, prefix)
	if !ok {
		return openAPIParameter{}, fmt.Errorf("unsupported parameter $ref %q", param.Ref)
	}
	resolved, exists := shared.Components.Parameters[name]
	if !exists {
		return openAPIParameter{}, fmt.Errorf("shared parameter %q not found", name)
	}
	return resolved, nil
}

func collectQueryParameterNames(t *testing.T, op openAPIOperation, shared openAPIDocument) []string {
	t.Helper()
	var names []string
	for _, raw := range op.Parameters {
		param, err := resolveParameter(raw, shared)
		if err != nil {
			t.Fatalf("resolve parameter: %v", err)
		}
		if param.In == "query" && param.Name != "" {
			names = append(names, param.Name)
		}
	}
	return names
}

func findQueryParameter(op openAPIOperation, name string, shared openAPIDocument) (openAPIParameter, bool) {
	for _, raw := range op.Parameters {
		param, err := resolveParameter(raw, shared)
		if err != nil {
			continue
		}
		if param.In == "query" && param.Name == name {
			return param, true
		}
	}
	return openAPIParameter{}, false
}

func stringEnumValues(values []any) []string {
	out := make([]string, 0, len(values))
	for _, v := range values {
		if s, ok := v.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

func extractRequestSummaryExtraFields(summarySchema, listSchema openAPISchema) []string {
	seen := make(map[string]struct{})
	for _, part := range summarySchema.AllOf {
		for prop := range part.Properties {
			if _, inList := listSchema.Properties[prop]; !inList {
				seen[prop] = struct{}{}
			}
		}
	}
	for prop := range summarySchema.Properties {
		if _, inList := listSchema.Properties[prop]; !inList {
			seen[prop] = struct{}{}
		}
	}
	fields := make([]string, 0, len(seen))
	for field := range seen {
		fields = append(fields, field)
	}
	slices.Sort(fields)
	return fields
}

func findMissingDocTokens(markdown string, tokens []string) []string {
	var missing []string
	for _, token := range tokens {
		if !strings.Contains(markdown, token) {
			missing = append(missing, token)
		}
	}
	return missing
}

func assertDocContainsAll(t *testing.T, docPath, markdown, category string, tokens []string) {
	t.Helper()
	if missing := findMissingDocTokens(markdown, tokens); len(missing) > 0 {
		t.Errorf("%s is missing documented %s: %v", docPath, category, missing)
	}
}
