package kernel

import (
	"encoding/json"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/tyk-swe/olp/internal/gateway/events"
	"github.com/tyk-swe/olp/internal/routing"
)

func rateLimitedProvider(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusTooManyRequests)
	_, _ = io.WriteString(w, `{"error":{"message":"rate limited","type":"rate_limit_error"}}`)
}

func streamingSuccessProvider(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/event-stream")
	w.WriteHeader(http.StatusOK)
	_, _ = io.WriteString(w, "data: {\"id\":\"chatcmpl-1\",\"object\":\"chat.completion.chunk\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"ok\"}}]}\n\n")
	_, _ = io.WriteString(w, "data: [DONE]\n\n")
}

func configureFailoverRoutes(t *testing.T, h *harness, primarySlug, fallbackSlug string) (primaryRev, fallbackRev string) {
	t.Helper()
	h.republish(func(snapshot *routing.Snapshot, a, b routing.Provider) {
		a.VendorID = "openai"
		b.VendorID = "openai"
		a.Capabilities = append(a.Capabilities, routing.Capability{Model: modelA, Operation: "embeddings", Surface: "openai", Mode: "unary"})
		b.Capabilities = append(b.Capabilities, routing.Capability{Model: modelB, Operation: "embeddings", Surface: "openai", Mode: "unary"})
		base := snapshot.Routes[routeSlug]
		base.Operations = []string{"generation", "embeddings"}
		primary := base
		primary.ID = uuid.NewString()
		primary.RevisionID = uuid.NewString()
		primary.Slug = primarySlug
		primary.Targets = []routing.Target{base.Targets[0]}
		primary.Retry = routing.Retry{
			classRateLimit: {
				MaxRetries:    1,
				BaseBackoffMS: 1,
				MaxBackoffMS:  1,
			},
		}
		primary.Fallbacks = []routing.Fallback{
			{
				Route: fallbackSlug,
				On:    []string{routing.FallbackRateLimit, routing.FallbackExhausted},
			},
		}
		fallback := base
		fallback.ID = uuid.NewString()
		fallback.RevisionID = uuid.NewString()
		fallback.Slug = fallbackSlug
		fallback.Targets = []routing.Target{base.Targets[1]}
		primaryRev = primary.RevisionID
		fallbackRev = fallback.RevisionID
		snapshot.Routes[primarySlug] = primary
		snapshot.Routes[fallbackSlug] = fallback
		snapshot.Providers[a.ID] = a
		snapshot.Providers[b.ID] = b
	})
	return primaryRev, fallbackRev
}

func setResponseMetadata(h *harness, secret string, enabled bool) {
	h.rt.mu.Lock()
	defer h.rt.mu.Unlock()
	auth := h.rt.keys[secret]
	auth.Policy.ResponseMetadata = enabled
	h.rt.keys[secret] = auth
}

func assertNonNegativeIntHeader(t *testing.T, h http.Header, name string) int64 {
	t.Helper()
	raw := h.Get(name)
	if raw == "" {
		t.Fatalf("missing header %s", name)
	}
	v, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || v < 0 {
		t.Fatalf("header %s = %q, want non-negative integer", name, raw)
	}
	return v
}

