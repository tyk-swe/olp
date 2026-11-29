package codewire_test

import (
	"net/http"
	"testing"

	"github.com/tyk-swe/olp/internal/codemode/codewire"
)

func TestForwardHeadersStripsHopByHopAuthOLPAndProxyLeakHeaders(t *testing.T) {
	source := http.Header{
		"Accept":             {"application/json"},
		"User-Agent":         {"claude-cli/2.1.321"},
		"Connection":         {"keep-alive, X-Custom-Hop"},
		"X-Custom-Hop":       {"secret-hop"},
		"Keep-Alive":         {"timeout=5"},
		"Transfer-Encoding":  {"chunked"},
		"Upgrade":            {"websocket"},
		"Authorization":      {"Bearer olp_secret"},
		"Chatgpt-Account-Id": {"acct-client"},
		"Cookie":             {"sid=abc"},
		"X-Api-Key":          {"olp_key"},
		"X-Goog-Api-Key":     {"goog_key"},
		"X-Olp-Code-Model":   {"gpt-5.4"},
		"X-Olp-End-User":     {"user-1"},
		"X-Forwarded-For":    {"203.0.113.9"},
		"X-Forwarded-Host":   {"gateway.internal"},
		"X-Forwarded-Proto":  {"https"},
		"X-Forwarded-Port":   {"443"},
		"Forwarded":          {"for=203.0.113.9;proto=https"},
		"X-Real-Ip":          {"203.0.113.9"},
		"Via":                {"1.1 proxy.internal"},
	}

	reqHeaders := codewire.ForwardHeaders(source, true)
	for _, kept := range []string{"Accept", "User-Agent"} {
		if reqHeaders.Get(kept) == "" {
			t.Fatalf("expected header %q to be preserved, got %+v", kept, reqHeaders)
		}
	}
	for _, stripped := range []string{
		"Connection", "X-Custom-Hop", "Keep-Alive", "Transfer-Encoding", "Upgrade",
		"Authorization", "Chatgpt-Account-Id", "Cookie", "X-Api-Key", "X-Goog-Api-Key",
		"X-Olp-Code-Model", "X-Olp-End-User",
		"X-Forwarded-For", "X-Forwarded-Host", "X-Forwarded-Proto", "X-Forwarded-Port",
		"Forwarded", "X-Real-Ip", "Via",
	} {
		if len(reqHeaders.Values(stripped)) != 0 {
			t.Fatalf("expected request header %q to be stripped, got %v", stripped, reqHeaders.Values(stripped))
		}
	}

	respHeaders := codewire.ForwardHeaders(source, false)
	if respHeaders.Get("X-Forwarded-For") != "" || respHeaders.Get("Via") != "" || respHeaders.Get("X-Olp-Code-Model") != "" {
		t.Fatalf("response headers leaked proxy/OLP fields: %+v", respHeaders)
	}
	if respHeaders.Get("Cookie") != "sid=abc" {
		t.Fatalf("non-request ForwardHeaders should preserve non-hop-by-hop response headers, got %+v", respHeaders)
	}
}

func TestForwardTrailersStripsConnectionNominatedAndProxyHeaders(t *testing.T) {
	headers := http.Header{"Connection": {"X-Drop-Trailer"}}
	trailers := http.Header{
		"X-Drop-Trailer":  {"drop"},
		"X-Olp-Internal":  {"drop"},
		"X-Forwarded-For": {"198.51.100.1"},
		"X-Checksum":      {"sha256=abc"},
	}
	got := codewire.ForwardTrailers(trailers, headers, true)
	if got.Get("X-Checksum") != "sha256=abc" {
		t.Fatalf("expected X-Checksum preserved, got %+v", got)
	}
	for _, stripped := range []string{"X-Drop-Trailer", "X-Olp-Internal", "X-Forwarded-For"} {
		if got.Get(stripped) != "" {
			t.Fatalf("expected trailer %q stripped, got %+v", stripped, got)
		}
	}
}
