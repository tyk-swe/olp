package awsframe

import (
	"bytes"
	"encoding/binary"
	"errors"
	"hash/crc32"
	"io"
	"testing"

	"github.com/aws/smithy-go/eventstream"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
)

func encodeMessageFrame(t *testing.T, headers map[string]string, payload []byte) []byte {
	t.Helper()
	msg := eventstream.Message{Payload: payload}
	for k, v := range headers {
		msg.Headers.Set(k, eventstream.StringValue(v))
	}
	var buf bytes.Buffer
	if err := eventstream.NewEncoder().Encode(&buf, msg); err != nil {
		t.Fatalf("encode eventstream message: %v", err)
	}
	return buf.Bytes()
}

func encodeRawFrame(headerBytes, payload []byte) []byte {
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

func TestReadEventWith(t *testing.T) {
	t.Parallel()

	validFrame := encodeMessageFrame(t, map[string]string{
		":message-type": "event",
		":event-type":   "chunk",
	}, []byte(`{"bytes":"e30="}`))

	t.Run("reads valid frame and preserves raw bytes", func(t *testing.T) {
		t.Parallel()
		decoder := eventstream.NewDecoder()
		msg, raw, err := ReadEventWith(decoder, bytes.NewReader(validFrame), len(validFrame))
		if err != nil {
			t.Fatalf("ReadEventWith returned error: %v", err)
		}
		if Header(msg, ":message-type") != "event" || Header(msg, ":event-type") != "chunk" {
			t.Fatalf("unexpected headers: message-type=%q event-type=%q", Header(msg, ":message-type"), Header(msg, ":event-type"))
		}
		if !bytes.Equal(raw, validFrame) {
			t.Fatalf("raw frame mismatch: got %d bytes, want %d bytes", len(raw), len(validFrame))
		}
	})

	t.Run("handles nil decoder defensively", func(t *testing.T) {
		t.Parallel()
		msg, _, err := ReadEventWith(nil, bytes.NewReader(validFrame), len(validFrame))
		if err != nil {
			t.Fatalf("ReadEventWith(nil, ...) returned error: %v", err)
		}
		if Header(msg, ":event-type") != "chunk" {
			t.Fatalf("unexpected event-type: %q", Header(msg, ":event-type"))
		}
	})

	t.Run("returns io.EOF on clean empty stream", func(t *testing.T) {
		t.Parallel()
		_, _, err := ReadEventWith(eventstream.NewDecoder(), bytes.NewReader(nil), 4096)
		if !errors.Is(err, io.EOF) {
			t.Fatalf("expected io.EOF, got %v", err)
		}
	})

	t.Run("returns io.ErrUnexpectedEOF on post-prelude truncation", func(t *testing.T) {
		t.Parallel()
		_, _, err := ReadEventWith(eventstream.NewDecoder(), bytes.NewReader(validFrame[:12]), 4096)
		if !errors.Is(err, io.ErrUnexpectedEOF) {
			t.Fatalf("expected io.ErrUnexpectedEOF, got %v", err)
		}
	})

	t.Run("returns io.ErrUnexpectedEOF on mid-prelude truncation", func(t *testing.T) {
		t.Parallel()
		_, _, err := ReadEventWith(eventstream.NewDecoder(), bytes.NewReader(validFrame[:6]), 4096)
		if !errors.Is(err, io.ErrUnexpectedEOF) {
			t.Fatalf("expected io.ErrUnexpectedEOF, got %v", err)
		}
	})

	t.Run("returns wire.ErrEventTooLarge when frame exceeds limit", func(t *testing.T) {
		t.Parallel()
		_, _, err := ReadEventWith(eventstream.NewDecoder(), bytes.NewReader(validFrame), len(validFrame)-1)
		if !errors.Is(err, wire.ErrEventTooLarge) {
			t.Fatalf("expected wire.ErrEventTooLarge, got %v", err)
		}
	})

	for _, limit := range []int{0, -1, -100} {
		t.Run("guards non-positive limit", func(t *testing.T) {
			t.Parallel()
			_, _, err := ReadEventWith(eventstream.NewDecoder(), bytes.NewReader(validFrame), limit)
			if !errors.Is(err, wire.ErrEventTooLarge) {
				t.Fatalf("limit=%d: expected wire.ErrEventTooLarge, got %v", limit, err)
			}
		})
	}

	t.Run("returns protocol error for total length smaller than 16", func(t *testing.T) {
		t.Parallel()
		var prelude [12]byte
		binary.BigEndian.PutUint32(prelude[0:4], 15)
		_, _, err := ReadEventWith(eventstream.NewDecoder(), bytes.NewReader(prelude[:]), 4096)
		if _, ok := errors.AsType[*wire.ProtocolError](err); !ok {
			t.Fatalf("expected *wire.ProtocolError, got %T (%v)", err, err)
		}
	})

	t.Run("returns protocol error for header length exceeding frame body", func(t *testing.T) {
		t.Parallel()
		var prelude [12]byte
		binary.BigEndian.PutUint32(prelude[0:4], 20)
		binary.BigEndian.PutUint32(prelude[4:8], 5)
		_, _, err := ReadEventWith(eventstream.NewDecoder(), bytes.NewReader(prelude[:]), 4096)
		if _, ok := errors.AsType[*wire.ProtocolError](err); !ok {
			t.Fatalf("expected *wire.ProtocolError, got %T (%v)", err, err)
		}
	})

	t.Run("rejects duplicate pseudo-headers before SDK decoding", func(t *testing.T) {
		t.Parallel()
		var dupHeaders bytes.Buffer
		dupHeaders.Write(encodeStringHeader(":message-type", "event"))
		dupHeaders.Write(encodeStringHeader(":message-type", "exception"))
		frame := encodeRawFrame(dupHeaders.Bytes(), []byte(`{}`))
		if _, _, err := ReadEventWith(eventstream.NewDecoder(), bytes.NewReader(frame), 4096); err == nil {
			t.Fatal("expected error for duplicate :message-type header")
		}
	})
}

func TestStreamError(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name        string
		headers     map[string]string
		payload     []byte
		wantCode    string
		wantMessage string
	}{
		{
			name: "throttlingException with JSON message",
			headers: map[string]string{
				":message-type":   "exception",
				":exception-type": "throttlingException",
			},
			payload:     []byte(`{"message":"rate exceeded"}`),
			wantCode:    "throttlingException",
			wantMessage: "rate exceeded",
		},
		{
			name: "validationException with JSON message",
			headers: map[string]string{
				":message-type":   "exception",
				":exception-type": "validationException",
			},
			payload:     []byte(`{"message":"bad parameter"}`),
			wantCode:    "validationException",
			wantMessage: "bad parameter",
		},
		{
			name: "modelTimeoutException with capitalized JSON Message",
			headers: map[string]string{
				":message-type":   "exception",
				":exception-type": "modelTimeoutException",
			},
			payload:     []byte(`{"Message":"model timed out"}`),
			wantCode:    "modelTimeoutException",
			wantMessage: "model timed out",
		},
		{
			name: "modelStreamErrorException with empty payload falls back",
			headers: map[string]string{
				":message-type":   "exception",
				":exception-type": "modelStreamErrorException",
			},
			wantCode:    "modelStreamErrorException",
			wantMessage: "Bedrock stream failed",
		},
		{
			name: "internalServerException with malformed JSON falls back",
			headers: map[string]string{
				":message-type":   "exception",
				":exception-type": "internalServerException",
			},
			payload:     []byte(`not-json`),
			wantCode:    "internalServerException",
			wantMessage: "Bedrock stream failed",
		},
		{
			name: "error frame with header code and error-message",
			headers: map[string]string{
				":message-type":  "error",
				":error-code":    "InternalFailure",
				":error-message": "upstream failure",
			},
			wantCode:    "InternalFailure",
			wantMessage: "upstream failure",
		},
		{
			name: "error frame with JSON message when error-message absent",
			headers: map[string]string{
				":message-type": "error",
				":error-code":   "ThrottlingException",
			},
			payload:     []byte(`{"message":"slow down"}`),
			wantCode:    "ThrottlingException",
			wantMessage: "slow down",
		},
		{
			name: "unknown message-type falls back from exception-type to error-code",
			headers: map[string]string{
				":message-type": "other",
				":error-code":   "CustomError",
			},
			wantCode:    "CustomError",
			wantMessage: "Bedrock stream failed",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			msg := eventstream.Message{Payload: tc.payload}
			for k, v := range tc.headers {
				msg.Headers.Set(k, eventstream.StringValue(v))
			}
			got := StreamError(msg, 4096)
			if got.Code != tc.wantCode || got.Message != tc.wantMessage {
				t.Fatalf("StreamError() = {Code:%q, Message:%q}, want {Code:%q, Message:%q}", got.Code, got.Message, tc.wantCode, tc.wantMessage)
			}
		})
	}
}
