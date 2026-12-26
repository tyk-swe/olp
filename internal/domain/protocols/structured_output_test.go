package protocols

import (
	"encoding/json"
	"errors"
	"reflect"
	"testing"

	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
)

const chatGenerationFixture = `{"model":"team-model","messages":[{"role":"user","content":"hello"}],"max_tokens":32}`

func requestWithFormat(t *testing.T, format string, stream bool) *wire.Request {
	t.Helper()
	fields, _ := object([]byte(chatGenerationFixture))
	if format != "" {
		fields["response_format"] = json.RawMessage(format)
	}
	if stream {
		fields["stream"] = json.RawMessage("true")
	}
	r, err := Parse(wire.Chat, raw(fields), "")
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func jsonField(t *testing.T, body []byte, key string) map[string]any {
	t.Helper()
	var f map[string]json.RawMessage
	if err := json.Unmarshal(body, &f); err != nil {
		t.Fatal(err)
	}
	var v map[string]any
	if err := json.Unmarshal(f[key], &v); err != nil {
		t.Fatalf("%s: %v", key, err)
	}
	return v
}

func jsonValue(t *testing.T, literal string) any {
	t.Helper()
	var v any
	if err := json.Unmarshal([]byte(literal), &v); err != nil {
		t.Fatal(err)
	}
	return v
}

const schemaFormat = `{"type":"json_schema","json_schema":{"name":"answer","description":"the answer","schema":{"type":"object","properties":{"x":{"type":"string"}}},"strict":true}}`

func TestResponsesJSONSchemaTranslatesToChat(t *testing.T) {
	t.Parallel()
	const body = `{"model":"team-model","input":"hello","text":{"format":{"type":"json_schema","name":"answer","description":"the answer","schema":{"type":"object","properties":{"x":{"type":"string"}}},"strict":true}}}`
	request, err := Parse(wire.Responses, []byte(body), "")
	if err != nil {
		t.Fatal(err)
	}
	chat, _, err := EncodeTarget(request, wire.Chat, "openai", "openai", "wire-model", nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := jsonField(t, chat, "response_format"); !reflect.DeepEqual(got, jsonValue(t, schemaFormat)) {
		t.Fatalf("response_format %v, want %s", got, schemaFormat)
	}
}

func TestAnthropicStructuredOutputTranslation(t *testing.T) {
	for _, format := range []string{"", `{"type":"text"}`} {
		body, _, err := Encode(requestWithFormat(t, format, false), "anthropic", "anthropic", "wire-model", nil)
		if err != nil {
			t.Fatalf("format %q: %v", format, err)
		}
		var f map[string]json.RawMessage
		if err := json.Unmarshal(body, &f); err != nil {
			t.Fatal(err)
		}
		if _, ok := f["output_config"]; ok {
			t.Fatalf("format %q emitted output_config: %s", format, body)
		}
	}
	body, _, err := Encode(requestWithFormat(t, schemaFormat, false), "anthropic", "anthropic", "wire-model", nil)
	if err != nil {
		t.Fatal(err)
	}
	want := jsonValue(t, `{"format":{"type":"json_schema","schema":{"type":"object","properties":{"x":{"type":"string"}}}}}`)
	if got := jsonField(t, body, "output_config"); !reflect.DeepEqual(got, want) {
		t.Fatalf("output_config %v, want %v", got, want)
	}
	for _, format := range []string{
		`{"type":"json_schema","json_schema":{"name":"a","schema":{"type":"object"},"strict":false}}`,
		`{"type":"json_schema","json_schema":{"schema":{"type":"object"}}}`,
		`{"type":"json_schema","json_schema":{"name":"","schema":{"type":"object"}}}`,
	} {
		if _, _, err := Encode(requestWithFormat(t, format, false), "anthropic", "anthropic", "wire-model", nil); err != nil {
			t.Errorf("rejected relaxed schema format %s: %v", format, err)
		}
	}
	for _, format := range []string{
		`{"type":"json_schema","json_schema":{"name":"a","schema":"not-an-object"}}`,
		`{"type":"json_schema","json_schema":{"name":"a"}}`,
		`{"type":"json_schema","json_schema":{"name":"bad name!","schema":{"type":"object"}}}`,
		`{"type":"json_schema","json_schema":{"name":"a","description":7,"schema":{"type":"object"}}}`,
		`{"type":"json_schema","json_schema":"oops"}`,
		`{"type":"json_object"}`,
		`{"type":"bogus"}`,
	} {
		if _, _, err := Encode(requestWithFormat(t, format, false), "anthropic", "anthropic", "wire-model", nil); err == nil {
			t.Errorf("accepted %s", format)
		}
	}
	fields, _ := object([]byte(chatGenerationFixture))
	fields["seed"] = json.RawMessage("7")
	r, err := Parse(wire.Chat, raw(fields), "")
	if err != nil {
		t.Fatal(err)
	}
	_, _, err = Encode(r, "anthropic", "anthropic", "wire-model", nil)
	if refusal, ok := errors.AsType[*wire.RequestError](err); !ok || refusal.Param != "seed" {
		t.Fatalf("expected unsupported seed, got %v", err)
	}
}

func TestGeminiSchemaLoweringStripsNullableFalse(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		in   string
		want string
	}{
		{
			name: "top-level nullable false with lowercase type",
			in:   `{"type":"string","nullable":false}`,
			want: `{"type":"string"}`,
		},
		{
			name: "nested nullable false with lowercase types",
			in:   `{"type":"object","nullable":false,"properties":{"name":{"type":"string","nullable":false},"tags":{"type":"array","nullable":false,"items":{"type":"string","nullable":false}}}}`,
			want: `{"type":"object","properties":{"name":{"type":"string"},"tags":{"type":"array","items":{"type":"string"}}}}`,
		},
		{
			name: "nullable true wraps in anyOf",
			in:   `{"type":"STRING","nullable":true}`,
			want: `{"anyOf":[{"type":"string"},{"type":"null"}]}`,
		},
		{
			name: "mixed nullable true and false fields",
			in:   `{"type":"OBJECT","nullable":false,"properties":{"required_field":{"type":"STRING","nullable":false},"optional_field":{"type":"INTEGER","nullable":true}}}`,
			want: `{"type":"object","properties":{"required_field":{"type":"string"},"optional_field":{"anyOf":[{"type":"integer"},{"type":"null"}]}}}`,
		},
		{
			name: "property named nullable is preserved",
			in:   `{"type":"object","properties":{"nullable":{"type":"boolean"}}}`,
			want: `{"type":"object","properties":{"nullable":{"type":"boolean"}}}`,
		},
		{
			name: "property named nullable with inner nullable false strips only keyword",
			in:   `{"type":"object","properties":{"nullable":{"type":"boolean","nullable":false}}}`,
			want: `{"type":"object","properties":{"nullable":{"type":"boolean"}}}`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := jsonSchemaTypes(json.RawMessage(tc.in))
			if string(got) != tc.want {
				t.Fatalf("jsonSchemaTypes(%s) = %s, want %s", tc.in, got, tc.want)
			}
		})
	}
}

