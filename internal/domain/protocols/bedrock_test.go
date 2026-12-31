package protocols

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/aws/smithy-go/eventstream"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
)

func TestBedrockImageFormatsAndRefusals(t *testing.T) {
	for _, format := range []string{"png", "jpeg", "gif", "webp"} {
		t.Run(format, func(t *testing.T) {
			part := Part{Kind: PartImage, MIME: "image/" + format, Data: "aW1hZ2U="}
			body, err := encodeBedrock(&Generation{Messages: []Message{{Role: "user", Parts: []Part{part}}}}, "model", "generation")
			if err != nil || !bytes.Contains(raw(body), []byte(fmt.Sprintf(`"format":%q`, format))) {
				t.Fatalf("image format lost: %s %v", raw(body), err)
			}
		})
	}
	for _, tc := range []struct {
		name, role, mime, url, data, detail string
	}{
		{"remote URL", "user", "image/png", "https://example.com/image.png", "", ""},
		{"invalid MIME", "user", "image/", "", "aW1hZ2U=", ""},
		{"unsupported svg MIME", "user", "image/svg+xml", "", "aW1hZ2U=", ""},
		{"invalid base64", "user", "image/png", "", "invalid!", ""},
		{"system image", "system", "image/png", "", "aW1hZ2U=", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			message := Message{Role: tc.role, Parts: []Part{{Kind: PartText, Text: "result"}, {Kind: PartImage, MIME: tc.mime, URL: tc.url, Data: tc.data, Detail: tc.detail}}}
			for _, operation := range []string{"generation", "token_count"} {
				if _, err := encodeBedrock(&Generation{Messages: []Message{message}}, "model", operation); err == nil {
					t.Errorf("%s accepted unsupported %s", operation, tc.name)
				}
			}
		})
	}
}

func TestObserveBedrockEventNonEventFrames(t *testing.T) {
	t.Parallel()

	t.Run("error with empty payload", func(t *testing.T) {
		t.Parallel()
		msg := eventstream.Message{}
		msg.Headers.Set(":message-type", eventstream.StringValue("error"))
		msg.Headers.Set(":error-code", eventstream.StringValue("InternalFailure"))
		msg.Headers.Set(":error-message", eventstream.StringValue("upstream error"))
		obs, err := ObserveBedrockEvent(&msg, 4096)
		if err != nil {
			t.Fatalf("ObserveBedrockEvent returned error for empty-payload error frame: %v", err)
		}
		if !obs.Failed || obs.Source.Valid() {
			t.Fatalf("expected Failed=true and invalid Source, got %+v", obs)
		}
	})

	t.Run("error with JSON payload", func(t *testing.T) {
		t.Parallel()
		msg := eventstream.Message{Payload: []byte(`{"message":"rate limit"}`)}
		msg.Headers.Set(":message-type", eventstream.StringValue("error"))
		msg.Headers.Set(":error-code", eventstream.StringValue("ThrottlingException"))
		obs, err := ObserveBedrockEvent(&msg, 4096)
		if err != nil {
			t.Fatalf("ObserveBedrockEvent returned error for JSON error frame: %v", err)
		}
		if !obs.Failed || !obs.Source.Valid() {
			t.Fatalf("expected Failed=true and valid Source, got %+v", obs)
		}
	})

	t.Run("exception with malformed non-empty payload", func(t *testing.T) {
		t.Parallel()
		msg := eventstream.Message{Payload: []byte(`{not-json`)}
		msg.Headers.Set(":message-type", eventstream.StringValue("exception"))
		msg.Headers.Set(":exception-type", eventstream.StringValue("internalServerException"))
		if _, err := ObserveBedrockEvent(&msg, 4096); err == nil {
			t.Fatal("expected protocol error for malformed non-empty exception payload")
		}
	})
}

