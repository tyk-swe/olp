package protocols

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
)

type reasoningMatrixRow struct {
	name     string
	source   wire.Format
	controls string
	cells    [5]string
}

var reasoningMatrixTargets = []struct {
	family   wire.Format
	provider string
	vendor   string
}{
	{wire.Chat, "openai", "openai"},
	{wire.Responses, "openai", "openai"},
	{wire.Anthropic, "anthropic", "anthropic"},
	{wire.Gemini, "gemini", "gemini"},
	{wire.Bedrock, "bedrock", "amazon-bedrock"},
}

func reasoningEnvelope(source wire.Format, controls string) string {
	suffix := ""
	if controls != "" {
		suffix = "," + controls
	}
	switch source {
	case wire.Chat:
		return `{"model":"route","messages":[{"role":"user","content":"think"}],"max_completion_tokens":4096` + suffix + `}`
	case wire.Responses:
		return `{"model":"route","input":"think","max_output_tokens":4096` + suffix + `}`
	case wire.Anthropic:
		return `{"model":"route","messages":[{"role":"user","content":"think"}],"max_tokens":4096` + suffix + `}`
	case wire.Gemini:
		config := `"maxOutputTokens":4096`
		if controls != "" {
			config += "," + controls
		}
		return `{"contents":[{"role":"user","parts":[{"text":"think"}]}],"generationConfig":{` + config + `}}`
	default:
		panic("unsupported reasoning matrix source")
	}
}

func reasoningControlMatrix() []reasoningMatrixRow {
	var rows []reasoningMatrixRow
	for _, source := range []wire.Format{wire.Chat, wire.Responses, wire.Anthropic, wire.Gemini} {
		rows = append(rows, reasoningMatrixRow{"omitted " + string(source), source, "", [5]string{"-", "-", "-", "-", "-"}})
	}
	sourceLevels := map[wire.Format][]string{
		wire.Chat:      {"minimal", "low", "medium", "high", "xhigh", "max"},
		wire.Responses: {"minimal", "low", "medium", "high", "xhigh", "max"},
		wire.Anthropic: {"low", "medium", "high", "xhigh", "max"},
	}
	for _, source := range []wire.Format{wire.Chat, wire.Responses, wire.Anthropic} {
		for _, level := range sourceLevels[source] {
			rows = append(rows, reasoningMatrixRow{string(source) + " effort " + level, source, effortControls(source, level), levelCells(source, level, true)})
		}
	}
	for _, level := range []string{"minimal", "low", "medium", "high", "xhigh"} {
		for _, spelling := range []string{level, strings.ToUpper(level)} {
			rows = append(rows, reasoningMatrixRow{"gemini effort " + spelling, wire.Gemini, effortControls(wire.Gemini, spelling), levelCells(wire.Gemini, level, true)})
		}
	}
	rows = append(rows,
		reasoningMatrixRow{"chat off", wire.Chat, effortControls(wire.Chat, "none"), levelCells(wire.Chat, "none", false)},
		reasoningMatrixRow{"responses off", wire.Responses, effortControls(wire.Responses, "none"), levelCells(wire.Responses, "none", false)},
		reasoningMatrixRow{"responses summary alone", wire.Responses, `"reasoning":{"summary":"concise"}`, [5]string{"-", "native", "-", `{"thinkingConfig":{"includeThoughts":true}}`, "!reasoning controls"}},
		reasoningMatrixRow{"responses summary with effort", wire.Responses, `"reasoning":{"effort":"high","summary":"detailed"}`, levelCells(wire.Responses, "high", true)},
		reasoningMatrixRow{"anthropic adaptive", wire.Anthropic, `"thinking":{"type":"adaptive"}`, [5]string{"-", `{"reasoning":{"summary":"auto"}}`, "native", `{"thinkingConfig":{"includeThoughts":true}}`, "-"}},
		reasoningMatrixRow{"anthropic disabled", wire.Anthropic, `"thinking":{"type":"disabled"}`, levelCells(wire.Anthropic, "none", false)},
		reasoningMatrixRow{"anthropic display alone", wire.Anthropic, `"thinking":{"type":"adaptive","display":"summarized"}`, [5]string{"-", `{"reasoning":{"summary":"auto"}}`, "native", `{"thinkingConfig":{"includeThoughts":true}}`, "!reasoning controls"}},
		reasoningMatrixRow{"anthropic displayed effort", wire.Anthropic, `"output_config":{"effort":"high"},"thinking":{"type":"adaptive","display":"summarized"}`, levelCells(wire.Anthropic, "high", true)},
		reasoningMatrixRow{"anthropic budget", wire.Anthropic, `"thinking":{"type":"enabled","budget_tokens":2048}`, nativeBudgetCells(wire.Anthropic, 2048, true)},
		reasoningMatrixRow{"anthropic displayed budget", wire.Anthropic, `"thinking":{"type":"enabled","budget_tokens":2048,"display":"summarized"}`, nativeBudgetCells(wire.Anthropic, 2048, true)},
		reasoningMatrixRow{"anthropic level and budget", wire.Anthropic, `"output_config":{"effort":"high"},"thinking":{"type":"enabled","budget_tokens":2048}`, levelCells(wire.Anthropic, "high", true)},
		reasoningMatrixRow{"gemini dynamic budget", wire.Gemini, `"thinkingConfig":{"thinkingBudget":-1}`, noControlCells(wire.Gemini)},
		reasoningMatrixRow{"gemini hidden", wire.Gemini, `"thinkingConfig":{"includeThoughts":false}`, noControlCells(wire.Gemini)},
		reasoningMatrixRow{"gemini visible", wire.Gemini, `"thinkingConfig":{"includeThoughts":true}`, visibleCells(true)},
		reasoningMatrixRow{"gemini hidden effort", wire.Gemini, `"thinkingConfig":{"thinkingLevel":"high","includeThoughts":false}`, levelCells(wire.Gemini, "high", false)},
		reasoningMatrixRow{"gemini visible effort", wire.Gemini, `"thinkingConfig":{"thinkingLevel":"high","includeThoughts":true}`, levelCells(wire.Gemini, "high", true)},
		reasoningMatrixRow{"gemini budget", wire.Gemini, `"thinkingConfig":{"thinkingBudget":2048}`, nativeBudgetCells(wire.Gemini, 2048, true)},
		reasoningMatrixRow{"gemini small exact budget", wire.Gemini, `"thinkingConfig":{"thinkingBudget":128}`, [5]string{"-", `{"reasoning":{"summary":"auto"}}`, `!1024`, "native", "!reasoning controls"}},
		reasoningMatrixRow{"gemini visible budget", wire.Gemini, `"thinkingConfig":{"thinkingBudget":2048,"includeThoughts":true}`, nativeBudgetCells(wire.Gemini, 2048, true)},
		reasoningMatrixRow{"gemini dynamic visible", wire.Gemini, `"thinkingConfig":{"thinkingBudget":-1,"includeThoughts":true}`, visibleCells(true)},
		reasoningMatrixRow{"gemini off suppresses visible", wire.Gemini, `"thinkingConfig":{"thinkingBudget":0,"includeThoughts":true}`, levelCells(wire.Gemini, "none", false)},
	)
	return rows
}

