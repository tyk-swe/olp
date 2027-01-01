//go:build integration

package integration_test

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/shopspring/decimal"
	"github.com/tyk-swe/olp/internal/gateway/logs"
	keyauthority "github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/limits/admission"
	"github.com/tyk-swe/olp/internal/platform/secrets"
	"github.com/tyk-swe/olp/internal/release"
	"github.com/tyk-swe/olp/internal/usage"
	"github.com/tyk-swe/olp/internal/usage/reports"
	"github.com/tyk-swe/olp/tests/harness"
	"github.com/tyk-swe/olp/tests/harness/vendor"
)

const (
	externalLogWriterSecret    = "olp_external_log_writer"
	externalLogForbiddenSecret = "olp_external_log_forbidden"
)

type logKeys map[string]keyauthority.Authority

func (k logKeys) Authenticate(secret string) (*keyauthority.Authority, error) {
	auth, ok := k[secret]
	if !ok {
		return nil, release.ErrInvalidKey
	}
	return &auth, nil
}

func newExternalLogsIngester(t *testing.T, pool *pgxpool.Pool, generationID string, keys logKeys) http.Handler {
	t.Helper()
	store := &logs.Store{
		Pool:    pool,
		Limiter: admission.NewDurable(newRunner(t), nil),
		Auth:    secrets.NewAuthKey([]byte(strings.Repeat("k", 32)), uuid.NewString()),
		RuntimeGeneration: func() string {
			return generationID
		},
		Log: slog.Default(),
	}
	return logs.New(keys, nil, store)
}

