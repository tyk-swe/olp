package admin

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/oapi-codegen/nullable"

	"github.com/tyk-swe/olp/internal/access"
	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/access/contract"
	"github.com/tyk-swe/olp/internal/access/httpkit"
	"github.com/tyk-swe/olp/internal/connectors"
	"github.com/tyk-swe/olp/internal/domain/guardrail"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/gateway/batch"
	"github.com/tyk-swe/olp/internal/guardrails"
	"github.com/tyk-swe/olp/internal/resources"
	"github.com/tyk-swe/olp/internal/resources/batches"
	"github.com/tyk-swe/olp/internal/resources/batches/upstream"
)

const (
	defaultPreviewLimit  = 20
	maxPreviewLimit      = 100
	maxPreviewExcerptLen = 280
)

func (a *API) refresh(r *http.Request, p authz.Principal) (httpkit.Reply, error) {
	id, err := parseJobID(r)
	if err != nil {
		return httpkit.Reply{}, err
	}
	rec, err := a.loadJob(r.Context(), id)
	if err != nil {
		return httpkit.Reply{}, err
	}
	if err := checkJobProjectScope(rec, p, authz.Change); err != nil {
		return httpkit.Reply{}, err
	}
	adapter := connectors.BatchAdapter(rec.adapter)
	reader, ok := a.Readers.For(adapter)
	if !ok {
		return httpkit.Reply{}, problem.Fail(http.StatusConflict, "batch_adapter_unsupported", "This batch adapter does not support live refresh.")
	}
	target, err := a.resolveTarget(r.Context(), rec)
	if err != nil {
		return httpkit.Reply{}, err
	}
	settlement, err := batches.NewStore(a.Access.Pool).Load(r.Context(), id)
	if err != nil {
		return httpkit.Reply{}, err
	}
	snapshot, err := reader.Poll(r.Context(), settlement, target)
	if err != nil {
		return httpkit.Reply{}, problem.Fail(http.StatusBadGateway, "upstream_error", "Could not refresh batch status from the upstream provider.")
	}
	adoption, adoptErr := reader.Adopt(settlement, snapshot)
	newState := snapshot.Status
	if adoptErr == nil && adoption.State != "" {
		newState = adoption.State
	}
	if _, err := access.Run(a.Access, r, access.Row("provider_resources", id.String()), func(tx pgx.Tx, _ authz.Principal) (struct{}, access.Event, error) {
		if adoptErr == nil && len(adoption.Metadata) > 0 && rec.kind != resources.KindStrictBatch {
			_, execErr := tx.Exec(r.Context(), `UPDATE olp.provider_resources SET state=$2, metadata=$3, updated_at=now() WHERE id=$1`, id, newState, adoption.Metadata)
			if execErr != nil {
				return struct{}{}, access.Event{}, execErr
			}
		} else if newState != "" {
			_, execErr := tx.Exec(r.Context(), `UPDATE olp.provider_resources SET state=$2, updated_at=now() WHERE id=$1`, id, newState)
			if execErr != nil {
				return struct{}{}, access.Event{}, execErr
			}
		}
		if snapshot.Expected != nil && (snapshot.Terminal || *snapshot.Expected != 0) {
			if _, err := tx.Exec(r.Context(), `UPDATE olp.batch_settlements SET expected_results=COALESCE(expected_results,$2), updated_at=now() WHERE resource_id=$1`, id, *snapshot.Expected); err != nil {
				return struct{}{}, access.Event{}, err
			}
		}
		return struct{}{}, a.auditEvent("batch_job.refresh", rec), nil
	}); err != nil {
		return httpkit.Reply{}, err
	}
	updated, err := a.loadJob(r.Context(), id)
	if err != nil {
		return httpkit.Reply{}, err
	}
	return httpkit.OK(toBatchJobItem(updated)), nil
}

