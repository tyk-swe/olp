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
