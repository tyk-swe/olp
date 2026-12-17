package openai

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/tyk-swe/olp/internal/domain/protocols/wire"

	"github.com/tyk-swe/olp/internal/domain/oif"
)

func TestObserveResponseUsageRejectsMalformedAccounting(t *testing.T) {
	for _, usage := range []string{
		`[]`,
		`{"input_tokens":-1,"output_tokens":0}`,
		`{"input_tokens":1.5,"output_tokens":0}`,
		`{"input_tokens":9223372036854775808,"output_tokens":0}`,
		`{"input_tokens":0,"output_tokens":-1}`,
		`{"input_tokens":0,"output_tokens":9223372036854775808}`,
		`{"input_tokens":9223372036854775807,"output_tokens":1}`,
		`{"input_tokens":0,"output_tokens":0,"total_tokens":-1}`,
		`{"input_tokens":0,"output_tokens":0,"total_tokens":"0"}`,
		`{"input_tokens":0,"output_tokens":0,"total_tokens":9223372036854775808}`,
		`{"input_tokens":2,"output_tokens":3,"input_tokens_details":[]}`,
		`{"input_tokens":2,"output_tokens":3,"input_tokens_details":{"cached_tokens":-1}}`,
		`{"input_tokens":2,"output_tokens":3,"input_tokens_details":{"cache_write_tokens":-1}}`,
		`{"input_tokens":2,"output_tokens":3,"input_tokens_details":{"cached_tokens":"1"}}`,
		`{"input_tokens":2,"output_tokens":3,"input_tokens_details":{"cached_tokens":9223372036854775808}}`,
		`{"input_tokens":2,"output_tokens":3,"output_tokens_details":true}`,
		`{"input_tokens":2,"output_tokens":3,"output_tokens_details":{"reasoning_tokens":-1}}`,
	} {
		t.Run(usage, func(t *testing.T) {
			body := []byte(`{"status":"completed","output":[],"usage":` + usage + `}`)
			if _, err := ObserveResponseUsage(body); err == nil {
				t.Fatal("invalid usage became known accounting evidence")
			}
			if doc, err := oif.ParseJSON(body, oif.Limits{}); err == nil {
				if _, err := ObserveResponseDocumentUsage(doc); err == nil {
					t.Fatal("immutable document admitted invalid accounting evidence")
				}
			}
			if _, err := DecodeResponse(body, "route"); err == nil {
				t.Fatal("unary decoder accepted different accounting semantics")
			}
		})
	}
	for _, usage := range []string{
		`{}`, `{"output_tokens":0}`, `{"input_tokens":0}`,
		`{"input_tokens":null,"output_tokens":0}`,
		`{"input_tokens":0,"output_tokens":null}`,
	} {
		t.Run("partial/"+usage, func(t *testing.T) {
			obs, err := ObserveResponseUsage([]byte(`{"status":"completed","output":[],"usage":` + usage + `}`))
			if err != nil || obs.Usage != nil || obs.Complete {
				t.Fatalf("partial usage = %+v err=%v, want nil usage and Complete=false", obs, err)
			}
		})
	}
	if obs, err := ObserveResponseUsage([]byte(`{"status":"completed","output":[],"usage":{"input_tokens":2,"output_tokens":3,"input_tokens_details":{"cached_tokens":5},"output_tokens_details":{"reasoning_tokens":7}}}`)); err != nil || obs.Usage == nil || *obs.Usage.CachedInputTokens != 2 || *obs.Usage.ReasoningTokens != 3 {
		t.Fatalf("clamped detail usage = %+v err=%v", obs, err)
	}
	if obs, err := ObserveResponseUsage([]byte(`{"status":"completed","output":[],"usage":{"input_tokens":1.0,"input_tokens":3.0,"output_tokens":0}}`)); err != nil || obs.Usage == nil || obs.Usage.InputTokens != 3 {
		t.Fatalf("integral float / duplicate key usage = %+v err=%v", obs, err)
	}
	for _, body := range []string{`null`, `[]`, `{"status":0}`, `{"status":false}`, `{"status":[]}`, `{"status":""}`} {
		if _, err := ObserveResponseUsage([]byte(body)); err == nil {
			t.Errorf("invalid observation accepted: %s", body)
		}
		doc, err := oif.ParseJSON([]byte(body), oif.Limits{})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := ObserveResponseDocumentUsage(doc); err == nil {
			t.Errorf("invalid document observation accepted: %s", body)
		}
	}
	if _, err := ObserveResponseDocumentUsage(oif.Document{}); err == nil {
		t.Fatal("missing document became accounting evidence")
	}
}

