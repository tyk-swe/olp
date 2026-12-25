package sinks

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/tyk-swe/olp/internal/platform/egress"
)

func loopbackPolicy() *egress.Policy {
	return &egress.Policy{
		Strict:          true,
		AllowedNetworks: []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")},
		PlainHTTPHosts:  []string{"127.0.0.1"},
	}
}

func TestDeliverSignedSinkTest(t *testing.T) {
	t.Run("delivers signed test payload without leaking secrets or body", func(t *testing.T) {
		var gotSig, gotIdem, gotEventID string
		var gotBody []byte
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			gotSig = r.Header.Get("X-OLP-Signature")
			gotIdem = r.Header.Get("Idempotency-Key")
			gotEventID = r.Header.Get("X-OLP-Event-ID")
			gotBody, _ = io.ReadAll(r.Body)
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("internal upstream response text"))
		}))
		defer server.Close()

		sink := Definition{
			ID:          "00000000-0000-4000-8000-000000000010",
			Name:        "Signed audit",
			Type:        "https",
			Destination: server.URL,
			Streams:     []string{"requests"},
			Enabled:     true,
		}
		secret := []byte("my-hmac-signing-secret")
		result := deliverTest(t.Context(), loopbackPolicy(), sink, secret, time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC))

		if result.Status != "delivered" {
			t.Fatalf("status = %q, error = %v", result.Status, result.ErrorCode)
		}
		if result.ErrorCode != nil {
			t.Fatalf("expected nil error_code, got %q", *result.ErrorCode)
		}
		if gotSig == "" || gotIdem == "" || gotEventID == "" {
			t.Errorf("missing expected headers: sig=%q idem=%q event=%q", gotSig, gotIdem, gotEventID)
		}
		var payload map[string]any
		if err := json.Unmarshal(gotBody, &payload); err != nil {
			t.Fatalf("body is not JSON: %v", err)
		}
		if payload["test"] != true || payload["stream"] != "requests" {
			t.Errorf("unexpected payload: %+v", payload)
		}
		rawResult, _ := json.Marshal(result)
		for _, forbidden := range []string{"my-hmac-signing-secret", "internal upstream response text"} {
			if strings.Contains(string(rawResult), forbidden) {
				t.Errorf("result leaked %q: %s", forbidden, rawResult)
			}
		}
	})

	t.Run("enforces egress policy", func(t *testing.T) {
		sink := Definition{
			ID:          "00000000-0000-4000-8000-000000000011",
			Destination: "http://127.0.0.1:9999/signed",
			Streams:     []string{"requests"},
		}
		result := deliverTest(t.Context(), &egress.Policy{Strict: true}, sink, nil, time.Now().UTC())
		if result.Status != "failed" || result.ErrorCode == nil || *result.ErrorCode != "endpoint" {
			t.Fatalf("expected endpoint error, got %+v", result)
		}
	})

	t.Run("returns status on non-2xx", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusUnauthorized)
		}))
		defer server.Close()
		sink := Definition{ID: "sink-status", Destination: server.URL, Streams: []string{"requests"}}
		result := deliverTest(t.Context(), loopbackPolicy(), sink, nil, time.Now().UTC())
		if result.Status != "failed" || result.ErrorCode == nil || *result.ErrorCode != "status" {
			t.Fatalf("expected status error, got %+v", result)
		}
	})

	t.Run("returns timeout when context expires", func(t *testing.T) {
		block := make(chan struct{})
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			<-block
			w.WriteHeader(http.StatusOK)
		}))
		defer func() {
			close(block)
			server.Close()
		}()
		sink := Definition{ID: "sink-timeout", Destination: server.URL, Streams: []string{"requests"}}
		ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
		defer cancel()
		result := deliverTest(ctx, loopbackPolicy(), sink, nil, time.Now().UTC())
		if result.Status != "failed" || result.ErrorCode == nil || *result.ErrorCode != "timeout" {
			t.Fatalf("expected timeout error, got %+v", result)
		}
	})
}

func TestSignedSinkTestLimiter(t *testing.T) {
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	limiter := newTestLimiter(2, time.Minute)
	limiter.now = func() time.Time { return now }

	if !limiter.allow("s1") {
		t.Fatal("expected first request to be allowed")
	}
	if !limiter.allow("s1") {
		t.Fatal("expected second request to be allowed")
	}
	if limiter.allow("s1") {
		t.Fatal("expected third request to be rate limited")
	}
	if !limiter.allow("s2") {
		t.Fatal("expected independent sink budget")
	}
	now = now.Add(61 * time.Second)
	if !limiter.allow("s1") {
		t.Fatal("expected request after window to be allowed")
	}
}