func effortControls(source wire.Format, level string) string {
	switch source {
	case wire.Chat:
		return `"reasoning_effort":"` + level + `"`
	case wire.Responses:
		return `"reasoning":{"effort":"` + level + `"}`
	case wire.Anthropic:
		return `"output_config":{"effort":"` + level + `"},"thinking":{"type":"adaptive"}`
	case wire.Gemini:
		return `"thinkingConfig":{"thinkingLevel":"` + level + `"}`
	default:
		panic("unsupported effort source")
	}
}

func levelCells(source wire.Format, level string, visible bool) [5]string {
	return [5]string{
		levelCell(wire.Chat, source, level, visible),
		levelCell(wire.Responses, source, level, visible),
		levelCell(wire.Anthropic, source, level, visible),
		levelCell(wire.Gemini, source, level, visible),
		`!"` + level + `"`,
	}
}

func levelCell(target, source wire.Format, level string, visible bool) string {
	if target == source {
		return "native"
	}
	if level != "none" && !matrixSupportsLevel(target, level) {
		return `!"` + level + `"`
	}
	visible = visible || source == wire.Chat && level != "none"
	switch target {
	case wire.Chat:
		return `{"reasoning_effort":"` + level + `"}`
	case wire.Responses:
		if visible && level != "none" {
			return `{"reasoning":{"effort":"` + level + `","summary":"auto"}}`
		}
		return `{"reasoning":{"effort":"` + level + `"}}`
	case wire.Anthropic:
		if level == "none" {
			return `{"thinking":{"type":"disabled"}}`
		}
		if visible {
			return `{"output_config":{"effort":"` + level + `"},"thinking":{"type":"adaptive","display":"summarized"}}`
		}
		return `{"output_config":{"effort":"` + level + `"},"thinking":{"type":"adaptive","display":"omitted"}}`
	case wire.Gemini:
		if level == "none" {
			return `{"thinkingConfig":{"thinkingBudget":0}}`
		}
		if visible {
			return `{"thinkingConfig":{"thinkingLevel":"` + strings.ToUpper(level) + `","includeThoughts":true}}`
		}
		return `{"thinkingConfig":{"thinkingLevel":"` + strings.ToUpper(level) + `"}}`
	default:
		panic("unsupported level target")
	}
}

func budgetCells(budget int64, visible bool) [5]string {
	thinking := fmt.Sprintf(`{"type":"enabled","budget_tokens":%d`, budget)
	config := fmt.Sprintf(`{"thinkingBudget":%d`, budget)
	if visible {
		thinking += `,"display":"summarized"`
		config += `,"includeThoughts":true`
	}
	responses := "-"
	if visible {
		responses = `{"reasoning":{"summary":"auto"}}`
	}
	return [5]string{"-", responses, `{"thinking":` + thinking + `}}`, `{"thinkingConfig":` + config + `}}`, "!reasoning controls"}
}

func noControlCells(source wire.Format) [5]string {
	cells := [5]string{"-", "-", "-", "-", "-"}
	for i, target := range reasoningMatrixTargets {
		if target.family == source {
			cells[i] = "native"
		}
	}
	return cells
}

func nativeBudgetCells(source wire.Format, budget int64, visible bool) [5]string {
	cells := budgetCells(budget, visible)
	for i, target := range reasoningMatrixTargets {
		if target.family == source {
			cells[i] = "native"
		}
	}
	return cells
}