func TestResponseEventUsageOwnsLifecycleCompleteness(t *testing.T) {
	for _, tc := range []struct {
		kind, status, wantStatus string
		complete                 bool
	}{
		{kind: "response.created", status: "queued", wantStatus: "queued"},
		{kind: "response.created", status: "in_progress", wantStatus: "in_progress"},
		{kind: "response.created", wantStatus: "in_progress"},
		{kind: "response.queued", status: "queued", wantStatus: "queued"},
		{kind: "response.queued", wantStatus: "queued"},
		{kind: "response.in_progress", status: "in_progress", wantStatus: "in_progress"},
		{kind: "response.in_progress", wantStatus: "in_progress"},
		{kind: "response.completed", status: "completed", wantStatus: "completed", complete: true},
		{kind: "response.completed", wantStatus: "completed", complete: true},
		{kind: "response.incomplete", status: "incomplete", wantStatus: "incomplete", complete: true},
		{kind: "response.incomplete", wantStatus: "incomplete", complete: true},
		{kind: "response.failed", status: "failed", wantStatus: "failed", complete: true},
		{kind: "response.failed", wantStatus: "failed", complete: true},
	} {
		t.Run(tc.kind+"/"+tc.status, func(t *testing.T) {
			status := ""
			if tc.status != "" {
				status = `,"status":"` + tc.status + `"`
			}
			body := `{"type":"` + tc.kind + `","response":{"output":[],"usage":{"input_tokens":0,"output_tokens":0,"input_tokens_details":{"cached_tokens":0}}` + status + `}}`
			event, err := LiftEvent(wire.Responses, body, tc.kind, 0, 4096)
			if err != nil {
				t.Fatal(err)
			}
			observed, known, err := ObserveResponseEventUsage(event)
			if err != nil || !known || observed.Status != tc.wantStatus || observed.Complete != tc.complete || observed.Usage == nil || observed.Usage.InputTokens != 0 || observed.Usage.OutputTokens != 0 || observed.Usage.CachedInputTokens == nil || *observed.Usage.CachedInputTokens != 0 || event.Source().Raw() != body {
				t.Fatalf("lifecycle proof changed native meaning: observed=%+v known=%t err=%v", observed, known, err)
			}
		})
	}
	for _, body := range []string{
		`{"type":"response.queued","response":{"status":1,"usage":{"input_tokens":0,"output_tokens":0}}}`,
		`{"type":"response.in_progress","response":{"status":false,"usage":{"input_tokens":0,"output_tokens":0}}}`,
		`{"type":"response.completed","response":{"status":"in_progress","usage":{"input_tokens":0,"output_tokens":0}}}`,
		`{"type":"response.completed","response":{"status":null,"usage":{"input_tokens":0,"output_tokens":0}}}`,
		`{"type":"response.completed"}`,
	} {
		event, err := LiftEvent(wire.Responses, body, "", 0, 4096)
		if err != nil {
			t.Fatal(err)
		}
		observed, known, err := ObserveResponseEventUsage(event)
		if err == nil || !known || observed.Usage != nil || observed.Complete {
			t.Errorf("native contradiction became accounting proof: body=%s observed=%+v known=%t err=%v", body, observed, known, err)
		}
	}
	if event, err := LiftEvent(wire.Responses, `{"type":"response.completed","response":{"status":"completed","usage":{}}}`, "", 0, 4096); err != nil {
		t.Fatal(err)
	} else if obs, known, err := ObserveResponseEventUsage(event); err != nil || !known || obs.Usage != nil || obs.Complete {
		t.Fatalf("empty completed usage = %+v known=%t err=%v", obs, known, err)
	}
	if event, err := LiftEvent(wire.Responses, `{"type":"response.completed","response":{"status":"completed","usage":{"input_tokens":0,"output_tokens":0}}}`, "message", 0, 4096); err != nil {
		t.Fatal(err)
	} else if obs, known, err := ObserveResponseEventUsage(event); err != nil || !known || !obs.Complete {
		t.Fatalf("mismatched SSE event name rejected: %+v known=%t err=%v", obs, known, err)
	}
	for _, kind := range []string{"response.created", "response.queued", "response.in_progress"} {
		for _, response := range []string{"", `,"response":null`} {
			event, err := LiftEvent(wire.Responses, `{"type":"`+kind+`"`+response+`}`, kind, 0, 4096)
			if err != nil {
				t.Fatal(err)
			}
			observed, known, err := ObserveResponseEventUsage(event)
			if err != nil || !known || observed.Usage != nil || observed.Complete {
				t.Errorf("sparse nonterminal changed: kind=%s observed=%+v known=%t err=%v", kind, observed, known, err)
			}
		}
	}
}

