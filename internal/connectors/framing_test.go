package connectors_test

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"hash/crc32"
	"io"
	"reflect"
	"strings"
	"testing"

	"github.com/aws/smithy-go/eventstream"

	"github.com/tyk-swe/olp/internal/connectors"
	"github.com/tyk-swe/olp/internal/domain/protocols"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/platform/upstream"
)

func TestWrapRequestVertexGoogleUnwrapsCountTokens(t *testing.T) {
	t.Parallel()

	wrapped := []byte(`{"generateContentRequest":{"model":"models/gemini-2.5-flash","contents":[{"role":"user","parts":[{"text":"hello"}]}],"systemInstruction":{"parts":[{"text":"be concise"}]},"tools":[{"functionDeclarations":[{"name":"lookup"}]}],"toolConfig":{"functionCallingConfig":{"mode":"AUTO"}}}}`)
	wrappedNoModel := []byte(`{"generateContentRequest":{"contents":[{"role":"user","parts":[{"text":"hello"}]}]}}`)
	topLevel := []byte(`{"contents":[{"role":"user","parts":[{"text":"hello"}]}]}`)

	vertexGemini := connectors.Config{
		Kind:            connectors.KindVertexAI,
		ProfileID:       "vertex-gemini",
		ProfileRevision: connectors.ProfileRevision,
	}
	vertexDefault := connectors.Config{
		Kind: connectors.KindVertexAI,
	}

	for _, tc := range []struct {
		name string
		cfg  connectors.Config
		body []byte
		want map[string]any
	}{
		{
			name: "vertex-gemini unwraps generateContentRequest and strips model",
			cfg:  vertexGemini,
			body: wrapped,
			want: map[string]any{
				"contents":          []any{map[string]any{"role": "user", "parts": []any{map[string]any{"text": "hello"}}}},
				"systemInstruction": map[string]any{"parts": []any{map[string]any{"text": "be concise"}}},
				"tools":             []any{map[string]any{"functionDeclarations": []any{map[string]any{"name": "lookup"}}}},
				"toolConfig":        map[string]any{"functionCallingConfig": map[string]any{"mode": "AUTO"}},
			},
		},
		{
			name: "default KindVertexAI resolves vertex-google and unwraps",
			cfg:  vertexDefault,
			body: wrapped,
			want: map[string]any{
				"contents":          []any{map[string]any{"role": "user", "parts": []any{map[string]any{"text": "hello"}}}},
				"systemInstruction": map[string]any{"parts": []any{map[string]any{"text": "be concise"}}},
				"tools":             []any{map[string]any{"functionDeclarations": []any{map[string]any{"name": "lookup"}}}},
				"toolConfig":        map[string]any{"functionCallingConfig": map[string]any{"mode": "AUTO"}},
			},
		},
		{
			name: "vertex-gemini unwraps generateContentRequest without model",
			cfg:  vertexGemini,
			body: wrappedNoModel,
			want: map[string]any{
				"contents": []any{map[string]any{"role": "user", "parts": []any{map[string]any{"text": "hello"}}}},
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := tc.cfg.WrapRequest(tc.body, "gemini-2.5-flash")
			var decoded map[string]any
			if err := json.Unmarshal(got, &decoded); err != nil {
				t.Fatalf("unmarshal wrapped body: %v (%s)", err, got)
			}
			if _, hasWrapper := decoded["generateContentRequest"]; hasWrapper {
				t.Fatalf("expected generateContentRequest to be unwrapped, got %s", got)
			}
			if _, hasModel := decoded["model"]; hasModel {
				t.Fatalf("expected model to be stripped, got %s", got)
			}
			if !reflect.DeepEqual(decoded, tc.want) {
				t.Fatalf("WrapRequest() = %#v, want %#v", decoded, tc.want)
			}
		})
	}

	unchangedCases := []struct {
		name string
		cfg  connectors.Config
		body []byte
	}{
		{
			name: "vertex-gemini leaves top-level contents unchanged",
			cfg:  vertexGemini,
			body: topLevel,
		},
		{
			name: "vertex-gemini leaves non-object generateContentRequest null unchanged",
			cfg:  vertexGemini,
			body: []byte(`{"generateContentRequest":null}`),
		},
		{
			name: "vertex-gemini leaves non-object generateContentRequest string unchanged",
			cfg:  vertexGemini,
			body: []byte(`{"generateContentRequest":"not-an-object"}`),
		},
		{
			name: "vertex-gemini leaves non-object generateContentRequest array unchanged",
			cfg:  vertexGemini,
			body: []byte(`{"generateContentRequest":[]}`),
		},
		{
			name: "vertex-gemini leaves invalid JSON unchanged",
			cfg:  vertexGemini,
			body: []byte(`{invalid`),
		},
		{
			name: "vertex-anthropic leaves body untouched",
			cfg: connectors.Config{
				Kind:            connectors.KindVertexAI,
				ProfileID:       "vertex-anthropic",
				ProfileRevision: connectors.ProfileRevision,
			},
			body: wrapped,
		},
		{
			name: "vertex-openai leaves body untouched",
			cfg: connectors.Config{
				Kind:            connectors.KindVertexAI,
				ProfileID:       "vertex-openai",
				ProfileRevision: connectors.ProfileRevision,
			},
			body: wrapped,
		},
		{
			name: "direct KindGemini leaves generateContentRequest wrapped",
			cfg: connectors.Config{
				Kind:            connectors.KindGemini,
				ProfileID:       "gemini-generation",
				ProfileRevision: connectors.ProfileRevision,
			},
			body: wrapped,
		},
	}

	for _, tc := range unchangedCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := tc.cfg.WrapRequest(tc.body, "gemini-2.5-flash")
			if !bytes.Equal(got, tc.body) {
				t.Fatalf("WrapRequest() = %s, want unchanged %s", got, tc.body)
			}
		})
	}
}

