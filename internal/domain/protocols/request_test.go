package protocols

import (
	"errors"
	"testing"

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
			"Anthropic messages stream with a system message between turns",
			wire.Anthropic,
			`{"model":"ignored","model":"body-model","stream":true,"max_tokens":16,"messages":[
				{"role":"user","content":"hello"},
				{"role":"assistant","content":"hi"},
				{"role":"system","content":"change the topic"},
				{"role":"user","content":"continue"}
			]}`,
			`{"model":"body-model","stream":true,"max_tokens":16,"messages":[{"role":"user","content":"hello"},{"role":"assistant","content":"hi"},{"role":"system","content":"change the topic"},{"role":"user","content":"continue"}]}`,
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
