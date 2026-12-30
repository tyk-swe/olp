package vendor_test

import (
	"io"
	"net/http"
	"reflect"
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

func TestBedrockAssessments(t *testing.T) {
	const (
		extra = `"region":"us-east-1","guardrail":"id","version":"1"`
		input = "email alice@example.com"
	)
	overlong := strings.Repeat("a", 4097)

	for _, tc := range []struct {
		name        string
		text        string
		response    string
		wantFlagged bool
		wantSpans   []vendor.Span
		wantErr     bool
	}{
		{
			name:        "none",
			text:        input,
			response:    `{"action":"NONE"}`,
			wantFlagged: false,
		},
		{
			name:        "missing assessments with output fails closed",
			text:        input,
			response:    `{"action":"GUARDRAIL_INTERVENED","outputs":[{"text":"Sorry, the model cannot answer this question."}]}`,
			wantFlagged: true,
		},
		{
			name:        "empty assessments with output fails closed",
			text:        input,
			response:    `{"action":"GUARDRAIL_INTERVENED","outputs":[{"text":"Sorry, the model cannot answer this question."}],"assessments":[]}`,
			wantFlagged: true,
		},
		{
			name:        "content policy blocked refusal",
			text:        input,
			response:    `{"action":"GUARDRAIL_INTERVENED","outputs":[{"text":"Blocked by content policy."}],"assessments":[{"contentPolicy":{"filters":[{"action":"BLOCKED","detected":true}]}}]}`,
			wantFlagged: true,
		},
		{
			name:        "topic policy blocked refusal",
			text:        input,
			response:    `{"action":"GUARDRAIL_INTERVENED","outputs":[{"text":"Blocked by topic policy."}],"assessments":[{"topicPolicy":{"topics":[{"action":"BLOCKED"}]}}]}`,
			wantFlagged: true,
		},
		{
			name:        "word policy custom word blocked refusal",
			text:        input,
			response:    `{"action":"GUARDRAIL_INTERVENED","outputs":[{"text":"Blocked by word policy."}],"assessments":[{"wordPolicy":{"customWords":[{"action":"BLOCKED","detected":true}]}}]}`,
			wantFlagged: true,
		},
		{
			name:        "word policy managed word blocked refusal",
			text:        input,
			response:    `{"action":"GUARDRAIL_INTERVENED","outputs":[{"text":"Blocked by managed word policy."}],"assessments":[{"wordPolicy":{"managedWordLists":[{"action":"BLOCKED","detected":true}]}}]}`,
			wantFlagged: true,
		},
		{
			name:        "contextual grounding policy blocked refusal",
			text:        input,
			response:    `{"action":"GUARDRAIL_INTERVENED","outputs":[{"text":"Blocked by grounding policy."}],"assessments":[{"contextualGroundingPolicy":{"filters":[{"action":"BLOCKED","detected":true}]}}]}`,
			wantFlagged: true,
		},
		{
			name:        "sensitive information policy blocked refusal",
			text:        input,
			response:    `{"action":"GUARDRAIL_INTERVENED","outputs":[{"text":"Blocked by PII policy."}],"assessments":[{"sensitiveInformationPolicy":{"piiEntities":[{"action":"BLOCKED","detected":true}]}}]}`,
			wantFlagged: true,
		},
		{
			name:        "automated reasoning findings fail closed",
			text:        input,
			response:    `{"action":"GUARDRAIL_INTERVENED","outputs":[{"text":"Blocked by reasoning policy."}],"assessments":[{"automatedReasoningPolicy":{"findings":[{"invalid":{}}]}}]}`,
			wantFlagged: true,
		},
		{
			name:        "anonymized PII entity emits replacement span",
			text:        input,
			response:    `{"action":"GUARDRAIL_INTERVENED","outputs":[{"text":"email {EMAIL}"}],"assessments":[{"sensitiveInformationPolicy":{"piiEntities":[{"action":"ANONYMIZED","detected":true}]}}]}`,
			wantFlagged: true,
			wantSpans:   []vendor.Span{{Start: 0, End: len(input), Replacement: "email {EMAIL}"}},
		},
		{
			name:        "anonymized regex with omitted detected emits replacement span",
			text:        input,
			response:    `{"action":"GUARDRAIL_INTERVENED","outputs":[{"text":"email [REDACTED]"}],"assessments":[{"sensitiveInformationPolicy":{"regexes":[{"action":"ANONYMIZED"}]}}]}`,
			wantFlagged: true,
			wantSpans:   []vendor.Span{{Start: 0, End: len(input), Replacement: "email [REDACTED]"}},
		},
		{
			name:        "anonymized with inactive blocked filter emits replacement span",
			text:        input,
			response:    `{"action":"GUARDRAIL_INTERVENED","outputs":[{"text":"email {EMAIL}"}],"assessments":[{"contentPolicy":{"filters":[{"action":"BLOCKED","detected":false}]},"sensitiveInformationPolicy":{"piiEntities":[{"action":"ANONYMIZED","detected":true}]}}]}`,
			wantFlagged: true,
			wantSpans:   []vendor.Span{{Start: 0, End: len(input), Replacement: "email {EMAIL}"}},
		},
		{
			name:        "inactive anonymized filter only fails closed",
			text:        input,
			response:    `{"action":"GUARDRAIL_INTERVENED","outputs":[{"text":"email {EMAIL}"}],"assessments":[{"sensitiveInformationPolicy":{"piiEntities":[{"action":"ANONYMIZED","detected":false}]}}]}`,
			wantFlagged: true,
		},
		{
			name:        "mixed blocked and anonymized in same assessment fails closed",
			text:        input,
			response:    `{"action":"GUARDRAIL_INTERVENED","outputs":[{"text":"Blocked."}],"assessments":[{"contentPolicy":{"filters":[{"action":"BLOCKED","detected":true}]},"sensitiveInformationPolicy":{"piiEntities":[{"action":"ANONYMIZED","detected":true}]}}]}`,
			wantFlagged: true,
		},
		{
			name:        "mixed blocked and anonymized across assessments fails closed",
			text:        input,
			response:    `{"action":"GUARDRAIL_INTERVENED","outputs":[{"text":"Blocked."}],"assessments":[{"sensitiveInformationPolicy":{"piiEntities":[{"action":"ANONYMIZED","detected":true}]}},{"sensitiveInformationPolicy":{"regexes":[{"action":"BLOCKED","detected":true}]}}]}`,
			wantFlagged: true,
		},
		{
			name:        "mixed anonymized and automated reasoning findings fails closed",
			text:        input,
			response:    `{"action":"GUARDRAIL_INTERVENED","outputs":[{"text":"Blocked."}],"assessments":[{"sensitiveInformationPolicy":{"piiEntities":[{"action":"ANONYMIZED","detected":true}]},"automatedReasoningPolicy":{"findings":[{"invalid":{}}]}}]}`,
			wantFlagged: true,
		},
		{
			name:        "anonymized unchanged output drops no-op span",
			text:        input,
			response:    `{"action":"GUARDRAIL_INTERVENED","outputs":[{"text":` + strconv.Quote(input) + `}],"assessments":[{"sensitiveInformationPolicy":{"piiEntities":[{"action":"ANONYMIZED","detected":true}]}}]}`,
			wantFlagged: true,
		},
		{
			name:     "anonymized overlong output fails as unavailable",
			text:     input,
			response: `{"action":"GUARDRAIL_INTERVENED","outputs":[{"text":` + strconv.Quote(overlong) + `}],"assessments":[{"sensitiveInformationPolicy":{"piiEntities":[{"action":"ANONYMIZED","detected":true}]}}]}`,
			wantErr:  true,
		},
		{
			name:        "empty input with anonymized assessment flags without error",
			text:        "",
			response:    `{"action":"GUARDRAIL_INTERVENED","outputs":[{"text":"{EMAIL}"}],"assessments":[{"sensitiveInformationPolicy":{"piiEntities":[{"action":"ANONYMIZED","detected":true}]}}]}`,
			wantFlagged: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := serve(t, reply(tc.response))
			decision, err := evaluate(t, server, "bedrock", configuration(server.URL, extra), vendor.Request{Role: vendor.User, Text: tc.text})
			if tc.wantErr {
				if err == nil {
					t.Fatalf("expected error, got decision=%+v spans=%+v", decision, decision.Spans())
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if decision.Flagged() != tc.wantFlagged {
				t.Fatalf("flagged=%t, want %t (decision=%+v)", decision.Flagged(), tc.wantFlagged, decision)
			}
			if tc.wantFlagged && !reflect.DeepEqual(decision.Categories(), []string{"vendor.bedrock"}) {
				t.Fatalf("categories=%+v, want [vendor.bedrock]", decision.Categories())
			}
			if !reflect.DeepEqual(decision.Spans(), tc.wantSpans) {
				t.Fatalf("spans=%+v, want %+v", decision.Spans(), tc.wantSpans)
			}
		})
	}
}
