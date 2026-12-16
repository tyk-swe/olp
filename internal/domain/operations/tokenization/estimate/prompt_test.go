package estimate

import (
	"fmt"
	"strings"
	"testing"

	"github.com/tyk-swe/olp/internal/domain/protocols/wire"

	"github.com/tyk-swe/olp/internal/domain/protocols/openai"
)

func TestBreakdownReconcilesWithContextInput(t *testing.T) {
	for _, length := range []int{4, 10_000} {
		request := mustParse(t, wire.Chat, fmt.Sprintf(`{
			"model":"fixture",
			"messages":[{"role":"developer","content":"Use the tool."},
				{"role":"user","content":[{"type":"text","text":"What is shown?"},{"type":"image_url","image_url":{"url":"https://example.test/image"}}]},
				{"role":"assistant","tool_calls":[{"id":"call_1","type":"function","function":{"name":"lookup","arguments":"{}"}}]},
				{"role":"tool","tool_call_id":"call_1","content":"A tool result"}],
			"tools":[{"type":"function","function":{"name":"lookup","parameters":{"type":"object","description":%q}}},
				{"type":"function","function":{"name":"search","parameters":{"type":"object","description":%q}}}]
		}`, strings.Repeat("catalog entry ", length), strings.Repeat("query filter ", length)))
		prompt := WalkWithBreakdown(request)
		for _, model := range []string{"gpt-5", "claude", "unknown-model"} {
			counter := ForModel(model, nil)
			result := prompt.Estimate(counter, nil)
			normal := Walk(request).Estimate(counter, nil)
			if result.ContextInput != normal.ContextInput || result.Input != normal.Input || result.Provenance != normal.Provenance {
				t.Fatalf("%s breakdown changed original token estimate: %+v vs %+v", model, result, normal)
			}
			b := result.Breakdown
			if b == nil || b.Instructions <= 0 || b.Conversation <= 0 || b.ToolCallsResults <= 0 ||
				b.Media != ImageTokens || b.ToolSchemas <= 0 || b.Unclassified < 0 ||
				b.Instructions+b.Conversation+b.ToolSchemas+b.ToolCallsResults+b.Media+b.Unclassified != result.ContextInput {
				t.Fatalf("%s categories do not explain %d tokens: %+v", model, result.ContextInput, b)
			}
			if length > 4 && b.ToolSchemas <= result.ContextInput/2 {
				t.Fatalf("%s missed the dominant schemas in a long request: %+v", model, b)
			}
		}
	}
}

func TestCompletionBreakdownShowsLargestPromptNotBatchTotal(t *testing.T) {
	request := mustParse(t, wire.Completions, `{"model":"fixture","prompt":[[1,2],[3,4,5]],"n":2,"max_tokens":10}`)
	result := WalkWithBreakdown(request).Estimate(ForModel("fixture", nil), nil)
	if result.Input != 5 || result.ContextInput != 3 || result.Breakdown == nil || *result.Breakdown != (Breakdown{Conversation: 3}) {
		t.Fatalf("batch breakdown should match the largest prompt: %+v, breakdown %+v", result, result.Breakdown)
	}
}

func mustParse(t testing.TB, family wire.Format, body string) *wire.Request {
	t.Helper()
	request, err := openai.Parse(family, []byte(body))
	if err != nil {
		t.Fatalf("parse %s: %v", body, err)
	}
	return request
}

func TestRepeatedPromptEstimatesHonorCalibration(t *testing.T) {
	t.Parallel()
	request := mustParse(t, wire.Chat, `{"model":"fixture","messages":[{"role":"user","content":"some text"}]}`)
	prompt := Walk(request)
	plain := ForModel("fixture", nil)
	scaled := ForModel("fixture", map[Family]float64{FamilyOther: 2})
	first := prompt.Input(plain)
	got := prompt.Input(scaled)
	if want := Walk(request).Input(scaled); got != want || got == first {
		t.Fatalf("plain %+v, calibrated %+v, want %+v", first, got, want)
	}
}

func TestSchemaTextCompactFastPath(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		raw  string
		want string
	}{
		{"compact-with-in-string-spaces-and-escapes", `{"type":"object","description":"hello \"world\" with spaces\nand tabs"}`, `{"type":"object","description":"hello \"world\" with spaces\nand tabs"}`},
		{"pretty-printed", "{\n  \"type\": \"object\",\n  \"properties\": { \"a\": { \"type\": \"string\" } }\n}", `{"type":"object","properties":{"a":{"type":"string"}}}`},
		{"invalid-json", `{"type":"object",}`, ""},
		{"empty", ``, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := SchemaText([]byte(tc.raw)); got != tc.want {
				t.Fatalf("SchemaText(%q) = %q, want %q", tc.raw, got, tc.want)
			}
		})
	}
}

func TestPreparedBoundsReserveOneRequestAndPriceEachDimension(t *testing.T) {
	t.Parallel()
	counter := ForModel("fixture", nil)
	source := mustParse(t, wire.Completions, `{"model":"route","prompt":[1,2,3,4,5,6],"max_tokens":2}`)
	prepared := mustParse(t, wire.Completions, `{"model":"route","prompt":[1,2],"max_tokens":8}`)
	bounds := PreparedBounds(source, Walk(source).Estimate(counter, nil), Walk(prepared).Estimate(counter, nil))
	if bounds.Reserve != 10 || bounds.Input != 6 || bounds.Reply != 8 {
		t.Fatalf("expected a 10 token hold, priced for up to 6 input and 8 output tokens, got %+v", bounds)
	}
}
