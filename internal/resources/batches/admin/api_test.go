package admin

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/connectors"
	"github.com/tyk-swe/olp/internal/domain/guardrail"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/guardrails"
	"github.com/tyk-swe/olp/internal/resources/adminlist"
	"github.com/tyk-swe/olp/internal/resources/batches"
)

func TestParseListQuery(t *testing.T) {
	t.Parallel()
	keyID := uuid.New()
	providerID := uuid.New()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/batch-jobs?route=gpt-batch&state=in_progress&api_key_id="+keyID.String()+"&provider_id="+providerID.String()+"&limit=25", nil)
	p := authz.Principal{AllProjects: true}
	q, err := adminlist.ParseQuery(req, p)
	if err != nil {
		t.Fatalf("ParseQuery: %v", err)
	}
	if q.Filters.Route == nil || *q.Filters.Route != "gpt-batch" {
		t.Fatalf("expected route gpt-batch, got %v", q.Filters.Route)
	}
	if q.Filters.State == nil || *q.Filters.State != "in_progress" {
		t.Fatalf("expected state in_progress, got %v", q.Filters.State)
	}
	if q.Filters.APIKeyID == nil || *q.Filters.APIKeyID != keyID {
		t.Fatalf("expected apiKeyID %s, got %v", keyID, q.Filters.APIKeyID)
	}
	if q.Filters.ProviderID == nil || *q.Filters.ProviderID != providerID {
		t.Fatalf("expected providerID %s, got %v", providerID, q.Filters.ProviderID)
	}
	if q.Limit != 25 {
		t.Fatalf("expected limit 25, got %d", q.Limit)
	}

	badReq := httptest.NewRequest(http.MethodGet, "/api/v1/batch-jobs?provider_id=not-a-uuid", nil)
	if _, err := adminlist.ParseQuery(badReq, p); err == nil {
		t.Fatal("expected error for invalid provider_id")
	}
}

func TestParseStreamAndPreviewLimit(t *testing.T) {
	t.Parallel()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/batch-jobs/123/preview?stream=output&limit=10", nil)
	stream, err := parseStreamParam(req)
	if err != nil || stream != "output" {
		t.Fatalf("expected output, got %q, err=%v", stream, err)
	}
	limit, err := parsePreviewLimit(req)
	if err != nil || limit != 10 {
		t.Fatalf("expected 10, got %d, err=%v", limit, err)
	}

	if _, err := parseStreamParam(httptest.NewRequest(http.MethodGet, "/?stream=invalid", nil)); err == nil {
		t.Fatal("expected error for invalid stream")
	}
	if _, err := parsePreviewLimit(httptest.NewRequest(http.MethodGet, "/?limit=500", nil)); err == nil {
		t.Fatal("expected error for limit > 100")
	}
}

func TestBatchStateGuards(t *testing.T) {
	t.Parallel()
	if !isCancellable("in_progress", "batch_123") {
		t.Fatal("in_progress with upstream id should be cancellable")
	}
	if isCancellable("completed", "batch_123") {
		t.Fatal("completed should not be cancellable")
	}
	if isCancellable("in_progress", "") {
		t.Fatal("missing upstream id should not be cancellable")
	}

	rec := batchJobRecord{
		adapter:      string(connectors.BatchOpenAI),
		state:        "completed",
		erroredCount: 2,
		inputFileID:  ptrString("file_in"),
		errorFileID:  ptrString("file_err"),
	}
	if !isRetryable(rec) {
		t.Fatal("completed openai_files job with errored lines and files should be retryable")
	}
	rec.state = "in_progress"
	if isRetryable(rec) {
		t.Fatal("in_progress job should not be retryable")
	}
}

