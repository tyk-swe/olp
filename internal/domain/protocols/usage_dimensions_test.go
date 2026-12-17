package protocols

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
)

func TestGeminiUsageModalityAndGrounding(t *testing.T) {
	body := `{"candidates":[{"index":0,"content":{"parts":[{"text":"hi"}]},"finishReason":"STOP",
			"groundingMetadata":{"webSearchQueries":["a","b"]}},
			{"index":1,"content":{"parts":[{"text":"ho"}]},"finishReason":"STOP",
			"groundingMetadata":{"webSearchQueries":["c"]}}],
		"usageMetadata":{"promptTokenCount":40,"candidatesTokenCount":10,"totalTokenCount":50,
			"promptTokensDetails":[{"modality":"TEXT","tokenCount":30},{"modality":"AUDIO","tokenCount":7},{"modality":"IMAGE","tokenCount":2},{"modality":"VIDEO","tokenCount":1}],
			"cacheTokensDetails":[{"modality":"AUDIO","tokenCount":3},{"modality":"VIDEO","tokenCount":2}],
			"candidatesTokensDetails":[{"modality":"AUDIO","tokenCount":4},{"modality":"IMAGE","tokenCount":1}]}}`
	c, err := Decode(wire.Gemini, wire.Gemini, []byte(body), "gemini", "")
	if err != nil {
		t.Fatal(err)
	}
	u := c.Usage
	checks := []struct {
		got  *int64
		want int64
	}{
		{u.AudioInputTokens, 7}, {u.ImageInputTokens, 3},
		{u.CachedAudioInputTokens, 3}, {u.CachedImageInputTokens, 2},
		{u.AudioOutputTokens, 4}, {u.ImageOutputTokens, 1},
	}
	for _, check := range checks {
		if check.got == nil || *check.got != check.want {
			t.Fatalf("usage %+v", u)
		}
	}
	want := map[string]int64{"google_search_query": 3, "google_search_prompt": 1}
	if !reflect.DeepEqual(u.ToolCalls, want) {
		t.Fatalf("tool calls %v, want %v", u.ToolCalls, want)
	}
	overflow := `{"candidates":[{"index":0,"content":{"parts":[{"text":"hi"}]},"finishReason":"STOP"}],
		"usageMetadata":{"promptTokenCount":40,"candidatesTokenCount":10,"totalTokenCount":50,
			"promptTokensDetails":[{"modality":"IMAGE","tokenCount":9223372036854775807},{"modality":"VIDEO","tokenCount":1}]}}`
	if _, err := Decode(wire.Gemini, wire.Gemini, []byte(overflow), "gemini", ""); err == nil {
		t.Fatal("overflowing image detail decoded without an error")
	}
}

