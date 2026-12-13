package protocols

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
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

func TestChatNullTokenLimitDoesNotDisplaceAnExplicitLimit(t *testing.T) {
	t.Parallel()
	const chat = `{"model":"route","messages":[{"role":"user","content":"hi"}],`
	for _, pair := range []string{`"max_tokens":null,"max_completion_tokens":23`, `"max_tokens":23,"max_completion_tokens":null`} {
		r, err := Parse(wire.Chat, []byte(chat+pair+"}"), "")
		if err != nil {
			t.Fatal(err)
		}
		for _, tc := range []struct {
			target        wire.Format
			vendor, limit string
			defaults      Object
		}{
			{wire.Chat, "mistral", "max_tokens", nil},
			{wire.Chat, "mistral", "max_tokens", Object{"max_tokens": raw(100)}},
			{wire.Anthropic, "anthropic", "max_tokens", Object{"max_tokens": raw(100)}},
			{wire.Responses, "openai", "max_output_tokens", nil},
		} {
			body, _, err := EncodeTarget(r, tc.target, tc.target.Surface(), tc.vendor, "served", tc.defaults)
			fields, decodeErr := object(body)
			if err != nil || decodeErr != nil || string(fields[tc.limit]) != "23" || fields["max_completion_tokens"] != nil {
				t.Errorf("%s to %s: got %s, %v", pair, tc.vendor, body, err)
			}
		}
	}
	if r, err := Parse(wire.Chat, []byte(chat+`"max_tokens":23,"max_completion_tokens":10}`), ""); err != nil {
		t.Fatalf("both token limits should prefer max_completion_tokens: %v", err)
	} else if encoded, _, err := EncodeTarget(r, wire.Responses, "openai", "openai", "served", nil); err != nil {
		t.Fatalf("encode dual limits: %v", err)
	} else if fields, _ := object(encoded); string(fields["max_output_tokens"]) != "10" {
		t.Fatalf("max_output_tokens = %s, want 10", fields["max_output_tokens"])
	}
}

func TestChatDropsOnlyUnsupportedNeutralControls(t *testing.T) {
	t.Parallel()
	const prefix = `{"model":"route","messages":[{"role":"user","content":"hello"}],"temperature":0,`
	for _, body := range []string{prefix + `"logprobs":false,"top_logprobs":0,"logit_bias":{}}`, prefix + ` "logprobs": false, "top_logprobs": 0, "logit_bias": { }}`} {
		request, err := Parse(wire.Chat, []byte(body), "")
		if err != nil {
			t.Fatal(err)
		}
		for _, vendor := range []string{"groq", "openai"} {
			encoded, _, err := EncodeTarget(request, wire.Chat, "openai_compatible", vendor, "served", nil)
			fields, decodeErr := object(encoded)
			if err != nil || decodeErr != nil || string(fields["temperature"]) != "0" {
				t.Fatalf("explicit zero on %s: %s, %v", vendor, encoded, err)
			}
			_, shape, _ := vendors.Shape(vendor, "generation")
			for _, name := range []string{"logprobs", "top_logprobs", "logit_bias"} {
				_, forwarded := fields[name]
				if forwarded == slices.Contains(shape.Unsupported, name) {
					t.Errorf("%s mishandled %s: %s", vendor, name, encoded)
				}
			}
		}
	}
}

func TestExplicitControlsOverrideTranslatedDefaults(t *testing.T) {
	t.Parallel()
	const chat = `{"model":"route","messages":[{"role":"user","content":"hi"}],`
	for _, tc := range []struct {
		source, target wire.Format
		body           string
		defaults       Object
		omit, keep     string
	}{
		{
			wire.Chat, wire.Gemini, chat + `"temperature":null,"frequency_penalty":0,"presence_penalty":0.0,"logprobs":false,"modalities":["text"]}`,
			Object{"generationConfig": json.RawMessage(`{"temperature":0.75,"frequencyPenalty":0.7,"presencePenalty":0.4,
				"responseLogprobs":true,"logprobs":3,"responseModalities":["IMAGE"],"maxOutputTokens":32}`)},
			"/generationConfig/temperature /generationConfig/frequencyPenalty /generationConfig/presencePenalty " +
				"/generationConfig/responseLogprobs /generationConfig/logprobs /generationConfig/responseModalities",
			"/generationConfig/maxOutputTokens",
		},
		{
			wire.Gemini, wire.Chat, `{` + geminiRequestContents + `,"generationConfig":{"temperature":null,"frequencyPenalty":0,"presencePenalty":0,"responseLogprobs":false}}`,
			Object{"temperature": raw(0.75), "frequency_penalty": raw(0.7), "presence_penalty": raw(0.4), "logprobs": raw(true), "top_logprobs": raw(3), "max_completion_tokens": raw(32)},
			"/temperature /frequency_penalty /presence_penalty /logprobs /top_logprobs", "/max_completion_tokens",
		},
		{
			wire.Responses, wire.Chat, `{"model":"route","input":"hi","service_tier":"auto"}`,
			Object{"service_tier": raw("priority"), "max_completion_tokens": raw(32)},
			"/service_tier", "/max_completion_tokens",
		},
		{
			wire.Anthropic, wire.Chat, chat + `"max_tokens":16,"metadata":{}}`,
			Object{"metadata": json.RawMessage(`{"tag":"default"}`), "seed": raw(32)},
			"/metadata", "/seed",
		},
	} {
		r, err := Parse(tc.source, []byte(tc.body), "route")
		if err != nil {
			t.Fatal(err)
		}
		prepared, _, err := PrepareTarget(r, tc.target, tc.target.Surface(), "", "served", tc.defaults, false)
		if err != nil {
			t.Fatal(err)
		}
		doc := prepared.Document()
		kept, _ := doc.Lookup(tc.keep)
		if kept.Raw() != "32" {
			t.Errorf("unrelated default lost in %s", doc.Raw())
		}
		for _, path := range strings.Fields(tc.omit) {
			if value, _ := doc.Lookup(path); wire.Present(value) {
				t.Errorf("default at %s overrode caller in %s", path, doc.Raw())
			}
		}
	}
}
