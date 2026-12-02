package protocols

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
)

func TestChatImageDetailSurvivesResponsesTranslation(t *testing.T) {
	for _, detail := range []string{"low", "high", "original", "auto", ""} {
		t.Run(detail, func(t *testing.T) {
			image := Object{"url": raw("https://example.test/image.png")}
			if detail != "" {
				image["detail"] = raw(detail)
			}
			body := raw(Object{"model": raw("route"), "messages": raw([]Object{{"role": raw("user"), "content": raw([]Object{{"type": raw("image_url"), "image_url": raw(image)}})}})})
			request, err := Parse(wire.Chat, body, "")
			if err != nil {
				t.Fatal(err)
			}
			encoded, _, err := EncodeTarget(request, wire.Responses, "openai", "openai", "native-model", nil)
			if err != nil {
				t.Fatal(err)
			}
			var target struct {
				Input []struct {
					Content []struct {
						Type     string
						ImageURL string `json:"image_url"`
						Detail   json.RawMessage
					}
				}
			}
			if err := json.Unmarshal(encoded, &target); err != nil {
				t.Fatal(err)
			}
			if len(target.Input) != 1 || len(target.Input[0].Content) != 1 {
				t.Fatalf("image input changed %s", encoded)
			}
			part := target.Input[0].Content[0]
			if part.Type != "input_image" || part.ImageURL != str(image["url"]) {
				t.Fatalf("image input changed %s", encoded)
			}
			if detail == "" {
				if len(part.Detail) != 0 {
					t.Fatalf("absent image detail replaced %s", encoded)
				}
				return
			}
			if str(part.Detail) != detail {
				t.Fatalf("image detail %q lost in %s", detail, encoded)
			}
		})
	}
}

func TestTranslationRefusesUnsupportedMediaAtSourcePart(t *testing.T) {
	const geminiStart = `{"generationConfig":{"maxOutputTokens":16},"contents":[{"parts":[`
	const geminiEnd = `]}]}`
	const toolImage = `{"model":"route","max_tokens":16,"messages":[{"role":"user","content":[{"type":"tool_result","tool_use_id":"call","content":[{"type":"text","text":"preview"},{"type":"image","source":{"type":"base64","media_type":"image/png","data":"eA=="}}]}]}]}`
	const systemImage = `{"model":"route","max_tokens":16,"messages":[{"role":"system","content":[{"type":"image_url","image_url":{"url":"https://example.test/image.png"}}]},{"role":"user","content":"hello"}]}`
	for _, tc := range []struct {
		source, target   wire.Format
		body, kind, path string
	}{
		{wire.Gemini, wire.Anthropic, geminiStart + `{"inlineData":{"mimeType":"audio/wav","data":"eA=="}}` + geminiEnd, "audio", "/contents/0/parts/0"},
		{wire.Gemini, wire.Chat, geminiStart + `{"inlineData":{"mimeType":"application/pdf","data":"eA=="}}` + geminiEnd, "document", "/contents/0/parts/0"},
		{wire.Gemini, wire.Chat, geminiStart + `{"fileData":{"mimeType":"video/mp4","fileUri":"https://generativelanguage.googleapis.com/v1beta/files/private"}}` + geminiEnd, "video", "/contents/0/parts/0"},
		{wire.Anthropic, wire.Chat, toolImage, "image", "/messages/0/content/0/content/1"},
		{wire.Anthropic, wire.Responses, toolImage, "image", "/messages/0/content/0/content/1"},
		{wire.Chat, wire.Anthropic, systemImage, "image", "/messages/0/content/0"},
		{wire.Anthropic, wire.Chat, `{"model":"route","max_tokens":16,"messages":[{"role":"user","content":[{"type":"document","source":{"type":"base64","media_type":"application/pdf","data":"eA=="}}]}]}`, "document", "/messages/0/content/0"},
	} {
		t.Run(string(tc.source)+"_"+tc.kind+"_to_"+string(tc.target), func(t *testing.T) {
			request, err := Parse(tc.source, []byte(tc.body), "route")
			if err != nil {
				t.Fatal(err)
			}
			vendor := tc.target.Surface()
			encoded, _, err := EncodeTarget(request, tc.target, vendor, vendor, "model", nil)
			var refusal *wire.RequestError
			if !errors.As(err, &refusal) || refusal.Code != "unsupported_parameter" || refusal.Param != tc.path || !strings.Contains(refusal.Message, tc.kind) {
				t.Fatalf("want refusal for %s at %s, got %s %#v", tc.kind, tc.path, encoded, err)
			}
		})
	}
}

