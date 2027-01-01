package logs

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/tyk-swe/olp/internal/domain/protocols"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/export/capture"
	"github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/limits"
	"github.com/tyk-swe/olp/internal/limits/admission"
	"github.com/tyk-swe/olp/internal/usage"
	"github.com/tyk-swe/olp/internal/usage/rates"
)

const (
	testTraceID = "abcdef00112233445566778899abcdef"
	testSpanID  = "1122334455667788"
	testParent  = "8877665544332211"
)

type stubAuth struct {
	byToken map[string]authority.Authority
}

func (s stubAuth) Authenticate(token string) (*authority.Authority, error) {
	auth, ok := s.byToken[token]
	if !ok {
		return nil, authority.ErrInvalidKey
	}
	return &auth, nil
}

type fakeStore struct {
	reserveErr error
	emitErr    error
	providers  map[string]resolvedProvider
	idemp      map[string]string
	emitted    []usage.Event
	spans      []spanRecord
	capture    *capture.Manager
	genID      string
}

func newFakeStore() *fakeStore {
	return &fakeStore{
		providers: map[string]resolvedProvider{},
		idemp:     map[string]string{},
		genID:     uuid.NewString(),
	}
}

func (f *fakeStore) reserve(context.Context, authority.Authority) ([]*admission.Lease, error) {
	return nil, f.reserveErr
}

func (f *fakeStore) record(_ context.Context, auth authority.Authority, key, requestID string, build buildEntry) (logResult, error) {
	composite := *auth.ProjectID + ":" + key
	if existing, ok := f.idemp[composite]; key != "" && ok {
		return logResult{RequestID: existing, Status: "deduplicated"}, nil
	}
	event, span := build()
	if err := f.emit(event); err != nil {
		return logResult{}, err
	}
	if span != nil {
		f.spans = append(f.spans, *span)
	}
	if key != "" {
		f.idemp[composite] = requestID
	}
	return logResult{RequestID: requestID, Status: "accepted"}, nil
}

func (f *fakeStore) resolveProvider(_ context.Context, _, provider string) (resolvedProvider, error) {
	return f.providers[strings.ToLower(provider)], nil
}

func (f *fakeStore) emit(event usage.Event) error {
	if f.emitErr != nil {
		return f.emitErr
	}
	if _, err := usage.Validate(&event); err != nil {
		return err
	}
	// Also verify wire round-trip (Encode -> Decode -> Validate).
	raw, err := usage.Encode(&event)
	if err != nil {
		return err
	}
	decoded, err := usage.Decode(raw)
	if err != nil {
		return err
	}
	if _, err := usage.Validate(decoded); err != nil {
		return err
	}
	f.emitted = append(f.emitted, *decoded)
	return nil
}

func (f *fakeStore) captureManager() *capture.Manager { return f.capture }
func (f *fakeStore) runtimeGenerationID() string      { return f.genID }

func testAuthorities() (stubAuth, string, string) {
	projectID := uuid.NewString()
	keyID := uuid.NewString()
	otherKeyID := uuid.NewString()
	return stubAuth{byToken: map[string]authority.Authority{
		"logs-key": {
			ID:        keyID,
			LookupID:  "logslookup",
			ProjectID: &projectID,
			Policy:    authority.KeyPolicy{Scopes: []string{"logs_write"}},
		},
		"inference-only": {
			ID:        otherKeyID,
			LookupID:  "inferlookup",
			ProjectID: &projectID,
			Policy:    authority.KeyPolicy{Scopes: []string{"inference", "traces_write"}},
		},
		"no-project": {
			ID:       uuid.NewString(),
			LookupID: "noproj",
			Policy:   authority.KeyPolicy{Scopes: []string{"logs_write"}},
		},
	}}, projectID, keyID
}

func newTestIngester(store *fakeStore) (*Ingester, string, string) {
	auth, projectID, keyID := testAuthorities()
	fixedNow := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	return &Ingester{
		keys:  auth,
		store: store,
		now:   func() time.Time { return fixedNow },
	}, projectID, keyID
}