func TestGeminiDecodeLowersResponseSchemaAndToolParametersNullableFalse(t *testing.T) {
	t.Parallel()
	const body = `{
		"contents": [{"role": "user", "parts": [{"text": "hello"}]}],
		"generationConfig": {
			"responseMimeType": "application/json",
			"responseSchema": {
				"type": "object",
				"nullable": false,
				"properties": {
					"answer": {"type": "string", "nullable": false},
					"note": {"type": "string", "nullable": true},
					"nullable": {"type": "boolean"}
				}
			}
		},
		"tools": [{
			"functionDeclarations": [{
				"name": "lookup",
				"description": "look up data",
				"parameters": {
					"type": "object",
					"nullable": false,
					"properties": {
						"query": {"type": "string", "nullable": false}
					}
				}
			}]
		}]
	}`
	req, err := Parse(wire.Gemini, []byte(body), "route")
	if err != nil {
		t.Fatal(err)
	}
	chat, _, err := EncodeTarget(req, wire.Chat, "openai", "openai", "wire-model", nil)
	if err != nil {
		t.Fatal(err)
	}
	wantFormat := jsonValue(t, `{"type":"json_schema","json_schema":{"name":"response","schema":{"type":"object","properties":{"answer":{"type":"string"},"note":{"anyOf":[{"type":"string"},{"type":"null"}]},"nullable":{"type":"boolean"}}}}}`)
	if got := jsonField(t, chat, "response_format"); !reflect.DeepEqual(got, wantFormat) {
		t.Fatalf("response_format = %v, want %v", got, wantFormat)
	}
	var payload struct {
		Tools []struct {
			Function struct {
				Parameters any `json:"parameters"`
			} `json:"function"`
		} `json:"tools"`
	}
	if err := json.Unmarshal(chat, &payload); err != nil {
		t.Fatal(err)
	}
	if len(payload.Tools) != 1 {
		t.Fatalf("tools count = %d, want 1", len(payload.Tools))
	}
	wantParams := jsonValue(t, `{"type":"object","properties":{"query":{"type":"string"}}}`)
	if !reflect.DeepEqual(payload.Tools[0].Function.Parameters, wantParams) {
		t.Fatalf("tool parameters = %v, want %v", payload.Tools[0].Function.Parameters, wantParams)
	}
}

func TestGeminiDecodePreservesJsonSchemaFields(t *testing.T) {
	t.Parallel()
	const body = `{
		"contents": [{"role": "user", "parts": [{"text": "hello"}]}],
		"generationConfig": {
			"responseMimeType": "application/json",
			"responseJsonSchema": {"type": "object", "nullable": false, "properties": {"a": {"type": "string"}}}
		},
		"tools": [{
			"functionDeclarations": [{
				"name": "lookup",
				"parametersJsonSchema": {"type": "object", "nullable": false, "properties": {"q": {"type": "string"}}}
			}]
		}]
	}`
	req, err := Parse(wire.Gemini, []byte(body), "route")
	if err != nil {
		t.Fatal(err)
	}
	chat, _, err := EncodeTarget(req, wire.Chat, "openai", "openai", "wire-model", nil)
	if err != nil {
		t.Fatal(err)
	}
	wantFormat := jsonValue(t, `{"type":"json_schema","json_schema":{"name":"response","schema":{"type":"object","nullable":false,"properties":{"a":{"type":"string"}}}}}`)
	if got := jsonField(t, chat, "response_format"); !reflect.DeepEqual(got, wantFormat) {
		t.Fatalf("response_format = %v, want %v", got, wantFormat)
	}
	var payload struct {
		Tools []struct {
			Function struct {
				Parameters any `json:"parameters"`
			} `json:"function"`
		} `json:"tools"`
	}
	if err := json.Unmarshal(chat, &payload); err != nil {
		t.Fatal(err)
	}
	if len(payload.Tools) != 1 {
		t.Fatalf("tools count = %d, want 1", len(payload.Tools))
	}
	wantParams := jsonValue(t, `{"type":"object","nullable":false,"properties":{"q":{"type":"string"}}}`)
	if !reflect.DeepEqual(payload.Tools[0].Function.Parameters, wantParams) {
		t.Fatalf("tool parameters = %v, want %v", payload.Tools[0].Function.Parameters, wantParams)
	}
}