func visibleCells(native bool) [5]string {
	cells := [5]string{
		"-",
		`{"reasoning":{"summary":"auto"}}`,
		"-",
		`{"thinkingConfig":{"includeThoughts":true}}`,
		"!reasoning controls",
	}
	if native {
		cells[3] = "native"
	}
	return cells
}

// Level support is frozen from https://developers.openai.com/api/reference/resources/chat/subresources/completions/methods/create,
// https://developers.openai.com/api/reference/resources/responses/methods/create,
// https://platform.claude.com/docs/en/api/messages/create, and
// https://ai.google.dev/api/generate-content, all checked 2026-12-02.
func matrixSupportsLevel(target wire.Format, level string) bool {
	switch target {
	case wire.Chat, wire.Responses:
		return slices.Contains([]string{"none", "minimal", "low", "medium", "high", "xhigh", "max"}, level)
	case wire.Anthropic:
		return slices.Contains([]string{"low", "medium", "high", "xhigh", "max"}, level)
	case wire.Gemini:
		return slices.Contains([]string{"minimal", "low", "medium", "high", "xhigh"}, level)
	default:
		return false
	}
}

func nativeProjection(source wire.Format, controls string) string {
	if controls == "" {
		return `{}`
	}
	return `{` + controls + `}`
}

func projectedReasoning(t *testing.T, encoded []byte, family wire.Format) json.RawMessage {
	t.Helper()
	var root map[string]json.RawMessage
	if err := json.Unmarshal(encoded, &root); err != nil {
		t.Fatalf("encoded request is not an object: %v", err)
	}
	projected := map[string]json.RawMessage{}
	switch family {
	case wire.Chat:
		if value := root["reasoning_effort"]; present(value) {
			projected["reasoning_effort"] = value
		}
	case wire.Responses:
		if value := root["reasoning"]; present(value) {
			projected["reasoning"] = value
		}
	case wire.Anthropic:
		if config := objectMember(t, root["output_config"], "effort"); present(config) {
			projected["output_config"] = raw(map[string]json.RawMessage{"effort": config})
		}
		if value := root["thinking"]; present(value) {
			projected["thinking"] = value
		}
	case wire.Gemini:
		generation := objectValue(t, root["generationConfig"])
		if value := generation["thinkingConfig"]; present(value) {
			projected["thinkingConfig"] = value
		}
	}
	return raw(projected)
}

func objectValue(t *testing.T, value json.RawMessage) map[string]json.RawMessage {
	t.Helper()
	if !present(value) {
		return nil
	}
	var object map[string]json.RawMessage
	if err := json.Unmarshal(value, &object); err != nil {
		t.Fatalf("%s is not an object: %v", value, err)
	}
	return object
}

func objectMember(t *testing.T, value json.RawMessage, key string) json.RawMessage {
	t.Helper()
	return objectValue(t, value)[key]
}

func requireSemanticJSON(t *testing.T, got json.RawMessage, want string) {
	t.Helper()
	var left, right any
	if json.Unmarshal(got, &left) != nil || json.Unmarshal([]byte(want), &right) != nil {
		t.Fatalf("reasoning projection = %s, want %s", got, want)
	}
	if string(raw(left)) != string(raw(right)) {
		t.Fatalf("reasoning projection = %s, want %s", got, want)
	}
}

func TestReasoningControlMatrix(t *testing.T) {
	for _, row := range reasoningControlMatrix() {
		t.Run(row.name, func(t *testing.T) {
			model := ""
			if row.source.Surface() == "gemini" {
				model = "route"
			}
			request, err := Parse(row.source, []byte(reasoningEnvelope(row.source, row.controls)), model)
			if err != nil {
				t.Fatal(err)
			}
			for i, target := range reasoningMatrixTargets {
				t.Run(string(target.family), func(t *testing.T) {
					encoded, _, err := EncodeTarget(request, target.family, target.provider, target.vendor, "native-model", nil)
					want := row.cells[i]
					if strings.HasPrefix(want, "!") {
						if err == nil || !strings.Contains(err.Error(), strings.TrimPrefix(want, "!")) {
							t.Fatalf("error = %v, want text %s", err, strings.TrimPrefix(want, "!"))
						}
						return
					}
					if err != nil {
						t.Fatal(err)
					}
					if want == "-" {
						want = `{}`
					} else if want == "native" {
						want = nativeProjection(row.source, row.controls)
					}
					requireSemanticJSON(t, projectedReasoning(t, encoded, target.family), want)
				})
			}
		})
	}
}

