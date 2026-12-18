package httpwire

import (
	"net/http"
	"slices"
	"testing"
)

func TestForwardHeadersStripsHopByHopProxyLeakAndExtra(t *testing.T) {
	src := http.Header{
		"Accept":                   {"application/json"},
		"Content-Type":             {"application/json"},
		"Connection":               {"keep-alive, X-Custom-Hop, X-Second-Hop"},
		"Keep-Alive":               {"timeout=5"},
		"Proxy-Connection":         {"keep-alive"},
		"Proxy-Authenticate":       {"Basic"},
		"Proxy-Authorization":      {"Basic secret"},
		"Te":                       {"trailers"},
		"Trailer":                  {"X-Checksum"},
		"Transfer-Encoding":        {"chunked"},
		"Upgrade":                  {"websocket"},
		"X-Custom-Hop":             {"drop"},
		"X-Second-Hop":             {"drop"},
		"X-Forwarded-For":          {"203.0.113.10"},
		"X-Forwarded-Host":         {"internal.local"},
		"X-Forwarded-Proto":        {"https"},
		"X-Forwarded-Port":         {"443"},
		"Forwarded":                {"for=203.0.113.10"},
		"X-Real-Ip":                {"203.0.113.10"},
		"Via":                      {"1.1 proxy"},
		"Cf-Connecting-Ip":         {"203.0.113.10"},
		"Cf-Ray":                   {"ray-123"},
		"True-Client-Ip":           {"203.0.113.10"},
		"X-Envoy-External-Address": {"203.0.113.10"},
		"X-Amzn-Trace-Id":          {"Root=1-abc"},
		"X-Request-Id":             {"req-123"},
		"Fly-Client-Ip":            {"203.0.113.10"},
		"Authorization":            {"Bearer secret"},
		"X-Api-Key":                {"sk-secret"},
		"X-Trace-Id":               {"trace-1", "trace-2"},
	}
	originalSnapshot := src.Clone()

	got := ForwardHeaders(http.Header{}, src, "authorization", "X-Api-Key")

	if got.Get("Accept") != "application/json" || got.Get("Content-Type") != "application/json" {
		t.Fatalf("expected safe headers preserved, got %v", got)
	}
	if !slices.Equal(got.Values("X-Trace-Id"), []string{"trace-1", "trace-2"}) {
		t.Fatalf("expected multi-value header preserved, got %v", got.Values("X-Trace-Id"))
	}
	for _, forbidden := range []string{
		"Connection", "Keep-Alive", "Proxy-Connection", "Proxy-Authenticate",
		"Proxy-Authorization", "Te", "Trailer", "Transfer-Encoding", "Upgrade",
		"X-Custom-Hop", "X-Second-Hop", "X-Forwarded-For", "X-Forwarded-Host",
		"X-Forwarded-Proto", "X-Forwarded-Port", "Forwarded", "X-Real-Ip", "Via",
		"Cf-Connecting-Ip", "Cf-Ray", "True-Client-Ip", "X-Envoy-External-Address",
		"X-Amzn-Trace-Id", "X-Request-Id", "Fly-Client-Ip",
		"Authorization", "X-Api-Key",
	} {
		if len(got.Values(forbidden)) != 0 {
			t.Errorf("expected %s to be stripped, got %v", forbidden, got.Values(forbidden))
		}
	}
	if len(src) != len(originalSnapshot) {
		t.Errorf("source headers were mutated")
	}
}

func TestForwardHeadersHandlesNilDestinationAndTrailers(t *testing.T) {
	headers := http.Header{"Connection": {"X-Drop-Trailer"}}
	trailers := http.Header{
		"X-Drop-Trailer": {"no"},
		"X-Keep-Trailer": {"yes"},
		"Via":            {"1.1 hop"},
	}

	got := ForwardTrailers(nil, trailers, headers)
	if got.Get("X-Keep-Trailer") != "yes" {
		t.Fatalf("expected X-Keep-Trailer preserved, got %v", got)
	}
	if got.Get("X-Drop-Trailer") != "" || got.Get("Via") != "" {
		t.Fatalf("expected connection-nominated and proxy trailers stripped, got %v", got)
	}
}