func TestResponseUsageCompletenessAgreesAcrossResultsAndEvents(t *testing.T) {
	for _, status := range []string{"completed", "incomplete", "failed"} {
		t.Run(status, func(t *testing.T) {
			for _, usage := range []string{"", `,"usage":{"input_tokens":2,"output_tokens":1}`} {
				response := `{"status":"` + status + `"` + usage + `}`
				result, err := ObserveResponseUsage([]byte(response))
				if err != nil {
					t.Fatal(err)
				}
				kind := "response." + status
				event, err := LiftEvent(wire.Responses, `{"type":"`+kind+`","response":`+response+`}`, kind, 0, 4096)
				if err != nil {
					t.Fatal(err)
				}
				streamed, known, err := ObserveResponseEventUsage(event)
				if err != nil || !known || streamed.Complete != result.Complete {
					t.Fatalf("result=%+v event=%+v known=%t err=%v", result, streamed, known, err)
				}
			}
		})
	}
}

func TestIncompleteToolResponsesPreserveFinishReasonAndUsage(t *testing.T) {
	for reason, finish := range map[string]string{"max_output_tokens": "length", "content_filter": "content_filter"} {
		t.Run(reason, func(t *testing.T) {
			body := []byte(`{"id":"limited-tool","status":"incomplete","incomplete_details":{"reason":"` + reason + `"},"output":[{"type":"function_call","call_id":"call-read","name":"read_file","arguments":"{}"}],"usage":{"input_tokens":3,"output_tokens":2,"total_tokens":5}}`)
			completion, err := DecodeResponse(body, "route")
			if err != nil {
				t.Fatal(err)
			}
			if completion.FinishReason != finish || len(completion.ToolCalls) != 1 || completion.ToolCalls[0].ID != "call-read" || completion.Usage == nil || completion.Usage.TotalTokens != 5 || !completion.UsageComplete {
				t.Fatalf("incomplete tool reply %+v", completion)
			}
		})
	}
}

func TestResponsesStreamUsesTerminalEventWhenStatusIsOmitted(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ kind, detail, finish string }{
		{"response.incomplete", "max_output_tokens", "length"},
		{"response.incomplete", "content_filter", "content_filter"},
		{"response.cancelled", "", "cancelled"},
	} {
		t.Run(tc.finish, func(t *testing.T) {
			events := `data: {"type":"` + tc.kind + `","response":{"id":"r","output":[{"type":"function_call","call_id":"c","name":"lookup","arguments":"{}"}],"incomplete_details":{"reason":"` + tc.detail + `"}}}` + "\n\n"
			stream, err := Stream(wire.Responses, strings.NewReader(events), 4096, "route")
			if err != nil || stream.FinishReason != tc.finish {
				t.Errorf("stream = %+v, err = %v, want %s", stream, err, tc.finish)
			}
			aggregate, err := Aggregate(wire.Responses, strings.NewReader(events), 4096, 4096)
			if err != nil {
				t.Fatal(err)
			}
			reply, err := DecodeResponse(aggregate.Body, "route")
			if err != nil || reply.FinishReason != tc.finish {
				t.Fatalf("aggregate = %s, err = %v, want %s", aggregate.Body, err, tc.finish)
			}
		})
	}
}