func postLogs(h http.Handler, token, contentType, body string, extraHeaders map[string]string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "/v1/logs", strings.NewReader(body))
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	for k, v := range extraHeaders {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestSingleLogIngestionMatchedAndUnconfiguredProvider(t *testing.T) {
	t.Parallel()
	store := newFakeStore()
	providerID := uuid.NewString()
	revID := uuid.NewString()
	store.providers["openai"] = resolvedProvider{ID: providerID, ActiveRevisionID: revID}
	ingester, _, keyID := newTestIngester(store)

	// 1. Matched configured provider with OpenAI usage, traceId, spanId, and custom metadata.
	matchedBody := `{
		"request": {
			"url": "https://api.openai.com/v1/chat/completions",
			"provider": "openai",
			"method": "POST",
			"headers": {"Authorization": "Bearer sk-secret", "Content-Type": "application/json"},
			"body": {"model": "gpt-4o", "messages": [{"role": "user", "content": "hello"}]}
		},
		"response": {
			"status": 200,
			"response_time": 420,
			"time": "2026-06-01T11:59:00Z",
			"streamingMode": false,
			"body": {
				"model": "gpt-4o-2024-08-06",
				"usage": {"prompt_tokens": 120, "completion_tokens": 30, "prompt_tokens_details": {"cached_tokens": 20}}
			}
		},
		"metadata": {
			"organization": "acme",
			"user": "alice@example.com",
			"traceId": "` + testTraceID + `",
			"spanId": "` + testSpanID + `",
			"parentSpanId": "` + testParent + `",
			"spanName": "direct-chat",
			"env": "prod"
		}
	}`

	rec := postLogs(ingester, "logs-key", jsonType, matchedBody, nil)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("status = %d, want 202: %s", rec.Code, rec.Body.String())
	}
	var resp logResult
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if _, err := uuid.Parse(resp.RequestID); err != nil || resp.Status != "accepted" {
		t.Fatalf("unexpected response: %+v", resp)
	}
	if len(store.emitted) != 1 {
		t.Fatalf("emitted = %d, want 1", len(store.emitted))
	}
	ev := store.emitted[0]
	if ev.Origin != usage.OriginExternalLog {
		t.Fatalf("origin = %q, want %q", ev.Origin, usage.OriginExternalLog)
	}
	if ev.APIKeyID != keyID {
		t.Fatalf("api_key_id = %q, want %q", ev.APIKeyID, keyID)
	}
	if ev.ProviderID == nil || *ev.ProviderID != providerID {
		t.Fatalf("provider_id = %v, want %q", ev.ProviderID, providerID)
	}
	if ev.UpstreamModel == nil || *ev.UpstreamModel != "gpt-4o-2024-08-06" {
		t.Fatalf("upstream_model = %v, want gpt-4o-2024-08-06", ev.UpstreamModel)
	}
	if ev.TraceID != testTraceID {
		t.Fatalf("trace_id = %q, want %q", ev.TraceID, testTraceID)
	}
	if ev.EndUserDigest == "" {
		t.Fatal("expected non-empty end_user_digest")
	}
	if ev.Attribution["env"] != "prod" || ev.Attribution["organization"] != "acme" {
		t.Fatalf("unexpected attribution: %v", ev.Attribution)
	}
	if ev.InputTokens == nil || *ev.InputTokens != 120 || ev.OutputTokens == nil || *ev.OutputTokens != 30 || ev.CachedInputTokens == nil || *ev.CachedInputTokens != 20 {
		t.Fatalf("unexpected usage quantities: %+v", ev.UsageQuantities)
	}
	if len(ev.Attempts) != 1 || ev.Attempts[0].Routing == nil || !ev.Attempts[0].Routing.BudgetExempt || ev.Attempts[0].Routing.CredentialSource != "caller" || ev.Attempts[0].Routing.ProviderRevisionID != revID {
		t.Fatalf("unexpected attempt routing: %+v", ev.Attempts[0].Routing)
	}
	if len(store.spans) != 1 || store.spans[0].TraceID != testTraceID || store.spans[0].SpanID != testSpanID || store.spans[0].ParentID != testParent || store.spans[0].Status != 1 {
		t.Fatalf("unexpected correlated span: %+v", store.spans)
	}

	// 2. Unconfigured external provider succeeds and marks unpriced without provider_id.
	unconfiguredBody := `{
		"request": {
			"url": "https://self-hosted.local/v1/chat/completions",
			"provider": "my-custom-vllm",
			"body": {"model": "llama-3.1-70b"}
		},
		"response": {"status": 200, "response_time": 150},
		"usage": {"input_tokens": 50, "output_tokens": 10}
	}`
	rec2 := postLogs(ingester, "logs-key", jsonType, unconfiguredBody, nil)
	if rec2.Code != http.StatusAccepted {
		t.Fatalf("unconfigured provider status = %d, want 202: %s", rec2.Code, rec2.Body.String())
	}
	if len(store.emitted) != 2 {
		t.Fatalf("emitted = %d, want 2", len(store.emitted))
	}
	ev2 := store.emitted[1]
	if ev2.ProviderID != nil || ev2.Attempts[0].ProviderID != "" || !ev2.Unpriced {
		t.Fatalf("expected nil/empty provider_id and unpriced=true, got provider=%v attemptProvider=%q unpriced=%v",
			ev2.ProviderID, ev2.Attempts[0].ProviderID, ev2.Unpriced)
	}
}