func bedrockAnthropicInvokeConfig() connectors.Config {
	return connectors.Config{
		Kind:            connectors.KindBedrock,
		ProfileID:       "bedrock-anthropic-invoke",
		ProfileRevision: connectors.ProfileRevision,
	}
}

func encodeBedrockEventStreamFrame(t *testing.T, headers map[string]string, payload []byte) []byte {
	t.Helper()
	msg := eventstream.Message{Payload: payload}
	for k, v := range headers {
		msg.Headers.Set(k, eventstream.StringValue(v))
	}
	var buf bytes.Buffer
	if err := eventstream.NewEncoder().Encode(&buf, msg); err != nil {
		t.Fatalf("encode eventstream frame: %v", err)
	}
	return buf.Bytes()
}

func encodeBedrockChunkFrame(t *testing.T, nativeJSON string) []byte {
	t.Helper()
	envelope, err := json.Marshal(struct {
		Bytes string `json:"bytes"`
	}{
		Bytes: base64.StdEncoding.EncodeToString([]byte(nativeJSON)),
	})
	if err != nil {
		t.Fatalf("marshal chunk envelope: %v", err)
	}
	return encodeBedrockEventStreamFrame(t, map[string]string{
		":message-type": "event",
		":event-type":   "chunk",
		":content-type": "application/json",
	}, envelope)
}

func encodeRawBedrockFrame(headerBytes, payload []byte) []byte {
	total := uint32(12 + len(headerBytes) + len(payload) + 4)
	frame := make([]byte, total)
	binary.BigEndian.PutUint32(frame[0:4], total)
	binary.BigEndian.PutUint32(frame[4:8], uint32(len(headerBytes)))
	binary.BigEndian.PutUint32(frame[8:12], crc32.ChecksumIEEE(frame[0:8]))
	copy(frame[12:], headerBytes)
	copy(frame[12+len(headerBytes):], payload)
	binary.BigEndian.PutUint32(frame[total-4:], crc32.ChecksumIEEE(frame[:total-4]))
	return frame
}

func encodeBedrockStringHeader(name, value string) []byte {
	var buf bytes.Buffer
	buf.WriteByte(byte(len(name)))
	buf.WriteString(name)
	buf.WriteByte(7)
	var length [2]byte
	binary.BigEndian.PutUint16(length[:], uint16(len(value)))
	buf.Write(length[:])
	buf.WriteString(value)
	return buf.Bytes()
}

