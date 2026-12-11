package guardstream

import (
	"bytes"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws/protocol/eventstream"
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

func toolExchanges(t *testing.T) []exchange {
	return []exchange{
		{family: wire.Chat, held: 2, copies: 1, frames: [][]byte{
			sse(`{"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"call_1","function":{"name":"lookup","arguments":"{\"q\":\"for"}}]}}]}`),
			sse(`{"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":"bidden\"}"}}]}}]}`),
			sse(`{"choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}]}`),
		}},
		{family: wire.Anthropic, held: 3, copies: 1, frames: [][]byte{
			sse(`{"type":"content_block_start","index":0,"content_block":{"type":"tool_use","id":"t1","name":"lookup","input":{}}}`),
			sse(`{"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":"{\"q\":\"for"}}`),
			sse(`{"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":"bidden\"}"}}`),
			sse(`{"type":"content_block_stop","index":0}`),
		}},
		{family: wire.Responses, held: 3, copies: 4, frames: [][]byte{
			sse(`{"type":"response.output_item.added","output_index":0,"item":{"id":"fc_1","type":"function_call","name":"lookup","arguments":""}}`),
			sse(`{"type":"response.function_call_arguments.delta","item_id":"fc_1","output_index":0,"delta":"{\"q\":\"for"}`),
			sse(`{"type":"response.function_call_arguments.delta","item_id":"fc_1","output_index":0,"delta":"bidden\"}"}`),
			sse(`{"type":"response.function_call_arguments.done","item_id":"fc_1","output_index":0,"arguments":"{\"q\":\"forbidden\"}"}`),
			sse(`{"type":"response.output_item.done","output_index":0,"item":{"id":"fc_1","type":"function_call","name":"lookup","arguments":"{\"q\":\"forbidden\"}"}}`),
			sse(`{"type":"response.completed","response":{"output":[{"id":"fc_1","type":"function_call","name":"lookup","arguments":"{\"q\":\"forbidden\"}"}]}}`),
		}},
		{family: wire.Gemini, held: 0, copies: 1, frames: [][]byte{
			sse(`{"candidates":[{"content":{"parts":[{"functionCall":{"name":"lookup","args":{"q":"forbidden"}}}]}}]}`),
		}},
		{family: wire.Bedrock, held: 3, copies: 1, frames: [][]byte{
			bedrock(t, "contentBlockStart", `{"contentBlockIndex":0,"start":{"toolUse":{"name":"lookup","toolUseId":"t1"}}}`),
			bedrock(t, "contentBlockDelta", `{"contentBlockIndex":0,"delta":{"toolUse":{"input":"{\"q\":\"for"}}}`),
			bedrock(t, "contentBlockDelta", `{"contentBlockIndex":0,"delta":{"toolUse":{"input":"bidden\"}"}}}`),
			bedrock(t, "contentBlockStop", `{"contentBlockIndex":0}`),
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

func checkRedacted(t *testing.T, e exchange, redacted string) {
	t.Helper()
	got := play(t, guardrail.Redact, false, e)
	if got.err != nil {
		t.Fatal(got.err)
	}
	for i := range e.held {
		if len(got.emitted[i]) != 0 {
			t.Fatalf("frame %d escaped before its content was complete: %q", i, got.emitted[i])
		}
	}
	all := got.all()
	if bytes.Contains(all, []byte("bidden")) {
		t.Fatalf("the keyword reached the client: %q", all)
	}
	if copies := bytes.Count(all, []byte(redacted)); copies != e.copies {
		t.Fatalf("the redacted content appears %d times, want %d: %q", copies, e.copies, all)
	}
	if frames := len(slices.Concat(got.emitted...)); frames != len(e.frames) {
		t.Fatalf("%d frames in, %d frames out: %q", len(e.frames), frames, all)
	}
}

func TestTextSplitAcrossFramesIsRedactedOnceInEveryFamily(t *testing.T) {
	for _, e := range textExchanges() {
		t.Run(string(e.family), func(t *testing.T) { checkRedacted(t, e, "it is [REDACTED] here") })
	}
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

func TestToolArgumentsAreHeldUntilCompleteThenRedactedInEveryFamily(t *testing.T) {
	for _, e := range toolExchanges(t) {
		t.Run(string(e.family), func(t *testing.T) {
			redacted := `{\"q\":\"[REDACTED]\"}`
			if e.family == wire.Gemini {
				redacted = `{"q":"[REDACTED]"}`
			}
			checkRedacted(t, e, redacted)
		})
	}
}

func TestGeminiStreamPreservesArgumentlessToolCall(t *testing.T) {
	t.Parallel()
	frame := sse(`{"candidates":[{"content":{"parts":[{"functionCall":{"name":"clock"}}]}}]}`)
	got := play(t, guardrail.Block, false, exchange{family: wire.GeminiStream, frames: [][]byte{frame}})
	if out := got.all(); got.err != nil || !bytes.Equal(out, frame) {
		t.Fatalf("error = %v, output = %q, want %q", got.err, out, frame)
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

func TestBlockedToolCallNeverReachesTheClientAndIsRecorded(t *testing.T) {
	for _, e := range toolExchanges(t) {
		t.Run(string(e.family), func(t *testing.T) {
			if got := checkBlocked(t, e); len(got.recorded) == 0 {
				t.Fatal("the blocking decision was not recorded")
			}
		})
	}
}

func TestStrictRoutesRefuseARewriteInsteadOfChangingOrLeakingFrames(t *testing.T) {
	for _, e := range slices.Concat(textExchanges(), toolExchanges(t)) {
		t.Run(string(e.family), func(t *testing.T) {
			got := play(t, guardrail.Redact, true, e)
			if !errors.Is(got.err, guardrails.ErrSurface) {
				t.Fatalf("error = %v, output %q", got.err, got.all())
			}
			if all := got.all(); bytes.Contains(all, []byte("bidden")) || bytes.Contains(all, []byte("[REDACTED]")) {
				t.Fatalf("a strict route changed or leaked content: %q", all)
			}
		})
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

func TestLogprobsAreRefusedBecauseTheyRepeatUninspectedText(t *testing.T) {
	for family, frame := range map[wire.Format]string{
		wire.Chat:        `{"choices":[{"index":0,"delta":{"content":"fine"},"logprobs":{"content":[{"token":"fine"}]}}]}`,
		wire.Completions: `{"choices":[{"index":0,"text":"fine","logprobs":{"tokens":["fine"]}}]}`,
	} {
		got := play(t, guardrail.Redact, false, exchange{family: family, frames: [][]byte{sse(frame)}})
		if !errors.Is(got.err, guardrails.ErrSurface) || len(got.all()) != 0 {
			t.Fatalf("%s: error = %v, output %q", family, got.err, got.all())
		}
	}
}

func TestToolFastSkipDoesNotBypassEscapesResponsesDeltasOrNonObjectFrames(t *testing.T) {
	escapedChat := exchange{family: wire.Chat, frames: [][]byte{
		sse(`{"choices":[{"index":0,"delta":{"\u0074ool_calls":[{"index":0,"function":{"name":"lookup","arguments":"{\"q\":\"forbidden\"}"}}]}}]}`),
		sse(`{"choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}]}`),
		sse("[DONE]"),
	}}
	checkBlocked(t, escapedChat)

	responsesArgsOnly := exchange{family: wire.Responses, frames: [][]byte{
		sse(`{"type":"response.function_call_arguments.delta","item_id":"fc_1","delta":"{\"q\":\"for"}`),
		sse(`{"type":"response.function_call_arguments.done","item_id":"fc_1","arguments":"{\"q\":\"forbidden\"}"}`),
	}}
	if got := play(t, guardrail.Block, false, responsesArgsOnly); got.err == nil || bytes.Contains(got.all(), []byte("forbidden")) {
		t.Fatalf("responses argument-only frames bypassed tool inspection: err=%v out=%q", got.err, got.all())
	}

	for _, raw := range []string{`"text"`, `[1,2]`} {
		got := play(t, guardrail.Block, false, exchange{family: wire.Chat, frames: [][]byte{sse(raw)}})
		if !errors.Is(got.err, guardrails.ErrSurface) || len(got.all()) != 0 {
			t.Fatalf("non-object frame %s: err=%v out=%q, want ErrSurface", raw, got.err, got.all())
		}
	}
}

func playTranslated(t *testing.T, action guardrail.Action, family wire.Format, frames [][]byte) run {
	t.Helper()
	result := run{}
	stream, err := New(Config{
		Engine: keywordEngine(t, action), Family: family, Window: 1 << 16, ToolContext: t.Context(), Translated: true,
		Record: func(decisions []guardrail.Evidence) { result.recorded = append(result.recorded, decisions...) },
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, frame := range frames {
		out, err := stream.Push(t.Context(), frame)
		if err != nil {
			result.err = err
			return result
		}
		result.emitted = append(result.emitted, out)
	}
	out, err := stream.Finish(t.Context())
	result.emitted, result.err = append(result.emitted, out), err
	return result
}

func TestChatReasoningIsGuardedAsItsOwnChannel(t *testing.T) {
	frames := [][]byte{
		sse(`{"choices":[{"index":0,"delta":{"reasoning_content":"it is for"}}]}`),
		sse(`{"choices":[{"index":0,"delta":{"reasoning_content":"bidden"}}]}`),
		sse(`{"choices":[{"index":0,"delta":{"content":"answer"}}]}`),
		sse(`{"choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}`),
	}
	blocked := playTranslated(t, guardrail.Block, wire.Chat, frames)
	if blocked.err == nil || bytes.Contains(blocked.all(), []byte("reasoning_content")) {
		t.Fatalf("blocked reasoning escaped: err=%v out=%q", blocked.err, blocked.all())
	}
	redacted := playTranslated(t, guardrail.Redact, wire.Chat, frames)
	if redacted.err != nil {
		t.Fatal(redacted.err)
	}
	all := redacted.all()
	if !bytes.Contains(all, []byte(`"reasoning_content":"it is [REDACTED]"`)) || !bytes.Contains(all, []byte(`"content":"answer"`)) || bytes.Contains(all, []byte("bidden")) {
		t.Fatalf("reasoning redaction wrong: %q", all)
	}

	native := exchange{family: wire.Chat, frames: frames, held: 2, copies: 1}
	checkBlocked(t, native)
	checkRedacted(t, native, `"reasoning_content":"it is [REDACTED]"`)
	checkRedacted(t, exchange{family: wire.Chat, copies: 1, frames: [][]byte{
		sse(`{"choices":[{"index":0,"delta":{"reasoning":"forbidden","content":"answer"},"finish_reason":"stop"}]}`),
	}}, `"reasoning":"[REDACTED]"`)
}

func TestResponsesReasoningRedactsDeltasAndRepeatedSnapshots(t *testing.T) {
	t.Parallel()
	e := exchange{family: wire.Responses, held: 2, copies: 7, frames: [][]byte{
		sse(`{"type":"response.reasoning_summary_text.delta","summary_index":1,"delta":"it is for"}`),
		sse(`{"type":"response.reasoning_summary_text.delta","summary_index":1,"delta":"bidden here"}`),
		sse(`{"type":"response.reasoning_summary_text.done","summary_index":1,"text":"it is forbidden here"}`),
		sse(`{"type":"response.reasoning_summary_part.done","summary_index":1,"part":{"type":"summary_text","text":"it is forbidden here"}}`),
		sse(`{"type":"response.reasoning_text.delta","content_index":1,"delta":"it is forbidden here"}`),
		sse(`{"type":"response.reasoning_text.done","content_index":1,"text":"it is forbidden here"}`),
		sse(`{"type":"response.output_item.done","item":{"type":"reasoning","summary":[{"text":"intro"},{"text":"it is forbidden here"}]}}`),
		sse(`{"type":"response.completed","response":{"output":[{"type":"reasoning","summary":[{"text":"intro"},{"text":"it is forbidden here"}]}]}}`),
	}}
	checkRedacted(t, e, "it is [REDACTED] here")
	checkBlocked(t, e)
}

func TestSignedReasoningIsCheckedWithoutRewriting(t *testing.T) {
	t.Parallel()
	for _, e := range []exchange{
		{family: wire.Anthropic, frames: [][]byte{
			sse(`{"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":"it is for"}}`),
			sse(`{"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"bidden here"}}`),
			sse(`{"type":"content_block_stop","index":0}`),
		}},
		{family: wire.Bedrock, frames: [][]byte{
			bedrock(t, "contentBlockDelta", `{"contentBlockIndex":0,"delta":{"reasoningContent":{"text":"it is for"}}}`),
			bedrock(t, "contentBlockDelta", `{"contentBlockIndex":0,"delta":{"reasoningContent":{"text":"bidden here"}}}`),
			bedrock(t, "contentBlockStop", `{"contentBlockIndex":0}`),
		}},
	} {
		t.Run(string(e.family), func(t *testing.T) {
			checkBlocked(t, e)
			got := play(t, guardrail.Redact, false, e)
			if !errors.Is(got.err, guardrails.ErrSurface) || len(got.all()) != 0 {
				t.Fatalf("error = %v, output %q", got.err, got.all())
			}
		})
	}
}

func TestTranslatedGeminiReasoningIsGuardedWithoutMergingAnswerText(t *testing.T) {
	harmlessBoundary := [][]byte{
		sse(`{"candidates":[{"content":{"parts":[{"text":"it is for","thought":true}]}}]}`),
		sse(`{"candidates":[{"content":{"parts":[{"text":"bidden but harmless"}]},"finishReason":"STOP"}]}`),
	}
	got := playTranslated(t, guardrail.Block, wire.Gemini, harmlessBoundary)
	if got.err != nil || !bytes.Contains(got.all(), []byte("bidden but harmless")) {
		t.Fatalf("reasoning and answer channels merged: err=%v out=%q", got.err, got.all())
	}

	frames := [][]byte{
		sse(`{"candidates":[{"content":{"parts":[{"text":"it is for","thought":true}]}}]}`),
		sse(`{"candidates":[{"content":{"parts":[{"text":"bidden","thought":true}]}}]}`),
		sse(`{"candidates":[{"content":{"parts":[{"text":"answer"}]},"finishReason":"STOP"}]}`),
	}
	redacted := playTranslated(t, guardrail.Redact, wire.Gemini, frames)
	if redacted.err != nil {
		t.Fatal(redacted.err)
	}
	all := redacted.all()
	if !bytes.Contains(all, []byte(`"text":"it is [REDACTED]","thought":true`)) || !bytes.Contains(all, []byte(`"text":"answer"`)) || bytes.Contains(all, []byte("bidden")) {
		t.Fatalf("Gemini reasoning redaction wrong: %q", all)
	}
}

func playTranslatedWindow(t *testing.T, action guardrail.Action, family wire.Format, frames [][]byte, window int) (run, int) {
	t.Helper()
	result := run{}
	stream, err := New(Config{
		Engine: keywordEngine(t, action), Family: family, Window: window, ToolContext: t.Context(), Translated: true,
		Record: func(decisions []guardrail.Evidence) { result.recorded = append(result.recorded, decisions...) },
	})
	if err != nil {
		t.Fatal(err)
	}
	firstEmit := -1
	for i, frame := range frames {
		out, err := stream.Push(t.Context(), frame)
		if err != nil {
			result.err = err
			return result, firstEmit
		}
		if len(out) > 0 && firstEmit < 0 {
			firstEmit = i
		}
		result.emitted = append(result.emitted, out)
	}
	out, err := stream.Finish(t.Context())
	result.emitted, result.err = append(result.emitted, out), err
	return result, firstEmit
}

func reasoningLongAnswerFrames(family wire.Format, reasoning string, answers int, resumed string) [][]byte {
	frames := make([][]byte, 0, answers+3)
	if family == wire.Chat {
		frames = append(frames, sse(`{"choices":[{"index":0,"delta":{"reasoning_content":`+strconv.Quote(reasoning)+`}}]}`))
		for range answers {
			frames = append(frames, sse(`{"choices":[{"index":0,"delta":{"content":"safe answer "}}]}`))
		}
		if resumed != "" {
			frames = append(frames, sse(`{"choices":[{"index":0,"delta":{"reasoning_content":`+strconv.Quote(resumed)+`}}]}`))
		}
		frames = append(frames, sse(`{"choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}`))
		return frames
	}
	frames = append(frames, sse(`{"candidates":[{"index":0,"content":{"parts":[{"text":`+strconv.Quote(reasoning)+`,"thought":true}]}}]}`))
	for range answers {
		frames = append(frames, sse(`{"candidates":[{"index":0,"content":{"parts":[{"text":"safe answer "}]}}]}`))
	}
	if resumed != "" {
		frames = append(frames, sse(`{"candidates":[{"index":0,"content":{"parts":[{"text":`+strconv.Quote(resumed)+`,"thought":true}]}}]}`))
	}
	frames = append(frames, sse(`{"candidates":[{"index":0,"finishReason":"STOP"}]}`))
	return frames
}

func TestTranslatedReasoningChannelSwitchDoesNotPinLongAnswers(t *testing.T) {
	for _, family := range []wire.Format{wire.Chat, wire.Gemini} {
		t.Run(string(family), func(t *testing.T) {
			frames := reasoningLongAnswerFrames(family, "safe reasoning", 100, "second benign reasoning")
			got, firstEmit := playTranslatedWindow(t, guardrail.Block, family, frames, 4096)
			if got.err != nil {
				t.Fatal(got.err)
			}
			if firstEmit < 0 || firstEmit >= len(frames)-2 {
				t.Fatalf("first release at input frame %d of %d", firstEmit, len(frames))
			}
			original := bytes.Join(frames, nil)
			if !bytes.Equal(got.all(), original) || len(original) <= 4096 {
				t.Fatalf("emitted %d bytes, original %d bytes; equal=%t first=%d", len(got.all()), len(original), bytes.Equal(got.all(), original), firstEmit)
			}
		})
	}
}

func TestTranslatedReasoningCanCompleteAcrossTemporaryChannelPause(t *testing.T) {
	for _, family := range []wire.Format{wire.Chat, wire.Gemini} {
		t.Run(string(family), func(t *testing.T) {
			frames := reasoningLongAnswerFrames(family, "for", 100, "bidden here")
			got, _ := playTranslatedWindow(t, guardrail.Block, family, frames, 4096)
			if !errors.Is(got.err, guardrails.ErrBlocked) {
				t.Fatalf("resumed forbidden reasoning error=%v", got.err)
			}
			if bytes.Contains(got.all(), []byte("bidden")) {
				t.Fatalf("completing forbidden data escaped: %q", got.all())
			}
		})
	}
}

func TestTranslatedReasoningRetroactiveRedactionFailsClosed(t *testing.T) {
	for _, family := range []wire.Format{wire.Chat, wire.Gemini} {
		t.Run(string(family), func(t *testing.T) {
			frames := reasoningLongAnswerFrames(family, "for", 100, "bidden here")
			got, _ := playTranslatedWindow(t, guardrail.Redact, family, frames, 4096)
			if !errors.Is(got.err, guardrails.ErrSurface) {
				t.Fatalf("retroactive redaction error=%v", got.err)
			}
			if bytes.Contains(got.all(), []byte("bidden")) {
				t.Fatalf("offending continuation escaped before fail-closed error: %q", got.all())
			}
		})
	}
}

func TestTranslatedReasoningPausesStayIndependentPerCandidate(t *testing.T) {
	for _, family := range []wire.Format{wire.Chat, wire.Gemini} {
		t.Run(string(family), func(t *testing.T) {
			var frames [][]byte
			if family == wire.Chat {
				frames = [][]byte{
					sse(`{"choices":[{"index":0,"delta":{"reasoning_content":"forbidden"}}]}`),
					sse(`{"choices":[{"index":1,"delta":{"content":"other candidate answer"}}]}`),
					sse(`{"choices":[{"index":0,"delta":{"reasoning_content":"x"}}]}`),
					sse(`{"choices":[{"index":0,"delta":{"content":"first candidate answer"}}]}`),
					sse(`{"choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}`),
					sse(`{"choices":[{"index":1,"delta":{},"finish_reason":"stop"}]}`),
				}
			} else {
				frames = [][]byte{
					sse(`{"candidates":[{"index":0,"content":{"parts":[{"text":"forbidden","thought":true}]}}]}`),
					sse(`{"candidates":[{"index":1,"content":{"parts":[{"text":"other candidate answer"}]}}]}`),
					sse(`{"candidates":[{"index":0,"content":{"parts":[{"text":"x","thought":true}]}}]}`),
					sse(`{"candidates":[{"index":0,"content":{"parts":[{"text":"first candidate answer"}]}}]}`),
					sse(`{"candidates":[{"index":0,"finishReason":"STOP"}]}`),
					sse(`{"candidates":[{"index":1,"finishReason":"STOP"}]}`),
				}
			}
			got, _ := playTranslatedWindow(t, guardrail.Block, family, frames, 4096)
			if got.err != nil {
				t.Fatal(got.err)
			}
			if !bytes.Equal(got.all(), bytes.Join(frames, nil)) {
				t.Fatalf("output changed order or bytes: %q", got.all())
			}
		})
	}
}

func reasoningBoundaryFrames(family wire.Format, resumed bool) [][]byte {
	reasoning := func(text string) []byte {
		if family == wire.Chat {
			return sse(`{"choices":[{"index":0,"delta":{"reasoning_content":` + strconv.Quote(text) + `}}]}`)
		}
		return sse(`{"candidates":[{"index":0,"content":{"parts":[{"text":` + strconv.Quote(text) + `,"thought":true}]}}]}`)
	}
	answer := func() []byte {
		if family == wire.Chat {
			return sse(`{"choices":[{"index":0,"delta":{"content":"answer"}}]}`)
		}
		return sse(`{"candidates":[{"index":0,"content":{"parts":[{"text":"answer"}]}}]}`)
	}
	finish := func() []byte {
		if family == wire.Chat {
			return sse(`{"choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}`)
		}
		return sse(`{"candidates":[{"index":0,"finishReason":"STOP"}]}`)
	}
	frames := [][]byte{reasoning("forbidden"), answer()}
	if resumed {
		frames = append(frames, reasoning("x"))
	}
	return append(frames, finish())
}

func TestTranslatedPausedReasoningWordBoundaryWaitsForContinuation(t *testing.T) {
	for _, family := range []wire.Format{wire.Chat, wire.Gemini} {
		for _, action := range []guardrail.Action{guardrail.Block, guardrail.Redact} {
			t.Run(string(family)+"/"+string(action), func(t *testing.T) {
				frames := reasoningBoundaryFrames(family, true)
				got, _ := playTranslatedWindow(t, action, family, frames, 4096)
				if got.err != nil {
					t.Fatal(got.err)
				}
				if len(got.emitted[0]) != 0 || len(got.emitted[1]) != 0 {
					t.Fatalf("ambiguous reasoning escaped before continuation: %#v", got.emitted)
				}
				if !bytes.Equal(got.all(), bytes.Join(frames, nil)) {
					t.Fatalf("continued reasoning was blocked, redacted, or reordered: %q", got.all())
				}
			})
		}
	}
}

func TestTranslatedPausedReasoningTerminalWordIsActedOnAtFinish(t *testing.T) {
	for _, family := range []wire.Format{wire.Chat, wire.Gemini} {
		t.Run(string(family)+"/block", func(t *testing.T) {
			frames := reasoningBoundaryFrames(family, false)
			got, _ := playTranslatedWindow(t, guardrail.Block, family, frames, 4096)
			if !errors.Is(got.err, guardrails.ErrBlocked) {
				t.Fatalf("terminal forbidden reasoning error=%v", got.err)
			}
			if bytes.Contains(got.all(), []byte("forbidden")) {
				t.Fatalf("terminal forbidden reasoning escaped: %q", got.all())
			}
		})
		t.Run(string(family)+"/redact", func(t *testing.T) {
			frames := reasoningBoundaryFrames(family, false)
			got, _ := playTranslatedWindow(t, guardrail.Redact, family, frames, 4096)
			if got.err != nil {
				t.Fatal(got.err)
			}
			all := got.all()
			if bytes.Contains(all, []byte("forbidden")) || !bytes.Contains(all, []byte("[REDACTED]")) || !bytes.Contains(all, []byte("answer")) {
				t.Fatalf("terminal reasoning was not redacted in its own channel: %q", all)
			}
			if family == wire.Chat && !bytes.Contains(all, []byte(`"reasoning_content":"[REDACTED]"`)) {
				t.Fatalf("chat redaction used the wrong channel: %q", all)
			}
			if family == wire.Gemini && !bytes.Contains(all, []byte(`"text":"[REDACTED]","thought":true`)) {
				t.Fatalf("gemini redaction used the wrong channel: %q", all)
			}
		})
	}
}
