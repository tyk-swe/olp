package protocols

import (
	"testing"

	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
)

func TestDecodeUsage(t *testing.T) {
	t.Parallel()

	t.Run("anthropic unconditional cache summation", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name       string
			raw        string
			wantInput  int64
			wantOutput int64
			wantCached int64
			wantWrite  int64
		}{
			{
				name:       "uncached greater than cache sum",
				raw:        `{"input_tokens":500,"output_tokens":60,"cache_read_input_tokens":120,"cache_creation_input_tokens":30}`,
				wantInput:  650,
				wantOutput: 60,
				wantCached: 120,
				wantWrite:  30,
			},
			{
				name:       "uncached equal to cache sum",
				raw:        `{"input_tokens":150,"output_tokens":40,"cache_read_input_tokens":100,"cache_creation_input_tokens":50}`,
				wantInput:  300,
				wantOutput: 40,
				wantCached: 100,
				wantWrite:  50,
			},
			{
				name:       "uncached less than cache sum",
				raw:        `{"input_tokens":100,"output_tokens":40,"cache_read_input_tokens":80,"cache_creation_input_tokens":50}`,
				wantInput:  230,
				wantOutput: 40,
				wantCached: 80,
				wantWrite:  50,
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				u, err := DecodeUsage(wire.Anthropic, []byte(tc.raw))
				if err != nil {
					t.Fatalf("DecodeUsage failed: %v", err)
				}
				if u == nil {
					t.Fatal("DecodeUsage returned nil")
				}
				if u.InputTokens != tc.wantInput || u.OutputTokens != tc.wantOutput ||
					u.CachedInputTokens == nil || *u.CachedInputTokens != tc.wantCached ||
					u.CacheWriteInputTokens == nil || *u.CacheWriteInputTokens != tc.wantWrite {
					t.Fatalf("got %+v, want input=%d output=%d cached=%d write=%d", u, tc.wantInput, tc.wantOutput, tc.wantCached, tc.wantWrite)
				}
			})
		}
	})

	t.Run("openai responses input_tokens_details", func(t *testing.T) {
		t.Parallel()
		raw := `{"input_tokens":200,"output_tokens":50,"total_tokens":250,"input_tokens_details":{"cached_tokens":80,"cache_write_tokens":20},"output_tokens_details":{"reasoning_tokens":10}}`
		u, err := DecodeUsage(wire.Responses, []byte(raw))
		if err != nil {
			t.Fatalf("DecodeUsage failed: %v", err)
		}
		if u == nil || u.InputTokens != 200 || u.OutputTokens != 50 ||
			u.CachedInputTokens == nil || *u.CachedInputTokens != 80 ||
			u.CacheWriteInputTokens == nil || *u.CacheWriteInputTokens != 20 ||
			u.ReasoningTokens == nil || *u.ReasoningTokens != 10 {
			t.Fatalf("unexpected responses usage: %+v", u)
		}
	})

	t.Run("openai chat prompt_tokens_details", func(t *testing.T) {
		t.Parallel()
		raw := `{"prompt_tokens":120,"completion_tokens":30,"prompt_tokens_details":{"cached_tokens":20,"cache_write_tokens":10}}`
		u, err := DecodeUsage(wire.Chat, []byte(raw))
		if err != nil {
			t.Fatalf("DecodeUsage failed: %v", err)
		}
		if u == nil || u.InputTokens != 120 || u.OutputTokens != 30 ||
			u.CachedInputTokens == nil || *u.CachedInputTokens != 20 ||
			u.CacheWriteInputTokens == nil || *u.CacheWriteInputTokens != 10 {
			t.Fatalf("unexpected chat usage: %+v", u)
		}
	})

	t.Run("gemini usageMetadata", func(t *testing.T) {
		t.Parallel()
		raw := `{"promptTokenCount":100,"candidatesTokenCount":25,"cachedContentTokenCount":40,"thoughtsTokenCount":15}`
		u, err := DecodeUsage(wire.Gemini, []byte(raw))
		if err != nil {
			t.Fatalf("DecodeUsage failed: %v", err)
		}
		if u == nil || u.InputTokens != 100 || u.OutputTokens != 40 ||
			u.CachedInputTokens == nil || *u.CachedInputTokens != 40 ||
			u.ReasoningTokens == nil || *u.ReasoningTokens != 15 {
			t.Fatalf("unexpected gemini usage: %+v", u)
		}
	})

	t.Run("bedrock converse usage", func(t *testing.T) {
		t.Parallel()
		raw := `{"inputTokens":100,"outputTokens":25,"cacheReadInputTokens":40,"cacheWriteInputTokens":10}`
		u, err := DecodeUsage(wire.Bedrock, []byte(raw))
		if err != nil {
			t.Fatalf("DecodeUsage failed: %v", err)
		}
		if u == nil || u.InputTokens != 150 || u.OutputTokens != 25 ||
			u.CachedInputTokens == nil || *u.CachedInputTokens != 40 ||
			u.CacheWriteInputTokens == nil || *u.CacheWriteInputTokens != 10 {
			t.Fatalf("unexpected bedrock usage: %+v", u)
		}
	})

	t.Run("partial or null usage returns nil without error", func(t *testing.T) {
		t.Parallel()
		cases := []struct {
			format wire.Format
			raw    string
		}{
			{wire.Anthropic, `{"input_tokens":100}`},
			{wire.Responses, `{"input_tokens":100}`},
			{wire.Chat, `{"input_tokens":100,"output_tokens":20}`},
			{wire.Gemini, `{"input_tokens":100,"output_tokens":20}`},
			{wire.Bedrock, `{"input_tokens":100,"output_tokens":20}`},
			{wire.Anthropic, `null`},
			{wire.Anthropic, ``},
		}
		for _, tc := range cases {
			u, err := DecodeUsage(tc.format, []byte(tc.raw))
			if err != nil {
				t.Errorf("format=%s raw=%s: unexpected error %v", tc.format, tc.raw, err)
			}
			if u != nil {
				t.Errorf("format=%s raw=%s: got %+v, want nil", tc.format, tc.raw, u)
			}
		}
	})

	t.Run("invalid negative or overflow counts return error", func(t *testing.T) {
		t.Parallel()
		cases := []struct {
			format wire.Format
			raw    string
		}{
			{wire.Anthropic, `{"input_tokens":-1,"output_tokens":10}`},
			{wire.Anthropic, `{"input_tokens":9223372036854775807,"output_tokens":1}`},
			{wire.Responses, `{"input_tokens":100,"output_tokens":10,"input_tokens_details":{"cached_tokens":-5}}`},
			{wire.Chat, `{"prompt_tokens":-1,"completion_tokens":10}`},
			{wire.Gemini, `{"promptTokenCount":10,"candidatesTokenCount":5,"cachedContentTokenCount":20}`},
			{wire.Bedrock, `{"inputTokens":-1,"outputTokens":10}`},
			{wire.Responses, `{bad json`},
		}
		for _, tc := range cases {
			if _, err := DecodeUsage(tc.format, []byte(tc.raw)); err == nil {
				t.Errorf("format=%s raw=%s: expected error, got nil", tc.format, tc.raw)
			}
		}
	})
}
