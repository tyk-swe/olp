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

func encodeBedrockEventFrame(t *testing.T, headers map[string]string, payload []byte) []byte {
	t.Helper()
	msg := eventstream.Message{Payload: payload}
	for k, v := range headers {
		msg.Headers.Set(k, eventstream.StringValue(v))
	}
	var buf bytes.Buffer
	if err := eventstream.NewEncoder().Encode(&buf, msg); err != nil {
		t.Fatalf("encode EventStream frame: %v", err)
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
	return encodeBedrockEventFrame(t, map[string]string{
		":message-type": "event",
		":event-type":   "chunk",
		":content-type": "application/json",
	}, envelope)
}

func encodeRawDuplicateHeaderFrame(t *testing.T) []byte {
	t.Helper()
	var hdr bytes.Buffer
	writeStrHeader := func(name, val string) {
		hdr.WriteByte(byte(len(name)))
		hdr.WriteString(name)
		hdr.WriteByte(7)
		var l [2]byte
		binary.BigEndian.PutUint16(l[:], uint16(len(val)))
		hdr.Write(l[:])
		hdr.WriteString(val)
	}
	writeStrHeader(":message-type", "event")
	writeStrHeader(":message-type", "exception")
	payload := []byte(`{"bytes":"e30="}`)
	totalLen := uint32(12 + hdr.Len() + len(payload) + 4)
	var frame bytes.Buffer
	var prelude [8]byte
	binary.BigEndian.PutUint32(prelude[0:4], totalLen)
	binary.BigEndian.PutUint32(prelude[4:8], uint32(hdr.Len()))
	frame.Write(prelude[:])
	var crcBuf [4]byte
	binary.BigEndian.PutUint32(crcBuf[:], crc32.ChecksumIEEE(prelude[:]))
	frame.Write(crcBuf[:])
	frame.Write(hdr.Bytes())
	frame.Write(payload)
	binary.BigEndian.PutUint32(crcBuf[:], crc32.ChecksumIEEE(frame.Bytes()))
	frame.Write(crcBuf[:])
	return frame.Bytes()
}

func TestAnthropicInvokeReaderValidMultiFrameStream(t *testing.T) {
	t.Parallel()

	var stream bytes.Buffer
	stream.Write(encodeBedrockChunkFrame(t, `{"type":"message_start","message":{"id":"msg_1","type":"message","role":"assistant","model":"claude-3-5-sonnet","content":[],"usage":{"input_tokens":10,"output_tokens":0}}}`))
	stream.Write(encodeBedrockChunkFrame(t, `{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`))
	stream.Write(encodeBedrockChunkFrame(t, `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"hello"}}`))
	stream.Write(encodeBedrockChunkFrame(t, `{"type":"content_block_stop","index":0}`))
	stream.Write(encodeBedrockChunkFrame(t, `{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":5}}`))
	stream.Write(encodeBedrockChunkFrame(t, `{"type":"message_stop"}`))

	cfg := bedrockAnthropicInvokeConfig()
	reader := cfg.StreamPayload(bytes.NewReader(stream.Bytes()), 4096)

	var emitted int
	completion, err := protocols.Stream(wire.Anthropic, wire.Anthropic, reader, 4096, "claude-route", func([]byte) error {
		emitted++
		return nil
	})
	if err != nil {
		t.Fatalf("protocols.Stream returned error: %v", err)
	}
	if emitted != 6 {
		t.Fatalf("emitted %d events, want 6", emitted)
	}
	if completion == nil || completion.FinishReason != "stop" {
		t.Fatalf("unexpected completion: %+v", completion)
	}
}

func TestAnthropicInvokeReaderExceptionAndErrorFrames(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name        string
		headers     map[string]string
		payload     []byte
		wantCode    string
		wantMessage string
		wantClass   upstream.Class
	}{
		{
			name: "throttlingException mid-stream",
			headers: map[string]string{
				":message-type":   "exception",
				":exception-type": "throttlingException",
			},
			payload:     []byte(`{"message":"Too many requests"}`),
			wantCode:    "throttlingException",
			wantMessage: "Too many requests",
			wantClass:   upstream.RateLimit,
		},
		{
			name: "validationException",
			headers: map[string]string{
				":message-type":   "exception",
				":exception-type": "validationException",
			},
			payload:     []byte(`{"Message":"Input validation failed"}`),
			wantCode:    "validationException",
			wantMessage: "Input validation failed",
			wantClass:   upstream.ClientError,
		},
		{
			name: "modelTimeoutException",
			headers: map[string]string{
				":message-type":   "exception",
				":exception-type": "modelTimeoutException",
			},
			payload:     []byte(`{"message":"Model timed out"}`),
			wantCode:    "modelTimeoutException",
			wantMessage: "Model timed out",
			wantClass:   upstream.Timeout,
		},
		{
			name: "modelStreamErrorException",
			headers: map[string]string{
				":message-type":   "exception",
				":exception-type": "modelStreamErrorException",
			},
			payload:     []byte(`{"Message":"Stream failed mid-flight"}`),
			wantCode:    "modelStreamErrorException",
			wantMessage: "Stream failed mid-flight",
			wantClass:   upstream.ServerError,
		},
		{
			name: "internalServerException with empty payload falls back",
			headers: map[string]string{
				":message-type":   "exception",
				":exception-type": "internalServerException",
			},
			wantCode:    "internalServerException",
			wantMessage: "Bedrock stream failed",
			wantClass:   upstream.ServerError,
		},
		{
			name: "error message-type with error-code and error-message",
			headers: map[string]string{
				":message-type":  "error",
				":error-code":    "ThrottlingException",
				":error-message": "Rate exceeded",
			},
			wantCode:    "ThrottlingException",
			wantMessage: "Rate exceeded",
			wantClass:   upstream.RateLimit,
		},
	}

	cfg := bedrockAnthropicInvokeConfig()
	classifier := upstream.Classifier{}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var stream bytes.Buffer
			stream.Write(encodeBedrockChunkFrame(t, `{"type":"message_start","message":{"id":"msg_1","type":"message","role":"assistant","model":"claude-3-5-sonnet","content":[],"usage":{"input_tokens":5,"output_tokens":0}}}`))
			stream.Write(encodeBedrockEventFrame(t, tc.headers, tc.payload))

			reader := cfg.StreamPayload(bytes.NewReader(stream.Bytes()), 4096)
			_, err := protocols.Stream(wire.Anthropic, wire.Anthropic, reader, 4096, "claude-route", func([]byte) error {
				return nil
			})
			var upstreamErr *wire.UpstreamError
			if !errors.As(err, &upstreamErr) {
				t.Fatalf("expected *wire.UpstreamError, got %T (%v)", err, err)
			}
			if upstreamErr.Code != tc.wantCode || upstreamErr.Message != tc.wantMessage {
				t.Fatalf("got UpstreamError{Code:%q Message:%q}, want {Code:%q Message:%q}", upstreamErr.Code, upstreamErr.Message, tc.wantCode, tc.wantMessage)
			}
			if got := classifier.Classify(upstream.Evidence{Error: upstreamErr}); got.Class != tc.wantClass {
				t.Fatalf("Classifier.Classify().Class = %q, want %q", got.Class, tc.wantClass)
			}
		})
	}
}