func TestGeminiStreamKeepsGroundingAcrossTokenUsageSnapshots(t *testing.T) {
	t.Parallel()
	input := "data: " + `{"candidates":[{"index":0,"content":{"parts":[{"text":"sample"}]},"groundingMetadata":{"webSearchQueries":["first","second"]}}]}` + "\n\n" +
		"data: " + `{"candidates":[{"index":0,"finishReason":"STOP","groundingMetadata":{"webSearchQueries":["third"]}}],"usageMetadata":{"promptTokenCount":10,"candidatesTokenCount":5,"totalTokenCount":15}}` + "\n\n" +
		"data: " + `{"usageMetadata":{"promptTokenCount":10,"candidatesTokenCount":6,"totalTokenCount":16}}` + "\n\n"
	completion, err := Stream(wire.Gemini, wire.GeminiStream, strings.NewReader(input), 4096, "route", func([]byte) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	usage := completion.Usage
	if !completion.UsageComplete || usage == nil || usage.TotalTokens != 16 || usage.ToolCalls["google_search_query"] != 3 || usage.ToolCalls["google_search_prompt"] != 1 {
		t.Fatalf("complete = %v, usage = %+v", completion.UsageComplete, usage)
	}
}

func assertUsageJSON(t *testing.T, usage *wire.Usage, want string) {
	t.Helper()
	got, err := json.Marshal(usage)
	if err != nil || string(got) != want {
		t.Fatalf("usage = %s, want %s: %v", got, want, err)
	}
}

func TestTranslatedUsageRetainsSharedDimensions(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		from, to wire.Format
		body     string
	}{
		{wire.Bedrock, wire.Anthropic, `{"output":{"message":{"role":"assistant","content":[{"text":"reply"}]}},"stopReason":"end_turn","usage":{"inputTokens":10,"outputTokens":5,"cacheReadInputTokens":3,"cacheWriteInputTokens":6,"cacheDetails":[{"ttl":"5m","inputTokens":4},{"ttl":"1h","inputTokens":2}]}}`},
		{wire.Chat, wire.Responses, `{"choices":[{"message":{"role":"assistant","content":"reply"},"finish_reason":"stop"}],"usage":{"prompt_tokens":10,"completion_tokens":5,"prompt_tokens_details":{"cached_tokens":2,"cache_write_tokens":3},"completion_tokens_details":{"reasoning_tokens":1}}}`},
		{wire.Chat, wire.Gemini, `{"choices":[{"message":{"role":"assistant","content":"reply"},"finish_reason":"stop"}],"usage":{"prompt_tokens":10,"completion_tokens":5,"prompt_tokens_details":{"audio_tokens":4},"completion_tokens_details":{"audio_tokens":2,"reasoning_tokens":1}}}`},
	} {
		t.Run(string(tc.from), func(t *testing.T) {
			reply, err := Decode(tc.from, tc.to, []byte(tc.body), "route", "")
			if err != nil {
				t.Fatal(err)
			}
			projected, err := Decode(tc.to, tc.to, reply.Body, "route", "")
			if err != nil {
				t.Fatal(err)
			}
			if reply.Usage == nil || !reflect.DeepEqual(projected.Usage, reply.Usage) {
				t.Fatalf("translated %s lost usage from %s", reply.Body, tc.body)
			}
		})
	}
}

func TestAnthropicUsageAccounting(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, usage, want string }{
		{
			"cache reads, tiered writes and server tools",
			`{"input_tokens":10,"output_tokens":5,"cache_read_input_tokens":3,"cache_creation_input_tokens":6,"cache_creation":{"ephemeral_5m_input_tokens":4,"ephemeral_1h_input_tokens":2},"server_tool_use":{"web_search_requests":2,"web_fetch_requests":0}}`,
			`{"input_tokens":19,"output_tokens":5,"total_tokens":24,"cached_input_tokens":3,"cache_write_input_tokens":6,"cache_write_5m_input_tokens":4,"cache_write_1h_input_tokens":2,"tool_calls":{"web_search":2}}`,
		},
		{"null cache categories", `{"input_tokens":10,"output_tokens":5,"cache_read_input_tokens":null,"cache_creation_input_tokens":null,"cache_creation":null,"server_tool_use":null}`, `{"input_tokens":10,"output_tokens":5,"total_tokens":15}`},
		{"explicit zeros", `{"input_tokens":0,"output_tokens":0,"cache_read_input_tokens":0}`, `{"input_tokens":0,"output_tokens":0,"total_tokens":0,"cached_input_tokens":0}`},
		{"output not reported", `{"input_tokens":10}`, `null`},
		{"input not reported", `{"output_tokens":5}`, `null`},
		{"negative input", `{"input_tokens":-1,"output_tokens":5}`, ""},
		{"integral float output", `{"input_tokens":10,"output_tokens":5.0}`, `{"input_tokens":10,"output_tokens":5,"total_tokens":15}`},
		{"fractional output", `{"input_tokens":10,"output_tokens":5.5}`, ""},
		{"text count", `{"input_tokens":"10","output_tokens":5}`, ""},
		{"total overflow", `{"input_tokens":9223372036854775807,"output_tokens":1}`, ""},
		{"cache write detail beyond total", `{"input_tokens":10,"output_tokens":5,"cache_creation_input_tokens":1,"cache_creation":{"ephemeral_5m_input_tokens":2}}`, ""},
		{"cache write detail without total", `{"input_tokens":10,"output_tokens":5,"cache_creation":{"ephemeral_5m_input_tokens":2}}`, ""},
		{"negative server tool count", `{"input_tokens":10,"output_tokens":5,"server_tool_use":{"web_search_requests":-1}}`, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := `{"id":"msg_1","type":"message","role":"assistant","model":"claude","content":[{"type":"text","text":"hi"}],"stop_reason":"end_turn","usage":` + tc.usage + `}`
			c, err := Decode(wire.Anthropic, wire.Anthropic, []byte(body), "route", "")
			if tc.want == "" {
				if err == nil {
					t.Fatalf("accepted %s", tc.usage)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			assertUsageJSON(t, c.Usage, tc.want)
		})
	}
}