// Gemini's own schema dialect spells types in capitals, and the Google SDKs
// emit it for a function's parameters. A provider that reads JSON Schema needs
// the standard names, and nothing else in the schema may change, the order of
// its members included: a structured output follows the order of the properties.
func TestGeminiSchemaTypesBecomeJSONSchemaTypes(t *testing.T) {
	const capitals = `{"type":"OBJECT","properties":{"title":{"type":"STRING"},"type":{"type":"STRING","enum":["OBJECT","ARRAY"]},` +
		`"tags":{"type":"ARRAY","items":{"type":"STRING"},"minItems":1},` +
		`"pair":{"type":"ARRAY","items":[{"type":"STRING"},{"type":"INTEGER"}]},` +
		`"count":{"type":"INTEGER","minimum":9007199254740993,"maximum":1.50},` +
		`"either":{"anyOf":[{"type":"STRING"},{"type":"NULL"}]},` +
		`"ref":{"oneOf":[{"type":"BOOLEAN"},{"type":"NUMBER"}],"not":{"type":"NULL"}},` +
		`"open":{"type":"OBJECT","additionalProperties":{"type":"STRING"},"patternProperties":{"^x":{"type":"INTEGER"}}},` +
		`"note":{"type":"STRING","description":"a <b> & c \u00e9 \"q\"","default":null,"nullable":true}},` +
		`"$defs":{"leaf":{"type":"STRING"}},"definitions":{"leaf":{"type":"ARRAY","prefixItems":[{"type":"INTEGER"}]}},` +
		`"required":["title","tags"],"additionalProperties":false}`
	const standard = `{"type":"object","properties":{"title":{"type":"string"},"type":{"type":"string","enum":["OBJECT","ARRAY"]},` +
		`"tags":{"type":"array","items":{"type":"string"},"minItems":1},` +
		`"pair":{"type":"array","items":[{"type":"string"},{"type":"integer"}]},` +
		`"count":{"type":"integer","minimum":9007199254740993,"maximum":1.50},` +
		`"either":{"anyOf":[{"type":"string"},{"type":"null"}]},` +
		`"ref":{"oneOf":[{"type":"boolean"},{"type":"number"}],"not":{"type":"null"}},` +
		`"open":{"type":"object","additionalProperties":{"type":"string"},"patternProperties":{"^x":{"type":"integer"}}},` +
		`"note":{"type":"string","description":"a <b> & c \u00e9 \"q\"","default":null,"nullable":true}},` +
		`"$defs":{"leaf":{"type":"string"}},"definitions":{"leaf":{"type":"array","prefixItems":[{"type":"integer"}]}},` +
		`"required":["title","tags"],"additionalProperties":false}`
	body := func(declaration, config string) string {
		return `{"contents":[{"role":"user","parts":[{"text":"x"}]}],"generationConfig":{` + config + `},
			"tools":[{"functionDeclarations":[{"name":"f",` + declaration + `}]}]}`
	}
	canonical := func(t *testing.T, raw string) *Generation {
		t.Helper()
		fields, err := object([]byte(raw))
		if err != nil {
			t.Fatal(err)
		}
		generation, err := decodeCanonical(wire.Gemini, fields)
		if err != nil {
			t.Fatal(err)
		}
		return generation
	}
	// The schema arrives as it was written, except for the type names.
	equal := func(t *testing.T, got json.RawMessage, want string) {
		t.Helper()
		if string(got) != want {
			t.Fatalf("schema = %s\nwant     %s", got, want)
		}
	}

	t.Run("function parameters", func(t *testing.T) {
		generation := canonical(t, body(`"parameters":`+capitals, ``))
		equal(t, generation.Tools[0].Schema, standard)
	})
	t.Run("response schema", func(t *testing.T) {
		generation := canonical(t, body(`"parametersJsonSchema":{"type":"object"}`, `"responseMimeType":"application/json","responseSchema":`+capitals))
		var format struct {
			JSONSchema struct {
				Schema json.RawMessage `json:"schema"`
			} `json:"json_schema"`
		}
		if err := json.Unmarshal(generation.Parameters["response_format"], &format); err != nil {
			t.Fatal(err)
		}
		// Writing the response format escapes the characters HTML cares about,
		// which a JSON reader reads back as the same text.
		equal(t, format.JSONSchema.Schema, strings.NewReplacer("<", `\u003c`, ">", `\u003e`, "&", `\u0026`).Replace(standard))
	})
	t.Run("a schema that is already standard keeps its bytes", func(t *testing.T) {
		generation := canonical(t, body(`"parameters":`+standard, ``))
		equal(t, generation.Tools[0].Schema, standard)
	})
	t.Run("names are written as they were", func(t *testing.T) {
		generation := canonical(t, body(`"parameters":{"type":"OBJECT","properties":{"caf\u00e9":{"type":"STRING"},"a\/b":{"type":"STRING","description":"\u003c"}}}`, ``))
		equal(t, generation.Tools[0].Schema, `{"type":"object","properties":{"caf\u00e9":{"type":"string"},"a\/b":{"type":"string","description":"\u003c"}}}`)
	})
	t.Run("whitespace and a member written twice survive a rewrite", func(t *testing.T) {
		generation := canonical(t, body(`"parameters":{ "type" : "OBJECT", "properties" : {"b":{"type":"STRING"},"a":{"type":"NUMBER"}},"properties":{"z":{"type":"BOOLEAN"}} }`, ``))
		equal(t, generation.Tools[0].Schema, `{"type":"object","properties":{"b":{"type":"string"},"a":{"type":"number"}},"properties":{"z":{"type":"boolean"}}}`)
	})
	t.Run("parametersJsonSchema is never rewritten", func(t *testing.T) {
		const schema = `{"type":"object","properties":{"kind":{"type":"string","default":"OBJECT"}}}`
		generation := canonical(t, body(`"parametersJsonSchema":`+schema, ``))
		equal(t, generation.Tools[0].Schema, schema)
	})
	t.Run("a schema that cannot be read is passed on as it is", func(t *testing.T) {
		for _, schema := range []string{`{"type":"OBJECT"`, `{"type":"OBJECT",}`, `[`, `"OBJECT"`, `7`} {
			if got := jsonSchemaTypes(json.RawMessage(schema)); string(got) != schema {
				t.Fatalf("jsonSchemaTypes(%s) = %s", schema, got)
			}
		}
	})
}