func postExternalLogs(t *testing.T, handler http.Handler, secret, body string, headers map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/logs", bytes.NewBufferString(body))
	if secret != "" {
		req.Header.Set("Authorization", "Bearer "+secret)
	}
	req.Header.Set("Content-Type", "application/json")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

func TestExternalLogsEndToEndIngestionPricingIdempotencyAndAnalytics(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool, _ := harness.Database(t)
	fixture := newUsageFixture(t, pool)

	writerAuth := keyauthority.Authority{
		ID:        fixture.keyID,
		LookupID:  strings.ReplaceAll(fixture.keyID, "-", ""),
		ProjectID: &fixture.projectID,
		Policy:    keyauthority.KeyPolicy{Scopes: []string{"logs_write"}},
	}
	forbiddenKeyID := uuid.NewString()
	fixture.addKey(t, forbiddenKeyID)
	forbiddenAuth := keyauthority.Authority{
		ID:        forbiddenKeyID,
		LookupID:  strings.ReplaceAll(forbiddenKeyID, "-", ""),
		ProjectID: &fixture.projectID,
		Policy:    keyauthority.KeyPolicy{Scopes: []string{"inference", "traces_write"}},
	}

	ingester := newExternalLogsIngester(t, pool, fixture.generationID, logKeys{
		externalLogWriterSecret:    writerAuth,
		externalLogForbiddenSecret: forbiddenAuth,
	})

	// 1. Key lacking logs_write scope is rejected with 403.
	if rec := postExternalLogs(t, ingester, externalLogForbiddenSecret, `{"request":{"provider":"openai"},"response":{"status":200}}`, nil); rec.Code != http.StatusForbidden {
		t.Fatalf("forbidden key status = %d, want 403 (%s)", rec.Code, rec.Body.String())
	}

	// 2. Single external log matching the configured provider is priced via pricebook,
	//    records a correlated trace span, and leaves live budgets untouched.
	traceIDHex := "abcdef0123456789abcdef0123456789"
	spanIDHex := "1122334455667788"
	matchedBody := `{
		"idempotency_key": "ext-matched-1",
		"request": {
			"provider": "openai",
			"url": "https://api.openai.com/v1/chat/completions",
			"method": "POST",
			"headers": {"Authorization": "Bearer sk-raw-secret"},
			"body": {"model": "` + vendor.Model + `", "messages": [{"role": "user", "content": "hello"}]}
		},
		"response": {
			"status": 200,
			"response_time": 215,
			"body": {"model": "` + vendor.Model + `", "choices": [{"message": {"role": "assistant", "content": "world"}}]}
		},
		"usage": {"prompt_tokens": 1000000, "completion_tokens": 500000},
		"metadata": {
			"traceId": "` + traceIDHex + `",
			"spanId": "` + spanIDHex + `",
			"spanName": "external.chat",
			"team": "ml-platform"
		}
	}`
	rec := postExternalLogs(t, ingester, externalLogWriterSecret, matchedBody, nil)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("matched log status = %d, want 202 (%s)", rec.Code, rec.Body.String())
	}
	var matchedResp struct {
		RequestID string `json:"request_id"`
		Status    string `json:"status"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &matchedResp); err != nil {
		t.Fatalf("decode matched response: %v", err)
	}
	if matchedResp.RequestID == "" || matchedResp.Status != "accepted" {
		t.Fatalf("unexpected matched response: %+v", matchedResp)
	}

	// Duplicate submission with the same idempotency_key returns 202 deduplicated with the same request_id
	// and does not double-count tokens, cost, or request totals.
	dupRec := postExternalLogs(t, ingester, externalLogWriterSecret, matchedBody, nil)
	if dupRec.Code != http.StatusAccepted {
		t.Fatalf("duplicate status = %d, want 202 (%s)", dupRec.Code, dupRec.Body.String())
	}
	var dupResp struct {
		RequestID string `json:"request_id"`
		Status    string `json:"status"`
	}
	if err := json.Unmarshal(dupRec.Body.Bytes(), &dupResp); err != nil {
		t.Fatalf("decode duplicate response: %v", err)
	}
	if dupResp.RequestID != matchedResp.RequestID || dupResp.Status != "deduplicated" {
		t.Fatalf("unexpected duplicate response: %+v (want request_id=%s, status=deduplicated)", dupResp, matchedResp.RequestID)
	}

	// 3. Batch submission with an unconfigured provider is stored without failing, marked unpriced,
	//    and remains readable in requests list and detail views.
	batchBody := `[
		{
			"idempotency_key": "ext-unconfigured-1",
			"request": {
				"provider": "custom-unconfigured-llm",
				"body": {"model": "my-custom-model"}
			},
			"response": {"status": 200, "response_time": 90},
			"usage": {"input_tokens": 250, "output_tokens": 100}
		},
		{
			"idempotency_key": "ext-unconfigured-1",
			"request": {
				"provider": "custom-unconfigured-llm",
				"body": {"model": "my-custom-model"}
			},
			"response": {"status": 200, "response_time": 90},
			"usage": {"input_tokens": 250, "output_tokens": 100}
		}
	]`
	batchRec := postExternalLogs(t, ingester, externalLogWriterSecret, batchBody, nil)
	if batchRec.Code != http.StatusAccepted {
		t.Fatalf("batch status = %d, want 202 (%s)", batchRec.Code, batchRec.Body.String())
	}
	var batchResp struct {
		Results []struct {
			RequestID string `json:"request_id"`
			Status    string `json:"status"`
		} `json:"results"`
	}
	if err := json.Unmarshal(batchRec.Body.Bytes(), &batchResp); err != nil {
		t.Fatalf("decode batch response: %v", err)
	}
	if len(batchResp.Results) != 2 || batchResp.Results[0].Status != "accepted" || batchResp.Results[1].Status != "deduplicated" || batchResp.Results[0].RequestID != batchResp.Results[1].RequestID {
		t.Fatalf("unexpected batch results: %+v", batchResp.Results)
	}
	unconfiguredRequestID := batchResp.Results[0].RequestID

	// 4. Verify matched provider pricing in reports.ReadSummary (1M input * $1/M + 0.5M output * $2/M = $2.00)
	//    and no double-counting from duplicates.
	now := time.Now().UTC()
	projectScope := reports.OnlyProjects(fixture.projectID)
	summary, err := reports.ReadSummary(ctx, pool, reports.Filters{
		Start:    now.Add(-time.Hour),
		End:      now.Add(time.Hour),
		Projects: projectScope,
	}, now)
	if err != nil {
		t.Fatalf("ReadSummary: %v", err)
	}
	if summary.RequestCount != 2 {
		t.Fatalf("RequestCount = %d, want 2", summary.RequestCount)
	}
	if summary.InputTokens != "1000250" || summary.OutputTokens != "500100" {
		t.Fatalf("tokens = (%s, %s), want (1000250, 500100)", summary.InputTokens, summary.OutputTokens)
	}
	wantCost := decimal.RequireFromString("2")
	if summary.EstimatedCost == nil || !decimal.RequireFromString(*summary.EstimatedCost).Equal(wantCost) {
		t.Fatalf("EstimatedCost = %v, want %s", summary.EstimatedCost, wantCost)
	}
	if summary.UnpricedCount != 1 {
		t.Fatalf("UnpricedCount = %d, want 1", summary.UnpricedCount)
	}

	// 5. External usage is priced but does not accrue spend or unpriced attempts.
	var charged bool
	if err := pool.QueryRow(ctx, `SELECT EXISTS (
		SELECT 1 FROM olp.api_key_cost_windows
		WHERE api_key_id=$1 AND (accrued <> 0 OR charged <> 0 OR unpriced_attempts <> 0)
	)`, fixture.keyID).Scan(&charged); err != nil || charged {
		t.Fatalf("budget-exempt usage charged the caller: charged=%v err=%v", charged, err)
	}
	var budgetExempt bool
	if err := pool.QueryRow(ctx, `SELECT budget_exempt FROM olp.attempt_usage_facts WHERE request_id = $1::uuid`, matchedResp.RequestID).Scan(&budgetExempt); err != nil {
		t.Fatalf("query budget_exempt: %v", err)
	}
	if !budgetExempt {
		t.Fatal("expected budget_exempt = true in olp.attempt_usage_facts")
	}

	// 6. Verify ListRequests & GetRequest work for both matched and unconfigured providers.
	listItems, _, err := reports.ListRequests(ctx, pool, reports.RequestFilters{
		Projects: projectScope,
	}, nil, 20)
	if err != nil {
		t.Fatalf("ListRequests: %v", err)
	}
	if len(listItems) != 2 {
		t.Fatalf("ListRequests len = %d, want 2", len(listItems))
	}

	unconfiguredDetail, err := reports.GetRequest(ctx, pool, unconfiguredRequestID)
	if err != nil {
		t.Fatalf("GetRequest(unconfigured): %v", err)
	}
	if unconfiguredDetail.Origin != string(usage.OriginExternalLog) {
		t.Fatalf("Origin = %q, want %q", unconfiguredDetail.Origin, usage.OriginExternalLog)
	}
	if unconfiguredDetail.Unpriced == nil || !*unconfiguredDetail.Unpriced {
		t.Fatalf("expected unconfigured provider request to be marked unpriced=true, got %v", unconfiguredDetail.Unpriced)
	}
	if len(unconfiguredDetail.Attempts) != 1 || unconfiguredDetail.Attempts[0].ProviderID != "" {
		t.Fatalf("expected empty attempt ProviderID for unconfigured provider, got %+v", unconfiguredDetail.Attempts)
	}

	matchedDetail, err := reports.GetRequest(ctx, pool, matchedResp.RequestID)
	if err != nil {
		t.Fatalf("GetRequest(matched): %v", err)
	}
	if len(matchedDetail.Attempts) != 1 || matchedDetail.Attempts[0].ProviderID != fixture.providerID {
		t.Fatalf("matched attempt ProviderID = %+v, want %s", matchedDetail.Attempts, fixture.providerID)
	}
	if matchedDetail.Unpriced != nil && *matchedDetail.Unpriced {
		t.Fatal("expected matched provider request to be priced (unpriced=false)")
	}

	// 7. Verify ReadTrace shows both the external log request and the correlated span.
	traceBytes, err := hex.DecodeString(traceIDHex)
	if err != nil {
		t.Fatalf("decode trace id: %v", err)
	}
	traceRes, err := reports.ReadTrace(ctx, pool, traceBytes, reports.TraceQueryOptions{
		Projects: projectScope,
	})
	if err != nil {
		t.Fatalf("ReadTrace: %v", err)
	}
	if len(traceRes.Requests) != 1 || traceRes.Requests[0].ID != matchedResp.RequestID {
		t.Fatalf("ReadTrace requests = %+v, want [%s]", traceRes.Requests, matchedResp.RequestID)
	}
	if len(traceRes.Spans) != 1 || traceRes.Spans[0].SpanID != spanIDHex {
		t.Fatalf("ReadTrace spans = %+v, want span %s", traceRes.Spans, spanIDHex)
	}

	// 8. Verify request feedback can be attached to an ingested external log request.
	target, err := reports.LookupRequestByID(ctx, pool, matchedResp.RequestID)
	if err != nil {
		t.Fatalf("LookupRequestByID: %v", err)
	}
	val := 1.0
	src := "sdk"
	fbInput, err := (reports.CreateFeedbackInput{Value: &val, Source: &src}).Validate()
	if err != nil {
		t.Fatalf("Validate feedback: %v", err)
	}
	entry, err := reports.InsertFeedback(ctx, pool, target, fbInput, &fixture.ownerID)
	if err != nil {
		t.Fatalf("InsertFeedback: %v", err)
	}
	if entry.RequestID != matchedResp.RequestID {
		t.Fatalf("feedback request_id = %q, want %q", entry.RequestID, matchedResp.RequestID)
	}
}

func TestExternalLogsPortkeyLatencyAndTimestamps(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool, _ := harness.Database(t)
	fixture := newUsageFixture(t, pool)

	writerAuth := keyauthority.Authority{
		ID:        fixture.keyID,
		LookupID:  strings.ReplaceAll(fixture.keyID, "-", ""),
		ProjectID: &fixture.projectID,
		Policy:    keyauthority.KeyPolicy{Scopes: []string{"logs_write"}},
	}
	ingester := newExternalLogsIngester(t, pool, fixture.generationID, logKeys{
		externalLogWriterSecret: writerAuth,
	})

	decodeAccepted := func(t *testing.T, rec *httptest.ResponseRecorder) string {
		t.Helper()
		if rec.Code != http.StatusAccepted {
			t.Fatalf("status = %d, want 202 (%s)", rec.Code, rec.Body.String())
		}
		var resp struct {
			RequestID string `json:"request_id"`
			Status    string `json:"status"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatalf("decode response: %v", err)
		}
		if resp.RequestID == "" || resp.Status != "accepted" {
			t.Fatalf("unexpected response: %+v", resp)
		}
		return resp.RequestID
	}

	// 1. Portkey payload with numeric response.time (no response_time, no timestamp).
	beforePortkey := time.Now().UTC().Add(-time.Second)
	portkeyBody := `{
		"request": {"provider": "openai", "body": {"model": "` + vendor.Model + `"}},
		"response": {"status": 200, "time": 420},
		"usage": {"prompt_tokens": 100, "completion_tokens": 50}
	}`
	portkeyID := decodeAccepted(t, postExternalLogs(t, ingester, externalLogWriterSecret, portkeyBody, nil))
	afterPortkey := time.Now().UTC().Add(time.Second)

	portkeyDetail, err := reports.GetRequest(ctx, pool, portkeyID)
	if err != nil {
		t.Fatalf("GetRequest(portkey): %v", err)
	}
	if portkeyDetail.TotalLatencyMS == nil || *portkeyDetail.TotalLatencyMS != 420 {
		t.Fatalf("portkey TotalLatencyMS = %v, want 420", portkeyDetail.TotalLatencyMS)
	}
	if portkeyDetail.CompletedAt == nil || portkeyDetail.CompletedAt.Before(beforePortkey) || portkeyDetail.CompletedAt.After(afterPortkey) {
		t.Fatalf("portkey CompletedAt = %v, want between %s and %s", portkeyDetail.CompletedAt, beforePortkey, afterPortkey)
	}
	if gotDiff := portkeyDetail.CompletedAt.Sub(portkeyDetail.StartedAt); gotDiff != 420*time.Millisecond {
		t.Fatalf("portkey completed-started = %s, want 420ms", gotDiff)
	}

	// 2. Backfilled log with numeric response.time and explicit timestamp within the 7-day window.
	backfillTime := time.Now().UTC().Add(-2 * time.Hour).Truncate(time.Second)
	backfillBody := `{
		"timestamp": "` + backfillTime.Format(time.RFC3339) + `",
		"request": {"provider": "openai", "body": {"model": "` + vendor.Model + `"}},
		"response": {"status": 200, "time": 310},
		"usage": {"prompt_tokens": 80, "completion_tokens": 20}
	}`
	backfillID := decodeAccepted(t, postExternalLogs(t, ingester, externalLogWriterSecret, backfillBody, nil))

	backfillDetail, err := reports.GetRequest(ctx, pool, backfillID)
	if err != nil {
		t.Fatalf("GetRequest(backfill): %v", err)
	}
	if backfillDetail.TotalLatencyMS == nil || *backfillDetail.TotalLatencyMS != 310 {
		t.Fatalf("backfill TotalLatencyMS = %v, want 310", backfillDetail.TotalLatencyMS)
	}
	if backfillDetail.CompletedAt == nil || !backfillDetail.CompletedAt.Equal(backfillTime) {
		t.Fatalf("backfill CompletedAt = %v, want %s", backfillDetail.CompletedAt, backfillTime)
	}
	if !backfillDetail.StartedAt.Equal(backfillTime.Add(-310 * time.Millisecond)) {
		t.Fatalf("backfill StartedAt = %s, want %s", backfillDetail.StartedAt, backfillTime.Add(-310*time.Millisecond))
	}

	// 3. Legacy payload with RFC3339 response.time and numeric response_time.
	legacyTime := time.Now().UTC().Add(-time.Hour).Truncate(time.Second)
	legacyBody := `{
		"request": {"provider": "openai", "body": {"model": "` + vendor.Model + `"}},
		"response": {"status": 200, "time": "` + legacyTime.Format(time.RFC3339) + `", "response_time": 185},
		"usage": {"prompt_tokens": 60, "completion_tokens": 15}
	}`
	legacyID := decodeAccepted(t, postExternalLogs(t, ingester, externalLogWriterSecret, legacyBody, nil))

	legacyDetail, err := reports.GetRequest(ctx, pool, legacyID)
	if err != nil {
		t.Fatalf("GetRequest(legacy): %v", err)
	}
	if legacyDetail.TotalLatencyMS == nil || *legacyDetail.TotalLatencyMS != 185 {
		t.Fatalf("legacy TotalLatencyMS = %v, want 185", legacyDetail.TotalLatencyMS)
	}
	if legacyDetail.CompletedAt == nil || !legacyDetail.CompletedAt.Equal(legacyTime) {
		t.Fatalf("legacy CompletedAt = %v, want %s", legacyDetail.CompletedAt, legacyTime)
	}

	// 4. Reject invalid and conflicting payloads with HTTP 400.
	invalidCases := []struct {
		name string
		body string
	}{
		{"outside replay window timestamp", `{"timestamp":"` + time.Now().UTC().AddDate(0, 0, -8).Format(time.RFC3339) + `","response":{"status":200,"time":420}}`},
		{"conflicting latency", `{"response":{"status":200,"time":420,"response_time":500}}`},
		{"conflicting timestamps", `{"timestamp":"` + legacyTime.Format(time.RFC3339) + `","response":{"status":200,"time":"` + backfillTime.Format(time.RFC3339) + `"}}`},
		{"negative response.time", `{"response":{"status":200,"time":-5}}`},
	}
	for _, tc := range invalidCases {
		rec := postExternalLogs(t, ingester, externalLogWriterSecret, tc.body, nil)
		if rec.Code != http.StatusBadRequest {
			t.Errorf("%s: status = %d, want 400 (%s)", tc.name, rec.Code, rec.Body.String())
		}
	}
}