func TestAnthropicStreamUsageTakesTheLatestCounts(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, delta, want string }{
		{"output only", `{"output_tokens":9}`, `{"input_tokens":13,"output_tokens":9,"total_tokens":22,"cached_input_tokens":3}`},
		{"restated input", `{"input_tokens":20,"output_tokens":9,"cache_read_input_tokens":4}`, `{"input_tokens":24,"output_tokens":9,"total_tokens":33,"cached_input_tokens":4}`},
		{"output omitted", `{}`, `null`},
		// Delta input and cache counts are nullable, https://platform.claude.com/docs/en/api/messages/create, accessed 2026-11-28.
		{"null counts keep the earlier ones", `{"input_tokens":null,"cache_read_input_tokens":null,"cache_creation_input_tokens":null,"output_tokens":9}`, `{"input_tokens":13,"output_tokens":9,"total_tokens":22,"cached_input_tokens":3}`},
		{"output null", `{"output_tokens":null}`, `null`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			source := "event: message_start\ndata: " + `{"type":"message_start","message":{"id":"msg_1","type":"message","role":"assistant","model":"claude","content":[],"stop_reason":null,"usage":{"input_tokens":10,"output_tokens":1,"cache_read_input_tokens":3}}}` +
				"\n\nevent: message_delta\ndata: " + `{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":` + tc.delta + `}` +
				"\n\nevent: message_stop\ndata: " + `{"type":"message_stop"}` + "\n\n"
			c, err := Stream(wire.Anthropic, wire.Anthropic, strings.NewReader(source), 4096, "route", func([]byte) error { return nil })
			if err != nil {
				t.Fatal(err)
			}
			assertUsageJSON(t, c.Usage, tc.want)
		})
	}
}

func TestGeminiUsageAccounting(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, usage, want string }{
		{
			"thoughts are output and the provider total is kept",
			`{"promptTokenCount":10,"candidatesTokenCount":5,"thoughtsTokenCount":3,"cachedContentTokenCount":4,"totalTokenCount":21}`,
			`{"input_tokens":10,"output_tokens":8,"total_tokens":21,"cached_input_tokens":4,"reasoning_tokens":3}`,
		},
		{"tool results count as input", `{"promptTokenCount":10,"toolUsePromptTokenCount":20,"candidatesTokenCount":3,"totalTokenCount":33}`, `{"input_tokens":30,"output_tokens":3,"total_tokens":33}`},
		{"tool results without provider total", `{"promptTokenCount":10,"toolUsePromptTokenCount":20,"candidatesTokenCount":2,"thoughtsTokenCount":1}`, `{"input_tokens":30,"output_tokens":3,"total_tokens":33,"reasoning_tokens":1}`},
		{"total not reported", `{"promptTokenCount":10,"candidatesTokenCount":5,"thoughtsTokenCount":3}`, `{"input_tokens":10,"output_tokens":8,"total_tokens":18,"reasoning_tokens":3}`},
		{"blocked prompt has no candidates count", `{"promptTokenCount":10,"totalTokenCount":10}`, `{"input_tokens":10,"output_tokens":0,"total_tokens":10}`},
		{"prompt not reported", `{"candidatesTokenCount":5}`, `null`},
		{"cache reads exceed input", `{"promptTokenCount":2,"candidatesTokenCount":1,"cachedContentTokenCount":3}`, ""},
		{"negative candidates", `{"promptTokenCount":10,"candidatesTokenCount":-1}`, ""},
		{"text total", `{"promptTokenCount":10,"candidatesTokenCount":5,"totalTokenCount":"15"}`, ""},
		{"negative modality count", `{"promptTokenCount":10,"candidatesTokenCount":5,"promptTokensDetails":[{"modality":"AUDIO","tokenCount":-1}]}`, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := `{"candidates":[{"index":0,"content":{"role":"model","parts":[{"text":"hi"}]},"finishReason":"STOP"}],"usageMetadata":` + tc.usage + `}`
			c, err := Decode(wire.Gemini, wire.Gemini, []byte(body), "route", "")
			media, mediaErr := GeminiUsage(json.RawMessage(tc.usage))
			if tc.want == "" {
				if err == nil || mediaErr == nil {
					t.Fatalf("accepted %s", tc.usage)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if mediaErr != nil {
				t.Fatal(mediaErr)
			}
			assertUsageJSON(t, media, tc.want)
			assertUsageJSON(t, c.Usage, tc.want)
		})
	}
}