func TestReasoningControlInvalidInput(t *testing.T) {
	for _, test := range []struct {
		name   string
		source wire.Format
		body   string
		want   string
	}{
		{"chat unknown", wire.Chat, `{"model":"route","messages":[{"role":"user","content":"x"}],"reasoning_effort":"extreme"}`, `"extreme"`},
		{"chat nonstring", wire.Chat, `{"model":"route","messages":[{"role":"user","content":"x"}],"reasoning_effort":{"level":"high"}}`, "must be a string"},
		{"responses unknown member", wire.Responses, `{"model":"route","input":"x","reasoning":{"effort":"high","extra":true}}`, "extra"},
		{"responses bad summary", wire.Responses, `{"model":"route","input":"x","reasoning":{"summary":"verbose"}}`, `"verbose"`},
		{"anthropic unknown output config member", wire.Anthropic, `{"model":"route","messages":[{"role":"user","content":"x"}],"max_tokens":4096,"output_config":{"effort":"high","extra":true}}`, "extra"},
		{"anthropic unknown thinking member", wire.Anthropic, `{"model":"route","messages":[{"role":"user","content":"x"}],"max_tokens":4096,"thinking":{"type":"adaptive","extra":true}}`, "extra"},
		{"anthropic bad level", wire.Anthropic, `{"model":"route","messages":[{"role":"user","content":"x"}],"max_tokens":4096,"output_config":{"effort":"minimal"}}`, `"minimal"`},
		{"anthropic fractional budget", wire.Anthropic, `{"model":"route","messages":[{"role":"user","content":"x"}],"max_tokens":4096,"thinking":{"type":"enabled","budget_tokens":1024.5}}`, "budget_tokens"},
		{"anthropic small budget", wire.Anthropic, `{"model":"route","messages":[{"role":"user","content":"x"}],"max_tokens":4096,"thinking":{"type":"enabled","budget_tokens":1023}}`, "1023"},
		{"anthropic unknown thinking", wire.Anthropic, `{"model":"route","messages":[{"role":"user","content":"x"}],"max_tokens":4096,"thinking":{"type":"between_tools"}}`, "thinking.type"},
		{"anthropic disabled with effort", wire.Anthropic, `{"model":"route","messages":[{"role":"user","content":"x"}],"max_tokens":4096,"output_config":{"effort":"high"},"thinking":{"type":"disabled"}}`, "cannot be combined"},
		{"gemini level and budget", wire.Gemini, `{"contents":[{"role":"user","parts":[{"text":"x"}]}],"generationConfig":{"thinkingConfig":{"thinkingLevel":"high","thinkingBudget":2048}}}`, "cannot both be set"},
		{"gemini level with zero budget", wire.Gemini, `{"contents":[{"role":"user","parts":[{"text":"x"}]}],"generationConfig":{"thinkingConfig":{"thinkingLevel":"low","thinkingBudget":0}}}`, "cannot both be set"},
		{"gemini mixed case", wire.Gemini, `{"contents":[{"role":"user","parts":[{"text":"x"}]}],"generationConfig":{"thinkingConfig":{"thinkingLevel":"High"}}}`, `"High"`},
		{"gemini sentinel", wire.Gemini, `{"contents":[{"role":"user","parts":[{"text":"x"}]}],"generationConfig":{"thinkingConfig":{"thinkingLevel":"THINKING_LEVEL_UNSPECIFIED"}}}`, `"THINKING_LEVEL_UNSPECIFIED"`},
		{"gemini unknown thinking member", wire.Gemini, `{"contents":[{"role":"user","parts":[{"text":"x"}]}],"generationConfig":{"thinkingConfig":{"thinkingLevel":"high","extra":true}}}`, "extra"},
		{"gemini fractional budget", wire.Gemini, `{"contents":[{"role":"user","parts":[{"text":"x"}]}],"generationConfig":{"thinkingConfig":{"thinkingBudget":1.5}}}`, "thinkingBudget"},
		{"gemini negative budget", wire.Gemini, `{"contents":[{"role":"user","parts":[{"text":"x"}]}],"generationConfig":{"thinkingConfig":{"thinkingBudget":-2}}}`, "thinkingBudget"},
		{"gemini nonbool visibility", wire.Gemini, `{"contents":[{"role":"user","parts":[{"text":"x"}]}],"generationConfig":{"thinkingConfig":{"includeThoughts":"true"}}}`, "includeThoughts"},
	} {
		t.Run(test.name, func(t *testing.T) {
			target := wire.Chat
			if test.source == wire.Chat {
				target = wire.Anthropic
			}
			_, parseErr := encodeReasoningBody(t, test.source, test.body, target)
			if parseErr == nil || !strings.Contains(parseErr.Error(), test.want) {
				t.Fatalf("error = %v, want text %q", parseErr, test.want)
			}
		})
	}
}

func encodeReasoningBody(t *testing.T, source wire.Format, body string, target wire.Format) ([]byte, error) {
	t.Helper()
	model := ""
	if source.Surface() == "gemini" {
		model = "route"
	}
	request, err := Parse(source, []byte(body), model)
	if err != nil {
		return nil, err
	}
	provider, vendor := target.Surface(), target.Surface()
	if target == wire.Bedrock || target == wire.BedrockCount {
		provider, vendor = "bedrock", "amazon-bedrock"
	}
	encoded, _, err := EncodeTarget(request, target, provider, vendor, "native-model", nil)
	return encoded, err
}

func TestGeminiBudgetLimitsAreRefusedForAnthropic(t *testing.T) {
	for _, test := range []struct {
		name string
		body string
		want string
	}{
		{"below minimum", `{"contents":[{"role":"user","parts":[{"text":"x"}]}],"generationConfig":{"maxOutputTokens":4096,"thinkingConfig":{"thinkingBudget":128}}}`, "1024"},
		{"budget must be below max tokens", `{"contents":[{"role":"user","parts":[{"text":"x"}]}],"generationConfig":{"maxOutputTokens":4096,"thinkingConfig":{"thinkingBudget":4096}}}`, "must be less than max_tokens"},
	} {
		t.Run(test.name, func(t *testing.T) {
			_, err := encodeReasoningBody(t, wire.Gemini, test.body, wire.Anthropic)
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("error = %v, want text %q", err, test.want)
			}
		})
	}
}

