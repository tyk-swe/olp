package protocols

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/protocols/openai"
	"github.com/tyk-swe/olp/internal/domain/protocols/sse"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
)

func TestChatGeminiMultipleCandidatesSurviveUnaryAndStreaming(t *testing.T) {
	source := []byte(`{"id":"multi","choices":[{"index":0,"message":{"role":"assistant","content":"alpha"},"finish_reason":"stop"},{"index":1,"message":{"role":"assistant","content":"beta"},"finish_reason":"stop"}],"usage":{"prompt_tokens":2,"completion_tokens":2,"total_tokens":4}}`)
	c, err := Decode(wire.Chat, wire.Gemini, source, "team-model", "")
	if err != nil {
		t.Fatal(err)
	}
	f, _ := object(c.Body)
	if len(arr(f["candidates"])) != 2 || !bytes.Contains(c.Body, []byte("beta")) {
		t.Fatalf("candidates %s", c.Body)
	}
	if _, err = Decode(wire.Chat, wire.Anthropic, source, "team-model", ""); err == nil {
		t.Fatal("silently dropped a candidate")
	}
	streamed := "data: " + `{"id":"multi","choices":[{"index":0,"delta":{"content":"alpha"},"finish_reason":"stop"},{"index":1,"delta":{"content":"beta"},"finish_reason":"stop"}]}` + "\n\ndata: " + `{"choices":[],"usage":{"prompt_tokens":2,"completion_tokens":2,"total_tokens":4}}` + "\n\ndata: [DONE]\n\n"
	var gem bytes.Buffer
	_, err = Stream(wire.Chat, wire.Gemini, strings.NewReader(streamed), 8192, "team-model", func(b []byte) error { gem.Write(b); return nil })
	if err != nil {
		t.Fatal(err)
	}
	var chat bytes.Buffer
	summary, err := Stream(wire.Gemini, wire.Chat, bytes.NewReader(gem.Bytes()), 8192, "team-model", func(b []byte) error { chat.Write(b); return nil })
	if err != nil {
		t.Fatal(err)
	}
	if summary.Usage == nil || summary.Usage.TotalTokens != 4 || strings.Count(chat.String(), "[DONE]") != 1 || !strings.Contains(chat.String(), `"index":1`) || !strings.Contains(chat.String(), `"role":"assistant"`) {
		t.Fatalf("lost candidate/usage/completion: %s", chat.String())
	}
	if _, err = Stream(wire.Chat, wire.Chat, bytes.NewReader(chat.Bytes()), 8192, "team-model", func([]byte) error { return nil }); err != nil {
		t.Fatal(err)
	}
}

func TestChatArrayContentSurvivesEveryGeminiCandidate(t *testing.T) {
	t.Parallel()
	body := []byte(`{"choices":[{"index":0,"message":{"role":"assistant","content":"first"},"finish_reason":"stop"},{"index":1,"message":{"role":"assistant","content":[{"type":"text","text":"sec"},{"type":"text","text":"ond"}]},"finish_reason":"length"}]}`)
	reply, err := Decode(wire.Chat, wire.Gemini, body, "route", "")
	if err != nil {
		t.Fatal(err)
	}
	var result struct {
		Candidates []struct {
			Index        int
			Content      struct{ Parts []struct{ Text string } }
			FinishReason string
		}
	}
	if err := json.Unmarshal(reply.Body, &result); err != nil || len(result.Candidates) != 2 {
		t.Fatalf("candidates %s, %v", reply.Body, err)
	}
	second := result.Candidates[1]
	if second.Index != 1 || len(second.Content.Parts) != 1 || second.Content.Parts[0].Text != "second" || second.FinishReason != "MAX_TOKENS" {
		t.Fatalf("second candidate changed: %s", reply.Body)
	}
}

func TestGeminiStreamKeepsResponseIdentityAndPrimaryFinishAcrossCandidates(t *testing.T) {
	t.Parallel()
	const withID = `data: {"responseId":"r1",`
	const withoutID = `data: {"modelVersion":"model",`
	const first = `"candidates":[{"index":0,"content":{"parts":[{"text":"one"}]},"finishReason":"STOP"}]}` + "\n\n"
	const second = `"candidates":[{"index":1,"content":{"parts":[{"text":"two"}]},"finishReason":"MAX_TOKENS"}],"usageMetadata":{"promptTokenCount":1,"candidatesTokenCount":2,"totalTokenCount":3}}` + "\n\n"
	both := map[int]string{0: "stop", 1: "length"}
	for _, tc := range []struct {
		name, frames, id, finish string
		choices                  map[int]string
	}{
		{"initial ID", withID + first + withoutID + second, "r1", "stop", both},
		{"late ID", withoutID + first + withID + second, "olp_stream", "stop", both},
		{"nonzero index", withID + second, "r1", "length", map[int]string{1: "length"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, target := range []wire.Format{wire.GeminiStream, wire.Chat} {
				var output bytes.Buffer
				summary, err := StreamWithEvents(wire.Gemini, target, strings.NewReader(tc.frames), 8192, "route", true, func(frame []byte) error {
					_, err := output.Write(frame)
					return err
				}, nil, int64(len(tc.choices)))
				if err != nil {
					t.Fatal(err)
				}
				if summary.UpstreamID != "r1" || summary.FinishReason != tc.finish || !summary.UsageComplete {
					t.Errorf("%s summary = %+v", target, summary)
				}
				if len(tc.choices) == 2 && summary.ProviderModel != "model" {
					t.Errorf("%s lost the model reported separately from the response ID", target)
				}
				if target != wire.Chat {
					continue
				}
				finishes := map[int]string{}
				for _, chunk := range streamDataObjects(t, output.Bytes()) {
					if chunk["id"] != tc.id {
						t.Errorf("want chunk ID %q, got %v", tc.id, chunk)
					}
					for _, item := range outArray(chunk["choices"]) {
						choice := outObject(item)
						if reason := outString(choice["finish_reason"]); reason != "" {
							finishes[int(outNumber(choice["index"]))] = reason
						}
					}
				}
				if !maps.Equal(finishes, tc.choices) {
					t.Errorf("choice finishes = %v, want %v", finishes, tc.choices)
				}
			}
		})
	}
}