func TestFailoverTelemetryHeadersOnExhaustedErrors(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name             string
		path             string
		body             string
		responseMetadata bool
	}{
		{
			name:             "non-streaming without response_metadata",
			path:             "/v1/chat/completions",
			body:             `{"model":"primary-failover","messages":[{"role":"user","content":"hi"}]}`,
			responseMetadata: false,
		},
		{
			name:             "non-streaming with response_metadata",
			path:             "/v1/chat/completions",
			body:             `{"model":"primary-failover","messages":[{"role":"user","content":"hi"}]}`,
			responseMetadata: true,
		},
		{
			name:             "pre-commit streaming without response_metadata",
			path:             "/v1/chat/completions",
			body:             `{"model":"primary-failover","stream":true,"messages":[{"role":"user","content":"hi"}]}`,
			responseMetadata: false,
		},
		{
			name:             "pre-commit streaming with response_metadata",
			path:             "/v1/chat/completions",
			body:             `{"model":"primary-failover","stream":true,"messages":[{"role":"user","content":"hi"}]}`,
			responseMetadata: true,
		},
		{
			name:             "unary embeddings without response_metadata",
			path:             "/v1/embeddings",
			body:             `{"model":"primary-failover","input":"hello"}`,
			responseMetadata: false,
		},
		{
			name:             "unary embeddings with response_metadata",
			path:             "/v1/embeddings",
			body:             `{"model":"primary-failover","input":"hello"}`,
			responseMetadata: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t, Config{})
			_, fallbackRev := configureFailoverRoutes(t, h, "primary-failover", "backup-failover")
			setResponseMetadata(h, fullKey, tc.responseMetadata)
			h.mock.set("a", rateLimitedProvider)
			h.mock.set("b", rateLimitedProvider)

			resp := h.do(t.Context(), http.MethodPost, tc.path, fullKey, []byte(tc.body), nil)
			defer func() { _ = resp.Body.Close() }()
			raw, _ := io.ReadAll(resp.Body)

			if resp.StatusCode != http.StatusTooManyRequests {
				t.Fatalf("status = %d, want 429; body = %s", resp.StatusCode, raw)
			}
			// Verify OpenAI error JSON schema is unchanged.
			var errBody map[string]any
			if err := json.Unmarshal(raw, &errBody); err != nil {
				t.Fatalf("error body is not JSON: %v (%s)", err, raw)
			}
			if _, ok := errBody["error"].(map[string]any); !ok {
				t.Fatalf("expected standard error envelope, got %v", errBody)
			}

			if resp.Header.Get("X-Request-Id") == "" {
				t.Errorf("expected X-Request-Id on error response")
			}
			// Primary runs 1 initial attempt + 1 retry = 2, then fallback runs 1 attempt = 3 total.
			if got := resp.Header.Get("X-Olp-Attempts"); got != "3" {
				t.Errorf("X-Olp-Attempts = %q, want 3", got)
			}
			if got := resp.Header.Get("X-Olp-Retries"); got != "1" {
				t.Errorf("X-Olp-Retries = %q, want 1", got)
			}
			if got := resp.Header.Get("X-Olp-Fallbacks"); got != "1" {
				t.Errorf("X-Olp-Fallbacks = %q, want 1", got)
			}
			if got := resp.Header.Get("X-Olp-Fallback-Reason"); !strings.Contains(got, routing.FallbackRateLimit) {
				t.Errorf("X-Olp-Fallback-Reason = %q, want to contain %q", got, routing.FallbackRateLimit)
			}
			assertNonNegativeIntHeader(t, resp.Header, "X-Olp-Overhead-Duration-Ms")

			if tc.responseMetadata {
				if got := resp.Header.Get("X-Olp-Provider"); got != "openai" {
					t.Errorf("X-Olp-Provider = %q, want openai", got)
				}
				if got := resp.Header.Get("X-Olp-Upstream-Model"); got != modelB {
					t.Errorf("X-Olp-Upstream-Model = %q, want %q", got, modelB)
				}
				if got := resp.Header.Get("X-Olp-Route-Revision"); got != fallbackRev {
					t.Errorf("X-Olp-Route-Revision = %q, want %q", got, fallbackRev)
				}
				if got := resp.Header.Get("X-Olp-Cost"); got != "" {
					t.Errorf("X-Olp-Cost = %q, want empty on error response", got)
				}
			} else {
				for _, gated := range []string{"X-Olp-Provider", "X-Olp-Upstream-Model", "X-Olp-Route-Revision", "X-Olp-Cost"} {
					if got := resp.Header.Get(gated); got != "" {
						t.Errorf("gated header %s = %q, want empty when response_metadata is disabled", gated, got)
					}
				}
			}
		})
	}
}

