package protocols

import (
	"bytes"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/tyk-swe/olp/internal/domain/protocols/openai"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
)

func TestResponsesTranslationReconcilesContentSnapshots(t *testing.T) {
	t.Parallel()
	const item = `{"type":"message","role":"assistant","content":[{"type":"output_text","text":"Hello"},{"type":"output_text","text":" world"}]}`
	events := []string{
		`{"type":"response.output_text.delta","output_index":0,"content_index":0,"delta":"Hel"}`,
		`{"type":"response.output_text.done","output_index":0,"content_index":0,"text":"Hello"}`,
		`{"type":"response.content_part.done","output_index":0,"content_index":0,"part":{"type":"output_text","text":"Hello"}}`,
		`{"type":"response.output_text.delta","output_index":0,"content_index":1,"delta":" world"}`,
		`{"type":"response.output_item.done","output_index":0,"item":` + item + `}`,
		`{"type":"response.content_part.done","output_index":1,"content_index":0,"part":{"type":"output_text","text":"!"}}`,
		`{"type":"response.refusal.delta","output_index":2,"content_index":0,"delta":"I "}`,
		`{"type":"response.refusal.done","output_index":2,"content_index":0,"refusal":"I cannot"}`,
		`{"type":"response.completed","response":{"id":"resp","status":"completed","output":[]}}`,
	}
	input := "data: " + strings.Join(events, "\n\ndata: ") + "\n\n"
	codec := PrepareResponse(&wire.Request{Family: wire.Responses}, &wire.Request{Family: wire.Chat}, "route", "")
	var frames bytes.Buffer
	_, err := codec.Stream(strings.NewReader(input), 8192, func(frame []byte) error {
		_, err := frames.Write(frame)
		return err
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	streamed, err := openai.Stream(wire.Chat, &frames, 8192, "route")
	if err != nil {
		t.Fatal(err)
	}
	aggregate, err := codec.Aggregate(strings.NewReader(input), 8192, nil)
	if err != nil {
		t.Fatal(err)
	}
	for name, got := range map[string]*wire.Completion{"streamed": streamed, "aggregate": aggregate} {
		if got.OutputText != "Hello world!" || got.Refusal != "I cannot" {
			t.Errorf("%s text = %q, refusal = %q", name, got.OutputText, got.Refusal)
		}
	}
}

func TestResponsesTranslationRejectsConflictingPartSnapshots(t *testing.T) {
	t.Parallel()
	for name, events := range map[string][]string{
		"changed text": {`{"type":"response.output_text.done","output_index":1,"content_index":0,"text":"no"}`},
		"changed type": {`{"type":"response.refusal.done","output_index":1,"content_index":0,"refusal":"yes"}`},
		"omitted part": {`{"type":"response.output_item.done","output_index":1,"item":{"type":"message","content":[]}}`},
		"late suffix": {
			`{"type":"response.output_text.delta","output_index":1,"content_index":1,"delta":"!"}`,
			`{"type":"response.output_item.done","output_index":1,"item":{"type":"message","content":[{"type":"output_text","text":"yes indeed"},{"type":"output_text","text":"!"}]}}`,
		},
	} {
		t.Run(name, func(t *testing.T) {
			input := `data: {"type":"response.output_text.delta","output_index":1,"content_index":0,"delta":"yes"}` + "\n\ndata: " +
				strings.Join(events, "\n\ndata: ") + "\n\ndata: " +
				`{"type":"response.completed","response":{"id":"resp","status":"completed","output":[]}}` + "\n\n"
			_, err := Stream(wire.Responses, wire.Chat, strings.NewReader(input), 8192, "route", func([]byte) error { return nil })
			if _, ok := errors.AsType[*wire.ProtocolError](err); !ok {
				t.Fatalf("snapshot conflict returned %v, want protocol error", err)
			}
		})
	}
}

func TestResponsesTranslationBoundsSparseContentParts(t *testing.T) {
	t.Parallel()
	var input strings.Builder
	for i := range 20 {
		fmt.Fprintf(&input, `data: {"type":"response.output_text.done","output_index":0,"content_index":%d,"text":"x"}`+"\n\n", i*1000)
	}
	input.WriteString(`data: {"type":"response.completed","response":{"id":"resp","status":"completed","output":[]}}` + "\n\n")
	_, err := Stream(wire.Responses, wire.Chat, strings.NewReader(input.String()), 256, "route", func([]byte) error { return nil })
	if !errors.Is(err, wire.ErrEventTooLarge) {
		t.Fatalf("many small parts returned %v, want size limit error", err)
	}
}

func TestNativeStreamUsageFollowsIncludeUsage(t *testing.T) {
	usage := `"usage":{"prompt_tokens":1,"completion_tokens":2,"total_tokens":3}`
	for _, format := range []wire.Format{wire.Chat, wire.Completions} {
		kind, choice := "chat.completion.chunk", `"delta":{"content":"hi"},"finish_reason":"stop"`
		if format == wire.Completions {
			kind, choice = "text_completion", `"text":"hi","finish_reason":"stop"`
		}
		for _, includeUsage := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/include_usage=%t", format, includeUsage), func(t *testing.T) {
				source := `data: {"id":"s","object":"` + kind + `","model":"upstream","choices":[{"index":0,` + choice + `}],` + usage + `}` + "\n\n" +
					`data: {"id":"s","object":"` + kind + `","model":"upstream","choices":[],` + usage + `}` + "\n\n" +
					"data: [DONE]\n\n"
				var emitted bytes.Buffer
				completion, err := StreamWithEvents(format, format, strings.NewReader(source), 8192, "route", includeUsage, func(frame []byte) error {
					_, err := emitted.Write(frame)
					return err
				}, nil)
				if err != nil {
					t.Fatal(err)
				}
				frames := strings.Split(strings.TrimSpace(emitted.String()), "\n\n")
				if includeUsage {
					if len(frames) != 3 || !strings.Contains(emitted.String(), `"usage"`) {
						t.Fatalf("usage frames missing %s", emitted.String())
					}
				} else if len(frames) != 2 || frames[1] != "data: [DONE]" || !strings.Contains(frames[0], `"model":"route"`) || strings.Contains(emitted.String(), `"usage"`) {
					t.Fatalf("usage leaked or frames changed %s", emitted.String())
				}
				if completion.Usage == nil || completion.Usage.TotalTokens != 3 {
					t.Fatalf("accounting lost usage %+v", completion.Usage)
				}
			})
		}
	}
}