func TestBatchIngestionAndIdempotency(t *testing.T) {
	t.Parallel()
	store := newFakeStore()
	ingester, _, _ := newTestIngester(store)

	externalReqID := uuid.NewString()
	batchBody := `[
		{"idempotency_key": "batch-item-1", "request": {"provider": "custom-1"}, "response": {"status": 200}, "usage": {"input_tokens": 10, "output_tokens": 5}},
		{"request_id": "` + externalReqID + `", "request": {"provider": "custom-2"}, "response": {"status": 200}, "usage": {"input_tokens": 20, "output_tokens": 8}}
	]`

	rec1 := postLogs(ingester, "logs-key", jsonType, batchBody, nil)
	if rec1.Code != http.StatusAccepted {
		t.Fatalf("first batch status = %d, want 202: %s", rec1.Code, rec1.Body.String())
	}
	var b1 batchResponse
	if err := json.Unmarshal(rec1.Body.Bytes(), &b1); err != nil {
		t.Fatal(err)
	}
	if len(b1.Results) != 2 || b1.Results[0].Status != "accepted" || b1.Results[1].Status != "accepted" || b1.Results[1].RequestID == externalReqID {
		t.Fatalf("unexpected first batch response: %+v", b1)
	}
	if _, err := uuid.Parse(b1.Results[1].RequestID); err != nil {
		t.Fatalf("batch request_id is not a UUID: %+v", b1)
	}
	if len(store.emitted) != 2 {
		t.Fatalf("emitted = %d, want 2", len(store.emitted))
	}

	// Retry the exact same batch: must return 202 with same request IDs and NOT emit duplicates.
	rec2 := postLogs(ingester, "logs-key", jsonType, batchBody, nil)
	if rec2.Code != http.StatusAccepted {
		t.Fatalf("retry batch status = %d, want 202: %s", rec2.Code, rec2.Body.String())
	}
	var b2 batchResponse
	if err := json.Unmarshal(rec2.Body.Bytes(), &b2); err != nil {
		t.Fatal(err)
	}
	if b2.Results[0].RequestID != b1.Results[0].RequestID || b2.Results[0].Status != "deduplicated" {
		t.Fatalf("expected deduplicated item 0, got %+v", b2.Results[0])
	}
	if b2.Results[1].RequestID != b1.Results[1].RequestID || b2.Results[1].Status != "deduplicated" {
		t.Fatalf("expected deduplicated item 1, got %+v", b2.Results[1])
	}
	if len(store.emitted) != 2 {
		t.Fatalf("emitted after retry = %d, want 2 (no duplicates)", len(store.emitted))
	}

	// Header Idempotency-Key deduplication on single request.
	single := `{"request":{"provider":"custom"},"response":{"status":200},"usage":{"input_tokens":5,"output_tokens":2}}`
	r1 := postLogs(ingester, "logs-key", jsonType, single, map[string]string{"Idempotency-Key": "hdr-123"})
	r2 := postLogs(ingester, "logs-key", jsonType, single, map[string]string{"Idempotency-Key": "hdr-123"})
	if r1.Code != http.StatusAccepted || r2.Code != http.StatusAccepted {
		t.Fatalf("header idempotency statuses = %d, %d; want 202, 202", r1.Code, r2.Code)
	}
	var s1, s2 logResult
	_ = json.Unmarshal(r1.Body.Bytes(), &s1)
	_ = json.Unmarshal(r2.Body.Bytes(), &s2)
	if s1.RequestID != s2.RequestID || s2.Status != "deduplicated" {
		t.Fatalf("expected same request_id and deduplicated, got %+v vs %+v", s1, s2)
	}
	if len(store.emitted) != 3 {
		t.Fatalf("emitted = %d, want 3", len(store.emitted))
	}
}

