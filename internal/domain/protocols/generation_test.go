package protocols

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/santhosh-tekuri/jsonschema/v6"
	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/operations/tokenization/estimate"
	"github.com/tyk-swe/olp/internal/domain/protocols/sse"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/tests/fixtures"
	"github.com/tyk-swe/olp/tests/harness/vendor"
)

func TestRecordedClientRequestsAgainstCompatibleChat(t *testing.T) {
	for _, tc := range []struct {
		file   string
		source wire.Format
		calls  int
		reply  string
	}{
		{"claude-initial", wire.Anthropic, 2, ""},
		{"claude-results", wire.Anthropic, 0, vendor.Answer},
		{"gemini-text", wire.GeminiStream, 0, vendor.Answer},
		{"gemini-initial", wire.GeminiStream, 1, ""},
		{"gemini-result", wire.GeminiStream, 0, vendor.Answer},
	} {
		t.Run(tc.file, func(t *testing.T) {
			body, err := fixtures.Files.ReadFile("clients/" + tc.file + ".json")
			if err != nil {
				t.Fatal(err)
			}
			request, err := Parse(tc.source, body, "compatible-fixture")
			if err != nil {
				t.Fatal(err)
			}
			target, _, err := EncodeTarget(request, wire.Chat, "openai_compatible", "custom-endpoint", vendor.Model, nil)
			if err != nil {
				t.Fatal(err)
			}
			if tc.file == "claude-results" {
				checkRecordedReadResults(t, body, target)
			}
			if tc.file == "gemini-result" {
				if bytes.Contains(target, []byte("thoughtSignature")) || bytes.Count(target, []byte("call_fixture_read_0")) != 2 || !bytes.Contains(target, []byte("the sample is indigo")) {
					t.Fatalf("Gemini result target did not keep the paired call and result without signature: %s", target)
				}
			}
			call := httptest.NewRequest("POST", "/v1/chat/completions", bytes.NewReader(target))
			call.Header.Set("Authorization", "Bearer "+vendor.Secret)
			reply := httptest.NewRecorder()
			vendor.Handler().ServeHTTP(reply, call)
			if reply.Code != 200 {
				t.Fatalf("vendor refused translated request: %s", reply.Body)
			}
			stream := NewCaptureStream(wire.Chat, 8192, true, true)
			if err := stream.Push(reply.Body.Bytes()); err != nil {
				t.Fatal(err)
			}
			output, calls, err := stream.Finish()
			if err != nil || output != tc.reply || len(calls) != tc.calls {
				t.Fatalf("reply %q, calls %v, error %v", output, calls, err)
			}
		})
	}
}

func checkRecordedReadResults(t *testing.T, source, target []byte) {
	t.Helper()
	var recorded struct {
		Messages []struct{ Content json.RawMessage }
	}
	if err := json.Unmarshal(source, &recorded); err != nil {
		t.Fatal(err)
	}
	var results []struct {
		ID      string `json:"tool_use_id"`
		Content string
	}
	if err := json.Unmarshal(recorded.Messages[len(recorded.Messages)-1].Content, &results); err != nil {
		t.Fatal(err)
	}
	var chat struct {
		Messages []struct {
			Role    string
			ID      string `json:"tool_call_id"`
			Content json.RawMessage
			Calls   []struct{ ID string } `json:"tool_calls"`
		}
	}
	if err := json.Unmarshal(target, &chat); err != nil {
		t.Fatal(err)
	}
	var callIDs []string
	actual := map[string]string{}
	for _, m := range chat.Messages {
		for _, call := range m.Calls {
			callIDs = append(callIDs, call.ID)
		}
		if m.Role == "tool" {
			if _, duplicate := actual[m.ID]; duplicate {
				t.Fatalf("duplicate tool result for %q", m.ID)
			}
			actual[m.ID] = str(m.Content)
		}
	}
	if len(results) != 2 || len(callIDs) != len(results) || len(actual) != len(results) {
		t.Fatalf("recorded %d results, translated calls %v, results %v", len(results), callIDs, actual)
	}
	for _, result := range results {
		if !slices.Contains(callIDs, result.ID) || actual[result.ID] != result.Content {
			t.Errorf("result for %q = %q, want %q linked to a call", result.ID, actual[result.ID], result.Content)
		}
	}
}

func TestTranslatedGenerationAcceptsExplicitClientDefaults(t *testing.T) {
	t.Parallel()
	const messages = `"messages":[{"role":"user","content":"hello"}]`
	for _, tc := range []struct {
		source, target wire.Format
		base, extra    string
	}{
		{wire.Chat, wire.Responses, `"model":"route",` + messages, `"store":false,"metadata":{ },"n":1,"frequency_penalty":0.0,"presence_penalty":-0,"logit_bias":{},"logprobs":false,"top_logprobs":0,"service_tier":"auto","modalities":[ "text" ]`},
		{wire.Chat, wire.Responses, `"model":"route",` + messages, `"n":1.0`},
		{wire.Chat, wire.Anthropic, `"model":"route",` + messages, `"n":1e0`},
		{wire.Chat, wire.Bedrock, `"model":"route",` + messages, `"n":10e-1`},
		{wire.Responses, wire.Chat, `"model":"route","input":"hello","store":false`, `"metadata":{},"truncation":"disabled","service_tier":"auto","top_logprobs":0`},
		{wire.Anthropic, wire.Chat, `"model":"route","max_tokens":32,` + messages, `"metadata":{}`},
		{wire.Gemini, wire.Chat, geminiRequestContents, `"generationConfig":{"responseModalities":["TEXT"],"responseLogprobs":false,"presencePenalty":0,"frequencyPenalty":0e-2}`},
	} {
		t.Run(string(tc.source), func(t *testing.T) {
			encode := func(fields string) []byte {
				t.Helper()
				r, err := Parse(tc.source, []byte("{"+fields+"}"), "route")
				if err != nil {
					t.Fatal(err)
				}
				body, _, err := EncodeTarget(r, tc.target, "openai", "openai", "served", nil)
				if err != nil {
					t.Fatal(err)
				}
				return body
			}
			plain := encode(tc.base)
			explicit := encode(tc.base + "," + tc.extra)
			if !bytes.Contains(plain, []byte("hello")) || sameJSON(t, explicit, string(plain)) != "" {
				t.Errorf("default fields changed translation from %s to %s", plain, explicit)
			}
		})
	}
}

func TestTranslatedGenerationStillRequiresActiveControls(t *testing.T) {
	t.Parallel()
	const chat = `"model":"route","messages":[{"role":"user","content":"hello"}]`
	for _, tc := range []struct {
		source, target wire.Format
		fields, param  string
	}{
		{wire.Chat, wire.Responses, chat + `,"store":true`, "/store"},
		{wire.Chat, wire.Responses, chat + `,"n":2`, "n"},
	} {
		r, err := Parse(tc.source, []byte("{"+tc.fields+"}"), "route")
		if err != nil {
			t.Fatal(err)
		}
		_, _, err = EncodeTarget(r, tc.target, "openai", "openai", "served", nil)
		if refusal, ok := errors.AsType[*wire.RequestError](err); !ok || refusal.Param != tc.param {
			t.Errorf("%s: got %v, want refusal for %s", tc.fields, err, tc.param)
		}
	}
	for _, tc := range []struct {
		source, target wire.Format
		fields         string
	}{
		{wire.Chat, wire.Responses, chat + `,"frequency_penalty":0.125`},
		{wire.Chat, wire.Responses, chat + `,"modalities":["text","audio"]`},
		{wire.Chat, wire.Responses, chat + `,"logprobs":true`},
		{wire.Chat, wire.Responses, chat + `,"custom_flag":false`},
		{wire.Responses, wire.Chat, `"model":"route","input":"hello","metadata":{"tag":"qa"}`},
		{wire.Responses, wire.Chat, `"model":"route","input":"hello","truncation":"auto"`},
		{wire.Responses, wire.Chat, `"model":"route","input":"hello","service_tier":"priority"`},
		{wire.Gemini, wire.Chat, geminiRequestContents + `,"generationConfig":{"responseLogprobs":true}`},
	} {
		r, err := Parse(tc.source, []byte("{"+tc.fields+"}"), "route")
		if err != nil {
			t.Fatal(err)
		}
		_, _, err = EncodeTarget(r, tc.target, "openai", "openai", "served", nil)
		if refusal, ok := errors.AsType[*wire.RequestError](err); !ok || refusal.Code != "unsupported_parameter" || refusal.Param == "" {
			t.Errorf("%s: want an actionable parameter refusal, got %v", tc.fields, err)
		}
	}
}