func (a *API) cancel(r *http.Request, p authz.Principal) (httpkit.Reply, error) {
	id, err := parseJobID(r)
	if err != nil {
		return httpkit.Reply{}, err
	}
	rec, err := a.loadJob(r.Context(), id)
	if err != nil {
		return httpkit.Reply{}, err
	}
	if err := checkJobProjectScope(rec, p, authz.Change); err != nil {
		return httpkit.Reply{}, err
	}
	if !isCancellable(rec.state, rec.upstreamID) {
		return httpkit.Reply{}, problem.Fail(http.StatusConflict, "batch_not_cancellable", "This batch job is already cancelling or has reached a terminal state.")
	}
	target, err := a.resolveTarget(r.Context(), rec)
	if err != nil {
		return httpkit.Reply{}, err
	}
	adapter := connectors.BatchAdapter(rec.adapter)
	if _, err := a.Readers.Cancel(r.Context(), adapter, rec.upstreamID, target); err != nil {
		return httpkit.Reply{}, problem.Fail(http.StatusBadGateway, "upstream_error", "Could not cancel batch job at the upstream provider.")
	}
	if _, err := access.Run(a.Access, r, access.Row("provider_resources", id.String()), func(tx pgx.Tx, _ authz.Principal) (struct{}, access.Event, error) {
		if _, execErr := tx.Exec(r.Context(), `UPDATE olp.provider_resources SET state='cancelling', updated_at=now() WHERE id=$1`, id); execErr != nil {
			return struct{}{}, access.Event{}, execErr
		}
		if _, err := tx.Exec(r.Context(), `UPDATE olp.batch_settlements SET next_attempt_at=now(), updated_at=now() WHERE resource_id=$1`, id); err != nil {
			return struct{}{}, access.Event{}, err
		}
		return struct{}{}, a.auditEvent("batch_job.cancel", rec), nil
	}); err != nil {
		return httpkit.Reply{}, err
	}
	updated, err := a.loadJob(r.Context(), id)
	if err != nil {
		return httpkit.Reply{}, err
	}
	return httpkit.OK(toBatchJobItem(updated)), nil
}

func parseStreamParam(r *http.Request) (string, error) {
	stream := r.URL.Query().Get("stream")
	if stream != "output" && stream != "error" {
		return "", problem.Invalid("stream", "stream must be output or error.")
	}
	return stream, nil
}