func bedrockChunkMessage(t *testing.T, nativeJSON string) eventstream.Message {
	t.Helper()
	payload, err := json.Marshal(map[string][]byte{"bytes": []byte(nativeJSON)})
	if err != nil {
		t.Fatalf("marshal chunk envelope: %v", err)
	}
	msg := eventstream.Message{Payload: payload}
	msg.Headers.Set(":message-type", eventstream.StringValue("event"))
	msg.Headers.Set(":event-type", eventstream.StringValue("chunk"))
	return msg
}

func TestObserveBedrockEventInvocationMetricsAndGenericUsage(t *testing.T) {
	t.Parallel()

	t.Run("invocationMetrics with input and output marks terminal and authoritative", func(t *testing.T) {
		t.Parallel()
		msg := bedrockChunkMessage(t, `{"generation":"","stop_reason":"stop","amazon-bedrock-invocationMetrics":{"inputTokenCount":12,"outputTokenCount":8,"invocationLatency":150}}`)
		obs, err := ObserveBedrockEvent(&msg, 4096)
		if err != nil {
			t.Fatalf("ObserveBedrockEvent returned error: %v", err)
		}
		if !obs.Terminal {
			t.Fatalf("Terminal = false, want true")
		}
		if !obs.Usage.Authoritative || obs.Usage.Value == nil {
			t.Fatalf("Usage = %+v, want Authoritative=true and non-nil Value", obs.Usage)
		}
		if obs.Usage.Value.InputTokens != 12 || obs.Usage.Value.OutputTokens != 8 || obs.Usage.Value.TotalTokens != 20 {
			t.Fatalf("Usage.Value = %+v, want in=12 out=8 total=20", obs.Usage.Value)
		}
	})

	t.Run("invocationMetrics with input only marks terminal and non-authoritative", func(t *testing.T) {
		t.Parallel()
		msg := bedrockChunkMessage(t, `{"amazon-bedrock-invocationMetrics":{"inputTokenCount":5}}`)
		obs, err := ObserveBedrockEvent(&msg, 4096)
		if err != nil {
			t.Fatalf("ObserveBedrockEvent returned error: %v", err)
		}
		if !obs.Terminal || obs.Usage.Authoritative || obs.Usage.Value == nil || obs.Usage.Value.InputTokens != 5 {
			t.Fatalf("got Terminal=%v Usage=%+v", obs.Terminal, obs.Usage)
		}
	})

	t.Run("empty invocationMetrics does not mark terminal", func(t *testing.T) {
		t.Parallel()
		msg := bedrockChunkMessage(t, `{"generation":"hi","amazon-bedrock-invocationMetrics":{}}`)
		obs, err := ObserveBedrockEvent(&msg, 4096)
		if err != nil {
			t.Fatalf("ObserveBedrockEvent returned error: %v", err)
		}
		if obs.Terminal || obs.Usage.Value != nil {
			t.Fatalf("got Terminal=%v Usage=%+v, want false/nil", obs.Terminal, obs.Usage)
		}
	})

	t.Run("generic fallback usage without invocationMetrics", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name      string
			native    string
			wantIn    int64
			wantOut   int64
			wantTotal int64
		}{
			{
				name:      "Llama intermediate chunk with null prompt_token_count",
				native:    `{"generation":"Hi","prompt_token_count":null,"generation_token_count":2,"stop_reason":null}`,
				wantIn:    0,
				wantOut:   2,
				wantTotal: 2,
			},
			{
				name:      "Llama final chunk",
				native:    `{"generation":"","prompt_token_count":11,"generation_token_count":7,"stop_reason":"stop"}`,
				wantIn:    11,
				wantOut:   7,
				wantTotal: 18,
			},
			{
				name:      "Titan chunk with outputTextTokenCount",
				native:    `{"outputText":"hello","inputTextTokenCount":9,"outputTextTokenCount":4,"completionReason":"FINISH"}`,
				wantIn:    9,
				wantOut:   4,
				wantTotal: 13,
			},
			{
				name:      "Titan chunk with totalOutputTextTokenCount",
				native:    `{"outputText":"hello","inputTextTokenCount":9,"totalOutputTextTokenCount":6,"completionReason":"FINISH"}`,
				wantIn:    9,
				wantOut:   6,
				wantTotal: 15,
			},
			{
				name:      "Nova metadata usage",
				native:    `{"metadata":{"usage":{"inputTokens":15,"outputTokens":10,"totalTokens":25}}}`,
				wantIn:    15,
				wantOut:   10,
				wantTotal: 25,
			},
			{
				name:      "generic prompt_tokens and completion_tokens",
				native:    `{"usage":{"prompt_tokens":6,"completion_tokens":4,"total_tokens":10}}`,
				wantIn:    6,
				wantOut:   4,
				wantTotal: 10,
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				msg := bedrockChunkMessage(t, tc.native)
				obs, err := ObserveBedrockEvent(&msg, 4096)
				if err != nil {
					t.Fatalf("ObserveBedrockEvent returned error: %v", err)
				}
				if obs.Terminal || obs.Usage.Authoritative {
					t.Fatalf("got Terminal=%v Authoritative=%v, want false/false", obs.Terminal, obs.Usage.Authoritative)
				}
				if obs.Usage.Value == nil || obs.Usage.Value.InputTokens != tc.wantIn || obs.Usage.Value.OutputTokens != tc.wantOut || obs.Usage.Value.TotalTokens != tc.wantTotal {
					t.Fatalf("Usage.Value = %+v, want in=%d out=%d total=%d", obs.Usage.Value, tc.wantIn, tc.wantOut, tc.wantTotal)
				}
			})
		}
	})

	t.Run("Converse messageStop and metadata unchanged", func(t *testing.T) {
		t.Parallel()
		stopMsg := eventstream.Message{Payload: []byte(`{"stopReason":"end_turn"}`)}
		stopMsg.Headers.Set(":message-type", eventstream.StringValue("event"))
		stopMsg.Headers.Set(":event-type", eventstream.StringValue("messageStop"))
		stopObs, err := ObserveBedrockEvent(&stopMsg, 4096)
		if err != nil || !stopObs.Terminal {
			t.Fatalf("messageStop obs=%+v err=%v", stopObs, err)
		}

		metaMsg := eventstream.Message{Payload: []byte(`{"usage":{"inputTokens":5,"outputTokens":3,"totalTokens":8}}`)}
		metaMsg.Headers.Set(":message-type", eventstream.StringValue("event"))
		metaMsg.Headers.Set(":event-type", eventstream.StringValue("metadata"))
		metaObs, err := ObserveBedrockEvent(&metaMsg, 4096)
		if err != nil || metaObs.Terminal || !metaObs.Usage.Authoritative || metaObs.Usage.Value == nil || metaObs.Usage.Value.TotalTokens != 8 {
			t.Fatalf("metadata obs=%+v err=%v", metaObs, err)
		}
	})
}