func TestGeminiUsageAndGroundingRejectMalformedTypes(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		body string
	}{
		{
			"non-object-grounding-metadata",
			`{"candidates":[{"index":0,"content":{"parts":[{"text":"hi"}]},"finishReason":"STOP","groundingMetadata":123}],"usageMetadata":{"promptTokenCount":5,"candidatesTokenCount":2,"totalTokenCount":7}}`,
		},
		{
			"non-array-web-search-queries",
			`{"candidates":[{"index":0,"content":{"parts":[{"text":"hi"}]},"finishReason":"STOP","groundingMetadata":{"webSearchQueries":"oops"}}],"usageMetadata":{"promptTokenCount":5,"candidatesTokenCount":2,"totalTokenCount":7}}`,
		},
		{
			"non-string-modality",
			`{"candidates":[{"index":0,"content":{"parts":[{"text":"hi"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":5,"candidatesTokenCount":2,"totalTokenCount":7,"promptTokensDetails":[{"modality":123,"tokenCount":5}]}}`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if _, err := Decode(wire.Gemini, wire.Gemini, []byte(tc.body), "route", ""); err == nil {
				t.Fatalf("unary Decode accepted malformed %s", tc.name)
			}
			streamBody := "data: " + tc.body + "\n\n"
			if _, err := Stream(wire.Gemini, wire.GeminiStream, strings.NewReader(streamBody), 4096, "route", func([]byte) error { return nil }); err == nil {
				t.Fatalf("Stream accepted malformed %s", tc.name)
			}
		})
	}
}

func TestAnthropicThinkingUsageIsPartOfOutput(t *testing.T) {
	t.Parallel()
	const usage = `{"input_tokens":7,"cache_read_input_tokens":3,"output_tokens":9,"output_tokens_details":{"thinking_tokens":4}}`
	reply, err := Decode(wire.Anthropic, wire.Chat, []byte(`{"type":"message","id":"m","role":"assistant","content":[{"type":"text","text":"ok"}],"stop_reason":"end_turn","usage":`+usage+`}`), "route", "")
	if err != nil {
		t.Fatal(err)
	}
	stream := strings.Join([]string{
		`data: {"type":"message_start","message":{"type":"message","role":"assistant","usage":{"input_tokens":7,"cache_read_input_tokens":3,"output_tokens":1,"output_tokens_details":{"thinking_tokens":1}}}}`,
		`data: {"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"input_tokens":null,"output_tokens":9,"output_tokens_details":{"thinking_tokens":4}}}`,
		`data: {"type":"message_stop"}`,
	}, "\n\n") + "\n\n"
	result, err := Stream(wire.Anthropic, wire.Chat, strings.NewReader(stream), 4096, "route", func([]byte) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	for _, u := range []*wire.Usage{reply.Usage, result.Usage} {
		if u == nil || u.InputTokens != 10 || u.OutputTokens != 9 || u.TotalTokens != 19 || u.ReasoningTokens == nil || *u.ReasoningTokens != 4 {
			t.Fatalf("usage = %+v", u)
		}
	}
}