func TestMessagesToolsAndReasoningEncodeAsResponses(t *testing.T) {
	const body = `{"model":"route","max_tokens":64,"tools":[{"name":"read_file","description":"Read a file","input_schema":{"type":"object","properties":{"path":{"type":"string"}}}}],"tool_choice":{"type":"tool","name":"read_file","disable_parallel_tool_use":true},"thinking":{"type":"adaptive"},"output_config":{"effort":"high"},"messages":[{"role":"assistant","content":[{"type":"tool_use","id":"call-read","name":"read_file","input":{"path":"main.go"}}]},{"role":"user","content":[{"type":"tool_result","tool_use_id":"call-read","content":"package main"}]}]}`
	request, err := Parse(wire.Anthropic, []byte(body), "")
	if err != nil {
		t.Fatal(err)
	}
	encoded, _, err := EncodeTarget(request, wire.Responses, "openai", "openai", "native-model", nil)
	if err != nil {
		t.Fatal(err)
	}
	var target struct {
		Input []struct {
			Type                    string
			CallID                  string `json:"call_id"`
			Name, Arguments, Output string
		}
		Tools []struct {
			Type, Name, Description string
			Parameters              struct {
				Properties map[string]struct{ Type string }
			}
		}
		ToolChoice struct{ Type, Name string } `json:"tool_choice"`
		Parallel   *bool                       `json:"parallel_tool_calls"`
		Reasoning  struct{ Effort string }
		MaxTokens  int `json:"max_output_tokens"`
	}
	if err := json.Unmarshal(encoded, &target); err != nil {
		t.Fatal(err)
	}
	if len(target.Input) != 2 || target.Input[0].Type != "function_call" || target.Input[0].CallID != "call-read" || target.Input[0].Name != "read_file" || target.Input[0].Arguments != `{"path":"main.go"}` || target.Input[1].Type != "function_call_output" || target.Input[1].CallID != target.Input[0].CallID || target.Input[1].Output != "package main" {
		t.Fatalf("tool history %s", encoded)
	}
	if len(target.Tools) != 1 || target.Tools[0].Type != "function" || target.Tools[0].Name != target.Input[0].Name || target.Tools[0].Description != "Read a file" || target.Tools[0].Parameters.Properties["path"].Type != "string" || target.ToolChoice.Type != "function" || target.ToolChoice.Name != target.Tools[0].Name || target.Parallel == nil || *target.Parallel || target.Reasoning.Effort != "high" || target.MaxTokens != 64 {
		t.Fatalf("tool and reasoning controls %s", encoded)
	}
}

