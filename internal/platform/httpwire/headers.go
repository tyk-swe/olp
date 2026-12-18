package httpwire

import (
	"net/http"
	"strings"
)

var hopByHopHeaders = []string{
	"Connection",
	"Proxy-Connection",
	"Keep-Alive",
	"Proxy-Authenticate",
	"Proxy-Authorization",
	"Te",
	"Trailer",
	"Transfer-Encoding",
	"Upgrade",
}

var proxyLeakHeaders = []string{
	"X-Forwarded-For",
	"X-Forwarded-Host",
	"X-Forwarded-Proto",
	"X-Forwarded-Port",
	"Forwarded",
	"X-Real-Ip",
	"Via",
	"Cf-Connecting-Ip",
	"Cf-Ipcountry",
	"Cf-Ray",
	"Cf-Visitor",
	"True-Client-Ip",
	"Fastly-Client-Ip",
	"X-Client-Ip",
	"X-Cluster-Client-Ip",
	"X-Envoy-External-Address",
	"X-Envoy-Internal",
	"X-Envoy-Original-Path",
	"X-Amzn-Trace-Id",
	"X-Request-Id",
	"Fly-Client-Ip",
	"Fly-Region",
	"Fly-Request-Id",
	"X-Vercel-Forwarded-For",
	"X-Vercel-Id",
	"X-Nginx-Proxy",
}

func ForwardHeaders(dst, src http.Header, extraStrip ...string) http.Header {
	return forwardHeaders(dst, src, src, extraStrip...)
}

func ForwardTrailers(dst, src, headers http.Header, extraStrip ...string) http.Header {
	return forwardHeaders(dst, src, headers, extraStrip...)
}

func forwardHeaders(dst, src, connectionSource http.Header, extraStrip ...string) http.Header {
	if dst == nil {
		dst = http.Header{}
	}
	if len(src) == 0 {
		return dst
	}
	stripped := stripSet(connectionSource, extraStrip)
	for name, values := range src {
		key := http.CanonicalHeaderKey(name)
		if stripped[key] {
			continue
		}
		for _, value := range values {
			dst.Add(key, value)
		}
	}
	return dst
}

func stripSet(connectionSource http.Header, extraStrip []string) map[string]bool {
	stripped := make(map[string]bool, len(hopByHopHeaders)+len(proxyLeakHeaders)+len(extraStrip)+4)
	for _, name := range hopByHopHeaders {
		stripped[name] = true
	}
	for _, name := range proxyLeakHeaders {
		stripped[name] = true
	}
	for _, name := range extraStrip {
		if trimmed := strings.TrimSpace(name); trimmed != "" {
			stripped[http.CanonicalHeaderKey(trimmed)] = true
		}
	}
	if connectionSource != nil {
		for _, connection := range connectionSource.Values("Connection") {
			for token := range strings.SplitSeq(connection, ",") {
				if trimmed := strings.TrimSpace(token); trimmed != "" {
					stripped[http.CanonicalHeaderKey(trimmed)] = true
				}
			}
		}
	}
	return stripped
}
