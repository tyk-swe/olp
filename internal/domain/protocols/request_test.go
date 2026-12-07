package protocols

import (
	"encoding/json"
	"errors"
	"testing"

	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/domain/vendors"
)

const geminiRequestContents = `"contents":[{"role":"user","parts":[{"text":"hello"}]}]`

func TestParseNativeRequestEnvelope(t *testing.T) {
	const pathRoute = "path-model"
	for _, tc := range []struct {
		name   string
		family wire.Format
		body   string
		route  string
		stream bool
	}{
		{
			"Anthropic messages stream with a system message between turns",
			wire.Anthropic,
			`{"model":"body-model","stream":true,"max_tokens":16,"messages":[
				{"role":"user","content":"hello"},
				{"role":"assistant","content":"hi"},
				{"role":"system","content":"change the topic"},
				{"role":"user","content":"continue"}
			]}`,
			"body-model",
			true,
		},
		{
			"Anthropic count uses the body model without a generation limit",
			wire.AnthropicCount,
			`{"model":"body-model","messages":[{"role":"user","content":"hello"}]}`,
			"body-model",
			false,
		},
		{"Gemini count with contents", wire.GeminiCount, `{` + geminiRequestContents + `}`, pathRoute, false},
		{"Gemini count with a wrapped request", wire.GeminiCount, `{"generateContentRequest":{` + geminiRequestContents + `}}`, pathRoute, false},
		{"Gemini unary generation", wire.Gemini, `{` + geminiRequestContents + `}`, pathRoute, false},
		{"Gemini streaming generation", wire.GeminiStream, `{` + geminiRequestContents + `}`, pathRoute, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			request, err := Parse(tc.family, []byte(tc.body), pathRoute)
			if err != nil {
				t.Fatal(err)
			}
			if request.Family != tc.family || request.Route != tc.route || request.Stream != tc.stream {
				t.Fatalf("family=%s route=%q stream=%t, want %s %q %t", request.Family, request.Route, request.Stream, tc.family, tc.route, tc.stream)
			}
			if body := request.OIF().Document().Raw(); body != tc.body {
				t.Fatalf("retained request body = %q, want %q", body, tc.body)
			}
		})
	}
}

func TestParseNativeRequestRejectsInvalidEnvelopes(t *testing.T) {
	for _, tc := range []struct {
		name      string
		family    wire.Format
		body      string
		pathRoute string
		param     string
	}{
		{
			"Anthropic count cannot stream",
			wire.AnthropicCount,
			`{"model":"route","stream":true,"messages":[{"role":"user","content":"hello"}]}`,
			"",
			"stream",
		},
		{
			"Anthropic generation needs a token limit",
			wire.Anthropic,
			`{"model":"route","messages":[{"role":"user","content":"hello"}]}`,
			"",
			"max_tokens",
		},
		{
			"Anthropic messages cannot contain null",
			wire.Anthropic,
			`{"model":"route","max_tokens":16,"messages":[{"role":"user","content":"hello"},null]}`,
			"",
			"",
		},
		{
			"Gemini count cannot use both envelopes",
			wire.GeminiCount,
			`{` + geminiRequestContents + `,"generateContentRequest":{` + geminiRequestContents + `}}`,
			"route",
			"generateContentRequest",
		},
		{"Gemini wrapper must be an object", wire.GeminiCount, `{"generateContentRequest":"hello"}`, "route", ""},
		{"Gemini parts cannot be empty", wire.GeminiCount, `{"generateContentRequest":{"contents":[{"parts":[]}]}}`, "route", "contents.parts"},
		{
			"Gemini validates controls inside the wrapper",
			wire.GeminiCount,
			`{"generateContentRequest":{` + geminiRequestContents + `,"generationConfig":{"maxOutputTokens":-1}}}`,
			"route",
			"generationConfig.maxOutputTokens",
		},
		{"Gemini body cannot set the model", wire.Gemini, `{"model":"other",` + geminiRequestContents + `}`, "route", "model"},
		{"Gemini body cannot select streaming", wire.Gemini, `{"stream":true,` + geminiRequestContents + `}`, "route", "stream"},
		{"Gemini path model must be a route slug", wire.Gemini, `{` + geminiRequestContents + `}`, "Not A Slug", "model"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			request, err := Parse(tc.family, []byte(tc.body), tc.pathRoute)
			rejection, ok := errors.AsType[*wire.RequestError](err)
			if request != nil || !ok || rejection.Code != "unsupported_parameter" || rejection.Param != tc.param {
				t.Fatalf("request=%v error=%#v, want unsupported_parameter for %q", request, err, tc.param)
			}
		})
	}
}