func TestToolStrictnessAcrossDialects(t *testing.T) {
	t.Parallel()
	const messages = `"messages":[{"role":"user","content":"hello"}]`
	const chatTool = `{"type":"function","function":{"name":"clock","parameters":{"type":"object"}%s}}`
	for _, tc := range []struct {
		source, target     wire.Format
		fields, tool, path string
	}{
		{wire.Chat, wire.Responses, messages, chatTool, "/tools/0/strict"},
		{wire.Responses, wire.Anthropic, `"input":"hello","max_output_tokens":32`, `{"type":"function","name":"clock","parameters":{"type":"object"}%s}`, "/tools/0/strict"},
		{wire.Anthropic, wire.Chat, messages + `,"max_tokens":32`, `{"type":"custom","name":"clock","input_schema":{"type":"object"}%s}`, "/tools/0/function/strict"},
		{wire.Chat, wire.Bedrock, messages, chatTool, "/toolConfig/tools/0/toolSpec/strict"},
	} {
		for _, strict := range []struct{ field, want string }{
			{`,"strict":true`, "true"}, {`,"strict":false`, "false"}, {},
		} {
			t.Run(string(tc.source)+"-"+string(tc.target)+"/"+strict.want, func(t *testing.T) {
				body := `{"model":"route",` + tc.fields + `,"tools":[` + fmt.Sprintf(tc.tool, strict.field) + `]}`
				request, err := Parse(tc.source, []byte(body), "")
				if err != nil {
					t.Fatal(err)
				}
				target, _, err := EncodeTarget(request, tc.target, tc.target.Surface(), tc.target.Surface(), "served", nil)
				if err != nil {
					t.Fatal(err)
				}
				doc, err := oif.ParseJSON(target, oif.Limits{})
				if err != nil {
					t.Fatal(err)
				}
				if got, ok := doc.Lookup(tc.path); ok != (strict.want != "") || got.Raw() != strict.want {
					t.Fatalf("want strict %q at %s in %s", strict.want, tc.path, target)
				}
			})
		}
	}
}

