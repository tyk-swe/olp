package awsframe

import (
	"bytes"
	"encoding/binary"
	"testing"
)

func encodeHeader(name string, kind byte, payload []byte) []byte {
	var buf bytes.Buffer
	buf.WriteByte(byte(len(name)))
	buf.WriteString(name)
	buf.WriteByte(kind)
	buf.Write(payload)
	return buf.Bytes()
}

func encodeStringHeader(name, value string) []byte {
	var payload [2]byte
	binary.BigEndian.PutUint16(payload[:], uint16(len(value)))
	return encodeHeader(name, 7, append(payload[:], value...))
}

func TestValidateHeadersAcceptsAllStandardKindsAndRejectsMalformedOrAmbiguousFrames(t *testing.T) {
	t.Parallel()
	if err := ValidateHeaders(nil); err != nil {
		t.Fatalf("empty header block failed: %v", err)
	}

	var valid bytes.Buffer
	valid.Write(encodeStringHeader(":message-type", "event"))
	valid.Write(encodeStringHeader(":event-type", "chunk"))
	valid.Write(encodeStringHeader(":content-type", "application/json"))
	valid.Write(encodeStringHeader(":error-code", "InternalFailure"))
	valid.Write(encodeStringHeader(":error-message", "internal error"))
	valid.Write(encodeHeader("flag-true", 0, nil))
	valid.Write(encodeHeader("flag-false", 1, nil))
	valid.Write(encodeHeader("byte-val", 2, []byte{0x7f}))
	valid.Write(encodeHeader("short-val", 3, []byte{0x01, 0x02}))
	valid.Write(encodeHeader("int-val", 4, []byte{0, 0, 0, 1}))
	valid.Write(encodeHeader("long-val", 5, make([]byte, 8)))
	valid.Write(encodeHeader("bytes-val", 6, []byte{0x00, 0x03, 'a', 'b', 'c'}))
	valid.Write(encodeHeader("ts-val", 8, make([]byte, 8)))
	valid.Write(encodeHeader("uuid-val", 9, make([]byte, 16)))
	if err := ValidateHeaders(valid.Bytes()); err != nil {
		t.Fatalf("ValidateHeaders rejected valid multi-type header block: %v", err)
	}

	var duplicate bytes.Buffer
	duplicate.Write(encodeStringHeader(":message-type", "event"))
	duplicate.Write(encodeStringHeader(":message-type", "exception"))

	invalidCases := map[string][]byte{
		"zero-length header name":            {0x00, 7, 0, 1, 'a'},
		"truncated header name":              {0x05, 'a', 'b'},
		"missing type tag after name":        {0x01, 'x'},
		"duplicate header name":              duplicate.Bytes(),
		"non-string :message-type":           encodeHeader(":message-type", 4, []byte{0, 0, 0, 1}),
		"non-string :event-type":             encodeHeader(":event-type", 6, []byte{0, 1, 'x'}),
		"non-string :exception-type":         encodeHeader(":exception-type", 0, nil),
		"non-string :content-type":           encodeHeader(":content-type", 2, []byte{1}),
		"non-string :error-code":             encodeHeader(":error-code", 4, []byte{0, 0, 0, 1}),
		"non-string :error-message":          encodeHeader(":error-message", 6, []byte{0, 1, 'x'}),
		"unknown header value kind":          encodeHeader("custom", 10, nil),
		"truncated variable-width length":    encodeHeader("custom", 7, []byte{0x00}),
		"truncated variable-width payload":   encodeHeader("custom", 7, []byte{0x00, 0x05, 'a', 'b'}),
		"truncated fixed-width uuid payload": encodeHeader("custom", 9, make([]byte, 15)),
	}
	for name, raw := range invalidCases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if err := ValidateHeaders(raw); err == nil {
				t.Fatalf("ValidateHeaders accepted invalid frame: %s", name)
			}
		})
	}
}