func TestAnthropicInvokeReaderPostPreludeTruncation(t *testing.T) {
	t.Parallel()

	cfg := bedrockAnthropicInvokeConfig()
	validFrame := encodeBedrockChunkFrame(t, `{"type":"ping"}`)

	for _, tc := range []struct {
		name string
		data []byte
	}{
		{name: "exact 12-byte prelude then EOF", data: validFrame[:12]},
		{name: "mid-body truncation", data: validFrame[:len(validFrame)-3]},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			// Direct reader check: must return truncated *wire.ProtocolError, not io.EOF.
			_, err := io.ReadAll(cfg.StreamPayload(bytes.NewReader(tc.data), 4096))
			if errors.Is(err, io.EOF) {
				t.Fatalf("expected truncated ProtocolError, got clean io.EOF")
			}
			var protoErr *wire.ProtocolError
			if !errors.As(err, &protoErr) || !protoErr.Truncated {
				t.Fatalf("expected *wire.ProtocolError{Truncated: true}, got %T (%+v)", err, err)
			}

			// End-to-end through streamAnthropicEvents.
			_, streamErr := protocols.Stream(wire.Anthropic, wire.Anthropic, cfg.StreamPayload(bytes.NewReader(tc.data), 4096), 4096, "claude-route", func([]byte) error {
				return nil
			})
			protoErr = nil
			if !errors.As(streamErr, &protoErr) || !protoErr.Truncated {
				t.Fatalf("protocols.Stream: expected *wire.ProtocolError{Truncated: true}, got %T (%+v)", streamErr, streamErr)
			}
		})
	}
}