func TestGeminiRefusesStrictToolAmongOrdinaryTools(t *testing.T) {
	t.Parallel()
	const body = `{"model":"route","input":"hello","tools":[{"type":"function","name":"first","strict":false},{"type":"function","name":"second","parameters":{"type":"object"},"strict":true}]}`
	encode := func(input string) error {
		request, err := Parse(wire.Responses, []byte(input), "")
		if err != nil {
			t.Fatal(err)
		}
		_, _, err = EncodeTarget(request, wire.Gemini, "gemini", "gemini", "served", nil)
		return err
	}
	if err := encode(strings.Replace(body, `"strict":true`, `"strict":false`, 1)); err != nil {
		t.Fatalf("non-strict tools refused: %v", err)
	}
	err := encode(body)
	if refusal, ok := errors.AsType[*wire.RequestError](err); !ok || refusal.Code != "unsupported_parameter" || !strings.Contains(refusal.Param, "strict") {
		t.Fatalf("want strict tool refusal, got %v", err)
	}
}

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
			mapped, _, err := EncodeTarget(request, wire.Anthropic, "anthropic", "anthropic", "served", Object{"max_tokens": raw(16)})
			if err != nil || !bytes.Contains(mapped, image["url"]) {
				t.Errorf("image detail %q on Anthropic: %s, %v", detail, mapped, err)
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
		{wire.Gemini, wire.Chat, geminiStart + `{"fileData":{"mimeType":"video/mp4","fileUri":"https://generativelanguage.googleapis.com/v1beta/files/private"}}` + geminiEnd, "video", "/contents/0/parts/0"},
		{wire.Anthropic, wire.Gemini, toolImage, "image", "/messages/0/content/0/content/1"},
		{wire.Anthropic, wire.Chat, toolImage, "image", "/messages/0/content/0/content/1"},
		{wire.Chat, wire.Anthropic, systemImage, "image", "/messages/0/content/0"},
	} {
		t.Run(string(tc.source)+"_"+tc.kind+"_to_"+string(tc.target), func(t *testing.T) {
			request, err := Parse(tc.source, []byte(tc.body), "route")
			if err != nil {
				t.Fatal(err)
			}
			vendor := tc.target.Surface()
			_, _, err = EncodeTarget(request, tc.target, vendor, vendor, "model", nil)
			requireMediaRefusal(t, err, tc.path, tc.kind)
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
		`"note":{"type":"STRING","description":"a <b> & c \u00e9 \"q\"","default":null}},` +
		`"$defs":{"leaf":{"type":"STRING"}},"definitions":{"leaf":{"type":"ARRAY","prefixItems":[{"type":"INTEGER"}]}},` +
		`"required":["title","tags"],"additionalProperties":false}`
	const standard = `{"type":"object","properties":{"title":{"type":"string"},"type":{"type":"string","enum":["OBJECT","ARRAY"]},` +
		`"tags":{"type":"array","items":{"type":"string"},"minItems":1},` +
		`"pair":{"type":"array","items":[{"type":"string"},{"type":"integer"}]},` +
		`"count":{"type":"integer","minimum":9007199254740993,"maximum":1.50},` +
		`"either":{"anyOf":[{"type":"string"},{"type":"null"}]},` +
		`"ref":{"oneOf":[{"type":"boolean"},{"type":"number"}],"not":{"type":"null"}},` +
		`"open":{"type":"object","additionalProperties":{"type":"string"},"patternProperties":{"^x":{"type":"integer"}}},` +
		`"note":{"type":"string","description":"a <b> & c \u00e9 \"q\"","default":null}},` +
		`"$defs":{"leaf":{"type":"string"}},"definitions":{"leaf":{"type":"array","prefixItems":[{"type":"integer"}]}},` +
		`"required":["title","tags"],"additionalProperties":false}`
	body := func(declaration, config string) string {
		return `{"contents":[{"role":"user","parts":[{"text":"x"}]}],"generationConfig":{` + config + `},
			"tools":[{"functionDeclarations":[{"name":"f",` + declaration + `}]}]}`
	}
	decode := func(t *testing.T, raw string) *Generation {
		t.Helper()
		fields, err := object([]byte(raw))
		if err != nil {
			t.Fatal(err)
		}
		generation, err := decodeGeneration(wire.Gemini, fields)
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
		generation := decode(t, body(`"parameters":`+capitals, ``))
		equal(t, generation.Tools[0].Schema, standard)
	})
	t.Run("response schema", func(t *testing.T) {
		generation := decode(t, body(`"parametersJsonSchema":{"type":"object"}`, `"responseMimeType":"application/json","responseSchema":`+capitals))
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
		generation := decode(t, body(`"parameters":`+standard, ``))
		equal(t, generation.Tools[0].Schema, standard)
	})
	t.Run("names are written as they were", func(t *testing.T) {
		generation := decode(t, body(`"parameters":{"type":"OBJECT","properties":{"caf\u00e9":{"type":"STRING"},"a\/b":{"type":"STRING","description":"\u003c"}}}`, ``))
		equal(t, generation.Tools[0].Schema, `{"type":"object","properties":{"caf\u00e9":{"type":"string"},"a\/b":{"type":"string","description":"\u003c"}}}`)
	})
	t.Run("whitespace and a member written twice survive a rewrite", func(t *testing.T) {
		generation := decode(t, body(`"parameters":{ "type" : "OBJECT", "properties" : {"b":{"type":"STRING"},"a":{"type":"NUMBER"}},"properties":{"z":{"type":"BOOLEAN"}} }`, ``))
		equal(t, generation.Tools[0].Schema, `{"type":"object","properties":{"b":{"type":"string"},"a":{"type":"number"}},"properties":{"z":{"type":"boolean"}}}`)
	})
	t.Run("parametersJsonSchema is never rewritten", func(t *testing.T) {
		const schema = `{"type":"object","properties":{"kind":{"type":"string","default":"OBJECT"}}}`
		generation := decode(t, body(`"parametersJsonSchema":`+schema, ``))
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

func TestResponsesReplyEchoedAsInputTranslates(t *testing.T) {
	translate := func(annotations string) error {
		body := `{"model":"route","input":[{"role":"user","content":"hello"},{"type":"message","role":"assistant","content":[{"type":"output_text","text":"{\"ok\":true}","parsed":{"ok":true},"logprobs":[],"annotations":` + annotations + `}]},{"type":"function_call","call_id":"call_a","name":"read","arguments":"{}","parsed_arguments":{}},{"type":"function_call_output","call_id":"call_a","output":"ok"},{"role":"user","content":"again"}]}`
		request, err := Parse(wire.Responses, []byte(body), "")
		if err != nil {
			return err
		}
		_, _, err = EncodeTarget(request, wire.Anthropic, "anthropic", "anthropic", "native-model", Object{"max_tokens": json.RawMessage("64")})
		return err
	}
	if err := translate(`[]`); err != nil {
		t.Fatalf("empty annotations: %v", err)
	}
	if err := translate(`[{"type":"url_citation","url":"https://example.com"}]`); err != nil {
		t.Fatalf("citation annotation should drop cleanly: %v", err)
	}
}

func TestResponsesParallelCallsShareOneChatTurn(t *testing.T) {
	t.Parallel()
	const chat = `{"choices":[{"index":0,"message":{"role":"assistant","content":"Checking","tool_calls":[{"id":"call_a","type":"function","function":{"name":"read","arguments":"{}"}},{"id":"call_b","type":"function","function":{"name":"read","arguments":"{}"}}]},"finish_reason":"tool_calls"}]}`
	caller, err := Parse(wire.Responses, []byte(`{"model":"route","input":"look","tools":[{"type":"function","name":"read","strict":false}],"tool_choice":"required"}`), "")
	if err != nil {
		t.Fatal(err)
	}
	reply, err := DecodeRequest(wire.Chat, wire.Responses, []byte(chat), "route", "", caller)
	if err != nil {
		t.Fatal(err)
	}
	doc, err := oif.ParseJSON(reply.Body, oif.Limits{})
	if err != nil {
		t.Fatal(err)
	}
	if strict, ok := doc.Lookup("/tools/0/strict"); !ok || strict.Raw() != "false" || fieldText(doc.Root(), "tool_choice") != "required" {
		t.Fatalf("tool settings %s", reply.Body)
	}
	if logs, ok := doc.Lookup("/output/0/content/0/logprobs"); !ok || logs.Raw() != "[]" {
		t.Fatalf("text item %s", reply.Body)
	}
	output, _ := doc.Lookup("/output")
	if output.Len() != 3 {
		t.Fatalf("parallel response %s", reply.Body)
	}
	body := fmt.Sprintf(`{"model":"route","input":[{"role":"user","content":"look"},%s,%s,%s,{"type":"function_call_output","call_id":"call_a","output":"a"},{"type":"function_call_output","call_id":"call_b","output":"b"}]}`, output.Elem(0).Raw(), output.Elem(1).Raw(), output.Elem(2).Raw())
	request, err := Parse(wire.Responses, []byte(body), "")
	if err != nil {
		t.Fatal(err)
	}
	encoded, _, err := EncodeTarget(request, wire.Chat, "openai_compatible", "custom", "target", nil)
	if err != nil {
		t.Fatal(err)
	}
	var target struct {
		Messages []struct {
			Content   string
			Role      string
			ToolCalls []struct{ ID string } `json:"tool_calls"`
			ToolID    string                `json:"tool_call_id"`
		}
	}
	if err := json.Unmarshal(encoded, &target); err != nil {
		t.Fatal(err)
	}
	roles := slices.Collect(func(yield func(string) bool) {
		for _, message := range target.Messages {
			if !yield(message.Role) {
				return
			}
		}
	})
	if strings.Join(roles, ",") != "user,assistant,tool,tool" || target.Messages[1].Content != "Checking" || len(target.Messages[1].ToolCalls) != 2 {
		t.Fatalf("parallel calls %s", encoded)
	}
	for i, id := range []string{"call_a", "call_b"} {
		if target.Messages[1].ToolCalls[i].ID != id || target.Messages[i+2].ToolID != id {
			t.Fatalf("unpaired result %s", encoded)
		}
	}
}

func TestParseForModelPreservesExactNativeIdentity(t *testing.T) {
	model := "Native/" + strings.Repeat("Long", 65) + ":Version"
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
	model := "Native/" + strings.Repeat("Long", 65) + ":Version"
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

func TestChatToolsAndReasoningEncodeAsResponses(t *testing.T) {
	const body = `{"model":"route","max_completion_tokens":64,"reasoning_effort":"high","parallel_tool_calls":false,"tools":[{"type":"function","function":{"name":"read_file","description":"Read a file","parameters":{"type":"object","properties":{"path":{"type":"string"}}}}}],"tool_choice":{"type":"function","function":{"name":"read_file"}},"messages":[{"role":"assistant","content":null,"annotations":[],"tool_calls":[{"id":"call-read","type":"function","function":{"name":"read_file","arguments":"{\"path\":\"main.go\"}","parsed_arguments":{"path":"main.go"}}}]},{"role":"tool","tool_call_id":"call-read","content":"package main"}]}`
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
		{"unsupported nested extension", `{"type":"function","function":{"name":"read_file","required_state":"opaque"}}`, "", ""},
		{"unsupported choice extension", `{"type":"function","function":{"name":"read_file"},"required_state":"opaque"}`, "", ""},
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

func requireMediaRefusal(t *testing.T, err error, path, kind string) {
	t.Helper()
	var refusal *wire.RequestError
	if !errors.As(err, &refusal) || refusal.Code != "unsupported_parameter" || refusal.Param != path || !strings.Contains(refusal.Message, kind) {
		t.Fatalf("want refusal for %s at %s, got %#v", kind, path, err)
	}
}

type mediaDialect struct {
	format        wire.Format
	message, path string
}

var translatedMediaDialects = []mediaDialect{
	{wire.Chat, `{"model":"route","max_tokens":16,"messages":[{"role":"user","content":[{"type":"text","text":"describe"},%s]}]}`, "/messages/0/content/1"},
	{wire.Responses, `{"model":"route","max_output_tokens":16,"input":[{"role":"user","content":[{"type":"input_text","text":"describe"},%s]}]}`, "/input/0/content/1"},
	{wire.Anthropic, `{"model":"route","max_tokens":16,"messages":[{"role":"user","content":[{"type":"text","text":"describe"},%s]}]}`, "/messages/0/content/1"},
	{wire.Gemini, `{"generationConfig":{"maxOutputTokens":16},"contents":[{"role":"user","parts":[{"text":"describe"},%s]}]}`, "/contents/0/parts/1"},
	{wire.Bedrock, "", "/messages/0/content/1"},
}

func TestTranslateUserMedia(t *testing.T) {
	const pdfURL = "data:application/pdf;base64,eA=="
	const remote = "https://example.test/attach/report.pdf"
	const fileName = "quarterly report.pdf"
	type mediaCase struct {
		kind, form string
		parts      map[wire.Format]string
	}
	cases := []mediaCase{
		{"text", "inline", map[wire.Format]string{
			wire.Chat:      `{"type":"text","text":"content"}`,
			wire.Responses: `{"type":"input_text","text":"content"}`,
			wire.Anthropic: `{"type":"text","text":"content"}`,
			wire.Gemini:    `{"text":"content"}`,
			wire.Bedrock:   `{"text":"content"}`,
		}},
		{"image", "url", map[wire.Format]string{
			wire.Chat:      `{"type":"image_url","image_url":{"url":"https://example.test/pic.png"}}`,
			wire.Responses: `{"type":"input_image","image_url":"https://example.test/pic.png"}`,
			wire.Anthropic: `{"type":"image","source":{"type":"url","url":"https://example.test/pic.png"}}`,
			wire.Gemini:    `{"fileData":{"mimeType":"image/png","fileUri":"https://example.test/pic.png"}}`,
			wire.Bedrock:   "",
		}},
		{"image", "inline", map[wire.Format]string{
			wire.Chat:      `{"type":"image_url","image_url":{"url":"data:image/png;base64,eA=="}}`,
			wire.Responses: `{"type":"input_image","image_url":"data:image/png;base64,eA=="}`,
			wire.Anthropic: `{"type":"image","source":{"type":"base64","media_type":"image/png","data":"eA=="}}`,
			wire.Gemini:    `{"inlineData":{"mimeType":"image/png","data":"eA=="}}`,
			wire.Bedrock:   `{"image":{"format":"png","source":{"bytes":"eA=="}}}`,
		}},
		{"document", "inline", map[wire.Format]string{
			wire.Chat:      `{"type":"file","file":{"filename":"` + fileName + `","file_data":"` + pdfURL + `"}}`,
			wire.Responses: `{"type":"input_file","filename":"` + fileName + `","file_data":"` + pdfURL + `"}`,
			wire.Anthropic: `{"type":"document","title":"` + fileName + `","source":{"type":"base64","media_type":"application/pdf","data":"eA=="}}`,
			wire.Gemini:    `{"inlineData":{"displayName":"` + fileName + `","mimeType":"application/pdf","data":"eA=="}}`,
			wire.Bedrock:   `{"document":{"format":"pdf","name":"document-1-2","source":{"bytes":"eA=="}}}`,
		}},
		{"document", "url", map[wire.Format]string{
			wire.Chat:      "",
			wire.Responses: `{"type":"input_file","filename":"` + fileName + `","file_url":"` + remote + `"}`,
			wire.Anthropic: `{"type":"document","title":"` + fileName + `","source":{"type":"url","url":"` + remote + `"}}`,
			wire.Gemini:    `{"fileData":{"displayName":"` + fileName + `","mimeType":"application/pdf","fileUri":"` + remote + `"}}`,
			wire.Bedrock:   "",
		}},
		{"audio", "inline", map[wire.Format]string{
			wire.Chat:      `{"type":"input_audio","input_audio":{"format":"wav","data":"eA=="}}`,
			wire.Responses: "", wire.Anthropic: "",
			wire.Gemini:  `{"inlineData":{"mimeType":"audio/wav","data":"eA=="}}`,
			wire.Bedrock: `{"audio":{"format":"wav","source":{"bytes":"eA=="}}}`,
		}},
		{"audio", "mp3", map[wire.Format]string{
			wire.Chat:      `{"type":"input_audio","input_audio":{"format":"mp3","data":"eA=="}}`,
			wire.Responses: "", wire.Anthropic: "",
			wire.Gemini:  `{"inlineData":{"mimeType":"audio/mp3","data":"eA=="}}`,
			wire.Bedrock: `{"audio":{"format":"mp3","source":{"bytes":"eA=="}}}`,
		}},
		{"video", "inline", map[wire.Format]string{
			wire.Chat: "", wire.Responses: "", wire.Anthropic: "",
			wire.Gemini:  `{"inlineData":{"mimeType":"video/mp4","data":"eA=="}}`,
			wire.Bedrock: `{"video":{"format":"mp4","source":{"bytes":"eA=="}}}`,
		}},
		{"audio", "url", map[wire.Format]string{
			wire.Chat: "", wire.Responses: "", wire.Anthropic: "", wire.Bedrock: "",
			wire.Gemini: `{"fileData":{"mimeType":"audio/wav","fileUri":"https://example.test/sound.wav"}}`,
		}},
		{"video", "url", map[wire.Format]string{
			wire.Chat: "", wire.Responses: "", wire.Anthropic: "", wire.Bedrock: "",
			wire.Gemini: `{"fileData":{"mimeType":"video/mp4","fileUri":"https://example.test/clip.mp4"}}`,
		}},
	}
	for _, modality := range RequestModalities() {
		if !slices.ContainsFunc(cases, func(tc mediaCase) bool { return tc.kind == modality || (tc.kind == "document" && modality == "file") }) {
			t.Fatalf("missing translation expectations for %s", modality)
		}
	}
	for _, row := range cases {
		for _, source := range translatedMediaDialects {
			sourcePart := row.parts[source.format]
			if source.message == "" || sourcePart == "" {
				continue
			}
			for _, target := range translatedMediaDialects {
				if source.format == target.format {
					continue
				}
				t.Run(row.kind+"/"+row.form+"/"+string(source.format)+"_to_"+string(target.format), func(t *testing.T) {
					sourceRequest, err := Parse(source.format, []byte(fmt.Sprintf(source.message, sourcePart)), "route")
					if err != nil {
						t.Fatal(err)
					}
					if row.kind == "document" && row.form == "url" && source.format == wire.Responses {
						_, _, err := PrepareTarget(sourceRequest, target.format, "", "", "model", nil, true)
						requireMediaRefusal(t, err, source.path, "MIME")
						return
					}
					if row.kind != "image" && row.form == "url" {
						_, _, err := PrepareTarget(sourceRequest, target.format, "", "", "model", nil, false)
						requireMediaRefusal(t, err, source.path, row.kind)
					}
					prepared, _, err := PrepareTarget(sourceRequest, target.format, "", "", "model", nil, row.kind != "image")
					wantPart, mapped := row.parts[target.format]
					if !mapped {
						t.Fatalf("missing expectation for %s", target.format)
					}
					if wantPart == "" || (row.kind == "image" && row.form == "url" && target.format == wire.Gemini) {
						requireMediaRefusal(t, err, source.path, row.kind)
						return
					}
					if err != nil {
						t.Fatal(err)
					}
					got, ok := prepared.Document().Lookup(target.path)
					if !ok {
						t.Fatalf("missing part at %s in %s", target.path, prepared.Document().Raw())
					}
					requireMediaPart(t, got.Bytes(), wantPart)
				})
			}
		}
	}
}

func requireMediaPart(t *testing.T, part []byte, want string) {
	t.Helper()
	var gotPart, wantPart any
	if err := json.Unmarshal(part, &gotPart); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(want), &wantPart); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(gotPart, wantPart) {
		t.Fatalf("translated part %s, want %s", part, want)
	}
}

func TestTranslatedDocumentEstimateSkipsBase64(t *testing.T) {
	estimatePDF := func(bytes string) int64 {
		t.Helper()
		request, err := Parse(wire.Gemini, []byte(`{"contents":[{"parts":[{"inlineData":{"mimeType":"application/pdf","data":"`+bytes+`"}}]}]}`), "route")
		if err != nil {
			t.Fatal(err)
		}
		encoded, family, err := EncodeTarget(request, wire.Chat, "openai", "openai", "model", nil)
		if err != nil {
			t.Fatal(err)
		}
		target, err := Parse(family, encoded, "")
		if err != nil {
			t.Fatal(err)
		}
		return estimate.Walk(target).Input(estimate.ForModel("model", nil)).Tokens
	}
	if small, large := estimatePDF("eA=="), estimatePDF(strings.Repeat("eHl6", 65536)); small != large {
		t.Fatalf("changing document byte length changed estimated tokens from %d to %d", small, large)
	}
}

func TestTranslatedToolResultKeepsMedia(t *testing.T) {
	const failedSnapshot = `{"model":"route","max_tokens":16,"messages":[{"role":"user","content":[{"type":"tool_result","tool_use_id":"snapshot","is_error":true,"content":[{"type":"image","source":{"type":"base64","media_type":"image/png","data":"eA=="}}]}]}]}`
	for _, tc := range []struct {
		name             string
		source, target   wire.Format
		body, path, want string
	}{
		{"image to responses", wire.Anthropic, wire.Responses,
			`{"model":"route","max_tokens":16,"messages":[{"role":"user","content":[{"type":"tool_result","tool_use_id":"snapshot","content":[{"type":"image","source":{"type":"base64","media_type":"image/png","data":"eA=="}}]}]}]}`,
			"/input/0", `{"type":"function_call_output","call_id":"snapshot","output":[{"type":"input_image","image_url":"data:image/png;base64,eA=="}]}`},
		{"failed image to bedrock", wire.Anthropic, wire.Bedrock, failedSnapshot,
			"/messages/0/content/0", `{"toolResult":{"toolUseId":"snapshot","status":"error","content":[{"image":{"format":"png","source":{"bytes":"eA=="}}}]}}`},
		{"failed image to responses", wire.Anthropic, wire.Responses, failedSnapshot,
			"/input/0", `{"type":"function_call_output","call_id":"snapshot","output":[{"type":"input_image","image_url":"data:image/png;base64,eA=="}]}`},
		{"document to responses", wire.Anthropic, wire.Responses,
			`{"model":"route","max_tokens":16,"messages":[{"role":"user","content":[{"type":"tool_result","tool_use_id":"scan","content":[{"type":"text","text":"found"},{"type":"document","title":"sample.pdf","source":{"type":"base64","media_type":"application/pdf","data":"eA=="}}]}]}]}`,
			"/input/0", `{"type":"function_call_output","call_id":"scan","output":[{"type":"input_text","text":"found"},{"type":"input_file","filename":"sample.pdf","file_data":"data:application/pdf;base64,eA=="}]}`},
		{"text document to anthropic", wire.Responses, wire.Anthropic,
			`{"model":"route","max_output_tokens":16,"input":[{"type":"function_call_output","call_id":"read","output":[{"type":"input_file","filename":"note.txt","file_data":"data:text/plain;base64,YQpi4pyT"}]}]}`,
			"/messages/0/content/0", `{"type":"tool_result","tool_use_id":"read","content":[{"type":"document","title":"note.txt","source":{"type":"text","media_type":"text/plain","data":"a\nb✓"}}]}`},
		{"document to anthropic", wire.Responses, wire.Anthropic,
			`{"model":"route","max_output_tokens":16,"input":[{"type":"function_call_output","call_id":"scan","output":[{"type":"input_file","filename":"sample.pdf","file_data":"data:application/pdf;base64,eA=="}]}]}`,
			"/messages/0/content/0", `{"type":"tool_result","tool_use_id":"scan","content":[{"type":"document","title":"sample.pdf","source":{"type":"base64","media_type":"application/pdf","data":"eA=="}}]}`},
		{"document to bedrock", wire.Responses, wire.Bedrock,
			`{"model":"route","input":[{"type":"function_call_output","call_id":"scan","output":[{"type":"input_file","filename":"sample.pdf","file_data":"data:application/pdf;base64,eA=="}]}]}`,
			"/messages/0/content/0", `{"toolResult":{"toolUseId":"scan","content":[{"document":{"format":"pdf","name":"document-1-1","source":{"bytes":"eA=="}}}]}}`},
		{"video to bedrock", wire.Responses, wire.Bedrock,
			`{"model":"route","input":[{"type":"function_call_output","call_id":"camera","output":[{"type":"input_file","file_data":"data:video/mp4;base64,eA=="}]}]}`,
			"/messages/0/content/0", `{"toolResult":{"toolUseId":"camera","content":[{"video":{"format":"mp4","source":{"bytes":"eA=="}}}]}}`},
		{"image to bedrock", wire.Responses, wire.Bedrock,
			`{"model":"route","input":[{"type":"function_call_output","call_id":"snapshot","output":[{"type":"input_image","image_url":"data:image/png;base64,eA=="}]}]}`,
			"/messages/0/content/0", `{"toolResult":{"toolUseId":"snapshot","content":[{"image":{"format":"png","source":{"bytes":"eA=="}}}]}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			request, err := Parse(tc.source, []byte(tc.body), "route")
			if err != nil {
				t.Fatal(err)
			}
			out, _, err := PrepareTarget(request, tc.target, "", "", "model", nil, false)
			if err != nil {
				t.Fatal(err)
			}
			part, ok := out.Document().Lookup(tc.path)
			if !ok {
				t.Fatalf("missing tool result in %s", out.Document().Raw())
			}
			requireMediaPart(t, part.Bytes(), tc.want)
		})
	}
}

func TestDocumentTranslationRefusesPrivateAndUnrepresentedSources(t *testing.T) {
	const chat = `{"model":"route","max_tokens":16,"messages":[{"role":"user","content":[%s]}]}`
	const anthropic = `{"model":"route","max_tokens":16,"messages":[{"role":"user","content":[%s]}]}`
	const responses = `{"model":"route","input":[{"role":"user","content":[%s]}]}`
	const gemini = `{"contents":[{"parts":[%s]}]}`
	for _, tc := range []struct {
		source                    wire.Format
		body, part, param, detail string
	}{
		{wire.Chat, chat, `{"type":"file","file":{"file_id":"file-abc"}}`, "/messages/0/content/0", "provider"},
		{wire.Responses, responses, `{"type":"input_file","file_id":"file-abc"}`, "/input/0/content/0", "provider"},
		{wire.Anthropic, anthropic, `{"type":"document","source":{"type":"file","file_id":"file-abc"}}`, "/messages/0/content/0", "provider"},
		{wire.Gemini, gemini, `{"fileData":{"mimeType":"application/pdf","fileUri":"gs://bucket/file"}}`, "/contents/0/parts/0", "provider"},
		{wire.Gemini, gemini, `{"fileData":{"mimeType":"application/pdf","fileUri":"s3://bucket/file"}}`, "/contents/0/parts/0", "provider"},
		{wire.Gemini, gemini, `{"fileData":{"mimeType":"application/pdf","fileUri":"ftp://example.test/file.pdf"}}`, "/contents/0/parts/0", "HTTPS"},
		{wire.Gemini, gemini, `{"inlineData":{"data":"eA=="}}`, "/contents/0/parts/0", "MIME"},
	} {
		t.Run(string(tc.source)+"/"+tc.detail, func(t *testing.T) {
			request, err := Parse(tc.source, []byte(fmt.Sprintf(tc.body, tc.part)), "route")
			if err != nil {
				t.Fatal(err)
			}
			target := wire.Chat
			if tc.source == wire.Chat {
				target = wire.Anthropic
			}
			_, _, err = PrepareTarget(request, target, "", "", "model", nil, true)
			requireMediaRefusal(t, err, tc.param, tc.detail)
		})
	}
}

func TestAnthropicPlainTextDocumentTranslatesAsFile(t *testing.T) {
	request, err := Parse(wire.Anthropic, []byte(`{"model":"route","max_tokens":16,"messages":[{"role":"user","content":[{"type":"document","title":"note.txt","source":{"type":"text","media_type":"text/plain","data":"a\nb✓"}}]}]}`), "")
	if err != nil {
		t.Fatal(err)
	}
	chat, _, err := PrepareTarget(request, wire.Chat, "", "", "model", nil, false)
	if err != nil || !strings.Contains(chat.Document().Raw(), "data:text/plain;base64,") {
		t.Fatalf("chat file = %v, err=%v", chat, err)
	}
	out, _, err := PrepareTarget(request, wire.Responses, "", "", "model", nil, false)
	if err != nil {
		t.Fatal(err)
	}
	part, ok := out.Document().Lookup("/input/0/content/0")
	if !ok {
		t.Fatalf("missing file in %s", out.Document().Raw())
	}
	requireMediaPart(t, part.Bytes(), `{"type":"input_file","filename":"note.txt","file_data":"data:text/plain;base64,YQpi4pyT"}`)
}

func TestNativeFileModalityUsesAvailableMediaType(t *testing.T) {
	for _, tc := range []struct{ part, modality string }{
		{`{"type":"input_file","file_url":"https://example.test/file","filename":"photo.png"}`, "file"},
		{`{"type":"input_file","file_data":"data:image/png;base64,eA=="}`, "image"},
		{`{"type":"input_file","file_data":"data:audio/wav;base64,eA=="}`, "audio"},
	} {
		request, err := Parse(wire.Responses, []byte(`{"model":"route","input":[{"role":"user","content":[`+tc.part+`]}]}`), "")
		if err != nil {
			t.Fatal(err)
		}
		if modalities := RequestFeatures(request).Modalities; !slices.Equal(modalities, []string{tc.modality}) {
			t.Fatalf("modalities for %s = %v", tc.part, modalities)
		}
	}
}

func TestAnthropicAdvisoryFieldsStayOnNativeRequests(t *testing.T) {
	const body = `{"model":"route","max_tokens":32,"metadata":{"user_id":"source-identity"},
		"system":[{"type":"text","text":"instructions"}],
		"tools":[{"type":"custom","strict":false,"name":"clock","input_schema":{"type":"object"}}],
		"messages":[{"role":"assistant","content":[{"type":"tool_use","name":"clock","id":"call","input":{}}]},
			{"role":"user","content":[{"type":"tool_result","tool_use_id":"call","content":[{"type":"text","text":"noon"}]},{"type":"text","text":"continue"}]}]}`
	for _, marker := range []string{`"model":`, `"text":"instructions"`, `"input_schema":`, `"type":"tool_use"`, `"type":"tool_result"`, `"text":"noon"`, `"text":"continue"`} {
		t.Run(marker, func(t *testing.T) {
			source := strings.Replace(body, marker, `"cache_control":{"type":"ephemeral"},`+marker, 1)
			request, err := Parse(wire.Anthropic, []byte(source), "")
			if err != nil {
				t.Fatal(err)
			}
			translated, _, err := EncodeTarget(request, wire.Chat, "openai_compatible", "custom", "target", nil)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Contains(translated, []byte(`"name":"clock"`)) || !bytes.Contains(translated, []byte(`"parameters":{"type":"object"}`)) {
				t.Fatalf("translated tool lost its name or schema: %s", translated)
			}
			for _, field := range []string{"cache_control", "source-identity", "user_id", "metadata"} {
				if bytes.Contains(translated, []byte(field)) {
					t.Errorf("forwarded %s in %s", field, translated)
				}
			}
			native, _, err := EncodeTarget(request, wire.Anthropic, "anthropic", "anthropic", "target", nil)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Contains(native, []byte(`"cache_control"`)) || !bytes.Contains(native, []byte(`"source-identity"`)) {
				t.Errorf("native hints or identity lost: %s", native)
			}
		})
	}
	for _, metadata := range []string{`{"user_id":"id","custom":null}`, `{"custom":"value"}`, `{"user_id":{}}`} {
		request, err := Parse(wire.Anthropic, []byte(strings.Replace(body, `{"user_id":"source-identity"}`, metadata, 1)), "")
		if err != nil {
			t.Fatal(err)
		}
		_, _, err = EncodeTarget(request, wire.Chat, "openai_compatible", "custom", "target", nil)
		if refusal, ok := errors.AsType[*wire.RequestError](err); !ok || refusal.Param != "/metadata" {
			t.Errorf("expected refusal for unmapped metadata %s, got %v", metadata, err)
		}
	}
}

func TestTranslatedToolErrorsPreserveResultText(t *testing.T) {
	const body = `{"model":"route","max_tokens":32,"messages":[
		{"role":"assistant","content":[{"type":"tool_use","name":"clock","id":"call","input":{}}]},
		{"role":"user","content":[{"type":"tool_result","tool_use_id":"call","is_error":true,"content":"clock unavailable"}]}]}`
	request, err := Parse(wire.Anthropic, []byte(body), "")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		target                                     wire.Format
		kind, vendor, textPath, statusPath, status string
	}{
		{wire.Chat, "openai_compatible", "custom", "/messages/1/content", "", ""},
		{wire.Responses, "openai", "openai", "/input/1/output", "", ""},
		{wire.Gemini, "gemini", "gemini", "/contents/1/parts/0/functionResponse/response/error", "", ""},
		{wire.Bedrock, "bedrock", "amazon-bedrock", "/messages/1/content/0/toolResult/content/0/text", "/messages/1/content/0/toolResult/status", `"error"`},
	} {
		t.Run(string(tc.target), func(t *testing.T) {
			encoded, _, err := EncodeTarget(request, tc.target, tc.kind, tc.vendor, "target", nil)
			if err != nil {
				t.Fatal(err)
			}
			doc, err := oif.ParseJSON(encoded, oif.Limits{})
			if err != nil {
				t.Fatal(err)
			}
			if text, _ := doc.Lookup(tc.textPath); text.Raw() != `"clock unavailable"` {
				t.Errorf("lost result text: %s", doc.Raw())
			}
			if tc.statusPath != "" {
				if status, _ := doc.Lookup(tc.statusPath); status.Raw() != tc.status {
					t.Errorf("lost failure status: %s", doc.Raw())
				}
			}
		})
	}

	t.Run("Anthropic round trip", func(t *testing.T) {
		generation, err := decodeGeneration(wire.Anthropic, request.Document())
		if err != nil {
			t.Fatal(err)
		}
		encoded, err := encodeGeneration(generation, wire.Anthropic, "target", "generation")
		if err != nil {
			t.Fatal(err)
		}
		doc, err := oif.ParseJSON(raw(encoded), oif.Limits{})
		if err != nil {
			t.Fatal(err)
		}
		result, _ := doc.Lookup("/messages/1/content/0")
		if wire.Field(result, "is_error").Raw() != "true" || wire.StringValue(wire.Field(wire.Field(result, "content").Elem(0), "text")) != "clock unavailable" {
			t.Errorf("lost failed tool result: %s", doc.Raw())
		}
	})
}

func TestAnthropicReplyAndStreamSplitCachedInput(t *testing.T) {
	for _, tc := range []struct {
		details string
		want    map[string]int64
	}{
		{`{"cached_tokens":8,"cache_write_tokens":5}`, map[string]int64{"input_tokens": 7, "output_tokens": 3, "cache_read_input_tokens": 8, "cache_creation_input_tokens": 5}},
		{`{"cached_tokens":0}`, map[string]int64{"input_tokens": 20, "output_tokens": 3, "cache_read_input_tokens": 0}},
		{`{}`, map[string]int64{"input_tokens": 20, "output_tokens": 3}},
		{`{"cached_tokens":21}`, map[string]int64{"input_tokens": 0, "output_tokens": 3, "cache_read_input_tokens": 20}},
	} {
		t.Run(tc.details, func(t *testing.T) {
			usage := `{"prompt_tokens":20,"completion_tokens":3,"total_tokens":23,"prompt_tokens_details":` + tc.details + `}`
			check := func(t *testing.T, data []byte) {
				t.Helper()
				var event struct{ Usage map[string]int64 }
				if err := json.Unmarshal(data, &event); err != nil {
					t.Fatal(err)
				}
				if !maps.Equal(event.Usage, tc.want) {
					t.Errorf("usage = %v, want %v", event.Usage, tc.want)
				}
			}
			response := `{"id":"reply","choices":[{"index":0,"message":{"role":"assistant","content":"hello"},"finish_reason":"stop"}],"usage":` + usage + `}`
			reply, err := Decode(wire.Chat, wire.Anthropic, []byte(response), "route", "")
			if tc.want == nil {
				if err == nil {
					t.Fatal("accepted cache reads exceeding total input")
				}
			} else {
				if err != nil {
					t.Fatal(err)
				}
				check(t, reply.Body)
			}
			stream := "data: " + `{"id":"reply","choices":[{"index":0,"delta":{"content":"hello"},"finish_reason":"stop"}]}` + "\n\ndata: " + `{"choices":[],"usage":` + usage + `}` + "\n\ndata: [DONE]\n\n"
			var frames bytes.Buffer
			_, err = Stream(wire.Chat, wire.Anthropic, strings.NewReader(stream), 8192, "route", func(frame []byte) error { _, err := frames.Write(frame); return err })
			if tc.want == nil {
				if err == nil {
					t.Fatal("accepted stream cache reads exceeding total input")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			var delta []byte
			if err := sse.Decode(&frames, 8192, func(frame sse.Frame) error {
				if frame.Event != nil && *frame.Event == "message_delta" {
					delta = []byte(frame.Data)
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			check(t, delta)
		})
	}
}

func TestAudioAndVideoFileInputsAgreeWithRouteSelectors(t *testing.T) {
	for _, tc := range []struct {
		mime, modality string
	}{
		{"audio/mpeg", "audio"}, {"video/mp4", "video"}, {"video/unknown", "video"},
	} {
		t.Run(tc.modality, func(t *testing.T) {
			for _, source := range translatedMediaDialects {
				if source.format != wire.Chat && source.format != wire.Responses {
					continue
				}
				data := "data:" + tc.mime + ";base64,eA=="
				part := `{"type":"input_file","file_data":"` + data + `"}`
				if source.format == wire.Chat {
					part = `{"type":"file","file":{"file_data":"` + data + `"}}`
				}
				request, err := Parse(source.format, []byte(fmt.Sprintf(source.message, part)), "route")
				if err != nil {
					t.Fatal(err)
				}
				if got := RequestFeatures(request).Modalities; !slices.Equal(got, []string{"text", tc.modality}) {
					t.Fatalf("%s file routed as %v", tc.mime, got)
				}
				out, _, err := PrepareTarget(request, wire.Gemini, "", "", "model", nil, false)
				if err != nil {
					t.Fatal(err)
				}
				got, _ := out.Document().Lookup("/contents/0/parts/1")
				requireMediaPart(t, got.Bytes(), `{"inlineData":{"mimeType":"`+tc.mime+`","data":"eA=="}}`)
			}
		})
	}
}

func TestTranslatedMediaPreservesSourceFormatAndMetadataOrRefuses(t *testing.T) {
	for _, tc := range []struct {
		source, target     wire.Format
		body, path, detail string
	}{
		{wire.Responses, wire.Bedrock, `{"model":"route","input":[{"type":"function_call_output","call_id":"sound","output":[{"type":"input_file","file_data":"data:audio/wav;base64,eA=="}]}]}`, "/input/0/output/0", "audio"},
		{wire.Chat, wire.Gemini, `{"model":"route","messages":[{"role":"developer","content":[{"type":"input_audio","input_audio":{"format":"mp3","data":"eA=="}}]}]}`, "/messages/0/content/0", "audio"},
	} {
		t.Run(tc.detail, func(t *testing.T) {
			req, err := Parse(tc.source, []byte(tc.body), "route")
			if err != nil {
				t.Fatal(err)
			}
			_, _, err = EncodeTarget(req, tc.target, "", "", "model", nil)
			requireMediaRefusal(t, err, tc.path, tc.detail)
		})
	}
}

func TestGeminiTranslatedToolStepSignatures(t *testing.T) {
	// The validator bypass sentinel and its placement are defined by
	// https://ai.google.dev/gemini-api/docs/thought-signatures?generate-content=true,
	// verified 2026-12-02.
	const sentinel = "skip_thought_signature_validator"
	type call struct {
		Args json.RawMessage `json:"args"`
		ID   string          `json:"id"`
		Name string          `json:"name"`
	}
	type response struct {
		ID       string            `json:"id"`
		Name     string            `json:"name"`
		Response map[string]string `json:"response"`
	}
	type part struct {
		FunctionCall     *call     `json:"functionCall"`
		FunctionResponse *response `json:"functionResponse"`
		Text             string    `json:"text"`
		ThoughtSignature string    `json:"thoughtSignature"`
	}
	type content struct {
		Parts []part `json:"parts"`
		Role  string `json:"role"`
	}
	decode := func(t *testing.T, encoded []byte) []content {
		t.Helper()
		var target struct {
			Contents []content `json:"contents"`
		}
		if err := json.Unmarshal(encoded, &target); err != nil {
			t.Fatal(err)
		}
		return target.Contents
	}

	t.Run("chat history marks only the first call of each current-turn model step", func(t *testing.T) {
		body := []byte(`{"model":"route","messages":[` +
			`{"role":"user","content":"before"},` +
			`{"role":"assistant","content":null,"tool_calls":[{"id":"call-old","type":"function","function":{"name":"lookup","arguments":"{\"q\":\"old\"}"}}]},` +
			`{"role":"tool","tool_call_id":"call-old","content":"old result"},` +
			`{"role":"user","content":"now"},` +
			`{"role":"assistant","content":"checking","tool_calls":[{"id":"call-one","type":"function","function":{"name":"lookup","arguments":"{\"q\":\"one\"}"}},{"id":"call-two","type":"function","function":{"name":"lookup","arguments":"{\"q\":\"two\"}"}}]},` +
			`{"role":"tool","tool_call_id":"call-one","content":"one result"},` +
			`{"role":"tool","tool_call_id":"call-two","content":"two result"},` +
			`{"role":"assistant","content":null,"tool_calls":[{"id":"call-next","type":"function","function":{"name":"finish","arguments":"{}"}}]},` +
			`{"role":"tool","tool_call_id":"call-next","content":"next result"}` +
			`]}`)
		request, err := Parse(wire.Chat, body, "")
		if err != nil {
			t.Fatal(err)
		}
		encoded, _, err := EncodeTarget(request, wire.Gemini, "gemini", "gemini", "native-model", nil)
		if err != nil {
			t.Fatal(err)
		}
		contents := decode(t, encoded)
		if len(contents) != 8 {
			t.Fatalf("contents length = %d in %s", len(contents), encoded)
		}
		if contents[1].Role != "model" || len(contents[1].Parts) != 1 || contents[1].Parts[0].ThoughtSignature != "" {
			t.Fatalf("previous-turn call changed signature placement %s", encoded)
		}
		step := contents[4]
		if step.Role != "model" || len(step.Parts) != 3 || step.Parts[0].Text != "checking" || step.Parts[0].ThoughtSignature != "" {
			t.Fatalf("text part changed %s", encoded)
		}
		first, sibling := step.Parts[1], step.Parts[2]
		if first.FunctionCall == nil || first.FunctionCall.ID != "call-one" || first.FunctionCall.Name != "lookup" || string(first.FunctionCall.Args) != `{"q":"one"}` || first.ThoughtSignature != sentinel {
			t.Fatalf("first current-step call does not carry exactly one sentinel %s", encoded)
		}
		if sibling.FunctionCall == nil || sibling.FunctionCall.ID != "call-two" || sibling.ThoughtSignature != "" {
			t.Fatalf("parallel sibling changed %s", encoded)
		}
		results := contents[5]
		if results.Role != "user" || len(results.Parts) != 2 || results.Parts[0].FunctionResponse == nil || results.Parts[1].FunctionResponse == nil || results.Parts[0].FunctionResponse.ID != "call-one" || results.Parts[1].FunctionResponse.ID != "call-two" || results.Parts[0].ThoughtSignature != "" || results.Parts[1].ThoughtSignature != "" {
			t.Fatalf("parallel results were not grouped without signatures %s", encoded)
		}
		next := contents[6]
		if next.Role != "model" || len(next.Parts) != 1 || next.Parts[0].FunctionCall == nil || next.Parts[0].FunctionCall.ID != "call-next" || next.Parts[0].ThoughtSignature != sentinel {
			t.Fatalf("next model step first call lacks sentinel %s", encoded)
		}
		if contents[7].Role != "user" || len(contents[7].Parts) != 1 || contents[7].Parts[0].FunctionResponse == nil || contents[7].Parts[0].FunctionResponse.ID != "call-next" || contents[7].Parts[0].ThoughtSignature != "" {
			t.Fatalf("final result changed %s", encoded)
		}
	})

	t.Run("responses consecutive calls replay as one marked gemini model step", func(t *testing.T) {
		body := []byte(`{"model":"route","input":[` +
			`{"type":"message","role":"user","content":[{"type":"input_text","text":"now"}]},` +
			`{"type":"function_call","call_id":"call-one","name":"lookup","arguments":"{\"q\":\"one\"}"},` +
			`{"type":"function_call","call_id":"call-two","name":"lookup","arguments":"{\"q\":\"two\"}"},` +
			`{"type":"function_call_output","call_id":"call-one","output":"one result"},` +
			`{"type":"function_call_output","call_id":"call-two","output":"two result"}` +
			`]}`)
		request, err := Parse(wire.Responses, body, "")
		if err != nil {
			t.Fatal(err)
		}
		encoded, _, err := EncodeTarget(request, wire.Gemini, "gemini", "gemini", "native-model", nil)
		if err != nil {
			t.Fatal(err)
		}
		contents := decode(t, encoded)
		if len(contents) != 3 || contents[1].Role != "model" || len(contents[1].Parts) != 2 {
			t.Fatalf("consecutive responses calls did not form one model step %s", encoded)
		}
		if contents[1].Parts[0].FunctionCall == nil || contents[1].Parts[0].FunctionCall.ID != "call-one" || contents[1].Parts[0].ThoughtSignature != sentinel || contents[1].Parts[1].FunctionCall == nil || contents[1].Parts[1].FunctionCall.ID != "call-two" || contents[1].Parts[1].ThoughtSignature != "" {
			t.Fatalf("responses model step signature placement changed %s", encoded)
		}
		if contents[2].Role != "user" || len(contents[2].Parts) != 2 || contents[2].Parts[0].FunctionResponse == nil || contents[2].Parts[1].FunctionResponse == nil || contents[2].Parts[0].FunctionResponse.ID != "call-one" || contents[2].Parts[1].FunctionResponse.ID != "call-two" {
			t.Fatalf("responses results were not grouped in one user step %s", encoded)
		}
	})

	t.Run("anthropic history keeps text between signed and unsigned calls", func(t *testing.T) {
		body := []byte(`{"model":"route","max_tokens":12,"messages":[` +
			`{"role":"user","content":"check"},` +
			`{"role":"assistant","content":[{"type":"tool_use","id":"call-one","name":"lookup","input":{"q":"one"}},{"type":"text","text":"between"},{"type":"tool_use","id":"call-two","name":"finish","input":{}}]},` +
			`{"role":"user","content":[{"type":"tool_result","tool_use_id":"call-one","content":"one result"},{"type":"tool_result","tool_use_id":"call-two","content":"two result"}]}` +
			`]}`)
		request, err := Parse(wire.Anthropic, body, "")
		if err != nil {
			t.Fatal(err)
		}
		encoded, _, err := EncodeTarget(request, wire.Gemini, "gemini", "gemini", "native-model", nil)
		if err != nil {
			t.Fatal(err)
		}
		contents := decode(t, encoded)
		if len(contents) != 3 {
			t.Fatalf("contents length = %d in %s", len(contents), encoded)
		}
		step := contents[1]
		if step.Role != "model" || len(step.Parts) != 3 {
			t.Fatalf("model step shape changed %s", encoded)
		}
		first, middle, second := step.Parts[0], step.Parts[1], step.Parts[2]
		if first.FunctionCall == nil || first.FunctionCall.ID != "call-one" || first.FunctionCall.Name != "lookup" || string(first.FunctionCall.Args) != `{"q":"one"}` || first.ThoughtSignature != sentinel || first.Text != "" || first.FunctionResponse != nil {
			t.Fatalf("first call is not exactly the signed first part %s", encoded)
		}
		if middle.FunctionCall != nil || middle.FunctionResponse != nil || middle.Text != "between" || middle.ThoughtSignature != "" {
			t.Fatalf("text between calls changed order or gained a signature %s", encoded)
		}
		if second.FunctionCall == nil || second.FunctionCall.ID != "call-two" || second.FunctionCall.Name != "finish" || string(second.FunctionCall.Args) != `{}` || second.ThoughtSignature != "" || second.Text != "" || second.FunctionResponse != nil {
			t.Fatalf("second call is not exactly the unsigned third part %s", encoded)
		}
		results := contents[2]
		if results.Role != "user" || len(results.Parts) != 2 || results.Parts[0].FunctionResponse == nil || results.Parts[1].FunctionResponse == nil || results.Parts[0].FunctionResponse.ID != "call-one" || results.Parts[1].FunctionResponse.ID != "call-two" {
			t.Fatalf("matching results were not grouped in order %s", encoded)
		}
	})

	t.Run("native provider signatures pass through unchanged", func(t *testing.T) {
		body := []byte(`{"contents":[{"role":"user","parts":[{"text":"now"}]},{"role":"model","parts":[{"functionCall":{"args":{"q":"one"},"id":"call-one","name":"lookup"},"thoughtSignature":"encrypted-provider-signature"},{"functionCall":{"args":{},"id":"call-two","name":"lookup"}}]},{"role":"user","parts":[{"functionResponse":{"id":"call-one","name":"lookup","response":{"output":"one result"}}},{"functionResponse":{"id":"call-two","name":"lookup","response":{"output":"two result"}}}]}]}`)
		request, err := Parse(wire.Gemini, body, "route")
		if err != nil {
			t.Fatal(err)
		}
		encoded, _, err := EncodeTarget(request, wire.Gemini, "gemini", "gemini", "native-model", nil)
		if err != nil {
			t.Fatal(err)
		}
		if string(encoded) != string(body) {
			t.Fatalf("native Gemini request changed\n got %s\nwant %s", encoded, body)
		}
	})
}

func TestResponsesNamedToolChoiceSelectsFunctionOnTranslatedRoutes(t *testing.T) {
	t.Parallel()
	r, err := Parse(wire.Responses, []byte(`{"model":"route","input":"hello","max_output_tokens":32,"tools":[{"type":"function","name":"greet","parameters":{"type":"object"}}],"tool_choice":{"type":"function","name":"greet"}}`), "")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		target     wire.Format
		kind, path string
	}{
		{wire.Chat, "openai", "/tool_choice/function/name"},
		{wire.Anthropic, "anthropic", "/tool_choice/name"},
		{wire.Gemini, "gemini", "/toolConfig/functionCallingConfig/allowedFunctionNames/0"},
		{wire.Bedrock, "bedrock", "/toolConfig/toolChoice/tool/name"},
	} {
		body, _, err := EncodeTarget(r, tc.target, tc.kind, tc.kind, "served", nil)
		if err != nil {
			t.Fatal(err)
		}
		doc, err := oif.ParseJSON(body, oif.Limits{})
		if err != nil {
			t.Fatal(err)
		}
		name, _ := doc.Lookup(tc.path)
		if wire.StringValue(name) != "greet" {
			t.Errorf("%s omitted named choice: %s", tc.target, body)
		}
	}
}

func TestTranslatedToolHistoryKeepsBlockOrder(t *testing.T) {
	t.Parallel()
	r, err := Parse(wire.Anthropic, []byte(`{"model":"route","max_tokens":12,"messages":[{"role":"user","content":"check"},{"role":"assistant","content":[{"type":"text","text":"before"},{"type":"tool_use","id":"a","name":"read","input":{}},{"type":"text","text":"after"}]},{"role":"user","content":[{"type":"tool_result","tool_use_id":"a","content":"ok"}]}]}`), "")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		target wire.Format
		kind   string
		paths  []string
	}{
		{wire.Gemini, "gemini", []string{"/contents/1/parts/0/text", "/contents/1/parts/1/functionCall/name", "/contents/1/parts/2/text"}},
		{wire.Bedrock, "bedrock", []string{"/messages/1/content/0/text", "/messages/1/content/1/toolUse/name", "/messages/1/content/2/text"}},
		{wire.Responses, "openai", []string{"/input/1/content/0/text", "/input/2/name", "/input/3/content/0/text"}},
	} {
		body, _, err := EncodeTarget(r, tc.target, tc.kind, tc.kind, "served", nil)
		if err != nil {
			t.Fatal(err)
		}
		doc, err := oif.ParseJSON(body, oif.Limits{})
		if err != nil {
			t.Fatal(err)
		}
		for i, want := range []string{"before", "read", "after"} {
			value, _ := doc.Lookup(tc.paths[i])
			if wire.StringValue(value) != want {
				t.Errorf("%s reordered transcript: %s", tc.target, body)
				break
			}
		}
	}
}

func TestTranslatedNullableSchemaAcceptsNullAndItsOriginalValues(t *testing.T) {
	t.Parallel()
	request, err := Parse(wire.Gemini, []byte(`{"contents":[{"parts":[{"text":"extract"}]}],"generationConfig":{"responseMimeType":"application/json","responseSchema":{"type":"OBJECT","properties":{"note":{"type":"STRING","enum":["known"],"nullable":true}},"required":["note"]}}}`), "route")
	if err != nil {
		t.Fatal(err)
	}
	body, _, err := EncodeTarget(request, wire.Chat, "openai", "openai", "served", nil)
	if err != nil {
		t.Fatal(err)
	}
	doc, err := oif.ParseJSON(body, oif.Limits{})
	if err != nil {
		t.Fatal(err)
	}
	field, _ := doc.Lookup("/response_format/json_schema/schema")
	var definition map[string]any
	if err := json.Unmarshal(field.Bytes(), &definition); err != nil {
		t.Fatal(err)
	}
	compiler := jsonschema.NewCompiler()
	const resource = "urn:example:translated-schema"
	if err := compiler.AddResource(resource, definition); err != nil {
		t.Fatal(err)
	}
	schema, err := compiler.Compile(resource)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		note  any
		valid bool
	}{{nil, true}, {"known", true}, {"unknown", false}} {
		err := schema.Validate(map[string]any{"note": tc.note})
		if (err == nil) != tc.valid {
			t.Errorf("note %v: want valid %v, got %v", tc.note, tc.valid, err)
		}
	}
}