func parsePreviewLimit(r *http.Request) (int, error) {
	raw := r.URL.Query().Get("limit")
	if raw == "" {
		return defaultPreviewLimit, nil
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < 1 || n > maxPreviewLimit {
		return 0, problem.Invalid("limit", "limit must be between 1 and 100.")
	}
	return n, nil
}

func streamFileID(rec batchJobRecord, streamName string) (string, error) {
	if streamName == "output" {
		if rec.outputFileID == nil || *rec.outputFileID == "" {
			return "", problem.Fail(http.StatusConflict, "batch_stream_unavailable", "This batch job has no output file yet.")
		}
		return *rec.outputFileID, nil
	}
	if rec.errorFileID == nil || *rec.errorFileID == "" {
		return "", problem.Fail(http.StatusConflict, "batch_stream_unavailable", "This batch job has no error file.")
	}
	return *rec.errorFileID, nil
}

func (a *API) preview(r *http.Request, p authz.Principal) (httpkit.Reply, error) {
	id, err := parseJobID(r)
	if err != nil {
		return httpkit.Reply{}, err
	}
	streamName, err := parseStreamParam(r)
	if err != nil {
		return httpkit.Reply{}, err
	}
	limit, err := parsePreviewLimit(r)
	if err != nil {
		return httpkit.Reply{}, err
	}
	rec, err := a.loadJob(r.Context(), id)
	if err != nil {
		return httpkit.Reply{}, err
	}
	if err := checkJobProjectScope(rec, p, authz.View); err != nil {
		return httpkit.Reply{}, err
	}
	fileID, err := streamFileID(rec, streamName)
	if err != nil {
		return httpkit.Reply{}, err
	}
	target, err := a.resolveTarget(r.Context(), rec)
	if err != nil {
		return httpkit.Reply{}, err
	}
	var engine *guardrails.Engine
	if streamName == "output" {
		engine = a.guardrailEngine(rec.route, rec.apiKeyID.String())
	}
	var resp contract.BatchJobPreviewResponse
	err = a.Readers.StreamFile(r.Context(), connectors.BatchAdapter(rec.adapter), target, fileID, func(body io.Reader) error {
		var buildErr error
		resp, buildErr = buildBoundedPreview(r.Context(), body, streamName, limit, engine, rec.route)
		return buildErr
	})
	if err != nil {
		if errors.Is(err, guardrails.ErrBlocked) {
			return httpkit.Reply{}, problem.Fail(http.StatusUnprocessableEntity, "guardrail_blocked", "Active output guardrails blocked this batch output preview.")
		}
		return httpkit.Reply{}, problem.Fail(http.StatusBadGateway, "upstream_error", "Could not stream batch preview from the upstream provider.")
	}
	return httpkit.OK(resp), nil
}

func (a *API) content(w http.ResponseWriter, r *http.Request, p authz.Principal) error {
	id, err := parseJobID(r)
	if err != nil {
		return err
	}
	streamName, err := parseStreamParam(r)
	if err != nil {
		return err
	}
	rec, err := a.loadJob(r.Context(), id)
	if err != nil {
		return err
	}
	if err := checkJobProjectScope(rec, p, authz.Change); err != nil {
		return err
	}
	fileID, err := streamFileID(rec, streamName)
	if err != nil {
		return err
	}
	target, err := a.resolveTarget(r.Context(), rec)
	if err != nil {
		return err
	}
	if _, err := access.Run(a.Access, r, access.Row("provider_resources", id.String()), func(_ pgx.Tx, _ authz.Principal) (struct{}, access.Event, error) {
		return struct{}{}, a.auditEvent("batch_job.content_download", rec), nil
	}); err != nil {
		return err
	}

	var engine *guardrails.Engine
	if streamName == "output" {
		engine = a.guardrailEngine(rec.route, rec.apiKeyID.String())
	}

	if err := http.NewResponseController(w).SetWriteDeadline(time.Now().Add(2 * time.Minute)); err != nil {
		return problem.Fail(http.StatusInternalServerError, "internal_error", "The batch response could not be bounded.")
	}
	var outBuf bytes.Buffer
	var headersWritten bool
	err = a.Readers.StreamFile(r.Context(), connectors.BatchAdapter(rec.adapter), target, fileID, func(body io.Reader) error {
		if engine != nil && engine.HasPhase(guardrail.Output) {
			action := batch.DefaultGuardrailAction(engine, guardrail.Output)
			if action == batch.GuardrailActionBlockBatch {
				// Scan into bounded buffer before writing status 200 so a block
				// verdict can cleanly return HTTP 422.
				_, scanErr := batch.ScanJSONLOutput(r.Context(), body, &outBuf, engine, batch.ScanOptions{
					Route:  rec.route,
					Action: action,
				})
				return scanErr
			}
			writeContentHeaders(w, rec.id.String(), streamName)
			headersWritten = true
			_, scanErr := batch.ScanJSONLOutput(r.Context(), body, w, engine, batch.ScanOptions{
				Route:  rec.route,
				Action: action,
			})
			return scanErr
		}
		writeContentHeaders(w, rec.id.String(), streamName)
		headersWritten = true
		_, copyErr := io.Copy(w, body)
		return copyErr
	})
	if err != nil {
		if !headersWritten {
			if errors.Is(err, guardrails.ErrBlocked) {
				return problem.Fail(http.StatusUnprocessableEntity, "guardrail_blocked", "Active output guardrails blocked this batch download.")
			}
			return problem.Fail(http.StatusBadGateway, "upstream_error", "Could not download batch content from the upstream provider.")
		}
		a.logger().Warn("batch job content stream interrupted", "job_id", rec.id, "error", err)
		return nil
	}
	if !headersWritten {
		writeContentHeaders(w, rec.id.String(), streamName)
		_, _ = io.Copy(w, &outBuf)
	}
	return nil
}

func writeContentHeaders(w http.ResponseWriter, jobID, streamName string) {
	w.Header().Set("Content-Type", "application/x-ndjson")
	w.Header().Set("Content-Disposition", `attachment; filename="olp-batch-`+jobID+`-`+streamName+`.jsonl"`)
	w.WriteHeader(http.StatusOK)
}

func (a *API) retry(r *http.Request, p authz.Principal) (httpkit.Reply, error) {
	id, err := parseJobID(r)
	if err != nil {
		return httpkit.Reply{}, err
	}
	idempotencyKey := strings.TrimSpace(r.Header.Get("Idempotency-Key"))
	if idempotencyKey == "" {
		return httpkit.Reply{}, problem.Invalid("Idempotency-Key", "Idempotency-Key header is required when retrying failed batch lines.")
	}
	if len(idempotencyKey) > 256 {
		return httpkit.Reply{}, problem.Invalid("Idempotency-Key", "Idempotency-Key must be at most 256 characters.")
	}

	rec, err := a.loadJob(r.Context(), id)
	if err != nil {
		return httpkit.Reply{}, err
	}
	if err := checkJobProjectScope(rec, p, authz.Change); err != nil {
		return httpkit.Reply{}, err
	}

	// Idempotent replay check: if this (parent_resource_id, retry_idempotency_key)
	// already created a linked retry job, return it immediately without resubmitting.
	var existingRetryID uuid.UUID
	err = a.Access.Pool.QueryRow(r.Context(),
		`SELECT resource_id FROM olp.batch_settlements WHERE parent_resource_id=$1 AND retry_idempotency_key=$2`,
		id, idempotencyKey).Scan(&existingRetryID)
	if err == nil {
		existing, loadErr := a.loadJob(r.Context(), existingRetryID)
		if loadErr != nil {
			return httpkit.Reply{}, loadErr
		}
		return httpkit.OK(toBatchJobItem(existing)), nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return httpkit.Reply{}, err
	}

	if !isRetryable(rec) {
		return httpkit.Reply{}, problem.Fail(http.StatusConflict, "batch_not_retryable", "This batch job has no retryable failed lines or input file.")
	}
	target, err := a.resolveTarget(r.Context(), rec)
	if err != nil {
		return httpkit.Reply{}, err
	}
	adapter := connectors.BatchAdapter(rec.adapter)

	// 1. Stream error file line-by-line to collect failed custom_id entries.
	var failedIDs map[string]struct{}
	if err := a.Readers.StreamFile(r.Context(), adapter, target, *rec.errorFileID, func(body io.Reader) error {
		var extractErr error
		failedIDs, extractErr = upstream.ExtractFailedCustomIDs(body, batches.MaxBatchBytes)
		return extractErr
	}); err != nil {
		return httpkit.Reply{}, problem.Fail(http.StatusBadGateway, "upstream_error", "Could not read batch error file to extract failed lines.")
	}
	if len(failedIDs) == 0 {
		return httpkit.Reply{}, problem.Fail(http.StatusConflict, "no_failed_lines", "No failed custom_id entries were found in the batch error file.")
	}

	// 2. Stream original input file line-by-line and keep only failed custom_ids.
	var filtered bytes.Buffer
	var matchedCount int64
	if err := a.Readers.StreamFile(r.Context(), adapter, target, *rec.inputFileID, func(body io.Reader) error {
		var filterErr error
		matchedCount, filterErr = upstream.FilterInputLinesByCustomID(body, &filtered, failedIDs, batches.MaxBatchBytes)
		return filterErr
	}); err != nil {
		return httpkit.Reply{}, problem.Fail(http.StatusBadGateway, "upstream_error", "Could not read original batch input file to build retry file.")
	}
	if matchedCount == 0 {
		return httpkit.Reply{}, problem.Fail(http.StatusConflict, "no_matching_input_lines", "None of the failed custom_id entries matched the original input file.")
	}

	// 3. Evaluate active route input guardrails on the filtered retry JSONL.
	retryContent := filtered.Bytes()
	var guardrailSummaryRaw json.RawMessage
	if engine := a.guardrailEngine(rec.route, rec.apiKeyID.String()); engine != nil && engine.HasPhase(guardrail.Input) {
		var scanned bytes.Buffer
		summary, scanErr := batch.ScanJSONLInput(r.Context(), bytes.NewReader(retryContent), &scanned, engine, batch.ScanOptions{
			Route:  rec.route,
			Action: batch.DefaultGuardrailAction(engine, guardrail.Input),
		})
		if errors.Is(scanErr, guardrails.ErrBlocked) {
			return httpkit.Reply{}, problem.Fail(http.StatusUnprocessableEntity, "guardrail_blocked", "Active input guardrails blocked the retry batch payload.")
		}
		if scanErr != nil {
			return httpkit.Reply{}, problem.Fail(http.StatusBadGateway, "guardrail_error", "Could not evaluate route guardrails on the retry batch payload.")
		}
		matchedCount -= summary.DroppedLines
		if matchedCount <= 0 {
			return httpkit.Reply{}, problem.Fail(http.StatusUnprocessableEntity, "guardrail_blocked", "No retry lines remained after input guardrails.")
		}
		retryContent = scanned.Bytes()
		guardrailSummaryRaw, _ = json.Marshal(summary)
	}

	store := batches.NewStore(a.Access.Pool)
	parent, err := store.Load(r.Context(), rec.id)
	if err != nil {
		return httpkit.Reply{}, err
	}
	// Reserve the idempotency key before the provider can accept another job.
	// The worker can recover the intent even if activation fails after dispatch.
	newInputFileID, err := a.Readers.UploadRetryFile(r.Context(), adapter, target, "retry-"+rec.id.String()+".jsonl", retryContent)
	if err != nil {
		return httpkit.Reply{}, problem.Fail(http.StatusBadGateway, "upstream_error", "Could not upload filtered retry JSONL file to the upstream provider.")
	}
	endpointPath := rec.endpoint
	if endpointPath == "" {
		endpointPath = "/v1/chat/completions"
	}
	newJobID := uuid.New()
	now := time.Now().UTC()
	intent := parent.Intent
	intent.ResourceID = newJobID
	intent.Submission = batches.FilesSubmission{
		InputFileID: newInputFileID, Endpoint: endpointPath, CompletionWindow: rec.completionWindow,
	}
	intent.SubmissionDigest = batches.EvidenceDigest([]byte("retry:" + rec.id.String() + ":" + idempotencyKey))
	intent.ExpectedResults = &matchedCount
	intent.CreatorDeadline = now.Add(operatorBatchTimeout)
	intent.CloseAfter = now.Add(72 * time.Hour)
	intent.ParentResourceID = &rec.id
	intent.RetryIdempotencyKey = idempotencyKey
	intent.GuardrailSummary = guardrailSummaryRaw
	if err := store.BeginSubmission(r.Context(), intent); err != nil {
		if errors.Is(err, batches.ErrSubmissionInFlight) {
			return httpkit.Reply{}, problem.Fail(http.StatusConflict, "retry_in_progress", "A retry for this key is already in progress.")
		}
		return httpkit.Reply{}, err
	}
	snapshot, err := a.Readers.SubmitRetryBatch(r.Context(), adapter, target, newInputFileID, endpointPath, rec.completionWindow)
	if err != nil {
		return httpkit.Reply{}, problem.Fail(http.StatusBadGateway, "submission_unknown", "The retry outcome is unknown. Check the linked job before retrying.")
	}
	res := intent.Binding.Resource(newJobID, snapshot.ID)
	res.State = snapshot.Status
	res.Metadata, _ = json.Marshal(map[string]string{
		"input_file_id": newInputFileID, "endpoint": endpointPath, "completion_window": rec.completionWindow, "upstream_model": rec.upstreamModel,
	})
	if _, err := access.Run(a.Access, r, access.Row("provider_resources", rec.id.String()), func(tx pgx.Tx, p authz.Principal) (struct{}, access.Event, error) {
		if err := checkJobProjectScope(rec, p, authz.Change); err != nil {
			return struct{}{}, access.Event{}, err
		}
		if _, err := resources.New(a.Access.Pool).PutTx(r.Context(), tx, &res); err != nil {
			return struct{}{}, access.Event{}, err
		}
		if err := store.ActivateTx(r.Context(), tx, newJobID, snapshot.ID, &matchedCount); err != nil {
			return struct{}{}, access.Event{}, err
		}
		return struct{}{}, a.auditEvent("batch_job.retry", rec), nil
	}); err != nil {
		return httpkit.Reply{}, err
	}

	created, err := a.loadJob(r.Context(), newJobID)
	if err != nil {
		return httpkit.Reply{}, err
	}
	return httpkit.Reply{Status: http.StatusCreated, Body: toBatchJobItem(created)}, nil
}

// buildBoundedPreview reads at most limit lines (and at most batches.MaxPageBytes
// total bytes) from r, runs active output guardrails when engine is non-nil,
// and returns redacted/truncated excerpts without persisting raw payloads.
func buildBoundedPreview(ctx context.Context, r io.Reader, streamName string, limit int, engine *guardrails.Engine, route string) (contract.BatchJobPreviewResponse, error) {
	resp := contract.BatchJobPreviewResponse{
		Stream: contract.BatchJobPreviewResponseStream(streamName),
		Lines:  make([]contract.BatchJobPreviewLine, 0, min(limit, defaultPreviewLimit)),
	}
	reader := bufio.NewReaderSize(r, 64<<10)
	var bytesRead, lineNumber int64
	var summary *batch.GuardrailSummary

	for {
		raw, ok, err := readPreviewLine(reader)
		if err != nil {
			return resp, err
		}
		if !ok {
			break
		}
		trimmed := bytes.TrimSpace(raw)
		if len(trimmed) == 0 {
			continue
		}
		lineNumber++
		bytesRead += int64(len(raw))
		if len(resp.Lines) >= limit || bytesRead > batches.MaxPageBytes {
			resp.Truncated = true
			break
		}

		lineBytes := trimmed
		redacted := false
		if engine != nil && streamName == "output" && engine.HasPhase(guardrail.Output) {
			var out bytes.Buffer
			lineSummary, scanErr := batch.ScanJSONLOutput(ctx, bytes.NewReader(trimmed), &out, engine, batch.ScanOptions{
				Route:  route,
				Action: batch.DefaultGuardrailAction(engine, guardrail.Output),
			})
			if scanErr != nil {
				return resp, scanErr
			}
			if summary == nil {
				copied := lineSummary
				summary = &copied
			} else {
				summary.ScannedLines += lineSummary.ScannedLines
				summary.FlaggedLines += lineSummary.FlaggedLines
				summary.BlockedLines += lineSummary.BlockedLines
				summary.DroppedLines += lineSummary.DroppedLines
				summary.RedactedLines += lineSummary.RedactedLines
				for _, t := range lineSummary.SampleTriggers {
					if len(summary.SampleTriggers) < batch.MaxSampleTriggers {
						t.LineNumber = lineNumber
						summary.SampleTriggers = append(summary.SampleTriggers, t)
					}
				}
			}
			if lineSummary.DroppedLines > 0 {
				redacted = true
				lineBytes = []byte(`{"redacted":true,"reason":"dropped_by_guardrail"}`)
			} else if lineSummary.RedactedLines > 0 {
				redacted = true
				lineBytes = bytes.TrimSpace(out.Bytes())
			}
		}

		resp.Lines = append(resp.Lines, parsePreviewLine(lineNumber, lineBytes, redacted))
	}

	if summary != nil {
		rawSummary, _ := json.Marshal(summary)
		var cs contract.BatchJobGuardrailSummary
		if json.Unmarshal(rawSummary, &cs) == nil {
			resp.GuardrailSummary = nullable.NewNullableWithValue(cs)
		}
	}
	return resp, nil
}

func parsePreviewLine(lineNumber int64, line []byte, redacted bool) contract.BatchJobPreviewLine {
	var parsed struct {
		CustomID string `json:"custom_id"`
		Key      string `json:"key"`
		RecordID string `json:"recordId"`
		Response *struct {
			StatusCode *int `json:"status_code"`
		} `json:"response"`
		Error *struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	_ = json.Unmarshal(line, &parsed)

	customID := parsed.CustomID
	if customID == "" {
		customID = parsed.Key
	}
	if customID == "" {
		customID = parsed.RecordID
	}

	var statusCode *int
	if parsed.Response != nil && parsed.Response.StatusCode != nil {
		statusCode = parsed.Response.StatusCode
	}
	var errCode, errMsg *string
	if parsed.Error != nil {
		if parsed.Error.Code != "" {
			c := parsed.Error.Code
			errCode = &c
		}
		if parsed.Error.Message != "" {
			m := truncateExcerpt(parsed.Error.Message, maxPreviewExcerptLen)
			errMsg = &m
		}
	}

	return contract.BatchJobPreviewLine{
		LineNumber:   lineNumber,
		CustomId:     httpkit.Nullable(nonemptyQueryValue(customID)),
		StatusCode:   httpkit.Nullable(statusCode),
		ErrorCode:    httpkit.Nullable(errCode),
		ErrorMessage: httpkit.Nullable(errMsg),
		Excerpt:      truncateExcerpt(string(line), maxPreviewExcerptLen),
		Redacted:     redacted,
	}
}

func truncateExcerpt(s string, maxLen int) string {
	if len(s) <= maxLen {
		return s
	}
	return s[:maxLen] + "…"
}

func readPreviewLine(reader *bufio.Reader) ([]byte, bool, error) {
	var line []byte
	for {
		part, err := reader.ReadSlice('\n')
		if len(line)+len(part) > batches.MaxLineBytes+1 {
			return nil, false, batches.ErrLineTooLarge
		}
		line = append(line, part...)
		switch err {
		case nil:
			return line, true, nil
		case bufio.ErrBufferFull:
			continue
		case io.EOF:
			if len(line) == 0 {
				return nil, false, nil
			}
			return line, true, nil
		default:
			return nil, false, err
		}
	}
}