func TestGeminiFinishReasonAgreesAcrossUnaryAndStreaming(t *testing.T) {
	for _, reason := range []string{"STOP", "MAX_TOKENS", "SAFETY", "RECITATION", "BLOCKLIST", "PROHIBITED_CONTENT", "SPII"} {
		t.Run(reason, func(t *testing.T) {
			body := fmt.Sprintf(`{"candidates":[{"index":0,"content":{"parts":[{"text":"hello"}]},"finishReason":%q}]}`, reason)
			unary, err := Decode(wire.Gemini, wire.Chat, []byte(body), "team-model", "")
			if err != nil {
				t.Fatal(err)
			}
			var streamed bytes.Buffer
			_, err = Stream(wire.Gemini, wire.Chat, strings.NewReader("data: "+body+"\n\n"), 8192, "team-model", func(frame []byte) error {
				_, err := streamed.Write(frame)
				return err
			})
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(streamed.String(), fmt.Sprintf(`"finish_reason":%q`, unary.FinishReason)) {
				t.Fatalf("unary finish reason %q differs from stream %s", unary.FinishReason, streamed.String())
			}
		})
	}
}

func TestCountingKeepsBedrockToolsAndInvalidGeneratedArgumentsRefuseTranslation(t *testing.T) {
	request, err := Parse(wire.InputTokens, []byte(`{"model":"team-model","input":"hello","tools":[{"type":"function","name":"weather","parameters":{"type":"object","properties":{}}}]}`), "team-model")
	if err != nil {
		t.Fatal(err)
	}
	body, _, err := Encode(request, "bedrock", "amazon-bedrock", "wire-model", nil)
	if err != nil || !bytes.Contains(body, []byte("toolConfig")) || bytes.Contains(body, []byte("inferenceConfig")) {
		t.Fatalf("count input lost tool tokens: %s %v", body, err)
	}
	malformed := []byte(`{"id":"t","choices":[{"index":0,"message":{"role":"assistant","content":null,"tool_calls":[{"id":"call","type":"function","function":{"name":"weather","arguments":"not-json"}}]},"finish_reason":"tool_calls"}]}`)
	if _, err = Decode(wire.Chat, wire.Anthropic, malformed, "team-model", ""); err == nil {
		t.Fatal("fabricated a native tool input from malformed generated arguments")
	}
}

func TestGeminiParallelResultsKeepDistinctCallRelationships(t *testing.T) {
	input := []byte(`{"contents":[{"role":"model","parts":[{"functionCall":{"name":"weather","args":{"city":"Paris"}}},{"functionCall":{"name":"weather","args":{"city":"London"}}}]},{"role":"user","parts":[{"functionResponse":{"name":"weather","response":{"temperature":20}}},{"functionResponse":{"name":"weather","response":{"temperature":16}}}]}]}`)
	request, err := Parse(wire.Gemini, input, "team-model")
	if err != nil {
		t.Fatal(err)
	}
	encoded, _, err := Encode(request, "openai", "openai", "wire-model", nil)
	if err != nil {
		t.Fatal(err)
	}
	document, _ := object(encoded)
	messages := arr(document["messages"])
	assistant, _ := object(messages[0])
	calls := arr(assistant["tool_calls"])
	if len(messages) != 3 || len(calls) != 2 {
		t.Fatalf("lost parallel tools: %s", encoded)
	}
	for i, call := range calls {
		tool, _ := object(call)
		result, _ := object(messages[i+1])
		if str(tool["id"]) != str(result["tool_call_id"]) {
			t.Fatalf("tool result attached to another call: %s", encoded)
		}
	}
	for _, mime := range []string{"", "text/plain"} {
		bad := []byte(`{"contents":[{"parts":[{"text":"hello"}]}],"generationConfig":{"responseMimeType":"` + mime + `","responseSchema":{"type":"object"}}}`)
		request, err = Parse(wire.Gemini, bad, "team-model")
		if err != nil {
			continue
		}
		if _, _, err = Encode(request, "openai", "openai", "wire-model", nil); err == nil {
			t.Fatal("response schema was silently dropped")
		}
	}
}

func TestResponsesMultilineSSEKeepsWholeJSONEvents(t *testing.T) {
	t.Parallel()
	source := "event: response.output_text.delta\ndata: {\ndata: \"type\":\"response.output_text.delta\",\ndata: \"delta\":\"sample\"\ndata: }\n\n" +
		"data: " + `{"type":"response.completed","response":{"id":"answer","status":"completed","output":[],"usage":{"input_tokens":1,"output_tokens":1}}}` + "\n\n"
	var text string
	_, err := Stream(wire.Responses, wire.Responses, strings.NewReader(source), 4096, "route", func(payload []byte) error {
		return sse.Decode(bytes.NewReader(payload), 4096, func(frame sse.Frame) error {
			var event struct {
				Delta string `json:"delta"`
			}
			if err := json.Unmarshal([]byte(frame.Data), &event); err != nil {
				return err
			}
			text += event.Delta
			return nil
		})
	})
	if err != nil || text != "sample" {
		t.Fatalf("relayed text = %q, error = %v", text, err)
	}
}

