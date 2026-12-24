package routing

import (
	"net/http"
	"slices"
	"testing"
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
		{"repeated header lines", []string{"realtime", "openai-beta.realtime-v1"}},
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
