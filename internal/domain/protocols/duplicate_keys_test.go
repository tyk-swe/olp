package protocols

import (
	"testing"

	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/domain/vendors"
)

func assertStrictJSON(t *testing.T, raw string) oif.Document {
	t.Helper()
	doc, err := oif.ParseJSONString(raw, oif.Limits{})
	if err != nil {
		t.Fatalf("emitted JSON contains duplicate keys or syntax error: %v\nraw=%s", err, raw)
	}
	return doc
}

func TestDuplicateKeysNormalizedAcrossProtocols(t *testing.T) {
	t.Parallel()

	t.Run("OpenAI chat duplicate model, max_tokens, stream_options, and nested messages", func(t *testing.T) {
		t.Parallel()
		body := []byte(`{
			"model":"ignored-route",
			"model":"real-route",
			"stream":true,
			"max_tokens":5,
			"max_tokens":64,
			"stream_options":{"include_usage":false,"include_usage":true},
			"messages":[{"role":"user","content":"old","content":"hello"}]
		}`)
		req, err := Parse(wire.Chat, body, "")
		if err != nil {
			t.Fatalf("Parse(Chat): %v", err)
		}
		if req.Route != "real-route" {
			t.Fatalf("req.Route = %q, want real-route", req.Route)
		}
		assertStrictJSON(t, req.OIF().Document().Raw())

		patched, err := patchNativeTarget(req, "openai", "gpt-4o", vendors.RequestShape{}, nil, nil)
		if err != nil {
			t.Fatalf("patchNativeTarget(Chat): %v", err)
		}
		strictDoc := assertStrictJSON(t, patched.Raw())
		if v, ok := strictDoc.Lookup("/model"); !ok || v.Raw() != `"gpt-4o"` {
			t.Fatalf("/model = (%q, %t)", v.Raw(), ok)
		}
		if v, ok := strictDoc.Lookup("/max_tokens"); !ok || v.Raw() != "64" {
			t.Fatalf("/max_tokens = (%q, %t)", v.Raw(), ok)
		}
		if v, ok := strictDoc.Lookup("/stream_options/include_usage"); !ok || v.Raw() != "true" {
			t.Fatalf("/stream_options/include_usage = (%q, %t)", v.Raw(), ok)
		}
		if v, ok := strictDoc.Lookup("/messages/0/content"); !ok || v.Raw() != `"hello"` {
			t.Fatalf("/messages/0/content = (%q, %t)", v.Raw(), ok)
		}
	})

	t.Run("Anthropic duplicate model, max_tokens, and nested messages", func(t *testing.T) {
		t.Parallel()
		body := []byte(`{
			"model":"ignored-claude",
			"model":"real-claude",
			"max_tokens":10,
			"max_tokens":128,
			"messages":[{"role":"user","content":"old","content":"hi"}]
		}`)
		req, err := Parse(wire.Anthropic, body, "")
		if err != nil {
			t.Fatalf("Parse(Anthropic): %v", err)
		}
		if req.Route != "real-claude" {
			t.Fatalf("req.Route = %q, want real-claude", req.Route)
		}
		assertStrictJSON(t, req.OIF().Document().Raw())

		patched, err := patchNativeTarget(req, "anthropic", "claude-3-7-sonnet", vendors.RequestShape{}, nil, nil)
		if err != nil {
			t.Fatalf("patchNativeTarget(Anthropic): %v", err)
		}
		strictDoc := assertStrictJSON(t, patched.Raw())
		if v, ok := strictDoc.Lookup("/model"); !ok || v.Raw() != `"claude-3-7-sonnet"` {
			t.Fatalf("/model = (%q, %t)", v.Raw(), ok)
		}
		if v, ok := strictDoc.Lookup("/max_tokens"); !ok || v.Raw() != "128" {
			t.Fatalf("/max_tokens = (%q, %t)", v.Raw(), ok)
		}
		if v, ok := strictDoc.Lookup("/messages/0/content"); !ok || v.Raw() != `"hi"` {
			t.Fatalf("/messages/0/content = (%q, %t)", v.Raw(), ok)
		}
	})

	t.Run("Gemini duplicate generationConfig and nested contents", func(t *testing.T) {
		t.Parallel()
		body := []byte(`{
			"generationConfig":{"maxOutputTokens":8,"maxOutputTokens":256},
			"contents":[{"role":"user","parts":[{"text":"old","text":"hello"}]}]
		}`)
		req, err := Parse(wire.Gemini, body, "gemini-route")
		if err != nil {
			t.Fatalf("Parse(Gemini): %v", err)
		}
		assertStrictJSON(t, req.OIF().Document().Raw())

		patched, err := patchNativeTarget(req, "google", "gemini-2.5-flash", vendors.RequestShape{}, nil, nil)
		if err != nil {
			t.Fatalf("patchNativeTarget(Gemini): %v", err)
		}
		strictDoc := assertStrictJSON(t, patched.Raw())
		if v, ok := strictDoc.Lookup("/generationConfig/maxOutputTokens"); !ok || v.Raw() != "256" {
			t.Fatalf("/generationConfig/maxOutputTokens = (%q, %t)", v.Raw(), ok)
		}
		if v, ok := strictDoc.Lookup("/contents/0/parts/0/text"); !ok || v.Raw() != `"hello"` {
			t.Fatalf("/contents/0/parts/0/text = (%q, %t)", v.Raw(), ok)
		}
	})

	t.Run("Bedrock duplicate inferenceConfig and nested messages", func(t *testing.T) {
		t.Parallel()
		body := []byte(`{
			"inferenceConfig":{"maxTokens":12,"maxTokens":512},
			"messages":[{"role":"user","content":[{"text":"old","text":"hello"}]}]
		}`)
		req, err := ParseBedrockRequest(body, "bedrock-route", false)
		if err != nil {
			t.Fatalf("ParseBedrockRequest: %v", err)
		}
		assertStrictJSON(t, req.OIF().Document().Raw())

		applied, err := oif.Apply(req.OIF().Document(), nil)
		if err != nil {
			t.Fatalf("oif.Apply(Bedrock): %v", err)
		}
		strictDoc := assertStrictJSON(t, applied.Raw())
		if v, ok := strictDoc.Lookup("/inferenceConfig/maxTokens"); !ok || v.Raw() != "512" {
			t.Fatalf("/inferenceConfig/maxTokens = (%q, %t)", v.Raw(), ok)
		}
		if v, ok := strictDoc.Lookup("/messages/0/content/0/text"); !ok || v.Raw() != `"hello"` {
			t.Fatalf("/messages/0/content/0/text = (%q, %t)", v.Raw(), ok)
		}
	})

	t.Run("Upstream response with duplicate keys is accepted and normalized", func(t *testing.T) {
		t.Parallel()
		body := []byte(`{
			"output":{"message":{"role":"assistant","content":[{"text":"old","text":"answer"}]}},
			"stopReason":"max_tokens",
			"stopReason":"end_turn",
			"usage":{"inputTokens":1,"inputTokens":4,"outputTokens":2,"totalTokens":6}
		}`)
		comp, err := Decode(wire.Bedrock, wire.Bedrock, body, "bedrock-route", "")
		if err != nil {
			t.Fatalf("Decode(Bedrock): %v", err)
		}
		strictDoc := assertStrictJSON(t, comp.Native.Source().Raw())
		if v, ok := strictDoc.Lookup("/stopReason"); !ok || v.Raw() != `"end_turn"` {
			t.Fatalf("/stopReason = (%q, %t)", v.Raw(), ok)
		}
		if v, ok := strictDoc.Lookup("/output/message/content/0/text"); !ok || v.Raw() != `"answer"` {
			t.Fatalf("/output/message/content/0/text = (%q, %t)", v.Raw(), ok)
		}
		if v, ok := strictDoc.Lookup("/usage/inputTokens"); !ok || v.Raw() != "4" {
			t.Fatalf("/usage/inputTokens = (%q, %t)", v.Raw(), ok)
		}
	})
}