func TestToBatchJobItem(t *testing.T) {
	t.Parallel()
	now := time.Now().UTC().Truncate(time.Second)
	id := uuid.New()
	parentID := uuid.New()
	retryID := uuid.New()
	expected := int64(10)
	summaryJSON, _ := json.Marshal(map[string]any{
		"phase":         "input",
		"action":        "drop_line",
		"lines_scanned": 10,
		"lines_passed":  9,
		"lines_dropped": 1,
	})
	rec := batchJobRecord{
		id:               id,
		kind:             "batch",
		adapter:          string(connectors.BatchOpenAI),
		surface:          "openai",
		lineOperation:    "generation",
		apiKeyID:         uuid.New(),
		apiKeyName:       "prod-key",
		route:            "gpt-batch",
		providerID:       uuid.New(),
		providerName:     "OpenAI",
		upstreamID:       "batch_abc",
		upstreamModel:    "gpt-4o-mini",
		state:            "completed",
		settlementState:  "closed",
		expectedResults:  &expected,
		settledResults:   10,
		succeededCount:   8,
		erroredCount:     2,
		createdAt:        now,
		updatedAt:        now,
		closeAfter:       now.Add(24 * time.Hour),
		parentJobID:      &parentID,
		retryJobIDs:      []uuid.UUID{retryID},
		guardrailSummary: summaryJSON,
		inputFileID:      ptrString("file_in"),
		outputFileID:     ptrString("file_out"),
		errorFileID:      ptrString("file_err"),
	}
	item := toBatchJobItem(rec)
	if item.Id != id {
		t.Fatalf("unexpected id: %s", item.Id)
	}
	if item.Counts.Succeeded != 8 || item.Counts.Errored != 2 {
		t.Fatalf("unexpected counts: %+v", item.Counts)
	}
	if !item.Retryable || item.Cancellable {
		t.Fatalf("expected Retryable=true Cancellable=false, got retry=%v cancel=%v", item.Retryable, item.Cancellable)
	}
	if item.RetryJobIds == nil || len(*item.RetryJobIds) != 1 || (*item.RetryJobIds)[0] != retryID {
		t.Fatalf("unexpected retry job ids: %v", item.RetryJobIds)
	}
	if !item.GuardrailSummary.IsSpecified() || item.GuardrailSummary.IsNull() {
		t.Fatal("expected guardrail summary to be populated")
	}
}

func TestBuildBoundedPreview(t *testing.T) {
	t.Parallel()
	lines := strings.Join([]string{
		`{"custom_id":"req-1","response":{"status_code":200,"body":{"choices":[{"message":{"content":"hello world"}}]}}}`,
		`{"custom_id":"req-2","response":{"status_code":200,"body":{"choices":[{"message":{"content":"second output"}}]}}}`,
		`{"custom_id":"req-3","response":{"status_code":200,"body":{"choices":[{"message":{"content":"third output"}}]}}}`,
	}, "\n") + "\n"

	resp, err := buildBoundedPreview(context.Background(), strings.NewReader(lines), "output", 2, nil, "gpt-batch")
	if err != nil {
		t.Fatalf("buildBoundedPreview: %v", err)
	}
	if len(resp.Lines) != 2 {
		t.Fatalf("expected 2 preview lines, got %d", len(resp.Lines))
	}
	if !resp.Truncated {
		t.Fatal("expected truncated=true when more lines exist")
	}
	customID, err := resp.Lines[0].CustomId.Get()
	if err != nil || customID != "req-1" || !strings.Contains(resp.Lines[0].Excerpt, "hello world") {
		t.Fatalf("unexpected first line: %+v", resp.Lines[0])
	}

	// Test output guardrail blocking during preview.
	cfg, _ := json.Marshal(map[string]any{"words": []string{"secret-token"}})
	rev := guardrails.Revision{
		ID:            "r1",
		GuardrailID:   "g1",
		ProjectID:     "p1",
		Type:          "builtin.keywords",
		Configuration: cfg,
		TimeoutMS:     1000,
		OnError:       guardrail.FailClosed,
	}
	engine, err := guardrails.Compile(
		[]guardrails.Entry{{
			GuardrailID: rev.GuardrailID,
			RevisionID:  rev.ID,
			Phase:       guardrail.Output,
			Action:      guardrail.Block,
		}},
		map[string]guardrails.Revision{rev.ID: rev},
	)
	if err != nil {
		t.Fatalf("compile engine: %v", err)
	}
	blockedInput := `{"custom_id":"req-1","response":{"status_code":200,"body":{"choices":[{"message":{"content":"contains secret-token here"}}]}}}` + "\n"
	_, err = buildBoundedPreview(context.Background(), strings.NewReader(blockedInput), "output", 5, engine, "gpt-batch")
	if !errors.Is(err, guardrails.ErrBlocked) {
		t.Fatalf("expected ErrBlocked, got %v", err)
	}

	// Unterminated final line exceeding batches.MaxLineBytes must fail with ErrLineTooLarge.
	oversized := strings.Repeat("x", batches.MaxLineBytes+1)
	_, err = buildBoundedPreview(context.Background(), strings.NewReader(oversized), "output", 5, nil, "gpt-batch")
	if !errors.Is(err, batches.ErrLineTooLarge) {
		t.Fatalf("expected ErrLineTooLarge for unterminated oversized line, got %v", err)
	}
}