func TestAnthropicInvokeStreamPayloadMultiFrame(t *testing.T) {
	t.Parallel()

	var raw bytes.Buffer
	raw.Write(encodeBedrockChunkFrame(t, `{"type":"message_start","message":{"id":"msg_1","type":"message","role":"assistant","content":[],"model":"claude-3-5-sonnet","stop_reason":null,"stop_sequence":null,"usage":{"input_tokens":5,"output_tokens":0}}}`))
	raw.Write(encodeBedrockChunkFrame(t, `{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`))
	raw.Write(encodeBedrockChunkFrame(t, `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"hi"}}`))
	raw.Write(encodeBedrockChunkFrame(t, `{"type":"content_block_stop","index":0}`))
	raw.Write(encodeBedrockChunkFrame(t, `{"type":"message_delta","delta":{"stop_reason":"end_turn","stop_sequence":null},"usage":{"output_tokens":1}}`))
	raw.Write(encodeBedrockChunkFrame(t, `{"type":"message_stop"}`))

	reader := bedrockAnthropicInvokeConfig().StreamPayload(bytes.NewReader(raw.Bytes()), 4096)
	var emitted int
	completion, err := protocols.Stream(wire.Anthropic, wire.Anthropic, reader, 4096, "fixture-model", func([]byte) error {
		emitted++
		return nil
	})
	if err != nil {
		t.Fatalf("protocols.Stream returned error: %v", err)
	}
	if emitted == 0 || completion == nil || completion.FinishReason != "stop" {
		t.Fatalf("unexpected completion: emitted=%d completion=%+v", emitted, completion)
	}
}

func TestAnthropicInvokeStreamPayloadExceptionAndErrorFrames(t *testing.T) {
	t.Parallel()

	classifier := upstream.Classifier{}
	cases := []struct {
		name        string
		headers     map[string]string
		payload     []byte
		wantCode    string
		wantMessage string
		wantClass   upstream.Class
	}{
		{
			name: "throttlingException classifies as RateLimit",
			headers: map[string]string{
				":message-type":   "exception",
				":exception-type": "throttlingException",
			},
			payload:     []byte(`{"message":"too many requests"}`),
			wantCode:    "throttlingException",
			wantMessage: "too many requests",
			wantClass:   upstream.RateLimit,
		},
		{
			name: "validationException classifies as ClientError",
			headers: map[string]string{
				":message-type":   "exception",
				":exception-type": "validationException",
			},
			payload:     []byte(`{"message":"invalid request payload"}`),
			wantCode:    "validationException",
			wantMessage: "invalid request payload",
			wantClass:   upstream.ClientError,
		},
		{
			name: "modelTimeoutException classifies as Timeout",
			headers: map[string]string{
				":message-type":   "exception",
				":exception-type": "modelTimeoutException",
			},
			payload:     []byte(`{"Message":"model timed out"}`),
			wantCode:    "modelTimeoutException",
			wantMessage: "model timed out",
			wantClass:   upstream.Timeout,
		},
		{
			name: "modelStreamErrorException preserves code and message",
			headers: map[string]string{
				":message-type":   "exception",
				":exception-type": "modelStreamErrorException",
			},
			payload:     []byte(`{"message":"stream failed"}`),
			wantCode:    "modelStreamErrorException",
			wantMessage: "stream failed",
			wantClass:   upstream.ServerError,
		},
		{
			name: "internalServerException falls back when payload is empty",
			headers: map[string]string{
				":message-type":   "exception",
				":exception-type": "internalServerException",
			},
			wantCode:    "internalServerException",
			wantMessage: "Bedrock stream failed",
			wantClass:   upstream.ServerError,
		},
		{
			name: "error frame uses error-code and error-message",
			headers: map[string]string{
				":message-type":  "error",
				":error-code":    "InternalFailure",
				":error-message": "upstream unavailable",
			},
			wantCode:    "InternalFailure",
			wantMessage: "upstream unavailable",
			wantClass:   upstream.ServerError,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			frame := encodeBedrockEventStreamFrame(t, tc.headers, tc.payload)

			// Direct reader check
			reader := bedrockAnthropicInvokeConfig().StreamPayload(bytes.NewReader(frame), 4096)
			_, err := io.ReadAll(reader)
			upstreamErr, ok := errors.AsType[*wire.UpstreamError](err)
			if !ok {
				t.Fatalf("direct read: expected *wire.UpstreamError, got %T (%v)", err, err)
			}
			if upstreamErr.Code != tc.wantCode || upstreamErr.Message != tc.wantMessage {
				t.Fatalf("direct read: got {Code:%q, Message:%q}, want {Code:%q, Message:%q}", upstreamErr.Code, upstreamErr.Message, tc.wantCode, tc.wantMessage)
			}

			// End-to-end check through streamAnthropicEvents + streamError + upstream.Classifier
			var midStream bytes.Buffer
			midStream.Write(encodeBedrockChunkFrame(t, `{"type":"message_start","message":{"id":"msg_1","type":"message","role":"assistant","content":[],"model":"claude-3-5-sonnet","stop_reason":null,"stop_sequence":null,"usage":{"input_tokens":5,"output_tokens":0}}}`))
			midStream.Write(frame)

			streamReader := bedrockAnthropicInvokeConfig().StreamPayload(bytes.NewReader(midStream.Bytes()), 4096)
			_, streamErr := protocols.Stream(wire.Anthropic, wire.Anthropic, streamReader, 4096, "fixture-model", func([]byte) error { return nil })
			gotErr, ok := errors.AsType[*wire.UpstreamError](streamErr)
			if !ok {
				t.Fatalf("end-to-end stream: expected *wire.UpstreamError, got %T (%v)", streamErr, streamErr)
			}
			if gotErr.Code != tc.wantCode || gotErr.Message != tc.wantMessage {
				t.Fatalf("end-to-end stream: got {Code:%q, Message:%q}, want {Code:%q, Message:%q}", gotErr.Code, gotErr.Message, tc.wantCode, tc.wantMessage)
			}
			outcome := classifier.Classify(upstream.Evidence{Error: gotErr})
			if outcome.Class != tc.wantClass {
				t.Fatalf("classifier class = %q, want %q", outcome.Class, tc.wantClass)
			}
		})
	}
}