func TestResponsesToolSnapshotsSurviveStreamingAndAggregation(t *testing.T) {
	for _, fragmented := range []bool{false, true} {
		t.Run(fmt.Sprintf("fragmented=%t", fragmented), func(t *testing.T) {
			created := `{"type":"response.created","response":{"id":"tools","status":"in_progress","output":[]}}`
			item := `{"type":"function_call","call_id":"call-read","name":"read_file","arguments":"{\"path\":\"main.go\"}"}`
			terminal := `{"type":"response.completed","response":{"id":"tools","status":"completed","output":[` + item + `],"usage":{"input_tokens":3,"output_tokens":2,"total_tokens":5}}}`
			deltas := func() string {
				if fragmented {
					return "data: " + `{"type":"response.output_item.added","output_index":0,"item":{"type":"function_call","call_id":"call-read","name":"read_file","arguments":""}}` + "\n\ndata: " + `{"type":"response.function_call_arguments.delta","output_index":0,"delta":"{\"path\":"}` + "\n\ndata: " + `{"type":"response.function_call_arguments.delta","output_index":0,"delta":"\"main.go\"}"}` + "\n\ndata: " + `{"type":"response.output_item.done","output_index":0,"item":` + item + `}` + "\n\n"
				}
				return ""
			}()
			source := "data: " + created + "\n\n" + deltas + "data: " + terminal + "\n\n"
			unary, err := AggregateTranslatedResponses(wire.Anthropic, strings.NewReader(source), 8192, "route", nil)
			if err != nil {
				t.Fatal(err)
			}
			if unary.FinishReason != "tool_calls" || len(unary.ToolCalls) != 1 || unary.ToolCalls[0].ID != "call-read" || unary.ToolCalls[0].Name != "read_file" || unary.ToolCalls[0].Arguments != `{"path":"main.go"}` || unary.Usage == nil || unary.Usage.TotalTokens != 5 || !unary.UsageComplete {
				t.Fatalf("aggregated tools %+v", unary)
			}
			var frames bytes.Buffer
			if _, err := Stream(wire.Responses, wire.Anthropic, strings.NewReader(source), 8192, "route", func(frame []byte) error { frames.Write(frame); return nil }); err != nil {
				t.Fatal(err)
			}
			capture := NewCaptureStream(wire.Anthropic, 8192, true, true)
			if err := capture.Push(frames.Bytes()); err != nil {
				t.Fatal(err)
			}
			_, calls, err := capture.Finish()
			if err != nil {
				t.Fatal(err)
			}
			if len(calls) != 1 {
				t.Fatalf("stream tool count %d", len(calls))
			}
			var streamed struct {
				Name      string
				Arguments json.RawMessage
			}
			if err := json.Unmarshal(calls[0], &streamed); err != nil {
				t.Fatal(err)
			}
			if streamed.Name != unary.ToolCalls[0].Name || string(streamed.Arguments) != unary.ToolCalls[0].Arguments || bytes.Count(frames.Bytes(), []byte(`"id":"call-read"`)) != 1 || !bytes.Contains(frames.Bytes(), []byte(`"stop_reason":"tool_use"`)) || !bytes.Contains(frames.Bytes(), []byte(`"output_tokens":2`)) {
				t.Fatalf("stream tools %s, aggregate %+v", frames.String(), unary)
			}

		})
	}
}

func TestTranslatedResponsesAllowEmptyUnsignedReasoning(t *testing.T) {
	for _, target := range []wire.Format{wire.Anthropic, wire.Chat} {
		t.Run(string(target), func(t *testing.T) {
			body := `{"id":"answer","status":"completed","output":[{"type":"reasoning","id":"rs_1","summary":[]},{"type":"message","role":"assistant","content":[{"type":"output_text","text":"Hello"}]},{"type":"function_call","id":"fc_1","call_id":"call_read","name":"read_file","arguments":"{}"}],"usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}`
			decoded, err := Decode(wire.Responses, target, []byte(body), "route", "")
			if err != nil || decoded.OutputText != "Hello" || len(decoded.ToolCalls) != 1 || decoded.Usage == nil || decoded.Usage.TotalTokens != 2 {
				t.Fatalf("unsigned reasoning interrupted unary answer %+v, %v", decoded, err)
			}
			source := "data: " + `{"type":"response.created","response":{"id":"answer","status":"in_progress","output":[]}}` + "\n\ndata: " + `{"type":"response.output_item.added","output_index":0,"item":{"type":"reasoning","id":"rs_1","summary":[]}}` + "\n\ndata: " + `{"type":"response.output_item.done","output_index":0,"item":{"type":"reasoning","id":"rs_1","summary":[]}}` + "\n\ndata: " + `{"type":"response.completed","response":` + body + `}` + "\n\n"
			unary, err := AggregateTranslatedResponses(target, strings.NewReader(source), 8192, "route", nil)
			if err != nil || unary.OutputText != decoded.OutputText || len(unary.ToolCalls) != len(decoded.ToolCalls) || unary.Usage == nil || unary.Usage.TotalTokens != decoded.Usage.TotalTokens {
				t.Fatalf("unsigned reasoning interrupted aggregate %+v, %v", unary, err)
			}
			var frames bytes.Buffer
			if _, err := Stream(wire.Responses, target, strings.NewReader(source), 8192, "route", func(frame []byte) error { _, err := frames.Write(frame); return err }); err != nil {
				t.Fatal(err)
			}
			capture := NewCaptureStream(target, 8192, true, true)
			if err := capture.Push(frames.Bytes()); err != nil {
				t.Fatal(err)
			}
			text, tools, err := capture.Finish()
			if err != nil || text != decoded.OutputText || len(tools) != len(decoded.ToolCalls) {
				t.Fatalf("unsigned reasoning interrupted stream %q, %v", text, err)
			}
		})
	}
}

func TestTranslatedResponsesRefuseOpaqueReasoning(t *testing.T) {
	targets := []wire.Format{wire.Anthropic, wire.Chat, wire.Gemini}
	for _, encrypted := range []string{`"opaque-native-state"`, `null`} {
		reasoning := `{"type":"reasoning","encrypted_content":` + encrypted + `,"summary":[{"type":"summary_text","text":"public plan"}]}`
		body := `{"id":"opaque","status":"completed","output":[` + reasoning + `],"usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}`
		for _, target := range targets {
			decoded, err := Decode(wire.Responses, target, []byte(body), "route", "")
			if err != nil {
				t.Fatalf("%s encrypted reasoning refused: %v", target, err)
			}
			if bytes.Contains(decoded.Body, []byte("opaque-native-state")) {
				t.Fatalf("%s encrypted reasoning leaked: %s", target, decoded.Body)
			}
			if target == wire.Chat && !bytes.Contains(decoded.Body, []byte(`"reasoning_content":"public plan"`)) {
				t.Fatalf("visible summary missing: %s", decoded.Body)
			}
			stream := "data: " + `{"type":"response.completed","response":` + body + `}` + "\n\n"
			var frames bytes.Buffer
			if _, err := Stream(wire.Responses, target, strings.NewReader(stream), 8192, "route", func(frame []byte) error { _, err := frames.Write(frame); return err }); err != nil {
				t.Fatalf("%s encrypted stream refused: %v", target, err)
			}
			if bytes.Contains(frames.Bytes(), []byte("opaque-native-state")) {
				t.Fatalf("%s encrypted stream leaked: %s", target, frames.Bytes())
			}
		}
	}
	for _, reasoning := range []string{
		`{"type":"reasoning","summary":{"text":"invalid summary"}}`,
		`{"type":"reasoning","content":[{"type":"reasoning_text","text":"valid","extra":true}]}`,
		`{"type":"reasoning","encrypted_content":{"opaque":true}}`,
	} {
		for _, target := range targets {
			body := `{"id":"opaque","status":"completed","output":[` + reasoning + `],"usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}`
			if _, err := Decode(wire.Responses, target, []byte(body), "route", ""); err == nil {
				t.Fatal("malformed reasoning silently disappeared", target)
			}
			stream := "data: " + `{"type":"response.completed","response":` + body + `}` + "\n\n"
			if _, err := AggregateTranslatedResponses(target, strings.NewReader(stream), 8192, "route", nil); err == nil {
				t.Fatal("aggregated malformed reasoning silently disappeared", target)
			}
			if _, err := Stream(wire.Responses, target, strings.NewReader(stream), 8192, "route", func([]byte) error { return nil }); err == nil {
				t.Fatal("streamed malformed reasoning silently disappeared", target)
			}
		}
	}
}