func TestHandlerErrorPrecedence(t *testing.T) {
	t.Parallel()
	// Nil Access ensures any unexpected database lookup panics instead of passing silently.
	a := &API{}
	p := authz.Principal{AllProjects: true}
	validID := uuid.New().String()

	newReq := func(method, target, jobID string, headers map[string]string) *http.Request {
		req := httptest.NewRequest(method, target, nil)
		req.SetPathValue("job_id", jobID)
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		return req
	}

	cases := []struct {
		name       string
		call       func() error
		wantStatus int
		wantCode   string
		wantField  string
	}{
		{
			name: "get invalid job_id",
			call: func() error {
				_, err := a.get(newReq(http.MethodGet, "/api/v1/batch-jobs/bad", "bad", nil), p)
				return err
			},
			wantStatus: http.StatusNotFound, wantCode: "not_found",
		},
		{
			name: "refresh invalid job_id",
			call: func() error {
				_, err := a.refresh(newReq(http.MethodPost, "/api/v1/batch-jobs/bad/refresh", "bad", nil), p)
				return err
			},
			wantStatus: http.StatusNotFound, wantCode: "not_found",
		},
		{
			name: "cancel invalid job_id",
			call: func() error {
				_, err := a.cancel(newReq(http.MethodPost, "/api/v1/batch-jobs/bad/cancel", "bad", nil), p)
				return err
			},
			wantStatus: http.StatusNotFound, wantCode: "not_found",
		},
		{
			name: "preview invalid job_id precedes invalid stream and limit",
			call: func() error {
				_, err := a.preview(newReq(http.MethodGet, "/api/v1/batch-jobs/bad/preview?stream=nope&limit=999", "bad", nil), p)
				return err
			},
			wantStatus: http.StatusNotFound, wantCode: "not_found",
		},
		{
			name: "preview invalid stream precedes invalid limit and db lookup",
			call: func() error {
				_, err := a.preview(newReq(http.MethodGet, "/api/v1/batch-jobs/"+validID+"/preview?stream=nope&limit=999", validID, nil), p)
				return err
			},
			wantStatus: http.StatusUnprocessableEntity, wantCode: "validation_failed", wantField: "stream",
		},
		{
			name: "preview invalid limit precedes db lookup",
			call: func() error {
				_, err := a.preview(newReq(http.MethodGet, "/api/v1/batch-jobs/"+validID+"/preview?stream=output&limit=999", validID, nil), p)
				return err
			},
			wantStatus: http.StatusUnprocessableEntity, wantCode: "validation_failed", wantField: "limit",
		},
		{
			name: "content invalid job_id precedes invalid stream",
			call: func() error {
				return a.content(httptest.NewRecorder(), newReq(http.MethodGet, "/api/v1/batch-jobs/bad/content?stream=nope", "bad", nil), p)
			},
			wantStatus: http.StatusNotFound, wantCode: "not_found",
		},
		{
			name: "content invalid stream precedes db lookup",
			call: func() error {
				return a.content(httptest.NewRecorder(), newReq(http.MethodGet, "/api/v1/batch-jobs/"+validID+"/content?stream=nope", validID, nil), p)
			},
			wantStatus: http.StatusUnprocessableEntity, wantCode: "validation_failed", wantField: "stream",
		},
		{
			name: "retry invalid job_id precedes missing Idempotency-Key",
			call: func() error {
				_, err := a.retry(newReq(http.MethodPost, "/api/v1/batch-jobs/bad/retry", "bad", nil), p)
				return err
			},
			wantStatus: http.StatusNotFound, wantCode: "not_found",
		},
		{
			name: "retry missing Idempotency-Key precedes db lookup",
			call: func() error {
				_, err := a.retry(newReq(http.MethodPost, "/api/v1/batch-jobs/"+validID+"/retry", validID, nil), p)
				return err
			},
			wantStatus: http.StatusUnprocessableEntity, wantCode: "validation_failed", wantField: "Idempotency-Key",
		},
		{
			name: "retry oversized Idempotency-Key precedes db lookup",
			call: func() error {
				req := newReq(http.MethodPost, "/api/v1/batch-jobs/"+validID+"/retry", validID, map[string]string{
					"Idempotency-Key": strings.Repeat("k", 257),
				})
				_, err := a.retry(req, p)
				return err
			},
			wantStatus: http.StatusUnprocessableEntity, wantCode: "validation_failed", wantField: "Idempotency-Key",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := tc.call()
			var prob *problem.Problem
			if !errors.As(err, &prob) {
				t.Fatalf("expected *problem.Problem, got %T (%v)", err, err)
			}
			if prob.Status != tc.wantStatus || prob.Code != tc.wantCode || prob.Field != tc.wantField {
				t.Fatalf("got problem{status=%d code=%q field=%q}, want {status=%d code=%q field=%q}",
					prob.Status, prob.Code, prob.Field, tc.wantStatus, tc.wantCode, tc.wantField)
			}
		})
	}
}

