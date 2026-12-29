package routing

import (
	"errors"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/tyk-swe/olp/internal/domain/oif"
)

func testRealtimeTemplate() *RealtimeTemplate {
	return &RealtimeTemplate{
		model:           "gpt-4o-realtime-preview",
		profileID:       "openai-direct",
		profileRevision: "v1",
	}
}

func TestRealtimeTemplateAdmitHandshakeSubprotocols(t *testing.T) {
	t.Parallel()
	tmpl := testRealtimeTemplate()
	const route = "realtime-route"
	const rawQuery = "model=" + route

	baseHeaders := func() http.Header {
		return http.Header{
			"Authorization":         {"Bearer olp_test_key"},
			"Connection":            {"Upgrade"},
			"Upgrade":               {"websocket"},
			"Sec-WebSocket-Version": {"13"},
			"Sec-WebSocket-Key":     {"dGhlIHNhbXBsZSBub25jZQ=="},
		}
	}

	t.Run("accepts absent Sec-WebSocket-Protocol", func(t *testing.T) {
		t.Parallel()
		if err := tmpl.AdmitHandshake(rawQuery, baseHeaders(), route); err != nil {
			t.Fatalf("AdmitHandshake() error = %v, want nil", err)
		}
	})

	for _, tc := range []struct {
		name   string
		header string
	}{
		{"single realtime token", "realtime"},
		{"multiple tokens", "realtime, openai-beta.realtime-v1"},
		{"tokens with tabs and spaces around comma", "realtime ,\t openai-beta.realtime-v1"},
		{"rfc6455 punctuation token", "chat.v1+json_2-beta"},
	} {
		t.Run("accepts "+tc.name, func(t *testing.T) {
			t.Parallel()
			h := baseHeaders()
			h.Set("Sec-WebSocket-Protocol", tc.header)
			if err := tmpl.AdmitHandshake(rawQuery, h, route); err != nil {
				t.Fatalf("AdmitHandshake(%q) error = %v, want nil", tc.header, err)
			}
		})
	}

	for _, tc := range []struct {
		name   string
		values []string
	}{
		{"empty header value", []string{""}},
		{"whitespace only", []string{"   "}},
		{"trailing comma", []string{"realtime, "}},
		{"leading comma", []string{",realtime"}},
		{"empty middle token", []string{"realtime,,v1"}},
		{"duplicate token", []string{"realtime, realtime"}},
		{"space inside token", []string{"real time"}},
		{"separator semicolon", []string{"realtime;v=1"}},
		{"separator quotes", []string{`"realtime"`}},
		{"separator slash", []string{"realtime/v1"}},
		{"control character", []string{"realtime\x00"}},
		{"non-ascii character", []string{"realtimé"}},
		{"duplicate token across header lines", []string{"realtime", "realtime"}},
		{"credential token on second header line", []string{"realtime", "openai-insecure-api-key.sk-test-123"}},
		{"openai insecure api key", []string{"openai-insecure-api-key.sk-test-123"}},
		{"openai insecure api key uppercase", []string{"OpenAI-Insecure-API-Key.sk-test-123"}},
		{"openai insecure api key bare", []string{"openai-insecure-api-key"}},
		{"openai insecure api key alongside realtime", []string{"realtime, openai-insecure-api-key.sk-test-123"}},
		{"bearer prefix credential token", []string{"realtime, bearer.sk-test-123"}},
		{"authorization prefix credential token", []string{"authorization.secret"}},
		{"api-key prefix credential token", []string{"api-key.secret"}},
	} {
		t.Run("rejects "+tc.name, func(t *testing.T) {
			t.Parallel()
			h := baseHeaders()
			h["Sec-WebSocket-Protocol"] = tc.values
			if err := tmpl.AdmitHandshake(rawQuery, h, route); err == nil {
				t.Fatalf("AdmitHandshake(%q) = nil, want error", tc.values)
			}
		})
	}

	t.Run("accepts repeated Sec-WebSocket-Protocol lines", func(t *testing.T) {
		t.Parallel()
		h := baseHeaders()
		h["Sec-WebSocket-Protocol"] = []string{"realtime", "openai-beta.realtime-v1"}
		if err := tmpl.AdmitHandshake(rawQuery, h, route); err != nil {
			t.Fatalf("AdmitHandshake() error = %v, want nil", err)
		}
	})

	t.Run("still requires Authorization header", func(t *testing.T) {
		t.Parallel()
		h := baseHeaders()
		h.Del("Authorization")
		h.Set("Sec-WebSocket-Protocol", "realtime")
		if err := tmpl.AdmitHandshake(rawQuery, h, route); err == nil {
			t.Fatal("AdmitHandshake without Authorization = nil, want error")
		}
	})
}