func TestAuthScopeRateLimitsAndValidation(t *testing.T) {
	t.Parallel()
	const validBody = `{"request":{"provider":"openai"},"response":{"status":200}}`

	t.Run("missing auth returns 401", func(t *testing.T) {
		ingester, _, _ := newTestIngester(newFakeStore())
		if rec := postLogs(ingester, "", jsonType, validBody, nil); rec.Code != http.StatusUnauthorized {
			t.Fatalf("status = %d, want 401", rec.Code)
		}
	})

	t.Run("key lacking logs_write returns 403", func(t *testing.T) {
		ingester, _, _ := newTestIngester(newFakeStore())
		if rec := postLogs(ingester, "inference-only", jsonType, validBody, nil); rec.Code != http.StatusForbidden {
			t.Fatalf("status = %d, want 403", rec.Code)
		}
	})

	t.Run("key without project returns 403", func(t *testing.T) {
		ingester, _, _ := newTestIngester(newFakeStore())
		if rec := postLogs(ingester, "no-project", jsonType, validBody, nil); rec.Code != http.StatusForbidden {
			t.Fatalf("status = %d, want 403", rec.Code)
		}
	})

	t.Run("rate limit exceeded returns 429", func(t *testing.T) {
		store := newFakeStore()
		store.reserveErr = &limits.ExceededError{}
		ingester, _, _ := newTestIngester(store)
		if rec := postLogs(ingester, "logs-key", jsonType, validBody, nil); rec.Code != http.StatusTooManyRequests {
			t.Fatalf("status = %d, want 429", rec.Code)
		}
	})

	t.Run("store unavailable returns 503", func(t *testing.T) {
		auth, _, _ := testAuthorities()
		ingester := New(auth, nil, nil)
		if rec := postLogs(ingester, "logs-key", jsonType, validBody, nil); rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("status = %d, want 503", rec.Code)
		}
	})

	t.Run("emit error returns 503 and key can be retried", func(t *testing.T) {
		store := newFakeStore()
		store.emitErr = errors.New("stream down")
		ingester, _, _ := newTestIngester(store)
		headers := map[string]string{"Idempotency-Key": "retry-after-emit-failure"}
		if rec := postLogs(ingester, "logs-key", jsonType, validBody, headers); rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("status = %d, want 503", rec.Code)
		}
		store.emitErr = nil
		rec := postLogs(ingester, "logs-key", jsonType, validBody, headers)
		if rec.Code != http.StatusAccepted {
			t.Fatalf("retry status = %d, want 202: %s", rec.Code, rec.Body.String())
		}
		if len(store.emitted) != 1 {
			t.Fatalf("emitted = %d, want 1", len(store.emitted))
		}
	})

	t.Run("invalid payloads and bounds", func(t *testing.T) {
		ingester, _, _ := newTestIngester(newFakeStore())
		var gzBuf bytes.Buffer
		gz := gzip.NewWriter(&gzBuf)
		_, _ = gz.Write([]byte(strings.Repeat(" ", logBodyLimit) + "{}"))
		_ = gz.Close()

		cases := []struct {
			name        string
			contentType string
			encoding    string
			body        string
			want        int
		}{
			{"unsupported media type", "text/plain", "", validBody, http.StatusUnsupportedMediaType},
			{"unsupported encoding", jsonType, "lz4", validBody, http.StatusUnsupportedMediaType},
			{"oversized gzipped body", jsonType, "gzip", gzBuf.String(), http.StatusRequestEntityTooLarge},
			{"empty body", jsonType, "", "", http.StatusBadRequest},
			{"empty array", jsonType, "", "[]", http.StatusBadRequest},
			{"oversized batch", jsonType, "", "[" + strings.Repeat("{},", logBatchLimit) + "{}]", http.StatusBadRequest},
			{"invalid json", jsonType, "", "{bad", http.StatusBadRequest},
			{"invalid status", jsonType, "", `{"response":{"status":999}}`, http.StatusBadRequest},
			{"negative tokens", jsonType, "", `{"usage":{"input_tokens":-1}}`, http.StatusBadRequest},
			{"invalid traceId", jsonType, "", `{"metadata":{"traceId":"short"}}`, http.StatusBadRequest},
			{"invalid request_id", jsonType, "", `{"request_id":"not-a-uuid"}`, http.StatusBadRequest},
		}
		for _, tc := range cases {
			headers := map[string]string{}
			if tc.encoding != "" {
				headers["Content-Encoding"] = tc.encoding
			}
			rec := postLogs(ingester, "logs-key", tc.contentType, tc.body, headers)
			if rec.Code != tc.want {
				t.Errorf("%s: status = %d, want %d (%s)", tc.name, rec.Code, tc.want, rec.Body.String())
			}
		}
	})
}

