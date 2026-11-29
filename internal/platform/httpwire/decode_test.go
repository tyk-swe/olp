package httpwire

import (
	"bytes"
	"compress/flate"
	"compress/gzip"
	"compress/zlib"
	"errors"
	"strings"
	"testing"

	"github.com/andybalholm/brotli"
	"github.com/klauspost/compress/zstd"
)

func TestDecodeSupportsAllEncodings(t *testing.T) {
	plain := []byte(strings.Repeat("hello codemode transport! ", 64))

	encodeGzip := func(in []byte) []byte {
		var buf bytes.Buffer
		w := gzip.NewWriter(&buf)
		_, _ = w.Write(in)
		_ = w.Close()
		return buf.Bytes()
	}
	encodeZlib := func(in []byte) []byte {
		var buf bytes.Buffer
		w := zlib.NewWriter(&buf)
		_, _ = w.Write(in)
		_ = w.Close()
		return buf.Bytes()
	}
	encodeRawDeflate := func(in []byte) []byte {
		var buf bytes.Buffer
		w, _ := flate.NewWriter(&buf, flate.DefaultCompression)
		_, _ = w.Write(in)
		_ = w.Close()
		return buf.Bytes()
	}
	encodeBrotli := func(in []byte) []byte {
		var buf bytes.Buffer
		w := brotli.NewWriter(&buf)
		_, _ = w.Write(in)
		_ = w.Close()
		return buf.Bytes()
	}
	encodeZstd := func(in []byte) []byte {
		enc, _ := zstd.NewWriter(nil)
		defer func() { _ = enc.Close() }()
		return enc.EncodeAll(in, nil)
	}

	cases := []struct {
		name     string
		encoding string
		payload  []byte
	}{
		{"empty", "", plain},
		{"identity", " identity ", plain},
		{"gzip", "gzip", encodeGzip(plain)},
		{"deflate-zlib", "deflate", encodeZlib(plain)},
		{"deflate-raw", "DEFLATE", encodeRawDeflate(plain)},
		{"br", "br", encodeBrotli(plain)},
		{"zstd", "zstd", encodeZstd(plain)},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := Decode(bytes.NewReader(tc.payload), tc.encoding, int64(len(plain)))
			if err != nil {
				t.Fatalf("Decode(%q) error: %v", tc.encoding, err)
			}
			if !bytes.Equal(got, plain) {
				t.Fatalf("Decode(%q) mismatch: got %d bytes, want %d", tc.encoding, len(got), len(plain))
			}
		})
	}
}

func TestDecodeEnforcesBoundsAndErrors(t *testing.T) {
	plain := []byte(strings.Repeat("A", 1024))
	var gz bytes.Buffer
	gw := gzip.NewWriter(&gz)
	_, _ = gw.Write(plain)
	_ = gw.Close()

	var br bytes.Buffer
	bw := brotli.NewWriter(&br)
	_, _ = bw.Write(plain)
	_ = bw.Close()

	if _, err := Decode(bytes.NewReader(plain), "", 512); !errors.Is(err, ErrBodyTooLarge) {
		t.Fatalf("plain over limit: got %v, want ErrBodyTooLarge", err)
	}
	if _, err := Decode(bytes.NewReader(gz.Bytes()), "gzip", 512); !errors.Is(err, ErrBodyTooLarge) {
		t.Fatalf("gzip expansion over limit: got %v, want ErrBodyTooLarge", err)
	}
	if _, err := Decode(bytes.NewReader(br.Bytes()), "br", 512); !errors.Is(err, ErrBodyTooLarge) {
		t.Fatalf("br expansion over limit: got %v, want ErrBodyTooLarge", err)
	}
	if _, err := Decode(bytes.NewReader([]byte("not-gzip")), "gzip", 1024); !errors.Is(err, ErrEncodingInvalid) {
		t.Fatalf("invalid gzip: got %v, want ErrEncodingInvalid", err)
	}
	if _, err := Decode(bytes.NewReader([]byte{0xff, 0xff, 0xff}), "br", 1024); !errors.Is(err, ErrEncodingInvalid) {
		t.Fatalf("invalid br: got %v, want ErrEncodingInvalid", err)
	}
	if _, err := Decode(bytes.NewReader([]byte("payload")), "lz4", 1024); !errors.Is(err, ErrEncodingUnsupported) {
		t.Fatalf("unsupported encoding: got %v, want ErrEncodingUnsupported", err)
	}
}