func TestRealtimeTemplateAdmitHandshakeHeaders(t *testing.T) {
	t.Parallel()
	tmpl := testRealtimeTemplate()
	const route = "realtime-route"
	const rawQuery = "model=" + route

	baseHeaders := func() http.Header {
		return http.Header{
			"Authorization":         {"Bearer olp_test_key"},
			"Connection":            {"Upgrade"},
			"Upgrade":               {"websocket"},
			"Sec-WebSocket-Version": {"13"},
			"Sec-WebSocket-Key":     {"dGhlIHNhbXBsZSBub25jZQ=="},
		}
	}

	t.Run("accepts OpenAI-Beta and browser upgrade headers", func(t *testing.T) {
		t.Parallel()
		h := baseHeaders()
		h.Set("OpenAI-Beta", "realtime=v1")
		h.Set("Cache-Control", "no-cache")
		h.Set("Pragma", "no-cache")
		h.Set("Accept-Language", "en-US,en;q=0.9")
		if err := tmpl.AdmitHandshake(rawQuery, h, route); err != nil {
			t.Fatalf("AdmitHandshake() error = %v, want nil", err)
		}
	})

	raw, err := os.ReadFile("../../docs/use/compatibility.md")
	if err != nil {
		t.Fatal(err)
	}
	_, handshake, _ := strings.Cut(string(raw), "#### Realtime handshake headers")
	handshake, _, _ = strings.Cut(handshake, "\n## ")
	checkHeader := func(t *testing.T, header string, repeated bool) {
		t.Helper()
		for line := range strings.Lines(handshake) {
			if strings.HasPrefix(line, "| ") && strings.Contains(line, "`"+header+"`") && strings.Contains(line, "One value per supplied header") != repeated {
				return
			}
		}
		t.Errorf("docs/use/compatibility.md missing handshake rule for %s (repeated=%t)", header, repeated)
	}
	for _, tc := range []struct {
		header string
		values []string
	}{
		{"Sec-WebSocket-Protocol", []string{"realtime", "openai-beta.realtime-v1"}},
		{"Sec-WebSocket-Extensions", []string{"permessage-deflate", "client_max_window_bits"}},
		{"Connection", []string{"keep-alive", "Upgrade"}},
		{"Accept-Encoding", []string{"gzip", "deflate"}},
		{"Accept-Language", []string{"en-US", "fr-CA;q=0.8"}},
		{"Cache-Control", []string{"no-cache", "no-store"}},
		{"Pragma", []string{"no-cache", "no-transform"}},
		{"Forwarded", []string{"for=192.0.2.43", "for=198.51.100.17"}},
		{"X-Forwarded-For", []string{"192.0.2.43", "198.51.100.17"}},
		{"Via", []string{"1.1 proxy-a", "1.1 proxy-b"}},
		{"Tracestate", []string{"vendor1=val1", "vendor2=val2"}},
		{"OpenAI-Beta", []string{"realtime=v1", "assistants=v2"}},
	} {
		t.Run("accepts multi-line list header "+tc.header, func(t *testing.T) {
			t.Parallel()
			checkHeader(t, tc.header, true)
			h := baseHeaders()
			h[tc.header] = tc.values
			if err := tmpl.AdmitHandshake(rawQuery, h, route); err != nil {
				t.Fatalf("AdmitHandshake(%s) error = %v, want nil", tc.header, err)
			}
		})
	}

	for _, tc := range []struct {
		header string
		values []string
	}{
		{"Authorization", []string{"Bearer key1", "Bearer key2"}},
		{"Upgrade", []string{"websocket", "websocket"}},
		{"Sec-WebSocket-Key", []string{"dGhlIHNhbXBsZSBub25jZQ==", "YW5vdGhlciBub25jZQ=="}},
		{"Sec-WebSocket-Version", []string{"13", "13"}},
		{"Origin", []string{"https://a.example", "https://b.example"}},
		{"User-Agent", []string{"agent-a", "agent-b"}},
		{"X-OLP-Attribution", []string{"team-a", "team-b"}},
		{"X-OLP-End-User", []string{"user-1", "user-2"}},
		{"X-OLP-Provider-Credential", []string{"cred-1", "cred-2"}},
		{"X-OLP-Agent-Identity", []string{"agent-1", "agent-2"}},
		{"X-Forwarded-Host", []string{"a.example", "b.example"}},
		{"X-Forwarded-Proto", []string{"https", "http"}},
		{"Traceparent", []string{"00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01", "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b8-01"}},
	} {
		t.Run("rejects repeated single-valued header "+tc.header, func(t *testing.T) {
			t.Parallel()
			checkHeader(t, tc.header, false)
			h := baseHeaders()
			h[tc.header] = tc.values
			err := tmpl.AdmitHandshake(rawQuery, h, route)
			incompat, ok := errors.AsType[*oif.Incompatibility](err)
			if !ok || incompat.Code != "realtime_control_unavailable" || incompat.Requirement != "single_header" {
				t.Fatalf("AdmitHandshake(%s) error = %v, want realtime_control_unavailable/single_header", tc.header, err)
			}
		})
	}

	for _, tc := range []struct {
		name   string
		values []string
	}{
		{"single unknown header", []string{"value"}},
		{"repeated unknown header", []string{"value1", "value2"}},
	} {
		t.Run("rejects "+tc.name+" with native_realtime_header", func(t *testing.T) {
			t.Parallel()
			h := baseHeaders()
			h["X-Custom-Unknown"] = tc.values
			err := tmpl.AdmitHandshake(rawQuery, h, route)
			incompat, ok := errors.AsType[*oif.Incompatibility](err)
			if !ok || incompat.Code != "realtime_control_unavailable" || incompat.Requirement != "native_realtime_header" {
				t.Fatalf("AdmitHandshake() error = %v, want realtime_control_unavailable/native_realtime_header", err)
			}
		})
	}

	for _, tc := range []struct {
		name   string
		values []string
	}{
		{"empty slice", []string{}},
		{"empty value", []string{""}},
		{"whitespace only", []string{" \t "}},
		{"empty second line", []string{"realtime=v1", ""}},
		{"control character NUL", []string{"realtime=v1\x00"}},
		{"carriage return", []string{"realtime=v1\r"}},
		{"line feed", []string{"realtime=v1\nX-Injected: 1"}},
		{"DEL character", []string{"realtime=v1\x7f"}},
		{"exceeds 2048 bytes single line", []string{strings.Repeat("a", 2049)}},
		{"exceeds 2048 bytes joined", []string{strings.Repeat("a", 1024), strings.Repeat("b", 1024)}},
	} {
		t.Run("rejects malformed OpenAI-Beta "+tc.name, func(t *testing.T) {
			t.Parallel()
			h := baseHeaders()
			h["OpenAI-Beta"] = tc.values
			err := tmpl.AdmitHandshake(rawQuery, h, route)
			incompat, ok := errors.AsType[*oif.Incompatibility](err)
			if !ok || incompat.Code != "realtime_control_unavailable" || incompat.Requirement != "valid_openai_beta" {
				t.Fatalf("AdmitHandshake(OpenAI-Beta=%q) error = %v, want realtime_control_unavailable/valid_openai_beta", tc.values, err)
			}
		})
	}
}