func TestBuildNativeOverlayChangesDropAndRewriteInteractions(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		body string
	}{
		{"absent-stream-options", `{"model":"route","stream":true,"messages":[{"role":"user","content":"hi"}]}`},
		{"false-stream-options", `{"model":"route","stream":true,"stream_options":{"include_usage":false},"messages":[{"role":"user","content":"hi"}]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			req, err := Parse(wire.Chat, []byte(tc.body), "")
			if err != nil {
				t.Fatal(err)
			}
			shape := vendors.RequestShape{Drop: []string{"stream_options"}}
			changes, _, ok := buildNativeOverlayChanges(req, req.OIF().Document().Root(), "upstream", shape, nil)
			if !ok {
				t.Fatal("expected overlay to handle dropped stream_options")
			}
			patched, err := oif.ApplySorted(req.OIF().Document(), changes)
			if err != nil {
				t.Fatalf("ApplySorted failed: %v", err)
			}
			if _, exists := patched.Root().Lookup("stream_options"); exists {
				t.Fatalf("stream_options survived drop: %s", patched.Raw())
			}
		})
	}

	req, err := Parse(wire.Chat, []byte(`{"model":"route","stream":true,"messages":[{"role":"user","content":"hi"}]}`), "")
	if err != nil {
		t.Fatal(err)
	}
	rwShape := vendors.RequestShape{Rewrites: []vendors.Rewrite{{From: "stream_options", To: "custom_opts"}}}
	if _, _, ok := buildNativeOverlayChanges(req, req.OIF().Document().Root(), "upstream", rwShape, nil); ok {
		t.Fatal("expected overlay to bail out when shape rewrites stream_options")
	}

	anthReq, err := Parse(wire.Anthropic, []byte(`{"model":"route","max_tokens":16,"messages":[{"role":"user","content":"hi"}]}`), "")
	if err != nil {
		t.Fatal(err)
	}
	var applied []oif.Provenance
	defaults := Object{"temperature": json.RawMessage("0.5")}
	_, handled, err := prepareNativeOverlay(anthReq, wire.Anthropic, "anthropic", "claude", defaults, &applied)
	if err != nil || !handled {
		t.Fatalf("handled=%v err=%v", handled, err)
	}
	if len(applied) != 1 || applied[0].Pointer != "/temperature" {
		t.Fatalf("unexpected provenance: %+v", applied)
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
		_, projErr := codec.Project(body)
		_, decErr := codec.ProjectDecoded(body, nativeComp)
		if (projErr == nil) != (decErr == nil) {
			t.Fatalf("Project err=%v, ProjectDecoded err=%v", projErr, decErr)
		}
		if decErr == nil {
			t.Fatal("expected inconsistent total_tokens error for Chat->Completions")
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

func TestTranslatedNullOptsOutOfGeminiGenerationDefaults(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		source, target     wire.Format
		kind, body         string
		defaults           Object
		temperature, limit string
	}{
		{wire.Chat, wire.Gemini, "gemini", `{"model":"route","messages":[{"role":"user","content":"hi"}],"temperature":null}`, Object{"generationConfig": json.RawMessage(`{"temperature":0.75,"maxOutputTokens":32}`)}, "/generationConfig/temperature", "/generationConfig/maxOutputTokens"},
		{wire.Gemini, wire.Chat, "openai", `{"contents":[{"parts":[{"text":"hi"}]}],"generationConfig":{"temperature":null}}`, Object{"temperature": json.RawMessage("0.75"), "max_completion_tokens": json.RawMessage("32")}, "/temperature", "/max_completion_tokens"},
	} {
		r, err := Parse(tc.source, []byte(tc.body), "route")
		if err != nil {
			t.Fatal(err)
		}
		body, _, err := EncodeTarget(r, tc.target, tc.kind, tc.kind, "served", tc.defaults)
		if err != nil {
			t.Fatal(err)
		}
		doc, err := oif.ParseJSON(body, oif.Limits{})
		if err != nil {
			t.Fatal(err)
		}
		temperature, _ := doc.Lookup(tc.temperature)
		limit, _ := doc.Lookup(tc.limit)
		if wire.Present(temperature) || limit.Raw() != "32" {
			t.Errorf("effective defaults %s", body)
		}
	}
}