func mustEncodeReasoning(t *testing.T, source wire.Format, body string, target wire.Format) []byte {
	t.Helper()
	encoded, err := encodeReasoningBody(t, source, body, target)
	if err != nil {
		t.Fatal(err)
	}
	return encoded
}

func jsonPath(t *testing.T, body []byte, path ...string) json.RawMessage {
	t.Helper()
	current := json.RawMessage(body)
	for _, key := range path {
		current = objectValue(t, current)[key]
		if len(current) == 0 {
			return nil
		}
	}
	return current
}

func TestReasoningPreservesGenerationFieldsAndBedrockDefaults(t *testing.T) {
	body := `{"model":"route","messages":[{"role":"user","content":"think"}],"max_completion_tokens":4096,"reasoning_effort":"high","response_format":{"type":"json_schema","json_schema":{"name":"answer","schema":{"type":"object","properties":{"x":{"type":"string"}}}}}}`
	request, err := Parse(wire.Chat, []byte(body), "")
	if err != nil {
		t.Fatal(err)
	}
	anthropic, _, err := EncodeTarget(request, wire.Anthropic, "anthropic", "anthropic", "native-model", nil)
	if err != nil {
		t.Fatal(err)
	}
	requireSemanticJSON(t, jsonPath(t, anthropic, "output_config", "effort"), `"high"`)
	if len(jsonPath(t, anthropic, "output_config", "format")) == 0 {
		t.Fatalf("structured output format missing from %s", anthropic)
	}
	requireSemanticJSON(t, jsonPath(t, anthropic, "max_tokens"), `4096`)

	defaults := Object{"generationConfig": raw(Object{"temperature": raw(0.25)})}
	gemini, _, err := EncodeTarget(request, wire.Gemini, "gemini", "gemini", "native-model", defaults)
	if err != nil {
		t.Fatal(err)
	}
	requireSemanticJSON(t, jsonPath(t, gemini, "generationConfig", "thinkingConfig", "thinkingLevel"), `"HIGH"`)
	requireSemanticJSON(t, jsonPath(t, gemini, "generationConfig", "maxOutputTokens"), `4096`)
	requireSemanticJSON(t, jsonPath(t, gemini, "generationConfig", "temperature"), `0.25`)
	if len(jsonPath(t, gemini, "generationConfig", "responseSchema")) == 0 && len(jsonPath(t, gemini, "generationConfig", "responseJsonSchema")) == 0 {
		t.Fatalf("structured output schema missing from %s", gemini)
	}

	budgeted, err := Parse(wire.Gemini, []byte(`{"contents":[{"role":"user","parts":[{"text":"think"}]}],"generationConfig":{"maxOutputTokens":4096,"thinkingConfig":{"thinkingBudget":2048}}}`), "route")
	if err != nil {
		t.Fatal(err)
	}
	chatBudget, _, err := EncodeTarget(budgeted, wire.Chat, "openai", "openai", "native-model", nil)
	if err != nil {
		t.Fatal(err)
	}
	requireSemanticJSON(t, jsonPath(t, chatBudget, "max_completion_tokens"), `4096`)
	requireSemanticJSON(t, projectedReasoning(t, chatBudget, wire.Chat), `{}`)

	plain, err := Parse(wire.Gemini, []byte(`{"contents":[{"role":"user","parts":[{"text":"think"}]}],"generationConfig":{"maxOutputTokens":4096}}`), "route")
	if err != nil {
		t.Fatal(err)
	}
	bedrockDefaults := Object{"additionalModelRequestFields": raw(Object{"operator": raw(true)})}
	bedrock, _, err := EncodeTarget(plain, wire.Bedrock, "bedrock", "amazon-bedrock", "native-model", bedrockDefaults)
	if err != nil {
		t.Fatal(err)
	}
	requireSemanticJSON(t, jsonPath(t, bedrock, "additionalModelRequestFields"), `{"operator":true}`)
	requireSemanticJSON(t, projectedReasoning(t, bedrock, wire.Bedrock), `{}`)
}

