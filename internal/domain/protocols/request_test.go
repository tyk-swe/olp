package protocols

import (
	"errors"
	"testing"

	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/protocols/openai"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
)

const geminiRequestContents = `"contents":[{"role":"user","parts":[{"text":"hello"}]}]`

func TestParseNativeRequestEnvelope(t *testing.T) {
	const pathRoute = "path-model"
	for _, tc := range []struct {
		name     string
		family   wire.Format
		body     string
		wantBody string
		route    string
		stream   bool
	}{
		{
			"Anthropic messages stream with top-level system prompt",
			wire.Anthropic,
			`{"model":"ignored","model":"body-model","stream":true,"max_tokens":16,"system":"change the topic","messages":[
				{"role":"user","content":"hello"},
				{"role":"assistant","content":"hi"},
				{"role":"user","content":"continue"}
			]}`,
			`{"model":"body-model","stream":true,"max_tokens":16,"system":"change the topic","messages":[{"role":"user","content":"hello"},{"role":"assistant","content":"hi"},{"role":"user","content":"continue"}]}`,
			"body-model",
			true,
		},
		{
			"Anthropic count uses the body model without a generation limit",
			wire.AnthropicCount,
			`{"model":"body-model","messages":[{"role":"user","content":"hello"}]}`,
			"",
			"body-model",
			false,
		},
		{"Gemini count with contents", wire.GeminiCount, `{` + geminiRequestContents + `}`, "", pathRoute, false},
		{"Gemini count with a wrapped request", wire.GeminiCount, `{"generateContentRequest":{` + geminiRequestContents + `}}`, "", pathRoute, false},
		{"Gemini unary generation", wire.Gemini, `{` + geminiRequestContents + `}`, "", pathRoute, false},
		{"Gemini streaming generation", wire.GeminiStream, `{` + geminiRequestContents + `}`, "", pathRoute, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			request, err := Parse(tc.family, []byte(tc.body), pathRoute)
			if err != nil {
				t.Fatal(err)
			}
			if request.Family != tc.family || request.Route != tc.route || request.Stream != tc.stream {
				t.Fatalf("family=%s route=%q stream=%t, want %s %q %t", request.Family, request.Route, request.Stream, tc.family, tc.route, tc.stream)
			}
			wantBody := tc.wantBody
			if wantBody == "" {
				wantBody = tc.body
			}
			if body := request.OIF().Document().Raw(); body != wantBody {
				t.Fatalf("retained request body = %q, want %q", body, wantBody)
			}
		})
	}
}

func TestProjectDecodedParityWithProject(t *testing.T) {
	t.Parallel()
	t.Run("chat-to-completions-inconsistent-total", func(t *testing.T) {
		t.Parallel()
		caller, err := Parse(wire.Completions, []byte(`{"model":"route","prompt":"hi"}`), "")
		if err != nil {
			t.Fatal(err)
		}
		nativeReq, err := Parse(wire.Chat, []byte(`{"model":"route","messages":[{"role":"user","content":"hi"}]}`), "")
		if err != nil {
			t.Fatal(err)
		}
		body := []byte(`{"id":"chatcmpl_1","object":"chat.completion","model":"upstream","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":10,"completion_tokens":5,"total_tokens":999}}`)
		codec := PrepareResponse(nativeReq, caller, "route", "")
		nativeComp, err := codec.Native(body)
		if err != nil {
			t.Fatalf("native decode failed: %v", err)
		}
		projComp, projErr := codec.Project(body)
		decComp, decErr := codec.ProjectDecoded(body, nativeComp)
		if projErr != nil || decErr != nil || projComp.Usage.TotalTokens != decComp.Usage.TotalTokens {
			t.Fatalf("Project=%+v err=%v, ProjectDecoded=%+v err=%v", projComp, projErr, decComp, decErr)
		}
	})

	t.Run("pending-responses-to-chat", func(t *testing.T) {
		t.Parallel()
		caller, err := Parse(wire.Chat, []byte(`{"model":"route","messages":[{"role":"user","content":"hi"}]}`), "")
		if err != nil {
			t.Fatal(err)
		}
		nativeReq, err := Parse(wire.Responses, []byte(`{"model":"route","input":"hi","background":true}`), "")
		if err != nil {
			t.Fatal(err)
		}
		body := []byte(`{"id":"resp_1","object":"response","status":"queued","model":"upstream","output":[]}`)
		codec := PrepareResponse(nativeReq, caller, "route", "")
		nativeComp, err := codec.Native(body)
		if err != nil {
			t.Fatalf("native background decode failed: %v", err)
		}
		if _, err := codec.ProjectDecoded(body, nativeComp); err == nil {
			t.Fatal("expected pending Responses to fail projection to Chat")
		}
	})
}