func TestChatUsageAccounting(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, usage, want string }{
		{
			"details",
			`{"prompt_tokens":100,"completion_tokens":40,"total_tokens":140,"prompt_tokens_details":{"cached_tokens":60,"cache_write_tokens":20,"audio_tokens":5},"completion_tokens_details":{"reasoning_tokens":12,"audio_tokens":3}}`,
			`{"input_tokens":100,"output_tokens":40,"total_tokens":140,"cached_input_tokens":60,"cache_write_input_tokens":20,"audio_input_tokens":5,"audio_output_tokens":3,"reasoning_tokens":12}`,
		},
		{"null total is computed", `{"prompt_tokens":11,"completion_tokens":7,"total_tokens":null}`, `{"input_tokens":11,"output_tokens":7,"total_tokens":18}`},
		{"unusable total is computed", `{"prompt_tokens":11,"completion_tokens":7,"total_tokens":-1}`, `{"input_tokens":11,"output_tokens":7,"total_tokens":18}`},
		{"unusable optional counts are ignored", `{"prompt_tokens":11,"completion_tokens":7,"prompt_tokens_details":{"cached_tokens":-1,"audio_tokens":"5"},"completion_tokens_details":{"reasoning_tokens":1.5}}`, `{"input_tokens":11,"output_tokens":7,"total_tokens":18}`},
		{"reasoning is part of output", `{"prompt_tokens":11,"completion_tokens":7,"completion_tokens_details":{"reasoning_tokens":9}}`, `{"input_tokens":11,"output_tokens":7,"total_tokens":18,"reasoning_tokens":7}`},
		{"null usage", `null`, `null`},
		{"output not reported", `{"prompt_tokens":11,"total_tokens":11}`, `null`},
		{"negative input", `{"prompt_tokens":-1,"completion_tokens":7}`, ""},
		{"computed total overflow", `{"prompt_tokens":9223372036854775807,"completion_tokens":1}`, ""},
		{"details are not an object", `{"prompt_tokens":11,"completion_tokens":7,"prompt_tokens_details":5}`, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := `{"id":"c","object":"chat.completion","model":"m","choices":[{"index":0,"message":{"role":"assistant","content":"hi"},"finish_reason":"stop"}],"usage":` + tc.usage + `}`
			c, err := DecodeChat([]byte(body), "route", wire.Chat)
			if tc.want == "" {
				if err == nil {
					t.Fatalf("accepted %s", tc.usage)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got, err := json.Marshal(c.Usage); err != nil || string(got) != tc.want {
				t.Fatalf("usage = %s, want %s: %v", got, tc.want, err)
			}
		})
	}
}

func TestResponsesUsageAccounting(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, usage, want string }{
		{
			"details",
			`{"input_tokens":100,"output_tokens":40,"total_tokens":140,"input_tokens_details":{"cached_tokens":60},"output_tokens_details":{"reasoning_tokens":12}}`,
			`{"input_tokens":100,"output_tokens":40,"total_tokens":140,"cached_input_tokens":60,"reasoning_tokens":12}`,
		},
		{"cache reads and writes share the input total", `{"input_tokens":11,"input_tokens_details":{"cached_tokens":8,"cache_write_tokens":5},"output_tokens":7}`, `{"input_tokens":11,"output_tokens":7,"total_tokens":18,"cached_input_tokens":8,"cache_write_input_tokens":3}`},
		{"provider total is kept", `{"input_tokens":11,"output_tokens":7,"total_tokens":99}`, `{"input_tokens":11,"output_tokens":7,"total_tokens":99}`},
		{"total not reported", `{"input_tokens":11,"output_tokens":7}`, `{"input_tokens":11,"output_tokens":7,"total_tokens":18}`},
		{"null total and details", `{"input_tokens":11,"output_tokens":7,"total_tokens":null,"input_tokens_details":null,"output_tokens_details":null}`, `{"input_tokens":11,"output_tokens":7,"total_tokens":18}`},
		{"null usage", `null`, `null`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			observed, err := ObserveResponseUsage([]byte(`{"status":"completed","output":[],"usage":` + tc.usage + `}`))
			if err != nil {
				t.Fatal(err)
			}
			if got, err := json.Marshal(observed.Usage); err != nil || string(got) != tc.want {
				t.Fatalf("usage = %s, want %s: %v", got, tc.want, err)
			}
		})
	}
}

func TestChatStreamCollectsReasoningContent(t *testing.T) {
	t.Parallel()
	events := strings.NewReader(
		`data: {"id":"chatcmpl-1","object":"chat.completion.chunk","model":"upstream","choices":[{"index":0,"delta":{"role":"assistant","reasoning_content":"plan"}}]}` + "\n\n" +
			`data: {"id":"chatcmpl-1","object":"chat.completion.chunk","model":"upstream","choices":[{"index":0,"delta":{"reasoning_content":" tightly","content":"answer"}}]}` + "\n\n" +
			`data: {"id":"chatcmpl-1","object":"chat.completion.chunk","model":"upstream","choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}` + "\n\n" +
			"data: [DONE]\n\n",
	)
	completion, err := Stream(wire.Chat, events, 4096, "route")
	if err != nil {
		t.Fatal(err)
	}
	if completion.ReasoningText != "plan tightly" || completion.OutputText != "answer" {
		t.Fatalf("reasoning=%q output=%q", completion.ReasoningText, completion.OutputText)
	}
}