func encodeTestBedrockFrame(t *testing.T, headers map[string]string, payload []byte) []byte {
	t.Helper()
	msg := eventstream.Message{Payload: payload}
	for k, v := range headers {
		msg.Headers.Set(k, eventstream.StringValue(v))
	}
	var buf bytes.Buffer
	if err := eventstream.NewEncoder().Encode(&buf, msg); err != nil {
		t.Fatalf("encode frame: %v", err)
	}
	return buf.Bytes()
}

func TestStreamBedrockEventsErrorAndExceptionFrames(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name        string
		headers     map[string]string
		payload     []byte
		wantCode    string
		wantMessage string
	}{
		{
			name: "error frame with header code and message and empty payload",
			headers: map[string]string{
				":message-type":  "error",
				":error-code":    "InternalFailure",
				":error-message": "service unavailable",
			},
			wantCode:    "InternalFailure",
			wantMessage: "service unavailable",
		},
		{
			name: "error frame with JSON message payload",
			headers: map[string]string{
				":message-type": "error",
				":error-code":   "ValidationException",
			},
			payload:     []byte(`{"message":"invalid input"}`),
			wantCode:    "ValidationException",
			wantMessage: "invalid input",
		},
		{
			name: "error frame with empty payload and no error message falls back",
			headers: map[string]string{
				":message-type": "error",
				":error-code":   "UnknownError",
			},
			wantCode:    "UnknownError",
			wantMessage: "Bedrock stream failed",
		},
		{
			name: "exception frame with lowercase JSON message",
			headers: map[string]string{
				":message-type":   "exception",
				":exception-type": "throttlingException",
			},
			payload:     []byte(`{"message":"too many requests"}`),
			wantCode:    "throttlingException",
			wantMessage: "too many requests",
		},
		{
			name: "exception frame with capitalized JSON Message",
			headers: map[string]string{
				":message-type":   "exception",
				":exception-type": "modelStreamErrorException",
			},
			payload:     []byte(`{"Message":"model failed mid-stream"}`),
			wantCode:    "modelStreamErrorException",
			wantMessage: "model failed mid-stream",
		},
		{
			name: "exception frame with malformed JSON payload falls back without panicking",
			headers: map[string]string{
				":message-type":   "exception",
				":exception-type": "internalServerException",
			},
			payload:     []byte(`not valid json`),
			wantCode:    "internalServerException",
			wantMessage: "Bedrock stream failed",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			frame := encodeTestBedrockFrame(t, tc.headers, tc.payload)
			_, err := streamBedrockEvents(bytes.NewReader(frame), 4096, "fixture-model", func([]byte) error { return nil }, nil, nil, false)
			var upstreamErr *wire.UpstreamError
			if !errors.As(err, &upstreamErr) {
				t.Fatalf("expected *wire.UpstreamError, got %T (%v)", err, err)
			}
			if upstreamErr.Code != tc.wantCode || upstreamErr.Message != tc.wantMessage {
				t.Fatalf("got UpstreamError{Code: %q, Message: %q}, want {Code: %q, Message: %q}", upstreamErr.Code, upstreamErr.Message, tc.wantCode, tc.wantMessage)
			}
		})
	}
}