func TestAnthropicOutputConfigFormatTranslatesWithReasoning(t *testing.T) {
	body := `{"model":"route","messages":[{"role":"user","content":"extract"}],"max_tokens":4096,"output_config":{"effort":"high","format":{"type":"json_schema","schema":{"type":"object","properties":{"x":{"type":"string"}},"required":["x"],"additionalProperties":false}}},"thinking":{"type":"adaptive"}}`
	request, err := Parse(wire.Anthropic, []byte(body), "")
	if err != nil {
		t.Fatal(err)
	}
	schema := `{"type":"object","properties":{"x":{"type":"string"}},"required":["x"],"additionalProperties":false}`

	chat, _, err := EncodeTarget(request, wire.Chat, "openai", "openai", "native-model", nil)
	if err != nil {
		t.Fatal(err)
	}
	requireSemanticJSON(t, jsonPath(t, chat, "reasoning_effort"), `"high"`)
	requireSemanticJSON(t, jsonPath(t, chat, "response_format", "type"), `"json_schema"`)
	requireSemanticJSON(t, jsonPath(t, chat, "response_format", "json_schema", "strict"), `true`)
	requireSemanticJSON(t, jsonPath(t, chat, "response_format", "json_schema", "schema"), schema)

	responses, _, err := EncodeTarget(request, wire.Responses, "openai", "openai", "native-model", nil)
	if err != nil {
		t.Fatal(err)
	}
	requireSemanticJSON(t, jsonPath(t, responses, "reasoning", "effort"), `"high"`)
	requireSemanticJSON(t, jsonPath(t, responses, "text", "format", "type"), `"json_schema"`)
	requireSemanticJSON(t, jsonPath(t, responses, "text", "format", "strict"), `true`)
	requireSemanticJSON(t, jsonPath(t, responses, "text", "format", "schema"), schema)

	gemini, _, err := EncodeTarget(request, wire.Gemini, "gemini", "gemini", "native-model", nil)
	if err != nil {
		t.Fatal(err)
	}
	requireSemanticJSON(t, jsonPath(t, gemini, "generationConfig", "thinkingConfig", "thinkingLevel"), `"HIGH"`)
	translatedSchema := jsonPath(t, gemini, "generationConfig", "responseSchema")
	if len(translatedSchema) == 0 {
		translatedSchema = jsonPath(t, gemini, "generationConfig", "responseJsonSchema")
	}
	requireSemanticJSON(t, translatedSchema, schema)
}

func TestReasoningFeatureReadsDisabledControls(t *testing.T) {
	for _, test := range []struct {
		name   string
		family wire.Format
		model  string
		body   string
	}{
		{"gemini zero budget", wire.Gemini, "route", `{"contents":[{"role":"user","parts":[{"text":"x"}]}],"generationConfig":{"thinkingConfig":{"thinkingBudget":0}}}`},
		{"anthropic disabled", wire.Anthropic, "", `{"model":"route","messages":[{"role":"user","content":"x"}],"max_tokens":4096,"thinking":{"type":"disabled"}}`},
		{"gemini wrapped zero budget", wire.GeminiCount, "route", `{"generateContentRequest":{"contents":[{"role":"user","parts":[{"text":"x"}]}],"generationConfig":{"thinkingConfig":{"thinkingBudget":0}}}}`},
	} {
		t.Run(test.name, func(t *testing.T) {
			request, err := Parse(test.family, []byte(test.body), test.model)
			if err != nil {
				t.Fatal(err)
			}
			if got := RequestFeatures(request).ReasoningEffort; got != "none" {
				t.Fatalf("ReasoningEffort = %q, want none", got)
			}
		})
	}
	wrappedTools, err := Parse(wire.GeminiCount, []byte(`{"generateContentRequest":{"contents":[{"role":"user","parts":[{"text":"x"}]}],"tools":[{"googleSearch":{}}]}}`), "route")
	if err != nil {
		t.Fatal(err)
	}
	if !RequestFeatures(wrappedTools).Tools {
		t.Fatal("wrapped Gemini native tool reported Tools=false")
	}
	anthropicDisabledWithEffort, err := Parse(wire.Anthropic, []byte(`{"model":"route","messages":[{"role":"user","content":"x"}],"max_tokens":4096,"output_config":{"effort":"high"},"thinking":{"type":"disabled"}}`), "")
	if err != nil {
		t.Fatal(err)
	}
	if got := RequestFeatures(anthropicDisabledWithEffort).ReasoningEffort; got != "high" {
		t.Fatalf("ReasoningEffort = %q, want high", got)
	}
	anthropicNative, _, err := EncodeTarget(anthropicDisabledWithEffort, wire.Anthropic, "anthropic", "anthropic", "native-model", nil)
	if err != nil {
		t.Fatal(err)
	}
	requireSemanticJSON(t, jsonPath(t, anthropicNative, "thinking", "type"), `"disabled"`)
	requireSemanticJSON(t, jsonPath(t, anthropicNative, "output_config", "effort"), `"high"`)
}