func TestAnthropicInvokeStreamPayloadTruncation(t *testing.T) {
	t.Parallel()

	chunk := encodeBedrockChunkFrame(t, `{"type":"ping"}`)
	cases := []struct {
		name string
		raw  []byte
	}{
		{name: "post-prelude truncation", raw: chunk[:12]},
		{name: "mid-prelude truncation", raw: chunk[:5]},
		{name: "mid-body truncation", raw: chunk[:len(chunk)-3]},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			reader := bedrockAnthropicInvokeConfig().StreamPayload(bytes.NewReader(tc.raw), 4096)
			_, err := io.ReadAll(reader)
			protoErr, ok := errors.AsType[*wire.ProtocolError](err)
			if !ok {
				t.Fatalf("direct read: expected *wire.ProtocolError, got %T (%v)", err, err)
			}
			if !protoErr.Truncated {
				t.Fatalf("direct read: expected Truncated=true, got %+v", protoErr)
			}

			streamReader := bedrockAnthropicInvokeConfig().StreamPayload(bytes.NewReader(tc.raw), 4096)
			_, streamErr := protocols.Stream(wire.Anthropic, wire.Anthropic, streamReader, 4096, "fixture-model", func([]byte) error { return nil })
			gotProto, ok := errors.AsType[*wire.ProtocolError](streamErr)
			if !ok || !gotProto.Truncated {
				t.Fatalf("end-to-end stream: expected truncated *wire.ProtocolError, got %T (%v)", streamErr, streamErr)
			}
		})
	}
}