func TestParseForModelPreservesExactNativeIdentity(t *testing.T) {
	model := "Native/" + strings.Repeat("Long", 50) + ":Version"
	body := []byte(`{"model":"` + model + `","messages":[{"role":"user","content":"hello"}],"max_tokens":64}`)
	request, err := ParseForModel(wire.Anthropic, body, model)
	if err != nil || request.Route != model {
		t.Fatalf("native model %v %v", request, err)
	}
	encoded, _, err := EncodeTarget(request, wire.Responses, "openai", "openai", request.Route, nil)
	if err != nil {
		t.Fatal(err)
	}
	var forwarded struct{ Model string }
	if err := json.Unmarshal(encoded, &forwarded); err != nil || forwarded.Model != model {
		t.Fatalf("forwarded native model %s %v", encoded, err)
	}
	if _, err := ParseForModel(wire.Anthropic, body, strings.ToLower(model)); err == nil {
		t.Fatal("case-insensitive native model accepted")
	}
	if _, err := Parse(wire.Anthropic, body, ""); err == nil {
		t.Fatal("inference slug validation bypassed")
	}
}

func TestParseForModelPreservesExactOpenAIIdentity(t *testing.T) {
	model := "Native/" + strings.Repeat("Long", 50) + ":Version"
	body := []byte(`{"model":"` + model + `","messages":[{"role":"user","content":"hello"}]}`)
	request, err := ParseForModel(wire.Chat, body, model)
	if err != nil || request.Route != model {
		t.Fatalf("native model %v %v", request, err)
	}
	if _, err := ParseForModel(wire.Chat, body, strings.ToLower(model)); err == nil {
		t.Fatal("case-insensitive native model accepted")
	}
	if _, err := Parse(wire.Chat, body, ""); err == nil {
		t.Fatal("inference slug validation bypassed")
	}
	doc, err := ParseSource(wire.Chat, body)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ParseDocument(wire.Chat, doc, ""); err == nil {
		t.Fatal("document slug validation bypassed")
	}
}

