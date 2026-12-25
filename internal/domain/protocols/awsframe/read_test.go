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

func encodeFrame(t *testing.T, headers map[string]string, payload []byte) []byte {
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

func makePrelude(totalLen, headerLen uint32) []byte {
	var prelude [12]byte
	binary.BigEndian.PutUint32(prelude[0:4], totalLen)
	binary.BigEndian.PutUint32(prelude[4:8], headerLen)
	binary.BigEndian.PutUint32(prelude[8:12], crc32.ChecksumIEEE(prelude[0:8]))
	return prelude[:]
}

func TestReadEventWith(t *testing.T) {
	t.Parallel()

	validFrame := encodeFrame(t, map[string]string{
		":message-type": "event",
		":event-type":   "chunk",
	}, []byte(`{"bytes":"e30="}`))

	t.Run("reads valid frame and preserves raw bytes", func(t *testing.T) {
		t.Parallel()
		dec := eventstream.NewDecoder()
		msg, raw, err := ReadEventWith(dec, bytes.NewReader(validFrame), 4096)
		if err != nil {
			t.Fatalf("ReadEventWith failed: %v", err)
		}
		if !bytes.Equal(raw, validFrame) {
			t.Fatalf("raw frame mismatch: got %d bytes, want %d bytes", len(raw), len(validFrame))
		}
		if Header(msg, ":message-type") != "event" || Header(msg, ":event-type") != "chunk" {
			t.Fatalf("unexpected headers: message-type=%q event-type=%q", Header(msg, ":message-type"), Header(msg, ":event-type"))
		}
	})

	t.Run("empty stream returns io.EOF", func(t *testing.T) {
		t.Parallel()
		_, _, err := ReadEventWith(eventstream.NewDecoder(), bytes.NewReader(nil), 4096)
		if !errors.Is(err, io.EOF) {
			t.Fatalf("expected io.EOF, got %v", err)
		}
	})

	t.Run("non-positive limits return ErrEventTooLarge", func(t *testing.T) {
		t.Parallel()
		for _, limit := range []int{0, -1, -4096} {
			_, _, err := ReadEventWith(eventstream.NewDecoder(), bytes.NewReader(validFrame), limit)
			if !errors.Is(err, wire.ErrEventTooLarge) {
				t.Fatalf("limit=%d: expected wire.ErrEventTooLarge, got %v", limit, err)
			}
		}
	})

	t.Run("frame exceeding limit returns ErrEventTooLarge", func(t *testing.T) {
		t.Parallel()
		_, _, err := ReadEventWith(eventstream.NewDecoder(), bytes.NewReader(validFrame), len(validFrame)-1)
		if !errors.Is(err, wire.ErrEventTooLarge) {
			t.Fatalf("expected wire.ErrEventTooLarge, got %v", err)
		}
	})

	t.Run("post-prelude EOF returns io.ErrUnexpectedEOF", func(t *testing.T) {
		t.Parallel()
		_, _, err := ReadEventWith(eventstream.NewDecoder(), bytes.NewReader(validFrame[:12]), 4096)
		if !errors.Is(err, io.ErrUnexpectedEOF) {
			t.Fatalf("expected io.ErrUnexpectedEOF, got %v", err)
		}
	})

	t.Run("mid-prelude and mid-body truncation return io.ErrUnexpectedEOF", func(t *testing.T) {
		t.Parallel()
		for _, cut := range []int{4, 16, len(validFrame) - 1} {
			_, _, err := ReadEventWith(eventstream.NewDecoder(), bytes.NewReader(validFrame[:cut]), 4096)
			if !errors.Is(err, io.ErrUnexpectedEOF) {
				t.Fatalf("cut=%d: expected io.ErrUnexpectedEOF, got %v", cut, err)
			}
		}
	})

	t.Run("invalid event and header lengths return ProtocolError", func(t *testing.T) {
		t.Parallel()
		cases := []struct {
			name    string
			prelude []byte
		}{
			{name: "total length below 16", prelude: makePrelude(12, 0)},
			{name: "header length exceeds payload space", prelude: makePrelude(32, 20)},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				_, _, err := ReadEventWith(eventstream.NewDecoder(), bytes.NewReader(tc.prelude), 4096)
				var protoErr *wire.ProtocolError
				if !errors.As(err, &protoErr) {
					t.Fatalf("expected *wire.ProtocolError, got %T (%v)", err, err)
				}
			})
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
			name: "throttlingException with lowercase message",
			headers: map[string]string{
				":message-type":   "exception",
				":exception-type": "throttlingException",
			},
			payload:     []byte(`{"message":"rate limit exceeded"}`),
			wantCode:    "throttlingException",
			wantMessage: "rate limit exceeded",
		},
		{
			name: "validationException with capitalized Message",
			headers: map[string]string{
				":message-type":   "exception",
				":exception-type": "validationException",
			},
			payload:     []byte(`{"Message":"invalid request"}`),
			wantCode:    "validationException",
			wantMessage: "invalid request",
		},
		{
			name: "modelTimeoutException",
			headers: map[string]string{
				":message-type":   "exception",
				":exception-type": "modelTimeoutException",
			},
			payload:     []byte(`{"message":"model timed out"}`),
			wantCode:    "modelTimeoutException",
			wantMessage: "model timed out",
		},
		{
			name: "modelStreamErrorException",
			headers: map[string]string{
				":message-type":   "exception",
				":exception-type": "modelStreamErrorException",
			},
			payload:     []byte(`{"Message":"stream aborted"}`),
			wantCode:    "modelStreamErrorException",
			wantMessage: "stream aborted",
		},
		{
			name: "internalServerException with malformed payload falls back",
			headers: map[string]string{
				":message-type":   "exception",
				":exception-type": "internalServerException",
			},
			payload:     []byte(`{not-json`),
			wantCode:    "internalServerException",
			wantMessage: "Bedrock stream failed",
		},
		{
			name: "error frame with header code and error-message",
			headers: map[string]string{
				":message-type":  "error",
				":error-code":    "InternalFailure",
				":error-message": "service unavailable",
			},
			wantCode:    "InternalFailure",
			wantMessage: "service unavailable",
		},
		{
			name: "error frame without message falls back",
			headers: map[string]string{
				":message-type": "error",
				":error-code":   "UnknownError",
			},
			wantCode:    "UnknownError",
			wantMessage: "Bedrock stream failed",
		},
		{
			name: "unknown message-type falls back from exception-type to error-code",
			headers: map[string]string{
				":message-type": "custom",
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
				t.Fatalf("StreamError() = %+v, want {Code:%q Message:%q}", *got, tc.wantCode, tc.wantMessage)
			}
		})
	}
}