func TestCheckJobProjectScope(t *testing.T) {
	t.Parallel()
	projA := uuid.New()
	projB := uuid.New()

	cases := []struct {
		name       string
		projectID  *uuid.UUID
		principal  authz.Principal
		need       authz.Need
		wantStatus int
		wantCode   string
	}{
		{name: "all projects allows unassigned view", principal: authz.Principal{AllProjects: true}, need: authz.View},
		{name: "all projects allows unassigned change", principal: authz.Principal{AllProjects: true}, need: authz.Change},
		{name: "viewer allows assigned view", projectID: &projA, principal: authz.Principal{Projects: map[string]string{projA.String(): "viewer"}}, need: authz.View},
		{name: "viewer denied assigned change", projectID: &projA, principal: authz.Principal{Projects: map[string]string{projA.String(): "viewer"}}, need: authz.Change, wantStatus: http.StatusForbidden, wantCode: "permission_denied"},
		{name: "manager allows assigned change", projectID: &projA, principal: authz.Principal{Projects: map[string]string{projA.String(): "manager"}}, need: authz.Change},
		{name: "other project returns not_found", projectID: &projB, principal: authz.Principal{Projects: map[string]string{projA.String(): "manager"}}, need: authz.View, wantStatus: http.StatusNotFound, wantCode: "not_found"},
		{name: "unassigned job returns not_found for scoped principal", principal: authz.Principal{Projects: map[string]string{projA.String(): "manager"}}, need: authz.View, wantStatus: http.StatusNotFound, wantCode: "not_found"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := checkJobProjectScope(batchJobRecord{projectID: tc.projectID}, tc.principal, tc.need)
			if tc.wantStatus == 0 {
				if err != nil {
					t.Fatalf("expected nil error, got %v", err)
				}
				return
			}
			var prob *problem.Problem
			if !errors.As(err, &prob) {
				t.Fatalf("expected *problem.Problem, got %T (%v)", err, err)
			}
			if prob.Status != tc.wantStatus || prob.Code != tc.wantCode {
				t.Fatalf("got problem{status=%d code=%q}, want {status=%d code=%q}", prob.Status, prob.Code, tc.wantStatus, tc.wantCode)
			}
		})
	}
}

func ptrString(s string) *string { return &s }
