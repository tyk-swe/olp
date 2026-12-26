package protocols_test

import (
	"bytes"
	"encoding/json"
	"slices"
	"testing"
	"unicode/utf8"

	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/protocols"
	"github.com/tyk-swe/olp/internal/domain/protocols/awsframe"
	"github.com/tyk-swe/olp/internal/domain/protocols/openai"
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
	message, err := awsframe.ReadEvent(bytes.NewReader(frame), len(frame))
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

func aggregateResponses(target wire.Format, body []byte) (*wire.Completion, error) {
	native, err := requestOf(wire.Responses, []byte("{}"))
	if err != nil {
		return nil, err
	}
	caller, err := requestOf(target, []byte("{}"))
	if err != nil {
		return nil, err
	}
	caller.IncludeUsage = true
	return protocols.PrepareResponse(native, caller, routeModel, "").Aggregate(bytes.NewReader(body), eventLimit, nil)
}

func TestStreamAggregatesTranslatedResponses(t *testing.T) {
	t.Parallel()
	var cases []golden.Case
	for _, scenario := range []streamScenario{{"tool call", responsesToolStream}, {"refusal", responsesRefusalStream}} {
		rows := newMatrix(preferred("", streamTargets), func(target wire.Format) (any, bool) {
			completion, err := aggregateResponses(target, scenario.body)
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

func TestWorkflowAnthropicReconstructsSparseStreamBlocks(t *testing.T) {
	t.Parallel()
	stream := dataFrames(
		`{"type":"message_start","message":{"type":"message","role":"assistant","id":"m"}}`,
		`{"type":"content_block_start","index":1,"content_block":{"type":"thinking"}}`,
		`{"type":"content_block_delta","index":1,"delta":{"type":"thinking_delta","thinking":"plan"}}`,
		`{"type":"content_block_delta","index":1,"delta":{"type":"signature_delta","signature":"sig"}}`,
		`{"type":"content_block_stop","index":1}`,
		`{"type":"content_block_start","index":3,"content_block":{"type":"text"}}`,
		`{"type":"content_block_delta","index":3,"delta":{"type":"text_delta","text":"checking"}}`,
		`{"type":"content_block_stop","index":3}`,
		`{"type":"content_block_start","index":7,"content_block":{"type":"tool_use","name":"check","id":"a"}}`,
		`{"type":"content_block_delta","index":7,"delta":{"type":"input_json_delta","partial_json":"{\"id\":7}"}}`,
		`{"type":"content_block_stop","index":7}`,
		`{"type":"content_block_start","index":8,"content_block":{"type":"tool_use","name":"now","id":"b"}}`,
		`{"type":"content_block_stop","index":8}`,
		`{"type":"message_delta","delta":{"stop_reason":"tool_use"}}`,
		`{"type":"message_stop"}`,
	)
	codec := protocols.PrepareResponse(&wire.Request{Family: wire.Anthropic}, &wire.Request{Family: wire.Responses}, routeModel, "")
	aggregate, err := codec.Aggregate(bytes.NewReader(stream), eventLimit, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(aggregate.OutputParts) != 4 || len(aggregate.ToolCalls) != 2 || aggregate.ToolCalls[1].Arguments != "{}" {
		t.Errorf("incomplete projected turn %+v, calls %+v", aggregate.OutputParts, aggregate.ToolCalls)
	}
	body, err := protocols.WorkflowStreamBody(wire.Anthropic, bytes.NewReader(stream), eventLimit)
	if err != nil {
		t.Fatal(err)
	}
	var turn struct {
		Content []struct {
			Text, Thinking, Signature, ID string
			Input                         json.RawMessage
		}
	}
	if err := json.Unmarshal(body, &turn); err != nil {
		t.Fatal(err)
	}
	c := turn.Content
	if len(c) != 4 || c[0].Thinking != "plan" || c[0].Signature != "sig" || c[1].Text != "checking" ||
		c[2].ID != "a" || string(c[2].Input) != `{"id":7}` || c[3].ID != "b" || string(c[3].Input) != "{}" {
		t.Fatalf("incomplete workflow turn %s", body)
	}
}

func TestWorkflowChatReconstructsInterleavedToolIDs(t *testing.T) {
	t.Parallel()
	stream := dataFrames(
		chatChunk+`{"tool_calls":[{"index":0,"id":"call_","function":{"name":"look","arguments":"{"}},{"index":1,"id":"other","function":{"name":"now","arguments":"{"}}]},"finish_reason":null}]}`,
		chatChunk+`{"tool_calls":[{"index":1,"id":"other","function":{"arguments":"}"}},{"index":0,"id":"one","function":{"name":"up","arguments":"}"}}]},"finish_reason":"tool_calls"}]}`,
		"[DONE]",
	)
	completion, err := openai.Stream(wire.Chat, bytes.NewReader(stream), eventLimit, routeModel)
	if err != nil {
		t.Fatal(err)
	}
	want := []wire.ToolCall{{ID: "call_one", Name: "lookup", Arguments: "{}"}, {ID: "other", Name: "now", Arguments: "{}"}}
	if !slices.Equal(completion.ToolCalls, want) {
		t.Errorf("collected calls = %+v, want %+v", completion.ToolCalls, want)
	}
	codec := protocols.PrepareResponse(&wire.Request{Family: wire.Chat}, &wire.Request{Family: wire.Responses}, routeModel, "")
	aggregate, err := codec.Aggregate(bytes.NewReader(stream), eventLimit, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(aggregate.ToolCalls, want) {
		t.Fatalf("translated calls = %+v, want %+v", aggregate.ToolCalls, want)
	}
}