func TestAnthropicInvokeReaderSizeLimits(t *testing.T) {
	t.Parallel()

	cfg := bedrockAnthropicInvokeConfig()

	t.Run("oversized EventStream frame returns wire.ErrEventTooLarge", func(t *testing.T) {
		t.Parallel()
		frame := encodeBedrockChunkFrame(t, `{"type":"ping"}`)
		limit := len(frame) - 1

		_, err := io.ReadAll(cfg.StreamPayload(bytes.NewReader(frame), limit))
		if !errors.Is(err, wire.ErrEventTooLarge) {
			t.Fatalf("direct read: expected wire.ErrEventTooLarge, got %v", err)
		}

		_, err = protocols.Stream(wire.Anthropic, wire.Anthropic, cfg.StreamPayload(bytes.NewReader(frame), limit), limit, "claude-route", func([]byte) error {
			return nil
		})
		if !errors.Is(err, wire.ErrEventTooLarge) {
			t.Fatalf("protocols.Stream: expected wire.ErrEventTooLarge, got %v", err)
		}
	})

	t.Run("oversized unwrapped SSE frame returns wire.ErrEventTooLarge", func(t *testing.T) {
		t.Parallel()
		// A long event type makes "event: <type>\ndata: <compact>\n\n" exceed the raw EventStream frame size.
		longType := strings.Repeat("a", 120)
		nativeJSON := `{"type":"` + longType + `"}`
		frame := encodeBedrockEventFrame(t, map[string]string{
			":message-type": "event",
			":event-type":   "chunk",
		}, []byte(`{"bytes":"`+base64.StdEncoding.EncodeToString([]byte(nativeJSON))+`"}`))
		unwrappedLen := len("event: ") + len(longType) + len("\ndata: ") + len(nativeJSON) + len("\n\n")
		if len(frame) >= unwrappedLen {
			t.Fatalf("test setup invariant failed: raw frame (%d) must be smaller than unwrapped SSE frame (%d)", len(frame), unwrappedLen)
		}
		limit := len(frame)

		_, err := io.ReadAll(cfg.StreamPayload(bytes.NewReader(frame), limit))
		if !errors.Is(err, wire.ErrEventTooLarge) {
			t.Fatalf("direct read: expected wire.ErrEventTooLarge, got %v", err)
		}

		_, err = protocols.Stream(wire.Anthropic, wire.Anthropic, cfg.StreamPayload(bytes.NewReader(frame), limit), limit, "claude-route", func([]byte) error {
			return nil
		})
		if !errors.Is(err, wire.ErrEventTooLarge) {
			t.Fatalf("protocols.Stream: expected wire.ErrEventTooLarge, got %v", err)
		}
	})
}

func TestAnthropicInvokeReaderProtocolErrors(t *testing.T) {
	t.Parallel()

	cfg := bedrockAnthropicInvokeConfig()

	cases := []struct {
		name  string
		frame []byte
	}{
		{
			name: "unexpected event-type",
			frame: encodeBedrockEventFrame(t, map[string]string{
				":message-type": "event",
				":event-type":   "metadata",
			}, []byte(`{}`)),
		},
		{
			name: "malformed chunk envelope JSON",
			frame: encodeBedrockEventFrame(t, map[string]string{
				":message-type": "event",
				":event-type":   "chunk",
			}, []byte(`{not-json`)),
		},
		{
			name: "empty chunk envelope bytes",
			frame: encodeBedrockEventFrame(t, map[string]string{
				":message-type": "event",
				":event-type":   "chunk",
			}, []byte(`{"bytes":""}`)),
		},
		{
			name: "invalid base64 payload",
			frame: encodeBedrockEventFrame(t, map[string]string{
				":message-type": "event",
				":event-type":   "chunk",
			}, []byte(`{"bytes":"!!!not-base64!!!"}`)),
		},
		{
			name:  "invalid native event JSON",
			frame: encodeBedrockChunkFrame(t, `{invalid-json`),
		},
		{
			name:  "missing native event type",
			frame: encodeBedrockChunkFrame(t, `{"foo":"bar"}`),
		},
		{
			name:  "duplicate pseudo-header rejected before SDK decode",
			frame: encodeRawDuplicateHeaderFrame(t),
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := io.ReadAll(cfg.StreamPayload(bytes.NewReader(tc.frame), 4096))
			var protoErr *wire.ProtocolError
			if !errors.As(err, &protoErr) {
				t.Fatalf("expected *wire.ProtocolError, got %T (%v)", err, err)
			}
		})
	}
}