func TestParseRealtimeOpenAIBeta(t *testing.T) {
	t.Parallel()

	got, err := ParseRealtimeOpenAIBeta(nil)
	if err != nil || got != "" {
		t.Fatalf("ParseRealtimeOpenAIBeta(nil) = (%q, %v), want (\"\", nil)", got, err)
	}

	got, err = ParseRealtimeOpenAIBeta([]string{" realtime=v1 ", "\tassistants=v2"})
	if err != nil || got != "realtime=v1,assistants=v2" {
		t.Fatalf("ParseRealtimeOpenAIBeta() = (%q, %v), want (%q, nil)", got, err, "realtime=v1,assistants=v2")
	}

	exactLimit := []string{strings.Repeat("a", 1024), strings.Repeat("b", 1023)}
	got, err = ParseRealtimeOpenAIBeta(exactLimit)
	if err != nil || len(got) != 2048 {
		t.Fatalf("ParseRealtimeOpenAIBeta(exact 2048) = (len=%d, %v), want (2048, nil)", len(got), err)
	}
}

func TestParseRealtimeSubprotocols(t *testing.T) {
	t.Parallel()

	got, err := ParseRealtimeSubprotocols(nil)
	if err != nil || got != nil {
		t.Fatalf("ParseRealtimeSubprotocols(nil) = (%v, %v), want (nil, nil)", got, err)
	}

	got, err = ParseRealtimeSubprotocols([]string{"realtime, openai-beta.realtime-v1", "custom.v2"})
	if err != nil {
		t.Fatalf("ParseRealtimeSubprotocols() error = %v", err)
	}
	want := []string{"realtime", "openai-beta.realtime-v1", "custom.v2"}
	if !slices.Equal(got, want) {
		t.Fatalf("ParseRealtimeSubprotocols() = %v, want %v", got, want)
	}
}
