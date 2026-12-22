package code

import (
	"bytes"
	"compress/gzip"
	"io"
	"net/http"
	"strings"
	"testing"

	codewire "github.com/tyk-swe/olp/internal/code/wire"
	"github.com/tyk-swe/olp/internal/platform/egress"
)

func TestSafePaidResponseScrubsCompressedSSEAndFailsClosed(t *testing.T) {
	t.Parallel()
	secret := "sk-live-secret-token-12345"
	var sensitive egress.Sensitive
	sensitive.Add(secret)
	attempt := &paidAttempt{
		forwarder: &Forwarder{},
		sensitive: sensitive,
	}

	// Compressed 2xx SSE stream must be decoded and scrubbed.
	var gz bytes.Buffer
	zw := gzip.NewWriter(&gz)
	_, _ = zw.Write([]byte("event: error\ndata: {\"error\":{\"message\":\"failed with " + secret + "\"}}\n\n"))
	_ = zw.Close()

	resp := &http.Response{
		StatusCode: http.StatusOK,
		Header: http.Header{
			"Content-Type":     {"text/event-stream"},
			"Content-Encoding": {"gzip"},
		},
		Body: io.NopCloser(bytes.NewReader(gz.Bytes())),
	}
	safe, err := attempt.safePaidResponse(resp)
	if err != nil {
		t.Fatalf("safePaidResponse(gzip SSE) = %v", err)
	}
	defer func() { _ = safe.Body.Close() }()
	if enc := safe.Header.Get("Content-Encoding"); enc != "" {
		t.Fatalf("Content-Encoding = %q, want empty after decode", enc)
	}
	body, err := io.ReadAll(safe.Body)
	if err != nil {
		t.Fatalf("ReadAll(safe.Body) = %v", err)
	}
	if strings.Contains(string(body), secret) {
		t.Fatalf("compressed SSE stream leaked secret: %s", body)
	}

	// Unsupported Content-Encoding on 2xx SSE must fail closed.
	bad := &http.Response{
		StatusCode: http.StatusOK,
		Header: http.Header{
			"Content-Type":     {"text/event-stream"},
			"Content-Encoding": {"unknown-codec"},
		},
		Body: io.NopCloser(strings.NewReader("data: hi\n\n")),
	}
	if got, err := attempt.safePaidResponse(bad); err == nil {
		_ = got.Body.Close()
		t.Fatal("safePaidResponse(unsupported encoding) succeeded, want error")
	}

	// Oversized SSE frame carrying a secret must fail closed without flushing unscrubbed bytes.
	oversized := "data: " + strings.Repeat("x", codewire.MaxBody+128) + secret + "\n\n" +
		"data: {\"error\":{\"message\":\"" + secret + "\"}}\n\n"
	var out bytes.Buffer
	if err := attempt.scrubPaidStream(strings.NewReader(oversized), &out); err == nil {
		t.Fatal("scrubPaidStream(oversized) = nil, want error")
	}
	if strings.Contains(out.String(), secret) {
		t.Fatalf("scrubPaidStream leaked secret on oversized frame")
	}
}
