package invoke

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/tyk-swe/olp/internal/connectors"
	"github.com/tyk-swe/olp/internal/domain/cache"
	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/protocols"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
)

func largeOpenAIChatBody(targetBytes int) []byte {
	var b strings.Builder
	b.Grow(targetBytes + 1024)
	b.WriteString(`{"model":"team-chat","temperature":0.2,"messages":[`)
	chunk := strings.Repeat("The quick brown fox jumps over the lazy dog. ", 40)
	for i := 0; b.Len() < targetBytes; i++ {
		if i > 0 {
			b.WriteByte(',')
		}
		role := "user"
		if i%2 == 1 {
			role = "assistant"
		}
		fmt.Fprintf(&b, `{"role":%q,"content":"turn %d: %s"}`, role, i, chunk)
	}
	b.WriteString(`]}`)
	return []byte(b.String())
}

func largeAnthropicBody(targetBytes int) []byte {
	var b strings.Builder
	b.Grow(targetBytes + 1024)
	b.WriteString(`{"model":"team-claude","max_tokens":256,"system":"You are a helpful assistant.","tools":[{"name":"lookup","input_schema":{"type":"object","properties":{"q":{"type":"string"}}}}],"messages":[`)
	chunk := strings.Repeat("The quick brown fox jumps over the lazy dog. ", 40)
	for i := 0; b.Len() < targetBytes; i++ {
		if i > 0 {
			b.WriteByte(',')
		}
		role := "user"
		if i%2 == 1 {
			role = "assistant"
		}
		fmt.Fprintf(&b, `{"role":%q,"content":"turn %d: %s"}`, role, i, chunk)
	}
	b.WriteString(`,{"role":"user","content":"final question"}]}`)
	return []byte(b.String())
}

func parseChatRequest(tb testing.TB, body []byte) *wire.Request {
	tb.Helper()
	req, err := protocols.Parse(wire.Chat, body, "")
	if err != nil {
		tb.Fatal(err)
	}
	return req
}

func parseAnthropicRequest(tb testing.TB, body []byte) *wire.Request {
	tb.Helper()
	req, err := protocols.Parse(wire.Anthropic, body, "")
	if err != nil {
		tb.Fatal(err)
	}
	return req
}