func TestReasoningReplayHistoryIsProjectedAway(t *testing.T) {
	for _, test := range []struct {
		name   string
		source wire.Format
		target wire.Format
		body   string
	}{
		{"chat", wire.Chat, wire.Anthropic, `{"model":"route","max_completion_tokens":4096,"messages":[{"role":"user","content":"start"},{"role":"assistant","reasoning_content":"private"},{"role":"assistant","content":"","reasoning_content":"private"},{"role":"assistant","content":null,"reasoning_content":"private"},{"role":"assistant","content":"answer","reasoning_content":"private","tool_calls":[{"id":"call-one","type":"function","function":{"name":"lookup","arguments":"{}"}}]},{"role":"tool","tool_call_id":"call-one","content":"result"}]}`},
		{"responses", wire.Responses, wire.Chat, `{"model":"route","input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"start"}]},{"type":"reasoning","summary":[{"type":"summary_text","text":"private"}],"encrypted_content":"opaque"},{"type":"message","role":"assistant","content":[{"type":"output_text","text":"answer"}]},{"type":"function_call","call_id":"call-one","name":"lookup","arguments":"{}"},{"type":"function_call_output","call_id":"call-one","output":"result"}]}`},
		{"anthropic", wire.Anthropic, wire.Chat, `{"model":"route","max_tokens":4096,"messages":[{"role":"user","content":"start"},{"role":"assistant","content":[{"type":"thinking","thinking":"private","signature":"opaque"}]},{"role":"assistant","content":[{"type":"thinking","thinking":"private","signature":"opaque"},{"type":"text","text":"answer"},{"type":"redacted_thinking","data":"opaque"},{"type":"tool_use","id":"call-one","name":"lookup","input":{}}]},{"role":"user","content":[{"type":"tool_result","tool_use_id":"call-one","content":"result"}]}]}`},
		{"gemini", wire.Gemini, wire.Chat, `{"contents":[{"role":"user","parts":[{"text":"start"}]},{"role":"model","parts":[{"thoughtSignature":"opaque"},{"text":"","thoughtSignature":"opaque"},{"text":"private","thought":true},{"text":"answer","thoughtSignature":"opaque"},{"functionCall":{"id":"call-one","name":"lookup","args":{}},"thoughtSignature":"opaque"}]},{"role":"user","parts":[{"functionResponse":{"id":"call-one","name":"lookup","response":{"output":"result"}}}]}]}`},
	} {
		t.Run(test.name, func(t *testing.T) {
			encoded := mustEncodeReasoning(t, test.source, test.body, test.target)
			text := string(encoded)
			if strings.Contains(text, "private") || strings.Contains(text, "opaque") || strings.Contains(text, "reasoning_content") || strings.Contains(text, "encrypted_content") {
				t.Fatalf("private reasoning state leaked in %s", encoded)
			}
			if !strings.Contains(text, "answer") || !strings.Contains(text, "call-one") || !strings.Contains(text, "result") {
				t.Fatalf("ordinary history changed in %s", encoded)
			}
			if test.name == "chat" && strings.Count(text, `"role":"assistant"`) != 1 {
				t.Fatalf("reasoning-only assistant placeholder survived in %s", encoded)
			}
			if test.name == "gemini" && strings.Contains(text, `"text":""`) {
				t.Fatalf("signature-only empty text survived in %s", encoded)
			}
		})
	}

	for _, test := range []struct {
		name   string
		source wire.Format
		body   string
	}{
		{"chat user reasoning", wire.Chat, `{"model":"route","max_completion_tokens":4096,"messages":[{"role":"user","content":"start","reasoning_content":"private"}]}`},
		{"anthropic user thinking", wire.Anthropic, `{"model":"route","max_tokens":4096,"messages":[{"role":"user","content":[{"type":"thinking","thinking":"private"}]}]}`},
		{"gemini user thought", wire.Gemini, `{"contents":[{"role":"user","parts":[{"text":"private","thought":true}]}]}`},
		{"gemini user signature", wire.Gemini, `{"contents":[{"role":"user","parts":[{"text":"answer","thoughtSignature":"opaque"}]}]}`},
		{"gemini ordinary signature part unknown member", wire.Gemini, `{"contents":[{"role":"user","parts":[{"text":"start"}]},{"role":"model","parts":[{"text":"answer","thoughtSignature":"opaque","extra":true}]}]}`},
	} {
		t.Run(test.name+" is refused", func(t *testing.T) {
			target := wire.Chat
			if test.source == wire.Chat {
				target = wire.Anthropic
			}
			_, err := encodeReasoningBody(t, test.source, test.body, target)
			if err == nil {
				t.Fatal("invalid reasoning history translated")
			}
			if test.name == "chat user reasoning" && !strings.Contains(err.Error(), "reasoning_content") {
				t.Fatalf("error = %v, want reasoning_content named", err)
			}
		})
	}
}