func TestAnthropicUsageNormalization(t *testing.T) {
	t.Parallel()
	u, err := extractUsage(nil, json.RawMessage(`{
		"model": "claude-3-5-sonnet-20241022",
		"usage": {"input_tokens": 100, "output_tokens": 40, "cache_read_input_tokens": 80, "cache_creation_input_tokens": 50}
	}`), new(200))
	if err != nil {
		t.Fatalf("extractUsage failed: %v", err)
	}
	if u.InputTokens == nil || *u.InputTokens != 230 || u.OutputTokens == nil || *u.OutputTokens != 40 ||
		u.CachedInputTokens == nil || *u.CachedInputTokens != 80 || u.CacheWriteInputTokens == nil || *u.CacheWriteInputTokens != 50 {
		t.Fatalf("unexpected normalized usage: %+v", u.UsageQuantities)
	}
}

func TestAnthropicUsageUnconditionalCacheSummationAndPricing(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name           string
		body           string
		wantInput      int64
		wantUncached   string
		wantCached     int64
		wantCacheWrite int64
		wantOutput     *int64
	}{
		{
			name: "response.body input_tokens greater than cache sum",
			body: `{
				"request": {"url": "https://api.anthropic.com/v1/messages", "provider": "anthropic"},
				"response": {
					"status": 200,
					"body": {
						"model": "claude-sonnet-4-5-20250929",
						"usage": {"input_tokens": 500, "output_tokens": 60, "cache_read_input_tokens": 120, "cache_creation_input_tokens": 30}
					}
				}
			}`,
			wantInput:      650,
			wantUncached:   "0.0005",
			wantCached:     120,
			wantCacheWrite: 30,
			wantOutput:     new(int64(60)),
		},
		{
			name: "top-level usage input_tokens equal to cache sum",
			body: `{
				"request": {"provider": "anthropic"},
				"response": {"status": 200},
				"usage": {"input_tokens": 150, "output_tokens": 40, "cache_read_input_tokens": 100, "cache_creation_input_tokens": 50}
			}`,
			wantInput:      300,
			wantUncached:   "0.00015",
			wantCached:     100,
			wantCacheWrite: 50,
			wantOutput:     new(int64(40)),
		},
		{
			name: "partial LogUsage fallback omits output_tokens",
			body: `{
				"request": {"provider": "anthropic"},
				"response": {"status": 200},
				"usage": {"input_tokens": 400, "cache_read_input_tokens": 100, "cache_creation_input_tokens": 50}
			}`,
			wantInput:      550,
			wantUncached:   "0.0004",
			wantCached:     100,
			wantCacheWrite: 50,
			wantOutput:     nil,
		},
	}

	price := &rates.Price{
		Model:     "claude-sonnet-4-5-20250929",
		Operation: "generation",
		TokenRates: rates.TokenRates{
			InputPerMillion:           new("3.00"),
			CachedInputPerMillion:     new("0.30"),
			CacheWriteInputPerMillion: new("3.75"),
			OutputPerMillion:          new("15.00"),
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			store := newFakeStore()
			ingester, _, _ := newTestIngester(store)
			rec := postLogs(ingester, "logs-key", jsonType, tc.body, nil)
			if rec.Code != http.StatusAccepted {
				t.Fatalf("status = %d, want 202: %s", rec.Code, rec.Body.String())
			}
			ev := store.emitted[0]
			if ev.InputTokens == nil || *ev.InputTokens != tc.wantInput {
				t.Fatalf("InputTokens = %v, want %d", ev.InputTokens, tc.wantInput)
			}
			if ev.CachedInputTokens == nil || *ev.CachedInputTokens != tc.wantCached {
				t.Fatalf("CachedInputTokens = %v, want %d", ev.CachedInputTokens, tc.wantCached)
			}
			if ev.CacheWriteInputTokens == nil || *ev.CacheWriteInputTokens != tc.wantCacheWrite {
				t.Fatalf("CacheWriteInputTokens = %v, want %d", ev.CacheWriteInputTokens, tc.wantCacheWrite)
			}
			if tc.wantOutput == nil {
				if ev.OutputTokens != nil {
					t.Fatalf("OutputTokens = %v, want nil", *ev.OutputTokens)
				}
				return
			}
			if ev.OutputTokens == nil || *ev.OutputTokens != *tc.wantOutput {
				t.Fatalf("OutputTokens = %v, want %d", ev.OutputTokens, *tc.wantOutput)
			}

			pricing := rates.EvaluatePrice(price, *ev.Attempts[0].Usage, ev.RequestStartedAt, true, nil)
			if !pricing.Complete {
				t.Fatalf("expected complete pricing, got %+v", pricing)
			}
			var gotUncached string
			for _, line := range pricing.Lines {
				if line.Component == "input_per_million" {
					gotUncached = line.Quantity
				}
			}
			if gotUncached != tc.wantUncached {
				t.Fatalf("billed uncached input quantity = %q, want %q (lines=%+v)", gotUncached, tc.wantUncached, pricing.Lines)
			}
		})
	}
}