func TestOpaqueResponsesReasoningDoesNotEmitVisibleSummaryBeforeRefusal(t *testing.T) {
	mixed := `{"type":"reasoning","encrypted_content":"opaque-native-state","summary":[{"type":"summary_text","text":"public plan"}]}`
	source := `data: {"type":"response.created","response":{"id":"opaque","status":"in_progress","output":[]}}` + "\n\n" +
		`data: {"type":"response.output_item.added","output_index":0,"item":` + mixed + `}` + "\n\n" +
		`data: {"type":"response.completed","response":{"id":"opaque","status":"completed","output":[],"usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}}` + "\n\n"
	for _, target := range []wire.Format{wire.Chat, wire.Anthropic, wire.Gemini} {
		var frames bytes.Buffer
		if _, err := Stream(wire.Responses, target, strings.NewReader(source), 8192, "route", func(frame []byte) error { _, err := frames.Write(frame); return err }); err != nil {
			t.Fatalf("%s encrypted reasoning refused: %v", target, err)
		}
		if bytes.Contains(frames.Bytes(), []byte("opaque-native-state")) {
			t.Fatalf("%s encrypted reasoning leaked: %s", target, frames.Bytes())
		}
		if target == wire.Chat && !bytes.Contains(frames.Bytes(), []byte(`"reasoning_content":"public plan"`)) {
			t.Fatalf("visible summary missing from Chat stream: %s", frames.Bytes())
		}
	}
}

func TestResponsesCompletedMessagesSurviveStreamingAndAggregation(t *testing.T) {
	source := "data: " + `{"type":"response.created","response":{"id":"completed-messages","status":"in_progress","output":[]}}` + "\n\ndata: " + `{"type":"response.output_text.delta","output_index":0,"content_index":0,"delta":"Hello"}` + "\n\ndata: " + `{"type":"response.output_item.done","output_index":0,"item":{"type":"message","role":"assistant","content":[{"type":"output_text","text":"Hello "}]}}` + "\n\ndata: " + `{"type":"response.output_item.done","output_index":1,"item":{"type":"message","role":"assistant","content":[{"type":"output_text","text":"back"}]}}` + "\n\ndata: " + `{"type":"response.completed","response":{"id":"completed-messages","status":"completed","output":[],"usage":{"input_tokens":7,"output_tokens":2,"total_tokens":9}}}` + "\n\n"
	unary, err := AggregateTranslatedResponses(wire.Anthropic, strings.NewReader(source), 8192, "route", nil)
	if err != nil {
		t.Fatal(err)
	}
	if unary.OutputText != "Hello back" || unary.FinishReason != "stop" || unary.Usage == nil || unary.Usage.TotalTokens != 9 {
		t.Fatalf("completed message %+v", unary)
	}
	var frames bytes.Buffer
	if _, err := Stream(wire.Responses, wire.Anthropic, strings.NewReader(source), 8192, "route", func(frame []byte) error { frames.Write(frame); return nil }); err != nil {
		t.Fatal(err)
	}
	capture := NewCaptureStream(wire.Anthropic, 8192, true, false)
	if err := capture.Push(frames.Bytes()); err != nil {
		t.Fatal(err)
	}
	text, _, err := capture.Finish()
	if err != nil || text != unary.OutputText {
		t.Fatalf("streamed text %q error %v frames %s", text, err, frames.String())
	}
}

func TestResponsesCancelledSnapshotPreservesPartialOutput(t *testing.T) {
	t.Parallel()
	const response = `{"id":"r","status":"cancelled","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"partial answer"}]}]}`
	events := "data: " + `{"type":"response.cancelled","response":` + response + "}\n\n"
	got, err := AggregateTranslatedResponses(wire.Chat, strings.NewReader(events), 8192, "route", nil)
	if err != nil || got.OutputText != "partial answer" || got.FinishReason != "cancelled" {
		t.Fatalf("cancelled snapshot = %+v, err = %v", got, err)
	}
}

