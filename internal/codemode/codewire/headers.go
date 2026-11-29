package codewire

import (
	"net/http"
	"strings"

	"github.com/tyk-swe/olp/internal/platform/httpwire"
)

var requestAuthStrip = []string{
	"Authorization",
	"Chatgpt-Account-Id",
	"Cookie",
	"X-Api-Key",
	"X-Goog-Api-Key",
}

func ForwardHeaders(source http.Header, request bool) http.Header {
	result := httpwire.ForwardHeaders(nil, source, requestStrip(request)...)
	return stripOLPHeaders(result)
}

func ForwardTrailers(source, headers http.Header, request bool) http.Header {
	result := httpwire.ForwardTrailers(nil, source, headers, requestStrip(request)...)
	return stripOLPHeaders(result)
}

func requestStrip(request bool) []string {
	if !request {
		return nil
	}
	return requestAuthStrip
}

func stripOLPHeaders(headers http.Header) http.Header {
	for name := range headers {
		if strings.HasPrefix(strings.ToLower(name), "x-olp-") {
			headers.Del(name)
		}
	}
	return headers
}