func BenchmarkGatewayRedundantJSONReparse(b *testing.B) {
	openAICfg := connectors.Config{
		Kind:            connectors.KindOpenAI,
		VendorID:        "openai",
		AuthMode:        connectors.AuthAPIKey,
		ProfileID:       "openai-chat",
		ProfileRevision: connectors.ProfileRevision,
	}
	anthropicCfg := connectors.Config{
		Kind:            connectors.KindAnthropic,
		VendorID:        "anthropic",
		AuthMode:        connectors.AuthAPIKey,
		ProfileID:       "anthropic-messages",
		ProfileRevision: connectors.ProfileRevision,
	}
	vertexAnthropicCfg := connectors.Config{
		Kind:            connectors.KindVertexAI,
		VendorID:        "anthropic",
		AuthMode:        connectors.AuthServiceAccount,
		ProfileID:       "vertex-anthropic",
		ProfileRevision: connectors.ProfileRevision,
	}
	policy := &cache.PromptPolicy{}

	for _, size := range []struct {
		name  string
		bytes int
	}{
		{"100KB", 100 << 10},
		{"1MB", 1 << 20},
	} {
		chatReq := parseChatRequest(b, largeOpenAIChatBody(size.bytes))
		anthropicReq := parseAnthropicRequest(b, largeAnthropicBody(size.bytes))

		b.Run(size.name+"/PrepareIdentity_OpenAIChat", func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				if _, err := protocols.PrepareIdentity(chatReq, "gpt-4o"); err != nil {
					b.Fatal(err)
				}
			}
		})

		b.Run(size.name+"/Prepare_SameFamily_OpenAIChat", func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				if _, err := Prepare(chatReq, openAICfg, "gpt-4o", false); err != nil {
					b.Fatal(err)
				}
			}
		})

		b.Run(size.name+"/Prepare_Anthropic_VertexWrap", func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				if _, err := Prepare(anthropicReq, vertexAnthropicCfg, "claude-3-7-sonnet", false); err != nil {
					b.Fatal(err)
				}
			}
		})

		chatInv, err := Prepare(chatReq, openAICfg, "gpt-4o", false)
		if err != nil {
			b.Fatal(err)
		}
		b.Run(size.name+"/OIFApply_Baseline", func(b *testing.B) {
			doc := chatInv.Prepared.Document()
			changes := []oif.Change{{
				Pointer: "/prompt_cache_key",
				Value:   `"olp-cache-key"`,
				Origin:  oif.ExplicitTransform,
				Reason:  "benchmark baseline",
			}}
			b.ReportAllocs()
			for b.Loop() {
				if _, err := oif.Apply(doc, changes); err != nil {
					b.Fatal(err)
				}
			}
		})

		b.Run(size.name+"/ApplyPromptCache_OpenAIChat", func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				if _, err := ApplyPromptCache(chatInv, openAICfg, policy, "olp-cache-key"); err != nil {
					b.Fatal(err)
				}
			}
		})

		anthropicInv, err := Prepare(anthropicReq, anthropicCfg, "claude-3-7-sonnet", false)
		if err != nil {
			b.Fatal(err)
		}
		b.Run(size.name+"/ApplyPromptCache_Anthropic", func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				if _, err := ApplyPromptCache(anthropicInv, anthropicCfg, policy, ""); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

func TestNoFullBodyReparseRegression(t *testing.T) {
	openAICfg := connectors.Config{
		Kind:            connectors.KindOpenAI,
		VendorID:        "openai",
		AuthMode:        connectors.AuthAPIKey,
		ProfileID:       "openai-chat",
		ProfileRevision: connectors.ProfileRevision,
	}
	anthropicCfg := connectors.Config{
		Kind:            connectors.KindAnthropic,
		VendorID:        "anthropic",
		AuthMode:        connectors.AuthAPIKey,
		ProfileID:       "anthropic-messages",
		ProfileRevision: connectors.ProfileRevision,
	}
	vertexAnthropicCfg := connectors.Config{
		Kind:            connectors.KindVertexAI,
		VendorID:        "anthropic",
		AuthMode:        connectors.AuthServiceAccount,
		ProfileID:       "vertex-anthropic",
		ProfileRevision: connectors.ProfileRevision,
	}

	const payloadSize = 1 << 20
	chatReq := parseChatRequest(t, largeOpenAIChatBody(payloadSize))
	anthropicReq := parseAnthropicRequest(t, largeAnthropicBody(payloadSize))

	// Same-family invoke.Prepare on a ~500-message 1 MB payload must stay O(1) allocs (not O(messages)).
	prepareAllocs := testing.AllocsPerRun(5, func() {
		if _, err := Prepare(chatReq, openAICfg, "gpt-4o", false); err != nil {
			t.Fatal(err)
		}
	})
	if prepareAllocs > 150 {
		t.Fatalf("same-family invoke.Prepare used %.0f allocs/op, want <= 150 (full-body reparse regression)", prepareAllocs)
	}

	// ApplyPromptCache on OpenAI Chat and Anthropic must stay O(1) allocs.
	chatInv, err := Prepare(chatReq, openAICfg, "gpt-4o", false)
	if err != nil {
		t.Fatal(err)
	}
	policy := &cache.PromptPolicy{}
	openAICacheAllocs := testing.AllocsPerRun(5, func() {
		if _, err := ApplyPromptCache(chatInv, openAICfg, policy, "olp-cache-key"); err != nil {
			t.Fatal(err)
		}
	})
	if openAICacheAllocs > 100 {
		t.Fatalf("ApplyPromptCache(OpenAI) used %.0f allocs/op, want <= 100 (full-body reparse regression)", openAICacheAllocs)
	}

	anthropicInv, err := Prepare(anthropicReq, anthropicCfg, "claude-3-7-sonnet", false)
	if err != nil {
		t.Fatal(err)
	}
	anthropicCacheAllocs := testing.AllocsPerRun(5, func() {
		if _, err := ApplyPromptCache(anthropicInv, anthropicCfg, policy, ""); err != nil {
			t.Fatal(err)
		}
	})
	if anthropicCacheAllocs > 150 {
		t.Fatalf("ApplyPromptCache(Anthropic) used %.0f allocs/op, want <= 150 (full-body reparse regression)", anthropicCacheAllocs)
	}

	// Verify Vertex Anthropic cloud wrapping produces valid envelope with O(1) allocs.
	wrappedInv, err := Prepare(anthropicReq, vertexAnthropicCfg, "claude-3-7-sonnet", false)
	if err != nil {
		t.Fatal(err)
	}
	var wrapped map[string]any
	if err := json.Unmarshal(wrappedInv.Prepared.Document().Bytes(), &wrapped); err != nil {
		t.Fatal(err)
	}
	if _, hasModel := wrapped["model"]; hasModel {
		t.Fatal("vertex-anthropic envelope must remove /model")
	}
	if wrapped["anthropic_version"] != "vertex-2023-10-16" {
		t.Fatalf("anthropic_version = %#v, want vertex-2023-10-16", wrapped["anthropic_version"])
	}
	wrapAllocs := testing.AllocsPerRun(5, func() {
		if _, err := Prepare(anthropicReq, vertexAnthropicCfg, "claude-3-7-sonnet", false); err != nil {
			t.Fatal(err)
		}
	})
	if wrapAllocs > 200 {
		t.Fatalf("vertex-anthropic invoke.Prepare used %.0f allocs/op, want <= 200 (full-body reparse regression)", wrapAllocs)
	}
}