func TestResponsesRefusalSnapshotsKeepClassification(t *testing.T) {
	const response = `{"id":"refusal","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"refusal","refusal":"Cannot help"}]}],"usage":{"input_tokens":3,"output_tokens":2,"total_tokens":5}}`
	for _, target := range []wire.Format{wire.Chat, wire.Anthropic} {
		for _, fragmented := range []bool{false, true} {
			for _, completedItem := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/fragments-%t/item-%t", target, fragmented, completedItem), func(t *testing.T) {
					delta := func() string {
						if fragmented {
							return `data: {"type":"response.refusal.delta","output_index":0,"delta":"Cannot "}` + "\n\n"
						}
						return ""
					}()
					item := func() string {
						if completedItem {
							return `data: {"type":"response.output_item.done","output_index":0,"item":{"type":"message","role":"assistant","content":[{"type":"refusal","refusal":"Cannot help"}]}}` + "\n\n"
						}
						return ""
					}()
					events := `data: {"type":"response.created","response":{"id":"refusal","status":"in_progress","output":[]}}` + "\n\n" + delta + item + `data: {"type":"response.completed","response":` + response + `}` + "\n\n"
					assertBody := func(body []byte) {
						t.Helper()
						if target == wire.Chat {
							var got struct {
								Choices []struct {
									Message struct{ Content, Refusal string }
								}
							}
							if err := json.Unmarshal(body, &got); err != nil || len(got.Choices) != 1 || got.Choices[0].Message.Refusal != "Cannot help" || got.Choices[0].Message.Content != "" {
								t.Fatalf("refusal changed %s %v", body, err)
							}
							return
						}
						var got struct {
							Content    []struct{ Text string }
							StopReason string `json:"stop_reason"`
						}
						if err := json.Unmarshal(body, &got); err != nil || len(got.Content) != 1 || got.Content[0].Text != "Cannot help" || got.StopReason != "refusal" {
							t.Fatalf("refusal changed %s %v", body, err)
						}
					}
					unary, err := Decode(wire.Responses, target, []byte(response), "route", "")
					if err != nil {
						t.Fatal(err)
					}
					assertBody(unary.Body)
					aggregated, err := AggregateTranslatedResponses(target, strings.NewReader(events), 8192, "route", nil)
					if err != nil {
						t.Fatal(err)
					}
					assertBody(aggregated.Body)
					var emitted bytes.Buffer
					if _, err := Stream(wire.Responses, target, strings.NewReader(events), 8192, "route", func(frame []byte) error { _, err := emitted.Write(frame); return err }); err != nil {
						t.Fatal(err)
					}
					var text strings.Builder
					streamErr := sse.Decode(strings.NewReader(emitted.String()), 8192, func(frame sse.Frame) error {
						if frame.Data == "[DONE]" {
							return nil
						}
						var event struct {
							Delta   struct{ Text string }
							Choices []struct{ Delta struct{ Refusal string } }
						}
						if err := json.Unmarshal([]byte(frame.Data), &event); err != nil {
							return err
						}
						if target == wire.Anthropic {
							text.WriteString(event.Delta.Text)
							return nil
						}
						for _, choice := range event.Choices {
							text.WriteString(choice.Delta.Refusal)
						}
						return nil
					})
					if streamErr != nil || text.String() != "Cannot help" {
						t.Fatalf("refusal stream changed %s %v", emitted.Bytes(), streamErr)
					}
					if target == wire.Chat && (bytes.Contains(emitted.Bytes(), []byte(`"content":`)) || !bytes.Contains(emitted.Bytes(), []byte(`"refusal":`))) {
						t.Fatalf("refusal became content %s", emitted.Bytes())
					}
					if target == wire.Anthropic && !bytes.Contains(emitted.Bytes(), []byte(`"stop_reason":"refusal"`)) {
						t.Fatalf("refusal became successful text %s", emitted.Bytes())
					}
				})
			}
		}
	}
}

func TestResponsesRefusalPartsAgreeAcrossUnaryAndStream(t *testing.T) {
	t.Parallel()
	const response = `{"id":"r","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"refusal","refusal":"Cannot "},{"type":"refusal","refusal":"help"}]}]}`
	events := "data: " + `{"type":"response.completed","response":` + response + "}\n\n"
	for _, target := range []wire.Format{wire.Chat, wire.Gemini} {
		t.Run(string(target), func(t *testing.T) {
			unary, err := Decode(wire.Responses, target, []byte(response), "route", "")
			if err != nil {
				t.Fatal(err)
			}
			aggregate, err := AggregateTranslatedResponses(target, strings.NewReader(events), 8192, "route", nil)
			if err != nil {
				t.Fatal(err)
			}
			for _, reply := range []*wire.Completion{unary, aggregate} {
				got, err := Decode(target, target, reply.Body, "route", "")
				if err != nil {
					t.Fatal(err)
				}
				if target == wire.Chat && got.Refusal != "Cannot help" || target == wire.Gemini && (got.OutputText != "Cannot help" || got.FinishReason != "content_filter") {
					t.Errorf("lost refusal in %s", reply.Body)
				}
			}
		})
	}
}

