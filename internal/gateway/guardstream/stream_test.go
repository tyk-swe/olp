package guardstream

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/aws/smithy-go/eventstream"
	"github.com/tyk-swe/olp/internal/domain/guardrail"
	"github.com/tyk-swe/olp/internal/domain/protocols"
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

// A provider pings for as long as a model is busy. Pings carry no content, so
// they neither wait behind held text or tool calls nor fill the window.
func TestAnthropicPingsPassHeldFramesWithoutFillingTheWindow(t *testing.T) {
	t.Parallel()
	var ping []byte
	upstream := "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"m\",\"type\":\"message\",\"role\":\"assistant\",\"content\":[]}}\n\n" +
		"event: ping\ndata: {\"type\": \"ping\"}\n\nevent: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"
	if _, err := protocols.Stream(wire.Anthropic, wire.Anthropic, strings.NewReader(upstream), 4096, "route", func(frame []byte) error {
		if bytes.Contains(frame, []byte("ping")) {
			ping = bytes.Clone(frame)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	for _, held := range []string{
		`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"held"}}`,
		`{"type":"content_block_start","index":0,"content_block":{"type":"tool_use","name":"lookup"}}`,
	} {
		g, err := New(Config{Engine: keywordEngine(t, guardrail.Block), Family: wire.Anthropic, Window: 256, Strict: true})
		if err != nil {
			t.Fatal(err)
		}
		if out, err := g.Push(context.Background(), sse(held)); err != nil || len(out) != 0 {
			t.Fatalf("%s was not held: %q, %v", held, out, err)
		}
		for i := range 20 {
			out, err := g.Push(context.Background(), ping)
			if err != nil || len(out) != 1 || !bytes.Equal(out[0], ping) {
				t.Fatalf("ping %d behind %s: released %q, error %v", i, held, out, err)
			}
		}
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

func TestBedrockToolStreamEmptyArgsAndNonBlockEvents(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		frames [][]byte
	}{
		{
			name: "parameterless_tool_call",
			frames: [][]byte{
				bedrock(t, "messageStart", `{"role":"assistant"}`),
				bedrock(t, "contentBlockStart", `{"contentBlockIndex":0,"start":{"toolUse":{"toolUseId":"tool_1","name":"get_time"}}}`),
				bedrock(t, "contentBlockStop", `{"contentBlockIndex":0}`),
				bedrock(t, "messageStop", `{"stopReason":"tool_use"}`),
				bedrock(t, "metadata", `{"usage":{"inputTokens":1,"outputTokens":1}}`),
			},
		},
		{
			name: "empty_delta_tool_input",
			frames: [][]byte{
				bedrock(t, "messageStart", `{"role":"assistant"}`),
				bedrock(t, "contentBlockStart", `{"contentBlockIndex":0,"start":{"toolUse":{"toolUseId":"tool_1","name":"get_time"}}}`),
				bedrock(t, "contentBlockDelta", `{"contentBlockIndex":0,"delta":{"toolUse":{"input":""}}}`),
				bedrock(t, "contentBlockStop", `{"contentBlockIndex":0}`),
				bedrock(t, "messageStop", `{"stopReason":"tool_use"}`),
			},
		},
		{
			name: "non_block_events_during_tool_block_0",
			frames: [][]byte{
				bedrock(t, "contentBlockStart", `{"contentBlockIndex":0,"start":{"toolUse":{"toolUseId":"tool_1","name":"lookup"}}}`),
				bedrock(t, "contentBlockDelta", `{"contentBlockIndex":0,"delta":{"toolUse":{"input":"{\"query\":"}}}`),
				bedrock(t, "messageStart", `{"role":"assistant"}`),
				bedrock(t, "metadata", `{"usage":{"inputTokens":1,"outputTokens":1}}`),
				bedrock(t, "messageStop", `{"stopReason":"tool_use"}`),
				bedrock(t, "metadata", `{"contentBlockIndex":null}`),
				bedrock(t, "contentBlockDelta", `{"contentBlockIndex":0,"delta":{"toolUse":{"input":"\"ok\"}"}}}`),
				bedrock(t, "contentBlockStop", `{"contentBlockIndex":0}`),
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := play(t, guardrail.Block, false, exchange{family: wire.Bedrock, frames: tc.frames})
			if got.err != nil {
				t.Fatalf("unexpected error: %v", got.err)
			}
			want := bytes.Join(tc.frames, nil)
			if !bytes.Equal(got.all(), want) {
				t.Fatalf("emitted bytes mismatch: got %d bytes, want %d bytes", len(got.all()), len(want))
			}
		})
	}

	t.Run("unindexed_tool_is_refused", func(t *testing.T) {
		t.Parallel()
		for _, frame := range [][]byte{
			bedrock(t, "contentBlockStart", `{"start":{"toolUse":{"name":"lookup"}}}`),
			bedrock(t, "contentBlockDelta", `{"contentBlockIndex":null,"delta":{"toolUse":{"input":"forbidden"}}}`),
		} {
			got := play(t, guardrail.Block, false, exchange{family: wire.Bedrock, frames: [][]byte{frame}})
			if !errors.Is(got.err, guardrails.ErrSurface) || len(got.all()) != 0 {
				t.Fatalf("unindexed tool: error = %v, output %q", got.err, got.all())
			}
		}
	})

	t.Run("blocked_tool_with_non_block_events_during_block_0", func(t *testing.T) {
		t.Parallel()
		got := play(t, guardrail.Block, false, exchange{family: wire.Bedrock, frames: [][]byte{
			bedrock(t, "contentBlockStart", `{"contentBlockIndex":0,"start":{"toolUse":{"toolUseId":"tool_1","name":"lookup"}}}`),
			bedrock(t, "contentBlockDelta", `{"contentBlockIndex":0,"delta":{"toolUse":{"input":"{\"query\":\"for"}}}`),
			bedrock(t, "metadata", `{"usage":{"inputTokens":1,"outputTokens":1}}`),
			bedrock(t, "contentBlockDelta", `{"contentBlockIndex":0,"delta":{"toolUse":{"input":"bidden\"}"}}}`),
			bedrock(t, "contentBlockStop", `{"contentBlockIndex":0}`),
		}})
		if !errors.Is(got.err, guardrails.ErrBlocked) || len(got.all()) != 0 {
			t.Fatalf("error = %v, output %q; want ErrBlocked with no emitted frames", got.err, got.all())
		}
	})
}

func externalPostStreamEngine(t *testing.T, phase guardrail.Phase, action guardrail.Action, monitor bool, onError guardrail.OnError, eval guardrails.EvaluatorFunc) *guardrails.Engine {
	t.Helper()
	rev := guardrails.Revision{
		ID:            "rev-ext",
		GuardrailID:   "guard-ext",
		ProjectID:     "project",
		Name:          "External Guard",
		Type:          "plugin",
		Configuration: json.RawMessage(`{"plugin_id":"example","plugin_version":"` + strings.Repeat("a", 64) + `"}`),
		TimeoutMS:     1000,
		OnError:       onError,
	}
	engine, err := guardrails.Compile([]guardrails.Entry{{
		GuardrailID: rev.GuardrailID,
		RevisionID:  rev.ID,
		Phase:       phase,
		Action:      action,
		Monitor:     monitor,
	}}, map[string]guardrails.Revision{rev.ID: rev})
	if err != nil {
		t.Fatal(err)
	}
	return engine.Bind(eval)
}

func TestPostStreamTerminalHoldingAcrossProtocols(t *testing.T) {
	t.Parallel()
	protocols := []struct {
		name     string
		family   wire.Format
		content  [][]byte
		terminal []byte
	}{
		{
			name:   "chat",
			family: wire.Chat,
			content: [][]byte{
				sse(`{"choices":[{"index":0,"delta":{"content":"hello "}}]}`),
				sse(`{"choices":[{"index":0,"delta":{"content":"world"}}]}`),
			},
			terminal: []byte("data: [DONE]\n\n"),
		},
		{
			name:   "responses",
			family: wire.Responses,
			content: [][]byte{
				sse(`{"type":"response.output_text.delta","output_index":0,"content_index":0,"delta":"hello "}`),
				sse(`{"type":"response.output_text.delta","output_index":0,"content_index":0,"delta":"world"}`),
			},
			terminal: wire.SSEFrame("response.completed", `{"type":"response.completed","response":{}}`),
		},
		{
			name:   "anthropic",
			family: wire.Anthropic,
			content: [][]byte{
				sse(`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"hello "}}`),
				sse(`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"world"}}`),
			},
			terminal: wire.SSEFrame("message_stop", `{"type":"message_stop"}`),
		},
		{
			name:   "gemini",
			family: wire.Gemini,
			content: [][]byte{
				sse(`{"candidates":[{"content":{"parts":[{"text":"hello "}]}}]}`),
			},
			terminal: sse(`{"candidates":[{"content":{"parts":[{"text":"world"}]},"finishReason":"STOP"}]}`),
		},
		{
			name:   "bedrock",
			family: wire.Bedrock,
			content: [][]byte{
				bedrock(t, "contentBlockDelta", `{"contentBlockIndex":0,"delta":{"text":"hello "}}`),
				bedrock(t, "contentBlockDelta", `{"contentBlockIndex":0,"delta":{"text":"world"}}`),
			},
			terminal: bedrock(t, "messageStop", `{"stopReason":"end_turn"}`),
		},
	}

	for _, proto := range protocols {
		for _, phase := range []guardrail.Phase{guardrail.Output, guardrail.OutputStream} {
			for _, blocked := range []bool{false, true} {
				name := proto.name + "/" + string(phase)
				if blocked {
					name += "/blocked"
				} else {
					name += "/passed"
				}
				t.Run(name, func(t *testing.T) {
					t.Parallel()
					var calls int
					var seenText string
					engine := externalPostStreamEngine(t, phase, guardrail.Block, false, guardrail.FailClosed, func(_ context.Context, _ guardrails.Revision, _ guardrails.Spec, e guardrails.Evaluation) (guardrails.Verdict, error) {
						calls++
						for _, seg := range e.Segments {
							seenText += seg.Text
						}
						if blocked {
							return guardrails.Flag("policy.violation"), nil
						}
						return guardrails.Verdict{}, nil
					})
					s, err := New(Config{
						Engine:      engine,
						Family:      proto.family,
						Window:      guardrails.DefaultWindowBytes,
						ToolContext: t.Context(),
					})
					if err != nil {
						t.Fatalf("New: %v", err)
					}
					// Content frames must stream immediately without holding.
					for i, frame := range proto.content {
						emitted, err := s.Push(t.Context(), frame)
						if err != nil {
							t.Fatalf("Push content[%d]: %v", i, err)
						}
						if len(emitted) != 1 || !bytes.Equal(emitted[0], frame) {
							t.Fatalf("content[%d] was buffered instead of emitted immediately: got %d frames", i, len(emitted))
						}
					}
					if calls != 0 {
						t.Fatalf("external evaluator called %d times mid-stream, want 0", calls)
					}
					// Terminal marker must be held until Finish.
					emitted, err := s.Push(t.Context(), proto.terminal)
					if err != nil {
						t.Fatalf("Push terminal: %v", err)
					}
					if len(emitted) != 0 {
						t.Fatalf("terminal frame was not held for blocking post-stream guardrail: got %d frames", len(emitted))
					}
					// Finish evaluates assembled segments.
					finalFrames, finishErr := s.Finish(t.Context())
					if calls != 1 {
						t.Fatalf("evaluator called %d times, want 1", calls)
					}
					if seenText != "hello world" {
						t.Fatalf("assembled text = %q, want %q", seenText, "hello world")
					}
					if blocked {
						if !errors.Is(finishErr, guardrails.ErrBlocked) {
							t.Fatalf("Finish err = %v, want ErrBlocked", finishErr)
						}
						if len(finalFrames) != 0 {
							t.Fatalf("blocked stream emitted %d terminal frames, want 0", len(finalFrames))
						}
					} else {
						if finishErr != nil {
							t.Fatalf("Finish err = %v, want nil", finishErr)
						}
						if len(finalFrames) != 1 || !bytes.Equal(finalFrames[0], proto.terminal) {
							t.Fatalf("passing stream did not emit held terminal frame: got %d frames", len(finalFrames))
						}
					}
				})
			}
		}
	}
}

func TestPostStreamAnnotateAndOverflow(t *testing.T) {
	t.Parallel()
	// Annotate does not hold even the terminal marker.
	var calls int
	engine := externalPostStreamEngine(t, guardrail.Output, guardrail.Annotate, false, guardrail.FailOpen, func(_ context.Context, _ guardrails.Revision, _ guardrails.Spec, _ guardrails.Evaluation) (guardrails.Verdict, error) {
		calls++
		return guardrails.Flag("audit.flag"), nil
	})
	s, err := New(Config{Engine: engine, Family: wire.Chat, Window: guardrails.DefaultWindowBytes, ToolContext: t.Context()})
	if err != nil {
		t.Fatal(err)
	}
	term := []byte("data: [DONE]\n\n")
	if out, err := s.Push(t.Context(), sse(`{"choices":[{"index":0,"delta":{"content":"hi"}}]}`)); err != nil || len(out) != 1 {
		t.Fatalf("content frame: out=%d err=%v", len(out), err)
	}
	if out, err := s.Push(t.Context(), term); err != nil || len(out) != 1 || !bytes.Equal(out[0], term) {
		t.Fatalf("annotate should not hold terminal frame: out=%d err=%v", len(out), err)
	}
	if _, err := s.Finish(t.Context()); err != nil {
		t.Fatalf("Finish: %v", err)
	}
	if calls != 1 {
		t.Fatalf("calls = %d, want 1", calls)
	}
	decisions := s.Decisions()
	if len(decisions) != 1 || decisions[0].Outcome != guardrail.Annotated {
		t.Fatalf("decisions = %+v, want 1 Annotated", decisions)
	}

	// MaxContentBytes overflow honors OnError (fail_closed vs fail_open).
	for _, onError := range []guardrail.OnError{guardrail.FailClosed, guardrail.FailOpen} {
		t.Run("overflow_"+string(onError), func(t *testing.T) {
			evalCalled := false
			eng := externalPostStreamEngine(t, guardrail.Output, guardrail.Block, false, onError, func(_ context.Context, _ guardrails.Revision, _ guardrails.Spec, _ guardrails.Evaluation) (guardrails.Verdict, error) {
				evalCalled = true
				return guardrails.Verdict{}, nil
			})
			st, err := New(Config{
				Engine:          eng,
				Family:          wire.Chat,
				Window:          guardrails.DefaultWindowBytes,
				MaxContentBytes: 10,
				ToolContext:     t.Context(),
			})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := st.Push(t.Context(), sse(`{"choices":[{"index":0,"delta":{"content":"123456789012345"}}]}`)); err != nil {
				t.Fatal(err)
			}
			if _, err := st.Push(t.Context(), term); err != nil {
				t.Fatal(err)
			}
			_, finishErr := st.Finish(t.Context())
			if evalCalled {
				t.Fatal("evaluator should not be called on overflow")
			}
			decs := st.Decisions()
			if onError == guardrail.FailClosed {
				if !errors.Is(finishErr, guardrails.ErrBlocked) || len(decs) != 1 || decs[0].Outcome != guardrail.FailedClosed {
					t.Fatalf("fail_closed overflow: err=%v decisions=%+v", finishErr, decs)
				}
			} else {
				if finishErr != nil || len(decs) != 1 || decs[0].Outcome != guardrail.FailedOpen {
					t.Fatalf("fail_open overflow: err=%v decisions=%+v", finishErr, decs)
				}
			}
		})
	}
}

func TestPostStreamAnnotateFailClosedErrorsAndOverflowAcrossProtocols(t *testing.T) {
	t.Parallel()
	protocols := []struct {
		name     string
		family   wire.Format
		content  [][]byte
		terminal []byte
	}{
		{
			name:     "chat",
			family:   wire.Chat,
			content:  [][]byte{sse(`{"choices":[{"index":0,"delta":{"content":"hello world overflow"}}]}`)},
			terminal: []byte("data: [DONE]\n\n"),
		},
		{
			name:     "completions",
			family:   wire.Completions,
			content:  [][]byte{sse(`{"choices":[{"index":0,"text":"hello world overflow"}]}`)},
			terminal: []byte("data: [DONE]\n\n"),
		},
		{
			name:     "responses",
			family:   wire.Responses,
			content:  [][]byte{sse(`{"type":"response.output_text.delta","output_index":0,"content_index":0,"delta":"hello world overflow"}`)},
			terminal: wire.SSEFrame("response.completed", `{"type":"response.completed","response":{}}`),
		},
		{
			name:     "anthropic",
			family:   wire.Anthropic,
			content:  [][]byte{sse(`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"hello world overflow"}}`)},
			terminal: wire.SSEFrame("message_stop", `{"type":"message_stop"}`),
		},
		{
			name:     "gemini",
			family:   wire.Gemini,
			content:  [][]byte{sse(`{"candidates":[{"content":{"parts":[{"text":"hello world overflow"}]}}]}`)},
			terminal: sse(`{"candidates":[{"content":{"parts":[{"text":"!"}]},"finishReason":"STOP"}]}`),
		},
		{
			name:     "bedrock",
			family:   wire.Bedrock,
			content:  [][]byte{bedrock(t, "contentBlockDelta", `{"contentBlockIndex":0,"delta":{"text":"hello world overflow"}}`)},
			terminal: bedrock(t, "messageStop", `{"stopReason":"end_turn"}`),
		},
	}

	for _, proto := range protocols {
		for _, mode := range []string{"error", "timeout", "overflow"} {
			t.Run(proto.name+"/"+mode, func(t *testing.T) {
				t.Parallel()
				evalCalled := false
				timeoutMS := int64(1000)
				if mode == "timeout" {
					timeoutMS = 10
				}
				rev := guardrails.Revision{
					ID:            "rev-annotate",
					GuardrailID:   "guard-annotate",
					ProjectID:     "project",
					Name:          "Annotate Guard",
					Type:          "plugin",
					Configuration: json.RawMessage(`{"plugin_id":"example","plugin_version":"` + strings.Repeat("a", 64) + `"}`),
					TimeoutMS:     timeoutMS,
					OnError:       guardrail.FailClosed,
				}
				engine, err := guardrails.Compile([]guardrails.Entry{{
					GuardrailID: rev.GuardrailID,
					RevisionID:  rev.ID,
					Phase:       guardrail.Output,
					Action:      guardrail.Annotate,
				}}, map[string]guardrails.Revision{rev.ID: rev})
				if err != nil {
					t.Fatal(err)
				}
				engine = engine.Bind(guardrails.EvaluatorFunc(func(ctx context.Context, _ guardrails.Revision, _ guardrails.Spec, _ guardrails.Evaluation) (guardrails.Verdict, error) {
					evalCalled = true
					if mode == "timeout" {
						<-ctx.Done()
						return guardrails.Verdict{}, ctx.Err()
					}
					return guardrails.Verdict{}, errors.New("evaluator down")
				}))
				maxBytes := 0
				if mode == "overflow" {
					maxBytes = 10
				}
				s, err := New(Config{
					Engine:          engine,
					Family:          proto.family,
					Window:          guardrails.DefaultWindowBytes,
					MaxContentBytes: maxBytes,
					ToolContext:     t.Context(),
				})
				if err != nil {
					t.Fatal(err)
				}
				for _, frame := range proto.content {
					emitted, err := s.Push(t.Context(), frame)
					if err != nil || len(emitted) != 1 || !bytes.Equal(emitted[0], frame) {
						t.Fatalf("content push: emitted=%d err=%v", len(emitted), err)
					}
				}
				emitted, err := s.Push(t.Context(), proto.terminal)
				if err != nil || len(emitted) != 1 || !bytes.Equal(emitted[0], proto.terminal) {
					t.Fatalf("annotate must flush terminal immediately: emitted=%d err=%v", len(emitted), err)
				}
				finalFrames, finishErr := s.Finish(t.Context())
				if finishErr != nil {
					t.Fatalf("Finish err = %v, want nil", finishErr)
				}
				if len(finalFrames) != 0 {
					t.Fatalf("Finish emitted %d extra frames, want 0", len(finalFrames))
				}
				if mode == "overflow" && evalCalled {
					t.Fatal("evaluator must not be called on MaxContentBytes overflow")
				}
				if mode != "overflow" && !evalCalled {
					t.Fatal("evaluator was not called")
				}
				decs := s.Decisions()
				if len(decs) != 1 || decs[0].Outcome != guardrail.FailedOpen {
					t.Fatalf("decisions = %+v, want 1 failed_open", decs)
				}
				if mode == "overflow" && !slices.Equal(decs[0].Categories, []string{"content.too_large"}) {
					t.Fatalf("overflow categories = %v, want [content.too_large]", decs[0].Categories)
				}
			})
		}
	}
}