func TestMessagesReasoningControlsArePreservedOrRefusedAcrossTargets(t *testing.T) {
	request, err := Parse(wire.Anthropic, []byte(`{"model":"team-model","messages":[{"role":"user","content":"Think carefully"}],"max_tokens":64,"thinking":{"type":"adaptive"},"output_config":{"effort":"high"}}`), "")
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		family           wire.Format
		provider, vendor string
		supported        bool
	}{
		{wire.Chat, "openai", "openai", true},
		{wire.Responses, "openai", "openai", true},
		{wire.Anthropic, "anthropic", "anthropic", true},
		{wire.Gemini, "gemini", "gemini", false},
		{"bedrock", "bedrock", "amazon-bedrock", false},
	} {
		t.Run(string(test.family), func(t *testing.T) {
			encoded, _, err := EncodeTarget(request, test.family, test.provider, test.vendor, "wire-model", nil)
			if !test.supported {
				if err == nil {
					t.Fatalf("reasoning control silently dropped %s", encoded)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			var target struct {
				ReasoningEffort string `json:"reasoning_effort"`
				Reasoning       struct{ Effort string }
				OutputConfig    struct{ Effort string } `json:"output_config"`
			}
			if err := json.Unmarshal(encoded, &target); err != nil {
				t.Fatal(err)
			}
			effort := func() string {
				switch test.family {
				case wire.Chat:
					return target.ReasoningEffort
				case wire.Responses:
					return target.Reasoning.Effort
				default:
					return target.OutputConfig.Effort
				}
			}()
			if effort != "high" {
				t.Fatalf("reasoning control lost %s", encoded)
			}
		})
	}
}

func TestChatToolsAndReasoningEncodeAsResponses(t *testing.T) {
	const body = `{"model":"route","max_completion_tokens":64,"reasoning_effort":"high","parallel_tool_calls":false,"tools":[{"type":"function","function":{"name":"read_file","description":"Read a file","parameters":{"type":"object","properties":{"path":{"type":"string"}}}}}],"tool_choice":{"type":"function","function":{"name":"read_file"}},"messages":[{"role":"assistant","content":null,"tool_calls":[{"id":"call-read","type":"function","function":{"name":"read_file","arguments":"{\"path\":\"main.go\"}"}}]},{"role":"tool","tool_call_id":"call-read","content":"package main"}]}`
	request, err := Parse(wire.Chat, []byte(body), "")
	if err != nil {
		t.Fatal(err)
	}
	encoded, _, err := EncodeTarget(request, wire.Responses, "openai", "openai", "native-model", nil)
	if err != nil {
		t.Fatal(err)
	}
	var target struct {
		Input []struct {
			Type                    string
			CallID                  string `json:"call_id"`
			Name, Arguments, Output string
		}
		Tools []struct {
			Type, Name, Description string
			Parameters              struct {
				Properties map[string]struct{ Type string }
			}
		}
		ToolChoice struct{ Type, Name string } `json:"tool_choice"`
		Parallel   *bool                       `json:"parallel_tool_calls"`
		Reasoning  struct{ Effort string }
		MaxTokens  int `json:"max_output_tokens"`
	}
	if err := json.Unmarshal(encoded, &target); err != nil {
		t.Fatal(err)
	}
	if len(target.Input) != 2 || target.Input[0].Type != "function_call" || target.Input[0].CallID != "call-read" || target.Input[0].Name != "read_file" || target.Input[0].Arguments != `{"path":"main.go"}` || target.Input[1].Type != "function_call_output" || target.Input[1].CallID != target.Input[0].CallID || target.Input[1].Output != "package main" {
		t.Fatalf("tool history %s", encoded)
	}
	if len(target.Tools) != 1 || target.Tools[0].Type != "function" || target.Tools[0].Name != target.Input[0].Name || target.Tools[0].Description != "Read a file" || target.Tools[0].Parameters.Properties["path"].Type != "string" || target.ToolChoice.Type != "function" || target.ToolChoice.Name != target.Tools[0].Name || target.Parallel == nil || *target.Parallel || target.Reasoning.Effort != "high" || target.MaxTokens != 64 {
		t.Fatalf("tool and reasoning controls %s", encoded)
	}
}

func TestChatToolChoicePreservesRequiredSemantics(t *testing.T) {
	for _, test := range []struct {
		name, choice, mode, function string
	}{
		{"automatic", `"auto"`, "auto", ""},
		{"disabled", `"none"`, "none", ""},
		{"required", `"required"`, "required", ""},
		{"forced function", `{"type":"function","function":{"name":"read_file"}}`, "function", "read_file"},
		{"null extension", `{"type":"function","function":{"name":"read_file","required_state":null},"required_state":null}`, "function", "read_file"},
		{"required nested state", `{"type":"function","function":{"name":"read_file","required_state":"opaque"}}`, "", ""},
		{"required choice state", `{"type":"function","function":{"name":"read_file"},"required_state":"opaque"}`, "", ""},
		{"unsupported type", `{"type":"server_tool","function":{"name":"read_file"}}`, "", ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			request, err := Parse(wire.Chat, []byte(`{"model":"route","messages":[{"role":"user","content":"Read main.go"}],"tools":[{"type":"function","function":{"name":"read_file","parameters":{"type":"object"}}}],"tool_choice":`+test.choice+`}`), "")
			if err != nil {
				t.Fatal(err)
			}
			encoded, _, err := EncodeTarget(request, wire.Responses, "openai", "openai", "native-model", nil)
			if test.mode == "" {
				if err == nil {
					t.Fatalf("unsupported required tool choice translated %s", encoded)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			var target struct {
				ToolChoice json.RawMessage `json:"tool_choice"`
			}
			if err := json.Unmarshal(encoded, &target); err != nil {
				t.Fatal(err)
			}
			if test.function == "" {
				var mode string
				if err := json.Unmarshal(target.ToolChoice, &mode); err != nil || mode != test.mode {
					t.Fatalf("tool selection changed %s, %v", target.ToolChoice, err)
				}
				return
			}
			var choice struct{ Type, Name string }
			if err := json.Unmarshal(target.ToolChoice, &choice); err != nil || choice.Type != test.mode || choice.Name != test.function {
				t.Fatalf("forced function changed %s, %v", target.ToolChoice, err)
			}
		})
	}
}

func TestGeminiArgumentlessCallHistoryUsesEmptyArguments(t *testing.T) {
	// FunctionCall.args is optional, https://github.com/googleapis/googleapis/blob/master/google/ai/generativelanguage/v1beta/content.proto, checked 2026-11-05.
	for _, args := range []string{"", `,"args":null`, `,"args":{}`} {
		body := []byte(`{"contents":[{"role":"model","parts":[{"functionCall":{"id":"call-clock","name":"clock"` + args + `}}]},{"role":"user","parts":[{"functionResponse":{"id":"call-clock","name":"clock","response":{"time":"noon"}}}]}]}`)
		request, err := Parse(wire.Gemini, body, "route")
		if err != nil {
			t.Fatal(err)
		}
		encoded, _, err := EncodeTarget(request, wire.Chat, "openai", "openai", "native-model", nil)
		if err != nil {
			t.Fatal(err)
		}
		var target struct {
			Messages []struct {
				ToolCalls []struct {
					ID       string
					Function struct{ Name, Arguments string }
				} `json:"tool_calls"`
				ToolCallID string `json:"tool_call_id"`
			}
		}
		if err := json.Unmarshal(encoded, &target); err != nil || len(target.Messages) != 2 || len(target.Messages[0].ToolCalls) != 1 {
			t.Fatalf("invalid translated history %s, %v", encoded, err)
		}
		call := target.Messages[0].ToolCalls[0]
		if call.Function.Arguments != "{}" || call.Function.Name != "clock" || call.ID != "call-clock" || target.Messages[1].ToolCallID != call.ID {
			t.Fatalf("argumentless history changed %s", encoded)
		}
	}
}

func TestTranslationRefusesProviderFilesWithoutHidingNativeText(t *testing.T) {
	for _, tc := range []struct {
		source        wire.Format
		body, pointer string
	}{
		{wire.Responses, `{"model":"route","input":[{"role":"user","content":[{"type":"input_text","text":"inspect"},{"type":"input_image","file_id":"file-123","detail":"auto"}]}],"temperature":0.5}`, "/input/0/content/1"},
		{wire.Anthropic, `{"model":"route","messages":[{"role":"user","content":[{"type":"text","text":"inspect"},{"type":"image","source":{"type":"file","file_id":"file-123"}}]}],"max_tokens":16,"temperature":0.5}`, "/messages/0/content/1"},
	} {
		t.Run(string(tc.source), func(t *testing.T) {
			request, err := Parse(tc.source, []byte(tc.body), "")
			if err != nil {
				t.Fatal(err)
			}
			if RequestText(request, 100) != "inspect" || !slices.Equal(RequestFeatures(request).Modalities, []string{"text", "image"}) || !slices.Contains(ParameterNames(request), "temperature") {
				t.Fatal("provider-held image hid native request features")
			}
			_, _, err = EncodeTarget(request, wire.Chat, "openai", "openai", "model", nil)
			refusal, ok := errors.AsType[*wire.RequestError](err)
			if !ok || refusal.Param != tc.pointer || !strings.Contains(refusal.Message, "provider-held") {
				t.Fatalf("unexpected refusal %v", err)
			}
		})
	}
}

func TestRemoteImageSourceCannotCarryInlineDocument(t *testing.T) {
	for _, tc := range []struct {
		source        wire.Format
		body, pointer string
	}{
		{wire.Gemini, `{"contents":[{"parts":[{"fileData":{"mimeType":"image/png","fileUri":"data:application/pdf;base64,eA=="}}]}]}`, "/contents/0/parts/0"},
		{wire.Anthropic, `{"model":"route","messages":[{"role":"user","content":[{"type":"image","source":{"type":"url","url":"data:application/pdf;base64,eA=="}}]}],"max_tokens":16}`, "/messages/0/content/0"},
	} {
		t.Run(string(tc.source), func(t *testing.T) {
			request, err := Parse(tc.source, []byte(tc.body), "route")
			if err != nil {
				t.Fatal(err)
			}
			_, _, err = EncodeTarget(request, wire.Chat, "openai", "openai", "model", nil)
			refusal, ok := errors.AsType[*wire.RequestError](err)
			if !ok || refusal.Param != tc.pointer || !strings.Contains(refusal.Message, "image") {
				t.Fatalf("expected an image refusal at %s, got %v", tc.pointer, err)
			}
		})
	}
}

func TestGeminiCountRefusalPointsInsideWrappedRequest(t *testing.T) {
	const media = `{"parts":[{"inlineData":{"mimeType":"audio/wav","data":"eA=="}}]}`
	for _, tc := range []struct{ request, path string }{
		{`"contents":[` + media + `]`, "/generateContentRequest/contents/0/parts/0"},
		{`"systemInstruction":` + media + `,"contents":[{"parts":[{"text":"hello"}]}]`, "/generateContentRequest/systemInstruction/parts/0"},
	} {
		request, err := Parse(wire.GeminiCount, []byte(`{"generateContentRequest":{`+tc.request+`}}`), "route")
		if err != nil {
			t.Fatal(err)
		}
		_, _, err = EncodeTarget(request, wire.AnthropicCount, "anthropic", "anthropic", "model", nil)
		refusal, ok := errors.AsType[*wire.RequestError](err)
		if !ok || refusal.Param != tc.path {
			t.Fatalf("expected refusal at %s, got %v", tc.path, err)
		}
	}
}