func TestChatStreamCollectsReasoningContentAfterFinish(t *testing.T) {
	t.Parallel()
	events := strings.NewReader(
		`data: {"id":"chatcmpl-1","object":"chat.completion.chunk","model":"upstream","choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}` + "\n\n" +
			`data: {"id":"chatcmpl-1","object":"chat.completion.chunk","model":"upstream","choices":[{"index":0,"delta":{"reasoning_content":"late"},"finish_reason":"stop"}]}` + "\n\n" +
			"data: [DONE]\n\n",
	)
	got, err := Stream(wire.Chat, events, 4096, "route")
	if err != nil || got.ReasoningText != "late" {
		t.Fatalf("completion=%+v err=%v", got, err)
	}
}

func TestChatStreamDoneWithoutFinishReason(t *testing.T) {
	t.Parallel()
	events := strings.NewReader(`data: {"choices":[{"index":0,"delta":{"content":"ok"}}]}` + "\n\ndata: [DONE]\n\n")
	got, err := Stream(wire.Chat, events, 4096, "route")
	if err != nil || got.OutputText != "ok" {
		t.Fatalf("completion=%+v err=%v", got, err)
	}
}

func TestDecodeResponseCollectsReasoningContent(t *testing.T) {
	t.Parallel()
	body := []byte(`{"id":"resp-1","object":"response","status":"completed","model":"upstream","output":[{"type":"reasoning","content":[{"type":"reasoning_text","text":"step one"},{"type":"output_text","text":"ignored"},{"type":"reasoning_text","text":" and two"}]},{"type":"message","content":[{"type":"output_text","text":"answer"}]}],"usage":{"input_tokens":1,"output_tokens":2,"total_tokens":3}}`)
	completion, err := DecodeResponse(body, "route")
	if err != nil {
		t.Fatal(err)
	}
	if completion.ReasoningText != "step one and two" || completion.OutputText != "answer" {
		t.Fatalf("reasoning=%q output=%q", completion.ReasoningText, completion.OutputText)
	}
}

func TestTolerantUpstreamResponseAndStreamQuirks(t *testing.T) {
	t.Parallel()
	chatBody := []byte(`{"id":"c1","object":"chat.completion.v2","model":"m","choices":[{"message":{"role":"model","content":[{"type":"text","text":"hel"},{"type":"text","text":"lo"}]}}]}`)
	chatComp, err := DecodeChat(chatBody, "route", wire.Chat)
	if err != nil || !strings.Contains(string(chatComp.Body), `"index":0`) || chatComp.OutputText != "hello" || chatComp.FinishReason != "stop" {
		t.Fatalf("array content / omitted finish_reason: %+v %v", chatComp, err)
	}

	streamBody := strings.Join([]string{
		`data: {"id":"c1","prompt_filter_results":[{"prompt_index":0}]}`,
		`data: {"id":"c1","object":"custom.chunk","model":"m","choices":[{"index":0,"delta":{"role":"assistant","content":"ok"},"finish_reason":"stop"}]}`,
		`data: {"id":"c1","choices":[{"index":0,"delta":{"content":"","tool_calls":[]},"finish_reason":null}]}`,
		`data: {"id":"c1","usage":{"prompt_tokens":4,"completion_tokens":2,"total_tokens":99}}`,
		"",
	}, "\n\n")
	var emitted strings.Builder
	streamComp, err := StreamMetadataEvents(wire.Chat, wire.Chat, strings.NewReader(streamBody), 4096, "route", true, func(b []byte) error {
		emitted.Write(b)
		return nil
	}, nil)
	if err != nil || streamComp.Usage == nil || streamComp.Usage.TotalTokens != 99 || !strings.Contains(emitted.String(), "data: [DONE]") {
		t.Fatalf("tolerant chat stream: %+v err=%v out=%s", streamComp, err, emitted.String())
	}

	for _, status := range []string{"cancelled", "partially_completed"} {
		respComp, err := DecodeResponse([]byte(`{"id":"r1","status":"`+status+`","output":[]}`), "route")
		if err != nil || respComp.FinishReason != status {
			t.Fatalf("status %s: %+v %v", status, respComp, err)
		}
	}
}