func TestOpenAIResponsesUsageDetails(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name           string
		body           string
		wantInput      int64
		wantOutput     *int64
		wantCached     int64
		wantCacheWrite int64
	}{
		{
			name: "response.body.usage with /responses URL",
			body: `{
				"request": {"url": "https://api.openai.com/v1/responses", "provider": "openai"},
				"response": {
					"status": 200,
					"body": {
						"id": "resp_1",
						"object": "response",
						"model": "gpt-4.1",
						"status": "completed",
						"output": [{"type": "message", "role": "assistant", "content": [{"type": "output_text", "text": "hello"}]}],
						"usage": {
							"input_tokens": 200,
							"output_tokens": 50,
							"total_tokens": 250,
							"input_tokens_details": {"cached_tokens": 80, "cache_write_tokens": 20}
						}
					}
				}
			}`,
			wantInput:      200,
			wantOutput:     new(int64(50)),
			wantCached:     80,
			wantCacheWrite: 20,
		},
		{
			name: "top-level usage with /responses URL",
			body: `{
				"request": {"url": "https://api.openai.com/v1/responses", "provider": "openai"},
				"response": {"status": 200},
				"usage": {
					"input_tokens": 300,
					"output_tokens": 40,
					"input_tokens_details": {"cached_tokens": 100, "cache_write_tokens": 25}
				}
			}`,
			wantInput:      300,
			wantOutput:     new(int64(40)),
			wantCached:     100,
			wantCacheWrite: 25,
		},
		{
			name: "top-level usage without URL falls back to LogUsage with input_tokens_details",
			body: `{
				"request": {"provider": "openai"},
				"response": {"status": 200},
				"usage": {
					"input_tokens": 150,
					"input_tokens_details": {"cached_tokens": 60, "cache_write_tokens": 15}
				}
			}`,
			wantInput:      150,
			wantOutput:     nil,
			wantCached:     60,
			wantCacheWrite: 15,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			store := newFakeStore()
			ingester, _, _ := newTestIngester(store)
			rec := postLogs(ingester, "logs-key", jsonType, tc.body, nil)
			if rec.Code != http.StatusAccepted {
				t.Fatalf("status = %d, want 202: %s", rec.Code, rec.Body.String())
			}
			ev := store.emitted[0]
			if ev.InputTokens == nil || *ev.InputTokens != tc.wantInput {
				t.Fatalf("InputTokens = %v, want %d", ev.InputTokens, tc.wantInput)
			}
			if tc.wantOutput == nil {
				if ev.OutputTokens != nil {
					t.Fatalf("OutputTokens = %v, want nil", *ev.OutputTokens)
				}
			} else if ev.OutputTokens == nil || *ev.OutputTokens != *tc.wantOutput {
				t.Fatalf("OutputTokens = %v, want %d", ev.OutputTokens, *tc.wantOutput)
			}
			if ev.CachedInputTokens == nil || *ev.CachedInputTokens != tc.wantCached {
				t.Fatalf("CachedInputTokens = %v, want %d", ev.CachedInputTokens, tc.wantCached)
			}
			if ev.CacheWriteInputTokens == nil || *ev.CacheWriteInputTokens != tc.wantCacheWrite {
				t.Fatalf("CacheWriteInputTokens = %v, want %d", ev.CacheWriteInputTokens, tc.wantCacheWrite)
			}
		})
	}
}