func TestFailoverTelemetryHeadersOnRecoveredSuccess(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name             string
		stream           bool
		responseMetadata bool
	}{
		{name: "non-streaming without response_metadata", stream: false, responseMetadata: false},
		{name: "non-streaming with response_metadata", stream: false, responseMetadata: true},
		{name: "streaming without response_metadata", stream: true, responseMetadata: false},
		{name: "streaming with response_metadata", stream: true, responseMetadata: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t, Config{})
			_, fallbackRev := configureFailoverRoutes(t, h, "primary-recover", "backup-recover")
			setResponseMetadata(h, fullKey, tc.responseMetadata)
			h.mock.set("a", rateLimitedProvider)

			body := `{"model":"primary-recover","messages":[{"role":"user","content":"hi"}]}`
			if tc.stream {
				h.mock.set("b", streamingSuccessProvider)
				body = `{"model":"primary-recover","stream":true,"messages":[{"role":"user","content":"hi"}]}`
			}
			resp := h.do(t.Context(), http.MethodPost, "/v1/chat/completions", fullKey, []byte(body), nil)
			defer func() { _ = resp.Body.Close() }()
			_, _ = io.ReadAll(resp.Body)

			if resp.StatusCode != http.StatusOK {
				t.Fatalf("status = %d, want 200", resp.StatusCode)
			}
			if got := resp.Header.Get("X-Olp-Attempts"); got != "3" {
				t.Errorf("X-Olp-Attempts = %q, want 3", got)
			}
			if got := resp.Header.Get("X-Olp-Retries"); got != "1" {
				t.Errorf("X-Olp-Retries = %q, want 1", got)
			}
			if got := resp.Header.Get("X-Olp-Fallbacks"); got != "1" {
				t.Errorf("X-Olp-Fallbacks = %q, want 1", got)
			}
			if got := resp.Header.Get("X-Olp-Fallback-Reason"); !strings.Contains(got, routing.FallbackRateLimit) {
				t.Errorf("X-Olp-Fallback-Reason = %q, want to contain %q", got, routing.FallbackRateLimit)
			}
			assertNonNegativeIntHeader(t, resp.Header, "X-Olp-Overhead-Duration-Ms")

			if tc.responseMetadata {
				if got := resp.Header.Get("X-Olp-Provider"); got != "openai" {
					t.Errorf("X-Olp-Provider = %q, want openai", got)
				}
				if got := resp.Header.Get("X-Olp-Upstream-Model"); got != modelB {
					t.Errorf("X-Olp-Upstream-Model = %q, want %q", got, modelB)
				}
				if got := resp.Header.Get("X-Olp-Route-Revision"); got != fallbackRev {
					t.Errorf("X-Olp-Route-Revision = %q, want %q", got, fallbackRev)
				}
				if tc.stream {
					if got := resp.Header.Get("X-Olp-Cost"); got != "" {
						t.Errorf("X-Olp-Cost = %q, want empty on streaming response", got)
					}
				}
			} else {
				for _, gated := range []string{"X-Olp-Provider", "X-Olp-Upstream-Model", "X-Olp-Route-Revision", "X-Olp-Cost"} {
					if got := resp.Header.Get(gated); got != "" {
						t.Errorf("gated header %s = %q, want empty when response_metadata is disabled", gated, got)
					}
				}
			}
		})
	}
}

func TestFailoverTelemetryHeadersStreamingRetrySuccess(t *testing.T) {
	t.Parallel()
	h := newHarness(t, Config{})
	configureFailoverRoutes(t, h, "primary-stream-retry", "backup-stream-retry")
	setResponseMetadata(h, fullKey, true)

	var calls atomic.Int32
	h.mock.set("a", func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 1 {
			rateLimitedProvider(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "data: {\"id\":\"chatcmpl-1\",\"object\":\"chat.completion.chunk\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"ok\"}}]}\n\n")
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
	})

	resp := h.do(t.Context(), http.MethodPost, "/v1/chat/completions", fullKey, []byte(`{"model":"primary-stream-retry","stream":true,"messages":[{"role":"user","content":"hi"}]}`), nil)
	defer func() { _ = resp.Body.Close() }()
	_, _ = io.ReadAll(resp.Body)

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
	if got := resp.Header.Get("X-Olp-Attempts"); got != "2" {
		t.Errorf("X-Olp-Attempts = %q, want 2", got)
	}
	if got := resp.Header.Get("X-Olp-Retries"); got != "1" {
		t.Errorf("X-Olp-Retries = %q, want 1", got)
	}
	if got := resp.Header.Get("X-Olp-Fallbacks"); got != "0" {
		t.Errorf("X-Olp-Fallbacks = %q, want 0", got)
	}
	if got := resp.Header.Get("X-Olp-Fallback-Reason"); got != "" {
		t.Errorf("X-Olp-Fallback-Reason = %q, want empty when no fallback ran", got)
	}
	if got := resp.Header.Get("X-Olp-Upstream-Model"); got != modelA {
		t.Errorf("X-Olp-Upstream-Model = %q, want %q", got, modelA)
	}
	assertNonNegativeIntHeader(t, resp.Header, "X-Olp-Overhead-Duration-Ms")
}