func TestUpstreamStreamAndProjectionTolerance(t *testing.T) {
	t.Parallel()
	projected, err := projectChatCompletion([]byte(`{"id":"c1","object":"chat.completion","model":"m","x_groq":{"id":"g1"},"prompt_filter_results":[],"choices":[{"index":0,"message":{"role":"assistant","content":"ok","reasoning_content":"plan","citations":[]},"content_filter_results":{},"finish_reason":"stop"}]}`), false)
	if err != nil || !strings.Contains(string(projected), `"text":"ok"`) {
		t.Fatalf("projectChatCompletion rejected provider metadata: %s %v", projected, err)
	}

	anthropicNative := strings.Join([]string{
		`event: message_start` + "\n" + `data: {"type":"message_start","message":{"id":"m1","type":"message","role":"assistant","model":"claude","usage":{"input_tokens":5,"output_tokens":0}}}`,
		`event: content_block_start` + "\n" + `data: {"type":"content_block_start","index":0,"content_block":{"type":"mcp_tool_use","id":"mc1","name":"search","input":{}}}`,
		`event: content_block_delta` + "\n" + `data: {"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":"{\"q\":\"go\"}"}}`,
		`event: content_block_stop` + "\n" + `data: {"type":"content_block_stop","index":0}`,
		`event: content_block_start` + "\n" + `data: {"type":"content_block_start","index":1,"content_block":{"type":"tool_use","id":"t1","name":"edit","input":{}}}`,
		`event: content_block_delta` + "\n" + `data: {"type":"content_block_delta","index":1,"delta":{"type":"input_json_delta","partial_json":"{\"truncated\":"}}`,
		`event: content_block_stop` + "\n" + `data: {"type":"content_block_stop","index":1}`,
		`event: message_delta` + "\n" + `data: {"type":"message_delta","delta":{"stop_reason":"max_tokens"},"usage":{"output_tokens":10}}`,
		`event: message_stop` + "\n" + `data: {"type":"message_stop"}`,
		"",
	}, "\n\n")
	if comp, err := Stream(wire.Anthropic, wire.Anthropic, strings.NewReader(anthropicNative), 8192, "route", func([]byte) error { return nil }); err != nil || comp.FinishReason != "length" {
		t.Fatalf("anthropic native mcp_tool_use / truncated tool args: %+v %v", comp, err)
	}

	geminiNative := strings.Join([]string{
		`data: {"candidates":[{"index":0,"content":{"role":"model","parts":[{"functionCall":{"name":"read","partialArgs":[{"jsonPath":"$.p"}],"willContinue":true}}]}}]}`,
		`data: {"candidates":[{"index":0,"content":{"role":"model","parts":[{"functionCall":{"partialArgs":[{"jsonPath":"$.p","stringValue":"a.go"}],"willContinue":false}}]},"finishReason":"STOP"}]}`,
		`data: {"candidates":[{"index":0,"groundingMetadata":{"webSearchQueries":["q"]}}],"usageMetadata":{"promptTokenCount":5,"candidatesTokenCount":3,"totalTokenCount":8}}`,
		"",
	}, "\n\n")
	if comp, err := Stream(wire.Gemini, wire.GeminiStream, strings.NewReader(geminiNative), 8192, "route", func([]byte) error { return nil }); err != nil || comp.Usage == nil || comp.Usage.TotalTokens != 8 {
		t.Fatalf("gemini native partialArgs / trailing grounding: %+v %v", comp, err)
	}

	cohereNative := strings.Join([]string{
		`event: message-start` + "\n" + `data: {"type":"message-start","id":"coh1"}`,
		`event: thinking-delta` + "\n" + `data: {"type":"thinking-delta","delta":{"text":"hmm"}}`,
		`event: message-end` + "\n" + `data: {"type":"message-end","delta":{"finish_reason":"CONTENT_FILTER","usage":{"billed_units":{"input_tokens":3,"output_tokens":1}}}}`,
		"",
	}, "\n\n")
	if comp, err := Stream(wire.CohereChat, wire.CohereChat, strings.NewReader(cohereNative), 8192, "route", func([]byte) error { return nil }); err != nil || comp.FinishReason != "content_filter" {
		t.Fatalf("cohere unknown event / finish reason: %+v %v", comp, err)
	}
}