func TestOpenAIResponsesPayloadCapture(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		body string
	}{
		{
			name: "with /responses request URL",
			body: `{
				"request": {
					"url": "https://api.openai.com/v1/responses",
					"provider": "openai",
					"body": {"model": "gpt-4.1", "input": "hello"}
				},
				"response": {
					"status": 200,
					"body": {
						"id": "resp_url",
						"object": "response",
						"model": "gpt-4.1",
						"status": "completed",
						"output": [{"type": "message", "role": "assistant", "content": [{"type": "output_text", "text": "world"}]}],
						"usage": {"input_tokens": 10, "output_tokens": 5}
					}
				}
			}`,
		},
		{
			name: "without request URL using response body output array fallback",
			body: `{
				"request": {
					"provider": "openai",
					"body": {"model": "gpt-4.1", "input": "hello"}
				},
				"response": {
					"status": 200,
					"body": {
						"id": "resp_fallback",
						"model": "gpt-4.1",
						"status": "completed",
						"output": [{"type": "message", "role": "assistant", "content": [{"type": "output_text", "text": "world"}]}],
						"usage": {"input_tokens": 10, "output_tokens": 5}
					}
				}
			}`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			store := newFakeStore()
			mgr := capture.NewManager(nil, nil, "", nil, nil)
			mgr.SeedPoliciesForTest(capture.Policy{
				ID: "capture-responses",
				Settings: capture.Settings{
					SampleRatio: "1",
					Include:     []capture.Include{capture.Input, capture.Output},
					MaxBytes:    65536,
					Enabled:     true,
				},
			})
			store.capture = mgr
			ingester, _, _ := newTestIngester(store)

			rec := postLogs(ingester, "logs-key", jsonType, tc.body, nil)
			if rec.Code != http.StatusAccepted {
				t.Fatalf("status = %d, want 202: %s", rec.Code, rec.Body.String())
			}
			if len(store.emitted) != 1 || !store.emitted[0].PayloadCaptured {
				t.Fatalf("expected PayloadCaptured=true, got %+v", store.emitted)
			}
		})
	}
}

func TestPartialAndOLPShorthandUsageFallback(t *testing.T) {
	t.Parallel()

	t.Run("partial input-only and output-only logs accepted", func(t *testing.T) {
		t.Parallel()
		store := newFakeStore()
		ingester, _, _ := newTestIngester(store)

		for _, body := range []string{
			`{"request":{"provider":"openai"},"response":{"status":200},"usage":{"input_tokens":42}}`,
			`{"request":{"provider":"anthropic"},"response":{"status":200},"usage":{"output_tokens":19}}`,
		} {
			rec := postLogs(ingester, "logs-key", jsonType, body, nil)
			if rec.Code != http.StatusAccepted {
				t.Fatalf("status = %d, want 202: %s", rec.Code, rec.Body.String())
			}
		}
		if store.emitted[0].InputTokens == nil || *store.emitted[0].InputTokens != 42 || store.emitted[0].OutputTokens != nil {
			t.Fatalf("unexpected input-only usage: %+v", store.emitted[0].UsageQuantities)
		}
		if store.emitted[1].OutputTokens == nil || *store.emitted[1].OutputTokens != 19 || store.emitted[1].InputTokens != nil {
			t.Fatalf("unexpected output-only usage: %+v", store.emitted[1].UsageQuantities)
		}
	})

	t.Run("OLP shorthand cached_input_tokens preserved on Responses and Anthropic", func(t *testing.T) {
		t.Parallel()
		store := newFakeStore()
		ingester, _, _ := newTestIngester(store)

		for _, body := range []string{
			`{"request":{"url":"https://api.openai.com/v1/responses","provider":"openai"},"response":{"status":200},"usage":{"input_tokens":100,"output_tokens":20,"cached_input_tokens":30,"cache_write_input_tokens":10}}`,
			`{"request":{"provider":"anthropic"},"response":{"status":200},"usage":{"input_tokens":100,"output_tokens":20,"cached_input_tokens":30,"cache_write_input_tokens":10}}`,
		} {
			rec := postLogs(ingester, "logs-key", jsonType, body, nil)
			if rec.Code != http.StatusAccepted {
				t.Fatalf("status = %d, want 202: %s", rec.Code, rec.Body.String())
			}
		}
		for i, ev := range store.emitted {
			if ev.InputTokens == nil || *ev.InputTokens != 100 ||
				ev.OutputTokens == nil || *ev.OutputTokens != 20 ||
				ev.CachedInputTokens == nil || *ev.CachedInputTokens != 30 ||
				ev.CacheWriteInputTokens == nil || *ev.CacheWriteInputTokens != 10 {
				t.Fatalf("case %d: unexpected OLP shorthand usage: %+v", i, ev.UsageQuantities)
			}
		}
	})

	t.Run("overflow and subset invariant violations rejected", func(t *testing.T) {
		t.Parallel()
		store := newFakeStore()
		ingester, _, _ := newTestIngester(store)

		for _, body := range []string{
			`{"request":{"provider":"anthropic"},"response":{"status":200},"usage":{"input_tokens":9223372036854775807,"cache_read_input_tokens":1}}`,
			`{"request":{"provider":"openai"},"response":{"status":200},"usage":{"input_tokens":50,"cached_input_tokens":60}}`,
		} {
			rec := postLogs(ingester, "logs-key", jsonType, body, nil)
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("body=%s: status = %d, want 400 (%s)", body, rec.Code, rec.Body.String())
			}
		}
	})
}