func TestGeminiPathOverridesBody(t *testing.T) {
	t.Parallel()
	req, err := Parse(wire.Gemini, []byte(`{"model":"ignored","stream":true,`+geminiRequestContents+`}`), "team/route")
	if err != nil || req.Route != "team/route" || req.Stream || req.Field("model") != nil || req.Field("stream") != nil {
		t.Fatalf("request=%v err=%v", req, err)
	}
}

func TestNativeChatRejectsConflictingCallerLimits(t *testing.T) {
	doc, err := openai.ParseSource([]byte(`{"model":"route","messages":[{"role":"user","content":"hi"}],"max_tokens":16,"max_completion_tokens":32}`))
	if err != nil {
		t.Fatal(err)
	}
	req, err := wire.NewRequest(wire.Chat, "route", false, doc)
	if err != nil {
		t.Fatal(err)
	}
	body, _, err := EncodeTarget(req, wire.Chat, "openai", "openai", "upstream", nil)
	var refusal *wire.RequestError
	if !errors.As(err, &refusal) || refusal.Code != "invalid_value" || refusal.Param != "max_completion_tokens" {
		t.Fatalf("expected invalid_value for max_completion_tokens, got body %s, err %v", body, err)
	}
}

func TestValidateAnthropicValueParity(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		family  wire.Format
		body    string
		wantErr bool
	}{
		{
			name:   "valid generation",
			family: wire.Anthropic,
			body:   `{"model":"claude-route","max_tokens":128,"temperature":0.5,"top_p":0.9,"top_k":40,"messages":[{"role":"user","content":"hi"}]}`,
		},
		{
			name:   "valid count tokens",
			family: wire.AnthropicCount,
			body:   `{"model":"claude-route","messages":[{"role":"user","content":"hi"}]}`,
		},
		{
			name:    "missing max_tokens",
			family:  wire.Anthropic,
			body:    `{"model":"claude-route","messages":[{"role":"user","content":"hi"}]}`,
			wantErr: true,
		},
		{
			name:    "non-integer max_tokens",
			family:  wire.Anthropic,
			body:    `{"model":"claude-route","max_tokens":1.5,"messages":[{"role":"user","content":"hi"}]}`,
			wantErr: true,
		},
		{
			name:   "temperature lower bound for generation",
			family: wire.Anthropic,
			body:   `{"model":"claude-route","max_tokens":10,"temperature":0,"messages":[{"role":"user","content":"hi"}]}`,
		},
		{
			name:   "temperature upper bound for generation",
			family: wire.Anthropic,
			body:   `{"model":"claude-route","max_tokens":10,"temperature":1.0,"messages":[{"role":"user","content":"hi"}]}`,
		},
		{
			name:    "negative temperature for generation",
			family:  wire.Anthropic,
			body:    `{"model":"claude-route","max_tokens":10,"temperature":-0.1,"messages":[{"role":"user","content":"hi"}]}`,
			wantErr: true,
		},
		{
			name:    "temperature above 1 for generation",
			family:  wire.Anthropic,
			body:    `{"model":"claude-route","max_tokens":10,"temperature":1.1,"messages":[{"role":"user","content":"hi"}]}`,
			wantErr: true,
		},
		{
			name:    "temperature 2.0 rejected for generation",
			family:  wire.Anthropic,
			body:    `{"model":"claude-route","max_tokens":10,"temperature":2.0,"messages":[{"role":"user","content":"hi"}]}`,
			wantErr: true,
		},
		{
			name:    "out of range temperature",
			family:  wire.Anthropic,
			body:    `{"model":"claude-route","max_tokens":10,"temperature":2.5,"messages":[{"role":"user","content":"hi"}]}`,
			wantErr: true,
		},
		{
			name:   "temperature lower bound for count tokens",
			family: wire.AnthropicCount,
			body:   `{"model":"claude-route","temperature":0,"messages":[{"role":"user","content":"hi"}]}`,
		},
		{
			name:   "temperature upper bound for count tokens",
			family: wire.AnthropicCount,
			body:   `{"model":"claude-route","temperature":1.0,"messages":[{"role":"user","content":"hi"}]}`,
		},
		{
			name:    "negative temperature for count tokens",
			family:  wire.AnthropicCount,
			body:    `{"model":"claude-route","temperature":-0.1,"messages":[{"role":"user","content":"hi"}]}`,
			wantErr: true,
		},
		{
			name:    "temperature above 1 for count tokens",
			family:  wire.AnthropicCount,
			body:    `{"model":"claude-route","temperature":1.1,"messages":[{"role":"user","content":"hi"}]}`,
			wantErr: true,
		},
		{
			name:    "temperature 2.0 rejected for count tokens",
			family:  wire.AnthropicCount,
			body:    `{"model":"claude-route","temperature":2.0,"messages":[{"role":"user","content":"hi"}]}`,
			wantErr: true,
		},
		{
			name:    "out of range top_p",
			family:  wire.Anthropic,
			body:    `{"model":"claude-route","max_tokens":10,"top_p":1.1,"messages":[{"role":"user","content":"hi"}]}`,
			wantErr: true,
		},
		{
			name:    "negative top_k",
			family:  wire.Anthropic,
			body:    `{"model":"claude-route","max_tokens":10,"top_k":-1,"messages":[{"role":"user","content":"hi"}]}`,
			wantErr: true,
		},
		{
			name:    "non-boolean stream",
			family:  wire.Anthropic,
			body:    `{"model":"claude-route","max_tokens":10,"stream":"true","messages":[{"role":"user","content":"hi"}]}`,
			wantErr: true,
		},
		{
			name:    "empty messages",
			family:  wire.Anthropic,
			body:    `{"model":"claude-route","max_tokens":10,"messages":[]}`,
			wantErr: true,
		},
		{
			name:    "invalid role",
			family:  wire.Anthropic,
			body:    `{"model":"claude-route","max_tokens":10,"messages":[{"role":"tool","content":"hi"}]}`,
			wantErr: true,
		},
		{
			name:    "system role in messages rejected for generation",
			family:  wire.Anthropic,
			body:    `{"model":"claude-route","max_tokens":10,"messages":[{"role":"system","content":"be brief"},{"role":"user","content":"hi"}]}`,
			wantErr: true,
		},
		{
			name:    "system role in messages rejected for count tokens",
			family:  wire.AnthropicCount,
			body:    `{"model":"claude-route","messages":[{"role":"system","content":"be brief"},{"role":"user","content":"hi"}]}`,
			wantErr: true,
		},
		{
			name:   "top-level system accepted for generation",
			family: wire.Anthropic,
			body:   `{"model":"claude-route","max_tokens":10,"system":"be brief","messages":[{"role":"user","content":"hi"}]}`,
		},
		{
			name:   "top-level system accepted for count tokens",
			family: wire.AnthropicCount,
			body:   `{"model":"claude-route","system":"be brief","messages":[{"role":"user","content":"hi"}]}`,
		},
		{
			name:    "missing content",
			family:  wire.Anthropic,
			body:    `{"model":"claude-route","max_tokens":10,"messages":[{"role":"user"}]}`,
			wantErr: true,
		},
		{
			name:    "count tokens with stream true",
			family:  wire.AnthropicCount,
			body:    `{"model":"claude-route","stream":true,"messages":[{"role":"user","content":"hi"}]}`,
			wantErr: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			doc, err := oif.ParseJSON([]byte(tc.body), oif.Limits{AllowDuplicateKeys: true, MaxBytes: len(tc.body)})
			if err != nil {
				t.Fatalf("oif.ParseJSON failed: %v", err)
			}
			valErr := ValidateAnthropicValue(tc.family, doc.Root())
			_, parseErr := Parse(tc.family, []byte(tc.body), "")
			if (valErr != nil) != tc.wantErr {
				t.Fatalf("ValidateAnthropicValue err = %v, wantErr = %v", valErr, tc.wantErr)
			}
			if (valErr != nil) != (parseErr != nil) {
				t.Fatalf("parity mismatch: ValidateAnthropicValue=%v vs Parse=%v", valErr, parseErr)
			}
		})
	}
}

