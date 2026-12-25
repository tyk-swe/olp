package capture

import (
	"strings"
	"testing"

	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
)

func TestCaptureCompletions(t *testing.T) {
	body := []byte(`{"choices":[{"index":0,"text":"one","finish_reason":"stop"},{"index":1,"text":"two","finish_reason":"eos_token"}]}`)
	for _, output := range []bool{false, true} {
		text, calls, err := Response(wire.Completions, body, output, true)
		want := ""
		if output {
			want = "one\ntwo"
		}
		if err != nil || text != want || len(calls) != 0 {
			t.Fatalf("completion capture: %q %v %v", text, calls, err)
		}
	}
	if _, _, err := Response(wire.Completions, []byte(strings.Replace(string(body), `"stop"`, `"length"`, 1)), true, true); err == nil {
		t.Fatal("truncated completion captured")
	}
}

func TestCaptureResponseToolCallsFamilies(t *testing.T) {
	for _, tc := range []struct {
		family wire.Format
		body   string
		want   int
	}{
		{wire.Chat, `{"choices":[{"finish_reason":"tool_calls","message":{"role":"assistant","content":"hi","tool_calls":[{"id":"c1","type":"function","function":{"name":"f","arguments":"{}"}}]}}]}`, 1},
		{wire.Responses, `{"output":[{"type":"message"},{"type":"function_call","id":"fc1","name":"g","arguments":"{}"}]}`, 1},
		{wire.Anthropic, `{"stop_reason":"tool_use","content":[{"type":"text","text":"hi"},{"type":"tool_use","id":"t1","name":"s","input":{}}]}`, 1},
		{wire.Gemini, `{"candidates":[{"finishReason":"STOP","content":{"role":"model","parts":[{"thought":true,"text":"hidden"},{"text":"out"},{"functionCall":{"name":"l","args":{}}}]}}]}`, 1},
		{wire.Bedrock, `{"stopReason":"tool_use","output":{"message":{"content":[{"toolUse":{"toolUseId":"t","name":"n","input":{}}}]}}}`, 1},
		{wire.CohereChat, `{"finish_reason":"TOOL_CALL","message":{"tool_calls":[{"id":"t","type":"function","function":{"name":"g","arguments":"{}"}}]}}`, 1},
	} {
		_, calls, err := Response(tc.family, []byte(tc.body), false, true)
		if err != nil || len(calls) != tc.want {
			t.Fatalf("%s: %d tool calls, want %d", tc.family, len(calls), tc.want)
		}
	}
}

func largeChatResponseBody(targetBytes int) []byte {
	var b strings.Builder
	b.Grow(targetBytes + 256)
	b.WriteString(`{"id":"chatcmpl-bench","object":"chat.completion","model":"gpt-4o","choices":[{"index":0,"finish_reason":"stop","message":{"role":"assistant","content":"`)
	chunk := strings.Repeat("The quick brown fox jumps over the lazy dog. ", 20)
	for b.Len() < targetBytes {
		b.WriteString(chunk)
	}
	b.WriteString(`"}}],"usage":{"prompt_tokens":100,"completion_tokens":50000,"total_tokens":50100}}`)
	return []byte(b.String())
}

func BenchmarkCaptureResponse(b *testing.B) {
	for _, size := range []struct {
		name  string
		bytes int
	}{
		{"100KB", 100 << 10},
		{"512KB", 512 << 10},
	} {
		body := largeChatResponseBody(size.bytes)
		b.Run(size.name+"/Chat", func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				if _, _, err := Response(wire.Chat, body, true, true); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

func TestCaptureResponseSingleParseRegression(t *testing.T) {
	body := largeChatResponseBody(512 << 10)
	text, calls, err := Response(wire.Chat, body, true, true)
	if err != nil {
		t.Fatalf("Response error: %v", err)
	}
	if len(text) < 512<<10 || len(calls) != 0 {
		t.Fatalf("unexpected capture output: len(text)=%d len(calls)=%d", len(text), len(calls))
	}
	allocs := testing.AllocsPerRun(5, func() {
		if _, _, err := Response(wire.Chat, body, true, true); err != nil {
			t.Fatal(err)
		}
	})
	// Single-parse capture.Response allocates ~15 allocs/op on 512 KB Chat responses.
	if allocs > 50 {
		t.Fatalf("capture.Response(512KB) used %.0f allocs/op, want <= 50 (double-parse regression)", allocs)
	}
}