func TestReasoningCountsAndOperationAliases(t *testing.T) {
	anthropicCount := `{"model":"route","messages":[{"role":"user","content":"x"}],"output_config":{"effort":"high"},"thinking":{"type":"adaptive"}}`
	inputTokens := mustEncodeReasoning(t, wire.AnthropicCount, anthropicCount, wire.InputTokens)
	requireSemanticJSON(t, jsonPath(t, inputTokens, "reasoning"), `{"effort":"high"}`)

	inputHigh := `{"model":"route","input":"x","reasoning":{"effort":"high"}}`
	anthropicCounted := mustEncodeReasoning(t, wire.InputTokens, inputHigh, wire.AnthropicCount)
	requireSemanticJSON(t, jsonPath(t, anthropicCounted, "output_config", "effort"), `"high"`)
	requireSemanticJSON(t, jsonPath(t, anthropicCounted, "thinking"), `{"type":"adaptive"}`)

	inputMax := `{"model":"route","input":"x","reasoning":{"effort":"max"}}`
	geminiMaxCount := mustEncodeReasoning(t, wire.InputTokens, inputMax, wire.GeminiCount)
	if len(jsonPath(t, geminiMaxCount, "generationConfig")) != 0 || len(jsonPath(t, geminiMaxCount, "generateContentRequest", "generationConfig")) != 0 {
		t.Fatalf("Gemini count gained generationConfig %s", geminiMaxCount)
	}

	anthropicFormatCount := `{"model":"route","messages":[{"role":"user","content":"x"}],"output_config":{"format":{"type":"json_schema","schema":{"type":"object","properties":{"x":{"type":"string"}},"required":["x"],"additionalProperties":false}}}}`
	if _, err := encodeReasoningBody(t, wire.AnthropicCount, anthropicFormatCount, wire.BedrockCount); err == nil || !strings.Contains(err.Error(), "response_format") {
		t.Fatalf("Bedrock count error = %v, want response_format refusal", err)
	}
	inputTextFormat := `{"model":"route","input":"x","text":{"format":{"type":"text"}}}`
	bedrockTextCount := mustEncodeReasoning(t, wire.InputTokens, inputTextFormat, wire.BedrockCount)
	if len(jsonPath(t, bedrockTextCount, "input", "converse", "outputConfig")) != 0 {
		t.Fatalf("Bedrock count gained outputConfig %s", bedrockTextCount)
	}

	geminiCount := mustEncodeReasoning(t, wire.AnthropicCount, anthropicCount, wire.GeminiCount)
	if len(jsonPath(t, geminiCount, "generationConfig")) != 0 {
		t.Fatalf("Gemini count gained generationConfig %s", geminiCount)
	}
	if _, err := encodeReasoningBody(t, wire.AnthropicCount, anthropicCount, wire.BedrockCount); err == nil || !strings.Contains(err.Error(), `"high"`) {
		t.Fatalf("Bedrock count error = %v, want named effort", err)
	}

	chat := mustEncodeReasoning(t, wire.GeminiStream, `{"contents":[{"role":"user","parts":[{"text":"x"}]}],"generationConfig":{"thinkingConfig":{"thinkingLevel":"high"}}}`, wire.Chat)
	requireSemanticJSON(t, jsonPath(t, chat, "reasoning_effort"), `"high"`)

	counted := mustEncodeReasoning(t, wire.GeminiCount, `{"contents":[{"role":"user","parts":[{"text":"x"}]}],"generationConfig":{"thinkingConfig":{"thinkingLevel":"high"}}}`, wire.InputTokens)
	requireSemanticJSON(t, jsonPath(t, counted, "reasoning"), `{"effort":"high"}`)

	normalized := mustEncodeReasoning(t, wire.InputTokens, "{\n  \"model\": \"route\", \"input\": \"x\", \"reasoning\": {\"effort\": \"high\"}\n}", wire.InputTokens)
	requireSemanticJSON(t, jsonPath(t, normalized, "reasoning"), `{"effort":"high"}`)
}

func TestReasoningParameterNames(t *testing.T) {
	for _, test := range []struct {
		name   string
		source wire.Format
		body   string
		want   []string
	}{
		{"chat implied visibility stays unnamed", wire.Chat, `{"model":"route","messages":[{"role":"user","content":"x"}],"reasoning_effort":"high"}`, []string{"reasoning_effort"}},
		{"gemini explicit visibility", wire.Gemini, `{"contents":[{"role":"user","parts":[{"text":"x"}]}],"generationConfig":{"thinkingConfig":{"thinkingLevel":"high","includeThoughts":true}}}`, []string{"reasoning_effort", "reasoning_visible"}},
		{"budget", wire.Anthropic, `{"model":"route","messages":[{"role":"user","content":"x"}],"max_tokens":4096,"thinking":{"type":"enabled","budget_tokens":2048}}`, []string{"reasoning_budget"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			model := ""
			if test.source.Surface() == "gemini" {
				model = "route"
			}
			request, err := Parse(test.source, []byte(test.body), model)
			if err != nil {
				t.Fatal(err)
			}
			names := ParameterNames(request)
			for _, want := range test.want {
				if !slices.Contains(names, want) {
					t.Fatalf("%v lacks %s", names, want)
				}
			}
			if test.name == "chat implied visibility stays unnamed" && slices.Contains(names, "reasoning_visible") {
				t.Fatalf("chat implied visibility became a policy control %v", names)
			}
		})
	}
}

func TestDefaultSummaryKeepsOperatorEffortAndExplicitOff(t *testing.T) {
	t.Parallel()
	req, err := Parse(wire.Chat, []byte(reasoningEnvelope(wire.Chat, "")), "")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name                     string
		family                   wire.Format
		provider, defaults, want string
	}{
		{"responses", wire.Responses, "openai", `{"reasoning":{"effort":"low"}}`, `{"reasoning":{"effort":"low","summary":"auto"}}`},
		{"responses disabled", wire.Responses, "openai", `{"reasoning":{"effort":"none"}}`, `{"reasoning":{"effort":"none"}}`},
		{"messages", wire.Anthropic, "anthropic", `{"thinking":{"type":"adaptive"}}`, `{"thinking":{"type":"adaptive","display":"summarized"}}`},
		{"messages absent", wire.Anthropic, "anthropic", `{}`, `{}`},
		{"gemini", wire.Gemini, "gemini", `{"generationConfig":{"thinkingConfig":{"thinkingLevel":"LOW"}}}`, `{"thinkingConfig":{"thinkingLevel":"LOW","includeThoughts":true}}`},
		{"gemini disabled", wire.Gemini, "gemini", `{"generationConfig":{"thinkingConfig":{"thinkingBudget":0}}}`, `{"thinkingConfig":{"thinkingBudget":0}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			defaults, err := object([]byte(tc.defaults))
			if err != nil {
				t.Fatal(err)
			}
			prepared, _, err := PrepareTargetWithPolicy(req, tc.family, tc.provider, tc.provider, "backend", defaults, false, ReasoningPolicy{DefaultSummary: true})
			if err != nil {
				t.Fatal(err)
			}
			requireSemanticJSON(t, projectedReasoning(t, prepared.Document().Bytes(), tc.family), tc.want)
		})
	}
}