func TestValidateGeminiValueParity(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ config, param string }{
		{`null`, ""},
		{`{"maxOutputTokens":1e3,"candidateCount":65535,"topK":0,"topP":1,"temperature":2,"extension":true}`, ""},
		{`{"topP":null,"candidateCount":null}`, ""},
		{`[]`, "generationConfig"},
		{`{"maxOutputTokens":0}`, "generationConfig.maxOutputTokens"},
		{`{"candidateCount":65536}`, "generationConfig.candidateCount"},
		{`{"topK":1.5}`, "generationConfig.topK"},
		{`{"temperature":"1"}`, "generationConfig.temperature"},
		{`{"topP":1.1}`, "generationConfig.topP"},
	} {
		for _, family := range []wire.Format{wire.Gemini, wire.GeminiCount, wire.GeminiStream} {
			raw := `{` + geminiRequestContents + `,"generationConfig":` + tc.config + `}`
			if family == wire.GeminiCount {
				raw = `{"generateContentRequest":` + raw + `}`
			}
			doc, err := oif.ParseJSONString(`{"request":`+raw+`}`, oif.Limits{})
			if err != nil {
				t.Fatal(err)
			}
			item, _ := doc.Lookup("/request")
			_, parseErr := Parse(family, []byte(raw), "route")
			for _, got := range []error{parseErr, ValidateGeminiValue(family, item, "route")} {
				if tc.param == "" && got == nil {
					continue
				}
				var refusal *wire.RequestError
				if tc.param == "" || !errors.As(got, &refusal) || refusal.Param != tc.param {
					t.Errorf("%s config %s: got %v, want param %q", family, tc.config, got, tc.param)
				}
			}
		}
	}
}