func TestPreDispatchRejectionsOmitFailoverHeaders(t *testing.T) {
	t.Parallel()
	h := newHarness(t, Config{})
	setResponseMetadata(h, fullKey, true)

	allTelemetry := []string{
		"X-Olp-Attempts",
		"X-Olp-Retries",
		"X-Olp-Fallbacks",
		"X-Olp-Fallback-Reason",
		"X-Olp-Overhead-Duration-Ms",
		"X-Olp-Provider",
		"X-Olp-Upstream-Model",
		"X-Olp-Route-Revision",
		"X-Olp-Cost",
	}

	cases := []struct {
		name       string
		key        string
		body       string
		wantStatus int
	}{
		{name: "authentication failure", key: "olp_bad_key", body: entryChat, wantStatus: http.StatusUnauthorized},
		{name: "malformed JSON", key: fullKey, body: "{not-json", wantStatus: http.StatusBadRequest},
		{name: "unknown model", key: fullKey, body: `{"model":"does-not-exist","messages":[{"role":"user","content":"hi"}]}`, wantStatus: http.StatusNotFound},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			resp := h.do(t.Context(), http.MethodPost, "/v1/chat/completions", tc.key, []byte(tc.body), nil)
			defer func() { _ = resp.Body.Close() }()
			_, _ = io.ReadAll(resp.Body)

			if resp.StatusCode != tc.wantStatus {
				t.Fatalf("status = %d, want %d", resp.StatusCode, tc.wantStatus)
			}
			for _, hdr := range allTelemetry {
				if got := resp.Header.Get(hdr); got != "" {
					t.Errorf("pre-dispatch rejection unexpectedly emitted %s = %q", hdr, got)
				}
			}
		})
	}
}

func TestOverheadDurationCalculation(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 12, 27, 1, 0, 0, 0, time.UTC)
	now := start.Add(250 * time.Millisecond)

	x := &Run{
		Identity: Identity{
			startedAt: start,
			now:       func() time.Time { return now },
		},
		Accounting: Accounting{
			attemptCount: 2,
			facts: []events.AttemptFact{
				{Ordinal: 1, Retry: 0, Duration: 100 * time.Millisecond},
				{Ordinal: 2, Retry: 1, Duration: 120 * time.Millisecond},
			},
		},
	}
	h := make(http.Header)
	x.ErrorHeaders(h)
	if got := h.Get("X-Olp-Overhead-Duration-Ms"); got != "30" {
		t.Errorf("X-Olp-Overhead-Duration-Ms = %q, want 30", got)
	}
	if got := h.Get("X-Olp-Retries"); got != "1" {
		t.Errorf("X-Olp-Retries = %q, want 1", got)
	}

	// Cumulative attempt durations exceeding total elapsed clamp to 0.
	x.Accounting.facts[1].Duration = 200 * time.Millisecond
	h2 := make(http.Header)
	x.ErrorHeaders(h2)
	if got := h2.Get("X-Olp-Overhead-Duration-Ms"); got != "0" {
		t.Errorf("clamped X-Olp-Overhead-Duration-Ms = %q, want 0", got)
	}
}

func TestCORSExposesFailoverHeadersOnError(t *testing.T) {
	t.Parallel()
	h := newHarness(t, Config{CORSAllowedOrigins: []string{"https://app.example"}})
	configureFailoverRoutes(t, h, "primary-cors", "backup-cors")
	h.mock.set("a", rateLimitedProvider)
	h.mock.set("b", rateLimitedProvider)

	resp := h.do(t.Context(), http.MethodPost, "/v1/chat/completions", fullKey,
		[]byte(`{"model":"primary-cors","messages":[{"role":"user","content":"hi"}]}`),
		map[string]string{"Origin": "https://app.example"})
	defer func() { _ = resp.Body.Close() }()
	_, _ = io.ReadAll(resp.Body)

	if resp.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("status = %d, want 429", resp.StatusCode)
	}
	exposed := resp.Header.Get("Access-Control-Expose-Headers")
	for _, want := range []string{
		"X-Request-Id",
		"X-OLP-Attempts",
		"X-OLP-Retries",
		"X-OLP-Fallbacks",
		"X-OLP-Fallback-Reason",
		"X-OLP-Overhead-Duration-Ms",
		"X-OLP-Route-Revision",
		"X-OLP-Provider",
		"X-OLP-Upstream-Model",
		"X-OLP-Cost",
	} {
		if !strings.Contains(exposed, want) {
			t.Errorf("Access-Control-Expose-Headers missing %q: %q", want, exposed)
		}
	}
}