func TestGeminiArgumentlessCallsSurviveUnaryAndStreaming(t *testing.T) {
	// FunctionCall.args is optional, https://github.com/googleapis/googleapis/blob/master/google/ai/generativelanguage/v1beta/content.proto, checked 2026-11-05.
	for _, args := range []string{"", `,"args":null`, `,"args":{}`} {
		for _, target := range []wire.Format{wire.Gemini, wire.Chat, wire.Anthropic, wire.Responses} {
			t.Run(string(target)+args, func(t *testing.T) {
				body := []byte(`{"candidates":[{"index":0,"content":{"role":"model","parts":[{"functionCall":{"id":"call-clock","name":"clock"` + args + `}}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":2,"candidatesTokenCount":1,"totalTokenCount":3}}`)
				completion, err := Decode(wire.Gemini, target, body, "route", "")
				if err != nil {
					t.Fatal(err)
				}
				if len(completion.ToolCalls) != 1 || completion.ToolCalls[0].Arguments != "{}" || completion.ToolCalls[0].ID != "call-clock" || completion.ToolCalls[0].Name != "clock" || completion.FinishReason != "tool_calls" {
					t.Fatalf("argumentless call changed %+v", completion)
				}
				if _, calls, err := CaptureResponse(target, completion.Body, false, true); err != nil || len(calls) != 1 {
					t.Fatalf("argumentless unary capture %s, %v", calls, err)
				}
				var frames bytes.Buffer
				streamed, err := Stream(wire.Gemini, target, strings.NewReader("data: "+string(body)+"\n\n"), 8192, "route", func(frame []byte) error { _, err := frames.Write(frame); return err })
				if err != nil || streamed == nil || streamed.FinishReason != "tool_calls" || streamed.Usage == nil || streamed.Usage.TotalTokens != completion.Usage.TotalTokens {
					t.Fatalf("argumentless stream failed %+v, %v", streamed, err)
				}
				capture := NewCaptureStream(target, 8192, false, true)
				if err := capture.Push(frames.Bytes()); err != nil {
					t.Fatal(err)
				}
				_, calls, err := capture.Finish()
				if err != nil || len(calls) != 1 {
					t.Fatalf("argumentless stream capture %s, %v", calls, err)
				}
				var call struct {
					Name      string
					Arguments json.RawMessage
				}
				if err := json.Unmarshal(calls[0], &call); err != nil || call.Name != "clock" || string(call.Arguments) != "{}" {
					t.Fatalf("argumentless stream changed %s, %v", calls[0], err)
				}
				if target == wire.Gemini && (!bytes.Contains(completion.Body, []byte(`"functionCall":{"id":"call-clock","name":"clock"`+args+`}`)) || !bytes.Contains(frames.Bytes(), []byte(`"functionCall":{"id":"call-clock","name":"clock"`+args+`}`))) {
					t.Fatalf("native call was rewritten, unary %s, stream %s", completion.Body, frames.Bytes())
				}
			})
		}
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

func TestGeminiIncompleteFunctionArgumentsRemainRefused(t *testing.T) {
	for _, args := range []string{`,"args":[]`, `,"args":""`, `,"partialArgs":[{"jsonPath":"$.time","stringValue":"noon"}]`, `,"willContinue":true`} {
		body := []byte(`{"candidates":[{"index":0,"content":{"role":"model","parts":[{"functionCall":{"id":"call-clock","name":"clock"` + args + `}}]},"finishReason":"STOP"}]}`)
		if _, err := Decode(wire.Gemini, wire.Chat, body, "route", ""); err == nil {
			t.Fatalf("accepted incomplete arguments %s", body)
		}
		var frames bytes.Buffer
		if _, err := Stream(wire.Gemini, wire.Chat, strings.NewReader("data: "+string(body)+"\n\n"), 8192, "route", func(frame []byte) error { _, err := frames.Write(frame); return err }); err == nil || frames.Len() != 0 {
			t.Fatalf("emitted incomplete call %s, %v", frames.Bytes(), err)
		}
		if strings.Contains(args, "partialArgs") || strings.Contains(args, "willContinue") {
			if _, _, err := CaptureResponse(wire.Gemini, body, false, true); err == nil {
				t.Fatalf("captured incomplete arguments %s", body)
			}
		}
	}
}

func TestPreparedStreamRequiresEveryDispatchedCandidate(t *testing.T) {
	caller, err := Parse(wire.Chat, []byte(`{"model":"route","messages":[{"role":"user","content":"hello"}],"stream":true}`), "route")
	if err != nil {
		t.Fatal(err)
	}
	native, err := Parse(wire.Gemini, []byte(`{"contents":[{"role":"user","parts":[{"text":"hello"}]}],"generationConfig":{"candidateCount":2}}`), "route")
	if err != nil {
		t.Fatal(err)
	}
	codec := PrepareResponse(native, caller, "route", "")
	incomplete := `{"candidates":[{"index":0,"content":{"role":"model","parts":[{"text":"one"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":1,"candidatesTokenCount":2,"totalTokenCount":3}}`
	result, err := codec.Stream(strings.NewReader("data: "+incomplete+"\n\n"), 8192, func([]byte) error { return nil }, nil)
	if err == nil || result == nil || result.Usage == nil || result.Usage.TotalTokens != 3 || result.UsageComplete {
		t.Fatalf("incomplete candidate set lost accounting or completed: %+v %v", result, err)
	}
	complete := `{"candidates":[{"index":0,"content":{"role":"model","parts":[{"text":"one"}]},"finishReason":"STOP"},{"index":1,"content":{"role":"model","parts":[{"text":"two"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":1,"candidatesTokenCount":2,"totalTokenCount":3}}`
	result, err = codec.Stream(strings.NewReader("data: "+complete+"\n\n"), 8192, func([]byte) error { return nil }, nil)
	if err != nil || result == nil || !result.UsageComplete {
		t.Fatalf("complete dispatched candidate set refused: %+v %v", result, err)
	}
}

func TestPreparedChatStreamRequiresEveryDispatchedChoice(t *testing.T) {
	native, err := Parse(wire.Chat, []byte(`{"model":"route","n":2,"messages":[{"role":"user","content":"hello"}],"stream":true}`), "route")
	if err != nil {
		t.Fatal(err)
	}
	codec := PrepareResponse(native, native, "route", "")
	first := "data: " + `{"choices":[{"index":0,"delta":{"content":"one"},"finish_reason":"stop"}]}` + "\n\n"
	second := "data: " + `{"choices":[{"index":1,"delta":{"content":"two"},"finish_reason":"stop"}]}` + "\n\n"
	usage := "data: " + `{"choices":[],"usage":{"prompt_tokens":1,"completion_tokens":2,"total_tokens":3}}` + "\n\n"
	done := "data: [DONE]\n\n"
	for _, test := range []struct {
		name, frames            string
		complete, usageComplete bool
	}{
		{"missing choice", first + usage + done, false, false},
		{"all choices", first + second + usage + done, true, true},
		{"missing terminator after all choices finished", first + second + usage, true, true},
		{"missing choice and terminator", first + usage, false, false},
		{"usage precedes the last finish without a terminator", first + usage + second, true, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			var output bytes.Buffer
			result, err := codec.Stream(strings.NewReader(test.frames), 8192, func(frame []byte) error {
				_, err := output.Write(frame)
				return err
			}, nil)
			if test.complete && err != nil {
				t.Fatal(err)
			}
			if !test.complete {
				var protocolErr *wire.ProtocolError
				if !errors.As(err, &protocolErr) || !protocolErr.Truncated {
					t.Fatalf("missing output did not report truncation: %v", err)
				}
			}
			if result == nil || result.Usage == nil || result.Usage.TotalTokens != 3 ||
				result.UsageComplete != test.usageComplete || strings.Contains(output.String(), done) != test.complete {
				t.Fatalf("completion = %+v, stream = %q", result, output.String())
			}
		})
	}
}

func TestStreamingChatToolNameIncludesEveryFragment(t *testing.T) {
	t.Parallel()
	frames := strings.Join([]string{
		`data: {"choices":[{"index":0,"delta":{"role":"assistant","tool_calls":[{"index":0,"id":"call","type":"function","function":{"name":"get_"}}]},"finish_reason":null}]}`,
		`data: {"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":"{\"city\":"}}]},"finish_reason":null}]}`,
		`data: {"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"name":"weather","arguments":"\"Oslo\"}"}}]},"finish_reason":"tool_calls"}]}`,
		"data: [DONE]", "",
	}, "\n\n")
	c, err := openai.Stream(wire.Chat, strings.NewReader(frames), 8192, "route")
	if err != nil {
		t.Fatal(err)
	}
	const arguments = `{"city":"Oslo"}`
	if len(c.ToolCalls) != 1 || c.ToolCalls[0].Name != "get_weather" || c.ToolCalls[0].Arguments != arguments {
		t.Fatalf("calls = %+v", c.ToolCalls)
	}
	for _, target := range []wire.Format{wire.Anthropic, wire.Responses} {
		capture := NewCaptureStream(target, 8192, false, true)
		if _, err := Stream(wire.Chat, target, strings.NewReader(frames), 8192, "route", capture.Push); err != nil {
			t.Fatalf("%s: %v", target, err)
		}
		_, calls, err := capture.Finish()
		if err != nil || len(calls) != 1 {
			t.Fatalf("%s calls = %s, error = %v", target, calls, err)
		}
		var call struct {
			Name      string
			Arguments json.RawMessage
		}
		if err := json.Unmarshal(calls[0], &call); err != nil {
			t.Fatal(err)
		}
		if call.Name != "get_weather" || string(call.Arguments) != arguments {
			t.Errorf("%s call = %s", target, calls[0])
		}
	}
}

func TestMalformedChatToolArgumentsStopBeforePublishingTheCall(t *testing.T) {
	t.Parallel()
	frames := strings.Join([]string{
		`data: {"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"call","type":"function","function":{"name":"get_weather"}}]},"finish_reason":null}]}`,
		`data: {"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":"{"}}]},"finish_reason":null}]}`,
		`data: {"choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}]}`,
		"data: [DONE]", "",
	}, "\n\n")
	for _, target := range []wire.Format{wire.Anthropic, wire.Responses} {
		var output bytes.Buffer
		_, err := Stream(wire.Chat, target, strings.NewReader(frames), 8192, "route", func(frame []byte) error {
			_, err := output.Write(frame)
			return err
		})
		var invalid *wire.ProtocolError
		if !errors.As(err, &invalid) || strings.Contains(output.String(), "get_weather") {
			t.Errorf("%s malformed call: %s, error %v", target, output.String(), err)
		}
	}
}

func TestTranslatedProviderLimitsAreReportedAsIncomplete(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		source       wire.Format
		body, reason string
	}{
		{wire.Gemini, `{"candidates":[{"index":0,"finishReason":"MODEL_ARMOR"}]}`, "content_filter"},
		{wire.Anthropic, `{"id":"m","role":"assistant","type":"message","content":[{"type":"text","text":"partial"}],"stop_reason":"model_context_window_exceeded"}`, "max_output_tokens"},
		{wire.Bedrock, `{"output":{"message":{"role":"assistant","content":[{"text":"partial"}]}},"stopReason":"model_context_window_exceeded"}`, "max_output_tokens"},
	} {
		c, err := Decode(tc.source, wire.Responses, []byte(tc.body), "route", "")
		if err != nil {
			t.Fatal(err)
		}
		var reply struct {
			Status  string
			Details struct{ Reason string } `json:"incomplete_details"`
		}
		if err := json.Unmarshal(c.Body, &reply); err != nil {
			t.Fatal(err)
		}
		if reply.Status != "incomplete" || reply.Details.Reason != tc.reason {
			t.Errorf("%s result: %s", tc.source, c.Body)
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

func TestChatArrayDeltaContentTranslatesAcrossProtocols(t *testing.T) {
	t.Parallel()
	streamed := strings.Join([]string{
		`data: {"id":"chat-arr","choices":[{"index":0,"delta":{"role":"assistant","content":[{"type":"text","text":"hello "},{"type":"text","text":"world"}]}}]}`,
		`data: {"id":"chat-arr","choices":[{"index":0,"delta":{},"finish_reason":"stop"}],"usage":{"prompt_tokens":2,"completion_tokens":2,"total_tokens":4}}`,
		`data: [DONE]`,
		"",
	}, "\n\n")
	for _, target := range []wire.Format{wire.Responses, wire.Anthropic, wire.GeminiStream} {
		t.Run(string(target), func(t *testing.T) {
			var out bytes.Buffer
			if _, err := Stream(wire.Chat, target, strings.NewReader(streamed), 8192, "route", func(b []byte) error {
				_, err := out.Write(b)
				return err
			}); err != nil {
				t.Fatalf("Chat -> %s failed: %v", target, err)
			}
			if !strings.Contains(out.String(), "hello world") {
				t.Fatalf("Chat -> %s dropped array delta content: %s", target, out.String())
			}
		})
	}
}

func TestTranslatedResponsesStreamCarriesSDKFields(t *testing.T) {
	t.Parallel()
	frames := strings.Join([]string{
		`data: {"choices":[{"index":0,"delta":{"role":"assistant","content":"Checking"}}]}`,
		`data: {"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"call_a","type":"function","function":{"name":"read","arguments":"{}"}}]},"finish_reason":"tool_calls"}]}`,
		`data: {"choices":[],"usage":{"prompt_tokens":2,"completion_tokens":3,"total_tokens":5}}`,
		"data: [DONE]", "",
	}, "\n\n")
	caller, err := Parse(wire.Responses, []byte(`{"model":"route","input":"check","stream":true,"tools":[{"type":"function","name":"read","strict":true,"parameters":{"type":"object"}}],"tool_choice":{"type":"function","name":"read"},"parallel_tool_calls":false}`), "")
	if err != nil {
		t.Fatal(err)
	}
	native, err := Parse(wire.Chat, []byte(`{"model":"upstream","messages":[{"role":"user","content":"check"}],"stream":true}`), "")
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	_, err = PrepareResponse(native, caller, "route", "").Stream(strings.NewReader(frames), 8192, func(frame []byte) error { _, err := out.Write(frame); return err }, nil)
	if err != nil {
		t.Fatal(err)
	}
	var events []string
	err = sse.Decode(&out, 8192, func(frame sse.Frame) error {
		doc, err := oif.ParseJSON([]byte(frame.Data), oif.Limits{})
		if err != nil {
			return err
		}
		check := func(path, want string) {
			t.Helper()
			if value, ok := doc.Lookup(path); !ok || value.Raw() != want {
				t.Errorf("want %s at %s in %s", want, path, frame.Data)
			}
		}
		check("/sequence_number", fmt.Sprint(len(events)))
		kind := fieldText(doc.Root(), "type")
		events = append(events, kind)
		switch kind {
		case "response.created", "response.in_progress", "response.completed":
			check("/response/tools/0/strict", "true")
			check("/response/parallel_tool_calls", "false")
			check("/response/tool_choice/name", `"read"`)
			if kind == "response.completed" {
				check("/response/usage/input_tokens_details/cached_tokens", "0")
				check("/response/usage/input_tokens_details/cache_write_tokens", "0")
				check("/response/usage/output_tokens_details/reasoning_tokens", "0")
				check("/response/usage/total_tokens", "5")
				check("/response/output/0/content/0/logprobs", "[]")
			}
		case "response.content_part.added", "response.content_part.done":
			check("/part/logprobs", "[]")
		case "response.output_text.delta", "response.output_text.done":
			check("/logprobs", "[]")
		case "response.function_call_arguments.done":
			check("/name", `"read"`)
			check("/arguments", `"{}"`)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, kind := range []string{"response.created", "response.in_progress", "response.content_part.added", "response.output_text.delta", "response.output_text.done", "response.content_part.done", "response.function_call_arguments.done", "response.completed"} {
		if !slices.Contains(events, kind) {
			t.Errorf("missing %s in %v", kind, events)
		}
	}
}

func TestAnthropicStreamClosesEachBlockBeforeTheNext(t *testing.T) {
	t.Parallel()
	source := strings.Join([]string{
		`data: {"type":"response.created","response":{"id":"m","status":"in_progress","output":[]}}`,
		`data: {"type":"response.reasoning_summary_text.delta","output_index":0,"summary_index":0,"delta":"plan"}`,
		`data: {"type":"response.output_text.delta","output_index":1,"delta":"checking"}`,
		`data: {"type":"response.output_item.added","output_index":2,"item":{"type":"function_call","call_id":"a","name":"lookup","arguments":""}}`,
		`data: {"type":"response.function_call_arguments.delta","output_index":2,"delta":"{"}`,
		`data: {"type":"response.output_item.added","output_index":3,"item":{"type":"function_call","call_id":"b","name":"lookup","arguments":""}}`,
		`data: {"type":"response.function_call_arguments.delta","output_index":3,"delta":"{}"}`,
		`data: {"type":"response.function_call_arguments.delta","output_index":2,"delta":"}"}`,
		`data: {"type":"response.completed","response":{"id":"m","status":"completed","output":[]}}`,
	}, "\n\n") + "\n\n"
	var frames bytes.Buffer
	result, err := Stream(wire.Responses, wire.Anthropic, strings.NewReader(source), 8192, "route", func(frame []byte) error { _, err := frames.Write(frame); return err })
	if err != nil {
		t.Fatal(err)
	}
	if result.Usage != nil || result.UsageComplete {
		t.Fatal("missing upstream usage was counted")
	}
	var events []string
	if err := sse.Decode(&frames, 8192, func(frame sse.Frame) error {
		data := []byte(frame.Data)
		index := string(jsonPath(t, data, "index"))
		switch str(jsonPath(t, data, "type")) {
		case "content_block_start":
			events = append(events, index+" "+str(jsonPath(t, data, "content_block", "type")))
		case "content_block_delta":
			if args := jsonPath(t, data, "delta", "partial_json"); present(args) {
				events = append(events, index+" "+str(args))
			}
		case "content_block_stop":
			events = append(events, index+" stop")
		case "message_delta":
			events = append(events, "final")
			requireSemanticJSON(t, jsonPath(t, data, "usage", "output_tokens"), "0")
			requireSemanticJSON(t, jsonPath(t, data, "delta", "stop_reason"), `"tool_use"`)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(events, ", "); got != "0 thinking, 0 stop, 1 text, 1 stop, 2 tool_use, 2 {, 2 }, 2 stop, 3 tool_use, 3 {}, 3 stop, final" {
		t.Errorf("block order = %s", got)
	}
}

func TestTranslatedChatStartsToolWithEmptyArguments(t *testing.T) {
	t.Parallel()
	frames := strings.Join([]string{
		`data: {"type":"response.created","response":{"id":"r","status":"in_progress","output":[]}}`,
		`data: {"type":"response.output_item.added","output_index":0,"item":{"type":"function_call","call_id":"call_a","name":"read","arguments":""}}`,
		`data: {"type":"response.function_call_arguments.delta","output_index":0,"delta":"{}"}`,
		`data: {"type":"response.completed","response":{"id":"r","status":"completed","output":[{"type":"function_call","call_id":"call_a","name":"read","arguments":"{}"}]}}`,
		"", "",
	}, "\n\n")
	var out bytes.Buffer
	_, err := Stream(wire.Responses, wire.Chat, strings.NewReader(frames), 8192, "route", func(frame []byte) error { _, err := out.Write(frame); return err })
	if err != nil {
		t.Fatal(err)
	}
	var arguments []string
	err = sse.Decode(&out, 8192, func(frame sse.Frame) error {
		if frame.Data == "[DONE]" {
			return nil
		}
		doc, err := oif.ParseJSON([]byte(frame.Data), oif.Limits{})
		if err != nil {
			return err
		}
		if logs, ok := doc.Lookup("/choices/0/logprobs"); !ok || logs.Kind() != oif.Null {
			t.Fatalf("choice logprobs %s", frame.Data)
		}
		if call, ok := doc.Lookup("/choices/0/delta/tool_calls/0"); ok {
			arguments = append(arguments, wire.Field(wire.Field(call, "function"), "arguments").Raw())
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(arguments, []string{`""`, `"{}"`}) {
		t.Fatalf("argument fragments %q", arguments)
	}
}
