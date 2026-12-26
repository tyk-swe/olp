package guardstream

import (
	"bytes"
	"encoding/json"
	"errors"
	"slices"
	"testing"

	"github.com/aws/smithy-go/eventstream"
	"github.com/tyk-swe/olp/internal/domain/guardrail"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/guardrails"
)

func keywordEngine(t *testing.T, action guardrail.Action) *guardrails.Engine {
	t.Helper()
	revision := guardrails.Revision{ID: "revision", GuardrailID: "guard", ProjectID: "project", Type: "builtin.keywords", Configuration: json.RawMessage(`{"words":["forbidden"]}`), TimeoutMS: 1000, OnError: guardrail.FailClosed}
	engine, err := guardrails.Compile([]guardrails.Entry{{GuardrailID: revision.GuardrailID, RevisionID: revision.ID, Phase: guardrail.OutputStream, Action: action}}, map[string]guardrails.Revision{revision.ID: revision})
	if err != nil {
		t.Fatal(err)
	}
	return engine
}

func sse(data string) []byte { return []byte("data: " + data + "\n\n") }

func bedrock(t *testing.T, event, payload string) []byte {
	t.Helper()
	var out bytes.Buffer
	message := eventstream.Message{Headers: eventstream.Headers{{Name: ":event-type", Value: eventstream.StringValue(event)}}, Payload: []byte(payload)}
	if err := eventstream.NewEncoder().Encode(&out, message); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

type exchange struct {
	family wire.Format
	frames [][]byte
	held   int
	copies int
}

func textExchanges() []exchange {
	return []exchange{
		{family: wire.Chat, held: 2, copies: 1, frames: [][]byte{
			sse(`{"choices":[{"index":0,"delta":{"content":"it is for"}}]}`),
			sse(`{"choices":[{"index":0,"delta":{"content":"bidden here"}}]}`),
			sse(`{"choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}`),
		}},
		{family: wire.Completions, held: 2, copies: 1, frames: [][]byte{
			sse(`{"choices":[{"index":0,"text":"it is for"}]}`),
			sse(`{"choices":[{"index":0,"text":"bidden here"}]}`),
			sse(`{"choices":[{"index":0,"text":"","finish_reason":"stop"}]}`),
		}},
		{family: wire.Anthropic, held: 0, copies: 1, frames: [][]byte{
			sse(`{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`),
			sse(`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"it is for"}}`),
			sse(`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"bidden here"}}`),
			sse(`{"type":"content_block_stop","index":0}`),
		}},
		{family: wire.Responses, held: 2, copies: 3, frames: [][]byte{
			sse(`{"type":"response.output_text.delta","output_index":0,"content_index":0,"delta":"it is for"}`),
			sse(`{"type":"response.output_text.delta","output_index":0,"content_index":0,"delta":"bidden here"}`),
			sse(`{"type":"response.output_text.done","output_index":0,"content_index":0,"text":"it is forbidden here"}`),
			sse(`{"type":"response.completed","response":{"output":[{"type":"message","content":[{"type":"output_text","text":"it is forbidden here"}]}]}}`),
		}},
		{family: wire.Gemini, held: 1, copies: 1, frames: [][]byte{
			sse(`{"candidates":[{"content":{"parts":[{"text":"it is for"}]}}]}`),
			sse(`{"candidates":[{"content":{"parts":[{"text":"bidden here"}]},"finishReason":"STOP"}]}`),
		}},
	}
}

type run struct {
	emitted  [][][]byte
	recorded []guardrail.Evidence
	err      error
}

func (r run) all() []byte {
	return bytes.Join(slices.Concat(r.emitted...), nil)
}

func play(t *testing.T, action guardrail.Action, strict bool, e exchange) run {
	t.Helper()
	result := run{}
	stream, err := New(Config{
		Engine: keywordEngine(t, action), Family: e.family, Window: 1 << 16, Strict: strict, ToolContext: t.Context(),
		Record: func(decisions []guardrail.Evidence) { result.recorded = append(result.recorded, decisions...) },
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, frame := range e.frames {
		frames, err := stream.Push(t.Context(), frame)
		if err != nil {
			result.err = err
			return result
		}
		result.emitted = append(result.emitted, frames)
	}
	frames, err := stream.Finish(t.Context())
	result.emitted, result.err = append(result.emitted, frames), err
	return result
}

func TestResponsesTerminalEvents(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"response.completed", "response.incomplete", "response.failed"} {
		for _, header := range []string{"", "message", kind} {
			frame := wire.SSEFrame(header, `{"type":"`+kind+`","response":{}}`)
			if !Terminal(wire.Responses, frame) {
				t.Fatalf("missed terminal frame %q", frame)
			}
		}
	}
	if Terminal(wire.Responses, sse(`{"type":"response.output_text.delta","delta":"response.completed"}`)) {
		t.Fatal("answer text ended the stream")
	}
}

func TestNativeTerminalEvents(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		family   wire.Format
		frame    []byte
		terminal bool
	}{
		{wire.Anthropic, sse(`{"type":"content_block_delta","delta":{"text":"message_stop"}}`), false},
		{wire.Anthropic, sse(`{"type":"message_stop"}`), true},
		{wire.Gemini, sse(`{"candidates":[{"content":{"parts":[{"text":"finishReason"}]}}]}`), false},
		{wire.GeminiStream, sse(`{"candidates":[{"finishReason":""}]}`), false},
		{wire.GeminiStream, sse(`{"candidates":[{},{"finishReason":"STOP"}]}`), true},
		{wire.GeminiStream, sse(`{"candidates":[{"finish\u0052eason":"STOP"}]}`), true},
		{wire.GeminiStream, sse(`{"promptFeedback":{"blockReason":"SAFETY"}}`), true},
		{wire.Bedrock, bedrock(t, "contentBlockDelta", `{"delta":{"text":"messageStop"}}`), false},
		{wire.Bedrock, bedrock(t, "messageStop", `{"stopReason":"end_turn"}`), true},
	} {
		if got := Terminal(tc.family, tc.frame); got != tc.terminal {
			t.Errorf("Terminal(%s, %q) = %t, want %t", tc.family, tc.frame, got, tc.terminal)
		}
	}
}

func checkBlocked(t *testing.T, e exchange) run {
	t.Helper()
	got := play(t, guardrail.Block, false, e)
	if got.err == nil {
		t.Fatalf("blocked content passed: %q", got.all())
	}
	if all := got.all(); bytes.Contains(all, []byte("for")) || bytes.Contains(all, []byte("lookup")) {
		t.Fatalf("blocked content reached the client: %q", all)
	}
	return got
}

func TestBlockedTextNeverReachesTheClient(t *testing.T) {
	for _, e := range textExchanges() {
		t.Run(string(e.family), func(t *testing.T) { checkBlocked(t, e) })
	}
}

func TestBedrockTextThatMustChangeIsRefused(t *testing.T) {
	got := play(t, guardrail.Redact, false, exchange{family: wire.Bedrock, frames: [][]byte{
		bedrock(t, "contentBlockDelta", `{"contentBlockIndex":0,"delta":{"text":"it is for"}}`),
		bedrock(t, "contentBlockDelta", `{"contentBlockIndex":0,"delta":{"text":"bidden here"}}`),
		bedrock(t, "contentBlockStop", `{"contentBlockIndex":0}`),
	}})
	if !errors.Is(got.err, guardrails.ErrSurface) || len(got.all()) != 0 {
		t.Fatalf("error = %v, output %q", got.err, got.all())
	}
}
