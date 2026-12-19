package protocols

import (
	"strings"
	"testing"

	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
)

func TestCaptureCompletions(t *testing.T) {
	body := []byte(`{"choices":[{"index":0,"text":"one","finish_reason":"stop"},{"index":1,"text":"two","finish_reason":"eos_token"}]}`)
	for _, output := range []bool{false, true} {
		text, calls, err := CaptureResponse(wire.Completions, body, output, true)
		want := ""
		if output {
			want = "one\ntwo"
		}
		if err != nil || text != want || len(calls) != 0 {
			t.Fatalf("completion capture: %q %v %v", text, calls, err)
		}
	}
	if _, _, err := CaptureResponse(wire.Completions, []byte(strings.Replace(string(body), `"stop"`, `"length"`, 1)), true, true); err == nil {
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
		_, calls, err := CaptureResponse(tc.family, []byte(tc.body), false, true)
		if err != nil || len(calls) != tc.want {
			t.Fatalf("%s: %d tool calls, want %d", tc.family, len(calls), tc.want)
		}
	}
}