func TestAnthropicInvokeStreamPayloadSizeLimits(t *testing.T) {
	t.Parallel()

	t.Run("oversized raw EventStream frame", func(t *testing.T) {
		t.Parallel()
		frame := encodeBedrockChunkFrame(t, `{"type":"ping"}`)
		limit := len(frame) - 1

		reader := bedrockAnthropicInvokeConfig().StreamPayload(bytes.NewReader(frame), limit)
		if _, err := io.ReadAll(reader); !errors.Is(err, wire.ErrEventTooLarge) {
			t.Fatalf("direct read: expected wire.ErrEventTooLarge, got %v", err)
		}

		streamReader := bedrockAnthropicInvokeConfig().StreamPayload(bytes.NewReader(frame), limit)
		if _, err := protocols.Stream(wire.Anthropic, wire.Anthropic, streamReader, limit, "fixture-model", func([]byte) error { return nil }); !errors.Is(err, wire.ErrEventTooLarge) {
			t.Fatalf("end-to-end stream: expected wire.ErrEventTooLarge, got %v", err)
		}
	})

	t.Run("oversized unwrapped SSE frame", func(t *testing.T) {
		t.Parallel()
		// A long event type (<= 128 bytes) makes the SSE frame ("event: <type>\ndata: <json>\n\n")
		// slightly larger than the raw EventStream frame when headers are minimal.
		longType := strings.Repeat("a", 120)
		nativeJSON := `{"type":"` + longType + `"}`
		envelope, err := json.Marshal(struct {
			Bytes string `json:"bytes"`
		}{
			Bytes: base64.StdEncoding.EncodeToString([]byte(nativeJSON)),
		})
		if err != nil {
			t.Fatalf("marshal envelope: %v", err)
		}
		frame := encodeBedrockEventStreamFrame(t, map[string]string{
			":message-type": "event",
			":event-type":   "chunk",
		}, envelope)
		sseLen := len("event: " + longType + "\ndata: " + nativeJSON + "\n\n")
		if len(frame) >= sseLen {
			t.Fatalf("test setup invalid: raw frame (%d) must be smaller than SSE frame (%d)", len(frame), sseLen)
		}
		limit := len(frame)

		reader := bedrockAnthropicInvokeConfig().StreamPayload(bytes.NewReader(frame), limit)
		if _, err := io.ReadAll(reader); !errors.Is(err, wire.ErrEventTooLarge) {
			t.Fatalf("direct read: expected wire.ErrEventTooLarge, got %v", err)
		}

		streamReader := bedrockAnthropicInvokeConfig().StreamPayload(bytes.NewReader(frame), limit)
		if _, err := protocols.Stream(wire.Anthropic, wire.Anthropic, streamReader, limit, "fixture-model", func([]byte) error { return nil }); !errors.Is(err, wire.ErrEventTooLarge) {
			t.Fatalf("end-to-end stream: expected wire.ErrEventTooLarge, got %v", err)
		}
	})

	for _, limit := range []int{0, -1} {
		t.Run("non-positive limit", func(t *testing.T) {
			t.Parallel()
			frame := encodeBedrockChunkFrame(t, `{"type":"ping"}`)
			reader := bedrockAnthropicInvokeConfig().StreamPayload(bytes.NewReader(frame), limit)
			if _, err := io.ReadAll(reader); !errors.Is(err, wire.ErrEventTooLarge) {
				t.Fatalf("limit=%d: expected wire.ErrEventTooLarge, got %v", limit, err)
			}
		})
	}
}

func TestAnthropicInvokeStreamPayloadProtocolErrors(t *testing.T) {
	t.Parallel()

	var dupHeaders bytes.Buffer
	dupHeaders.Write(encodeBedrockStringHeader(":message-type", "event"))
	dupHeaders.Write(encodeBedrockStringHeader(":message-type", "exception"))

	cases := []struct {
		name string
		raw  []byte
	}{
		{
			name: "unexpected event-type",
			raw: encodeBedrockEventStreamFrame(t, map[string]string{
				":message-type": "event",
				":event-type":   "metadata",
			}, []byte(`{}`)),
		},
		{
			name: "malformed chunk envelope JSON",
			raw: encodeBedrockEventStreamFrame(t, map[string]string{
				":message-type": "event",
				":event-type":   "chunk",
			}, []byte(`{bad-json`)),
		},
		{
			name: "empty chunk bytes field",
			raw: encodeBedrockEventStreamFrame(t, map[string]string{
				":message-type": "event",
				":event-type":   "chunk",
			}, []byte(`{"bytes":""}`)),
		},
		{
			name: "invalid base64 chunk payload",
			raw: encodeBedrockEventStreamFrame(t, map[string]string{
				":message-type": "event",
				":event-type":   "chunk",
			}, []byte(`{"bytes":"!!!not-base64!!!"}`)),
		},
		{
			name: "native event missing type",
			raw:  encodeBedrockChunkFrame(t, `{"hello":"world"}`),
		},
		{
			name: "native event invalid JSON",
			raw:  encodeBedrockChunkFrame(t, `{not-json`),
		},
		{
			name: "duplicate pseudo-header rejected before SDK decoding",
			raw:  encodeRawBedrockFrame(dupHeaders.Bytes(), []byte(`{}`)),
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			reader := bedrockAnthropicInvokeConfig().StreamPayload(bytes.NewReader(tc.raw), 4096)
			_, err := io.ReadAll(reader)
			if _, ok := errors.AsType[*wire.ProtocolError](err); !ok {
				t.Fatalf("expected *wire.ProtocolError, got %T (%v)", err, err)
			}
		})
	}
}
