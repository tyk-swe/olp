package protocols_test

import (
	"bytes"
	"testing"
	"unicode/utf8"

	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/protocols"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/tests/harness/golden"
)

var streamTargets = []wire.Format{wire.Chat, wire.Completions, wire.Responses, wire.Anthropic, wire.Gemini, wire.GeminiStream, wire.Bedrock, wire.MistralFIM, wire.CohereChat}

type binaryFrame struct {
	Event   string `json:"event,omitempty"`
	Payload string `json:"payload,omitempty"`
	Digest  string `json:"digest"`
}

type streamOutcome struct {
	Frames     []any     `json:"frames"`
	Events     int       `json:"events"`
	Error      *failure  `json:"error,omitempty"`
	Completion *observed `json:"completion,omitempty"`
}

func recordFrame(frame []byte) any {
	if utf8.Valid(frame) {
		return string(frame)
	}
	message, err := protocols.ReadBedrockEvent(bytes.NewReader(frame), len(frame))
	if err != nil {
		return binaryFrame{Digest: digest(frame)}
	}
	kind := message.Headers.Get(":event-type")
	if kind == nil {
		return binaryFrame{Payload: string(message.Payload), Digest: digest(frame)}
	}
	return binaryFrame{Event: kind.String(), Payload: string(message.Payload), Digest: digest(frame)}
}

type streamRecorder struct {
	raw    bytes.Buffer
	frames []any
	events int
}

func (r *streamRecorder) emit(frame []byte) error {
	r.raw.Write(frame)
	r.frames = append(r.frames, recordFrame(bytes.Clone(frame)))
	return nil
}

func (r *streamRecorder) observe(oif.Event) error {
	r.events++
	return nil
}

func runStream(source, target wire.Format, body []byte, includeUsage bool) (streamOutcome, []byte) {
	recorder := &streamRecorder{frames: []any{}}
	completion, err := protocols.StreamWithEvents(source, target, bytes.NewReader(body), eventLimit, routeModel, includeUsage, recorder.emit, recorder.observe)
	return streamOutcome{Frames: recorder.frames, Events: recorder.events, Error: classify(err), Completion: observe(completion)}, recorder.raw.Bytes()
}

func TestAnthropicStreamKeepsServerToolInputNative(t *testing.T) {
	t.Parallel()
	tail := namedFrames(
		namedEvent{"content_block_start", `{"content_block":{"type":"server_tool_use","id":"srvtoolu_fetch","name":"web_fetch"},"index":0,"type":"content_block_start"}`},
		namedEvent{"content_block_delta", `{"delta":{"type":"input_json_delta","partial_json":"{\"url\":"},"index":0,"type":"content_block_delta"}`},
		namedEvent{"content_block_delta", `{"delta":{"type":"input_json_delta","partial_json":"\"https://example.test/\"}"},"index":0,"type":"content_block_delta"}`},
		namedEvent{"content_block_stop", `{"index":0,"type":"content_block_stop"}`},
		namedEvent{"content_block_start", `{"content_block":{"type":"web_fetch_tool_result","tool_use_id":"srvtoolu_fetch","content":{"type":"web_fetch_result","url":"https://example.test/","content":{"type":"document","source":{"type":"text","media_type":"text/plain","data":"Hello"}}}},"index":1,"type":"content_block_start"}`},
		namedEvent{"content_block_stop", `{"index":1,"type":"content_block_stop"}`},
		namedEvent{"message_delta", `{"delta":{"stop_reason":"end_turn"},"type":"message_delta","usage":{"output_tokens":7,"server_tool_use":{"web_fetch_requests":1}}}`},
		namedEvent{"message_stop", `{"type":"message_stop"}`},
	)
	source := append(namedFrames(namedEvent{"message_start", anthropicStart}), tail...)
	native, frames := runStream(wire.Anthropic, wire.Anthropic, source, true)
	if native.Error != nil || !bytes.HasSuffix(frames, tail) {
		t.Fatalf("server tool stream changed: %+v\n%s", native.Error, frames)
	}
	c := native.Completion
	if c == nil || c.Finish != "stop" || len(c.ToolCalls) != 0 || !c.UsageComplete || c.Usage == nil || c.Usage.ToolCalls["web_fetch"] != 1 {
		t.Fatalf("server tool completion = %+v", c)
	}
	if translated, out := runStream(wire.Anthropic, wire.Chat, source, true); translated.Error == nil || bytes.Contains(out, []byte(`"tool_calls"`)) {
		t.Fatalf("server tool translated into a client call: %s", out)
	}
}

func TestStreamTranslationMatrix(t *testing.T) {
	t.Parallel()
	var cases []golden.Case
	for _, source := range streamSources() {
		for _, scenario := range source.scenarios {
			rows := newMatrix(preferred(source.format, streamTargets), func(target wire.Format) (any, bool) {
				outcome, _ := runStream(source.format, target, scenario.body, true)
				return outcome, outcome.Error == nil
			})
			for _, target := range rows.stored {
				cases = append(cases, golden.Case{Name: string(source.format) + " to " + string(target) + ", " + scenario.name, Run: func(*testing.T) any {
					return rows.row(target)
				}})
			}
		}
		for _, target := range []wire.Format{wire.Chat, wire.Completions} {
			scenario := source.scenarios[0]
			cases = append(cases, golden.Case{Name: string(source.format) + " to " + string(target) + ", " + scenario.name + ", usage not requested", Run: func(*testing.T) any {
				outcome, _ := runStream(source.format, target, scenario.body, false)
				return outcome
			}})
		}
	}
	golden.Check(t, "testdata/stream_matrix.golden.json", cases)
}

func TestStreamAggregatesTranslatedResponses(t *testing.T) {
	t.Parallel()
	var cases []golden.Case
	for _, scenario := range []streamScenario{{"tool call", responsesToolStream}, {"refusal", responsesRefusalStream}} {
		rows := newMatrix(preferred("", streamTargets), func(target wire.Format) (any, bool) {
			completion, err := protocols.AggregateTranslatedResponses(target, bytes.NewReader(scenario.body), eventLimit, routeModel, nil)
			return unaryOutcome(completion, err), err == nil
		})
		for _, target := range rows.stored {
			cases = append(cases, golden.Case{Name: string(target) + ", " + scenario.name, Run: func(*testing.T) any {
				return rows.row(target)
			}})
		}
	}
	golden.Check(t, "testdata/stream_aggregate.golden.json", cases)
}

type decoded struct {
	Body       any       `json:"body,omitempty"`
	Error      *failure  `json:"error,omitempty"`
	Completion *observed `json:"completion,omitempty"`
}

func unaryOutcome(completion *wire.Completion, err error) decoded {
	if completion == nil {
		return decoded{Error: classify(err)}
	}
	return decoded{Body: document(completion.Body), Error: classify(err), Completion: observe(completion)}
}