// AWS Bedrock Converse ToolName pattern ^[a-zA-Z0-9_-]{1,64}$ across
// ToolSpecification.name, SpecificToolChoice.name, and ToolUseBlock.name:
// https://docs.aws.amazon.com/bedrock/latest/APIReference/API_runtime_ContentBlock.html (checked 2026-12-02)
func TestBedrockToolNameValidation(t *testing.T) {
	t.Parallel()

	assertUnsupportedParam := func(t *testing.T, err error, wantParam string) {
		t.Helper()
		var reqErr *wire.RequestError
		if !errors.As(err, &reqErr) {
			t.Fatalf("expected *wire.RequestError, got %T (%v)", err, err)
		}
		if reqErr.Code != "unsupported_parameter" || reqErr.Param != wantParam {
			t.Fatalf("got RequestError{Code: %q, Param: %q}, want {Code: %q, Param: %q}", reqErr.Code, reqErr.Param, "unsupported_parameter", wantParam)
		}
	}

	namedToolChoice := func(name string) json.RawMessage {
		return raw(map[string]any{
			"type":     "function",
			"function": map[string]any{"name": name},
		})
	}

	valid64 := strings.Repeat("a", 64)
	invalid65 := strings.Repeat("a", 65)

	validNames := []struct {
		label string
		name  string
	}{
		{"1-char", "a"},
		{"64-char", valid64},
		{"alphanumeric underscore hyphen", "Tool_Name-09"},
	}

	for _, tc := range validNames {
		t.Run("valid/"+tc.label, func(t *testing.T) {
			t.Parallel()
			gen := &Generation{
				Messages: []Message{
					{Role: "user", Parts: []Part{{Kind: PartText, Text: "run tool"}}},
					{Role: "assistant", Calls: []wire.ToolCall{{ID: "call_1", Name: tc.name, Arguments: `{"k":"v"}`}}},
					{Role: "tool", ToolID: "call_1", Parts: []Part{{Kind: PartText, Text: "ok"}}},
				},
				Tools:      []Tool{{Name: tc.name, Description: "test tool"}},
				Parameters: Object{"tool_choice": namedToolChoice(tc.name)},
			}
			body, err := encodeBedrock(gen, "model", "generation")
			if err != nil {
				t.Fatalf("encodeBedrock rejected valid tool name %q: %v", tc.name, err)
			}
			encoded := raw(body)
			wantField := []byte(fmt.Sprintf(`"name":%q`, tc.name))
			if bytes.Count(encoded, wantField) != 3 {
				t.Fatalf("expected %q in toolSpec, toolChoice, and toolUse (3 times), got %d in %s", wantField, bytes.Count(encoded, wantField), encoded)
			}
		})
	}

	invalidNames := []struct {
		label string
		name  string
	}{
		{"empty", ""},
		{"dot", "ns.tool"},
		{"colon", "ns:tool"},
		{"space", "my tool"},
		{"non-ASCII latin", "café"},
		{"non-ASCII multi-byte", "ツール"},
		{"65-char", invalid65},
	}

	for _, tc := range invalidNames {
		t.Run("toolSpec/"+tc.label, func(t *testing.T) {
			t.Parallel()
			gen := &Generation{
				Messages: []Message{{Role: "user", Parts: []Part{{Kind: PartText, Text: "hi"}}}},
				Tools:    []Tool{{Name: tc.name}},
			}
			for _, op := range []string{"generation", "token_count"} {
				_, err := encodeBedrock(gen, "model", op)
				assertUnsupportedParam(t, err, "tool name")
			}
		})

		t.Run("toolChoice/"+tc.label, func(t *testing.T) {
			t.Parallel()
			gen := &Generation{
				Messages:   []Message{{Role: "user", Parts: []Part{{Kind: PartText, Text: "hi"}}}},
				Tools:      []Tool{{Name: "valid_tool"}},
				Parameters: Object{"tool_choice": namedToolChoice(tc.name)},
			}
			_, err := encodeBedrock(gen, "model", "generation")
			assertUnsupportedParam(t, err, "tool name")
		})

		t.Run("toolUse/"+tc.label, func(t *testing.T) {
			t.Parallel()
			gen := &Generation{
				Messages: []Message{
					{Role: "user", Parts: []Part{{Kind: PartText, Text: "hi"}}},
					{Role: "assistant", Calls: []wire.ToolCall{{ID: "call_1", Name: tc.name, Arguments: `{}`}}},
				},
			}
			_, err := encodeBedrock(gen, "model", "generation")
			assertUnsupportedParam(t, err, "tool name")
		})
	}

	t.Run("duplicate tool names refused", func(t *testing.T) {
		t.Parallel()
		gen := &Generation{
			Messages: []Message{{Role: "user", Parts: []Part{{Kind: PartText, Text: "hi"}}}},
			Tools:    []Tool{{Name: "lookup"}, {Name: "lookup"}},
		}
		_, err := encodeBedrock(gen, "model", "generation")
		assertUnsupportedParam(t, err, "tool name")
	})

	t.Run("valid unknown named toolChoice refused", func(t *testing.T) {
		t.Parallel()
		gen := &Generation{
			Messages:   []Message{{Role: "user", Parts: []Part{{Kind: PartText, Text: "hi"}}}},
			Tools:      []Tool{{Name: "lookup"}},
			Parameters: Object{"tool_choice": namedToolChoice("other_tool")},
		}
		_, err := encodeBedrock(gen, "model", "generation")
		assertUnsupportedParam(t, err, "unknown named tool")
	})
}
