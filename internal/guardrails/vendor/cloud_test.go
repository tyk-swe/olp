package vendor_test

import (
	"io"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/tyk-swe/olp/internal/guardrails/vendor"
)

func TestModelArmorTemplateConfiguration(t *testing.T) {
	const endpoint = "https://modelarmor.example"
	const regionalTemplate = "projects/guardrail-project/locations/us-central1/templates/prompt-filter"
	overlongSegment := strings.Repeat("a", 64)

	// Template ID syntax from https://docs.cloud.google.com/model-armor/manage-templates#create-ma-template, checked 2026-11-28.
	for _, tc := range []struct {
		name     string
		template string
		valid    bool
	}{
		{"regional", regionalTemplate, true},
		{"numeric project and multi-region", "projects/123456789012/locations/us/templates/_Prompt_Filter-1", true},
		// Legacy project ID format from https://docs.cloud.google.com/artifact-registry/docs/docker/names#domain, checked 2026-11-28.
		{"domain-scoped project", "projects/example.com:guardrail-project/locations/us/templates/prompt-filter", true},
		{"template ID at limit", "projects/guardrail-project/locations/us/templates/" + strings.Repeat("a", 63), true},
		{"incomplete resource", "projects/guardrail-project/locations/us", false},
		{"wrong collection", "projects/guardrail-project/locations/us/policies/prompt-filter", false},
		{"empty location", "projects/guardrail-project/locations//templates/prompt-filter", false},
		{"extra segment", regionalTemplate + "/settings", false},
		{"space in template ID", "projects/guardrail-project/locations/us/templates/prompt filter", false},
		{"overlong project", "projects/" + overlongSegment + "/locations/us/templates/prompt-filter", false},
		{"overlong project domain label", "projects/" + overlongSegment + ".example:guardrail-project/locations/us/templates/prompt-filter", false},
		{"overlong project domain", "projects/" + strings.Repeat("segment.", 32) + "example:guardrail-project/locations/us/templates/prompt-filter", false},
		{"overlong location", "projects/guardrail-project/locations/" + overlongSegment + "/templates/prompt-filter", false},
		{"overlong template ID", "projects/guardrail-project/locations/us/templates/" + overlongSegment, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := vendor.Parse("model_armor", configuration(endpoint, `"template":`+strconv.Quote(tc.template)))
			if (err == nil) != tc.valid {
				t.Fatalf("Parse template %q returned %v, want valid=%t", tc.template, err, tc.valid)
			}
		})
	}
}

func TestCloudContracts(t *testing.T) {
	for _, tc := range []struct {
		kind                  vendor.Type
		extra, path, response string
	}{
		{"bedrock", `"region":"us-east-1","guardrail":"id","version":"1"`, "/guardrail/id/version/1/apply", `{"action":"GUARDRAIL_INTERVENED"}`},
		{"azure.content_safety", "", "/contentsafety/text:analyze", `{"categoriesAnalysis":[{"category":"Hate","severity":4},{"category":"SelfHarm","severity":0},{"category":"Sexual","severity":0},{"category":"Violence","severity":0}]}`},
		{"azure.prompt_shields", "", "/contentsafety/text:shieldPrompt", `{"userPromptAnalysis":{"attackDetected":true},"documentsAnalysis":[]}`},
		{"model_armor", `"template":"projects/p/locations/us/templates/t"`, "/v1/projects/p/locations/us/templates/t:sanitizeUserPrompt", `{"sanitizationResult":{"filterMatchState":"MATCH_FOUND","invocationResult":"SUCCESS"}}`},
		{"lakera", "", "/v2/guard", `{"flagged":true}`},
		{"presidio", "", "/analyze", `[{"entity_type":"EMAIL_ADDRESS","start":1,"end":4,"score":1}]`},
	} {
		t.Run(string(tc.kind), func(t *testing.T) {
			server := serve(t, func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != tc.path {
					t.Errorf("path %s", r.URL.Path)
				}
				if r.Header.Get("Authorization") == "" && r.Header.Get("Ocp-Apim-Subscription-Key") == "" {
					t.Error("missing credentials")
				}
				raw, _ := io.ReadAll(r.Body)
				if !strings.Contains(string(raw), "éabc") {
					t.Error("missing input")
				}
				_, _ = io.WriteString(w, tc.response)
			})
			decision, err := evaluate(t, server, tc.kind, configuration(server.URL, tc.extra), vendor.Request{Role: vendor.User, Text: "éabc"})
			if err != nil || !decision.Flagged() {
				t.Fatalf("decision=%+v error=%v", decision, err)
			}
			if spans := decision.Spans(); tc.kind == "presidio" && (len(spans) != 1 || spans[0].Start != 2 || spans[0].End != 5) {
				t.Fatalf("Presidio character offsets are not UTF-8 byte offsets: %+v", spans)
			}
		})
	}
}