func TestExternalLogsProtocolUsageParity(t *testing.T) {
	t.Parallel()

	anthropicBody := `{
		"id": "msg_parity_1",
		"type": "message",
		"role": "assistant",
		"model": "claude-sonnet-4-5-20250929",
		"stop_reason": "end_turn",
		"content": [{"type": "text", "text": "hello"}],
		"usage": {
			"input_tokens": 500,
			"output_tokens": 75,
			"cache_read_input_tokens": 180,
			"cache_creation_input_tokens": 60,
			"cache_creation": {"ephemeral_5m_input_tokens": 40, "ephemeral_1h_input_tokens": 20}
		}
	}`

	responsesBody := `{
		"id": "resp_parity_1",
		"object": "response",
		"status": "completed",
		"model": "gpt-4.1",
		"output": [{"type": "message", "id": "msg_1", "status": "completed", "role": "assistant", "content": [{"type": "output_text", "text": "hello"}]}],
		"usage": {
			"input_tokens": 320,
			"output_tokens": 45,
			"total_tokens": 365,
			"input_tokens_details": {"cached_tokens": 120, "cache_write_tokens": 30},
			"output_tokens_details": {"reasoning_tokens": 10}
		}
	}`

	cases := []struct {
		name     string
		format   wire.Format
		provider string
		url      string
		respBody string
	}{
		{
			name:     "anthropic messages",
			format:   wire.Anthropic,
			provider: "anthropic",
			url:      "https://api.anthropic.com/v1/messages",
			respBody: anthropicBody,
		},
		{
			name:     "openai responses",
			format:   wire.Responses,
			provider: "openai",
			url:      "https://api.openai.com/v1/responses",
			respBody: responsesBody,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			completion, err := protocols.Decode(tc.format, tc.format, []byte(tc.respBody), "test-route", "")
			if err != nil {
				t.Fatalf("protocols.Decode failed: %v", err)
			}
			want := usage.ObservedAttemptUsage(completion.Usage, true, "generation").UsageQuantities

			store := newFakeStore()
			ingester, _, _ := newTestIngester(store)
			logPayload := `{"request":{"url":"` + tc.url + `","provider":"` + tc.provider + `"},"response":{"status":200,"body":` + tc.respBody + `}}`
			rec := postLogs(ingester, "logs-key", jsonType, logPayload, nil)
			if rec.Code != http.StatusAccepted {
				t.Fatalf("POST /v1/logs status = %d, want 202: %s", rec.Code, rec.Body.String())
			}
			got := store.emitted[0].UsageQuantities
			assertEqualPtr := func(field string, a, b *int64) {
				t.Helper()
				if (a == nil) != (b == nil) || (a != nil && *a != *b) {
					t.Errorf("%s mismatch: logs=%v protocols=%v", field, a, b)
				}
			}
			assertEqualPtr("InputTokens", got.InputTokens, want.InputTokens)
			assertEqualPtr("OutputTokens", got.OutputTokens, want.OutputTokens)
			assertEqualPtr("CachedInputTokens", got.CachedInputTokens, want.CachedInputTokens)
			assertEqualPtr("CacheWriteInputTokens", got.CacheWriteInputTokens, want.CacheWriteInputTokens)
			assertEqualPtr("CacheWrite5MInputTokens", got.CacheWrite5MInputTokens, want.CacheWrite5MInputTokens)
			assertEqualPtr("CacheWrite1HInputTokens", got.CacheWrite1HInputTokens, want.CacheWrite1HInputTokens)
		})
	}
}
