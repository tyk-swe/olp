package codewire_test

import (
	"bytes"
	"compress/gzip"
	"compress/zlib"
	"errors"
	"testing"

	"github.com/andybalholm/brotli"
	"github.com/klauspost/compress/zstd"
	"github.com/tyk-swe/olp/internal/codemode"
	"github.com/tyk-swe/olp/internal/codemode/codewire"
)

func TestDecodeSupportsIdentityGzipDeflateBrotliZstdAndBounds(t *testing.T) {
	payload := []byte(`{"model":"gpt-5.4","input":"hello"}`)

	got, err := codewire.Decode(payload, "", 1024)
	if err != nil || !bytes.Equal(got, payload) {
		t.Fatalf("identity decode = %q, %v", got, err)
	}

	var gz bytes.Buffer
	gw := gzip.NewWriter(&gz)
	_, _ = gw.Write(payload)
	_ = gw.Close()
	got, err = codewire.Decode(gz.Bytes(), "gzip", 1024)
	if err != nil || !bytes.Equal(got, payload) {
		t.Fatalf("gzip decode = %q, %v", got, err)
	}

	var zl bytes.Buffer
	zw := zlib.NewWriter(&zl)
	_, _ = zw.Write(payload)
	_ = zw.Close()
	got, err = codewire.Decode(zl.Bytes(), "deflate", 1024)
	if err != nil || !bytes.Equal(got, payload) {
		t.Fatalf("deflate decode = %q, %v", got, err)
	}

	var br bytes.Buffer
	bw := brotli.NewWriter(&br)
	_, _ = bw.Write(payload)
	_ = bw.Close()
	got, err = codewire.Decode(br.Bytes(), "br", 1024)
	if err != nil || !bytes.Equal(got, payload) {
		t.Fatalf("brotli decode = %q, %v", got, err)
	}

	enc, _ := zstd.NewWriter(nil)
	zs := enc.EncodeAll(payload, nil)
	_ = enc.Close()
	got, err = codewire.Decode(zs, "zstd", 1024)
	if err != nil || !bytes.Equal(got, payload) {
		t.Fatalf("zstd decode = %q, %v", got, err)
	}

	if _, err := codewire.Decode(gz.Bytes(), "gzip", int64(len(payload)-1)); !isRefusal(err, 413, "code_body_too_large") {
		t.Fatalf("gzip oversize err = %v, want 413", err)
	}
	if _, err := codewire.Decode([]byte("not-gzip"), "gzip", 1024); !isRefusal(err, 400, "code_encoding_invalid") {
		t.Fatalf("corrupt gzip err = %v, want 400", err)
	}
	if _, err := codewire.Decode(payload, "lz4", 1024); !isRefusal(err, 415, "code_encoding_unsupported") {
		t.Fatalf("unsupported encoding err = %v, want 415", err)
	}
}

func isRefusal(err error, status int, code string) bool {
	refusal, ok := errors.AsType[*codemode.Refusal](err)
	return ok && refusal.Status == status && refusal.Code == code
}
