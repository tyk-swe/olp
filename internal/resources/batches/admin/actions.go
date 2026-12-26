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
	snapshot, err := reader.Poll(r.Context(), toSettlement(rec), target)
	if err != nil {
		return httpkit.Reply{}, problem.Fail(http.StatusBadGateway, "upstream_error", "Could not refresh batch status from the upstream provider.")
	}
	adoption, adoptErr := reader.Adopt(toSettlement(rec), snapshot)
	newState := snapshot.Status
	if adoptErr == nil && adoption.State != "" {
		newState = adoption.State
	}
	if _, err := access.Run(a.Access, r, access.Row("batch_jobs", id.String()), func(tx pgx.Tx, _ authz.Principal) (struct{}, access.Event, error) {
		if adoptErr == nil && len(adoption.Metadata) > 0 {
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
		if snapshot.Expected != nil {
			_, _ = tx.Exec(r.Context(), `UPDATE olp.batch_settlements SET expected_results=COALESCE(expected_results,$2), updated_at=now() WHERE resource_id=$1`, id, *snapshot.Expected)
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
	if _, err := a.Readers.Cancel(r.Context(), adapter, toSettlement(rec), target); err != nil {
		return httpkit.Reply{}, problem.Fail(http.StatusBadGateway, "upstream_error", "Could not cancel batch job at the upstream provider.")
	}
	if _, err := access.Run(a.Access, r, access.Row("batch_jobs", id.String()), func(tx pgx.Tx, _ authz.Principal) (struct{}, access.Event, error) {
		if _, execErr := tx.Exec(r.Context(), `UPDATE olp.provider_resources SET state='cancelling', updated_at=now() WHERE id=$1`, id); execErr != nil {
			return struct{}{}, access.Event{}, execErr
		}
		_, _ = tx.Exec(r.Context(), `UPDATE olp.batch_settlements SET next_attempt_at=now(), updated_at=now() WHERE resource_id=$1`, id)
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
	if _, err := access.Run(a.Access, r, access.Row("batch_jobs", id.String()), func(_ pgx.Tx, _ authz.Principal) (struct{}, access.Event, error) {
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
		retryContent = scanned.Bytes()
		guardrailSummaryRaw, _ = json.Marshal(summary)
	}

	// 4. Upload filtered JSONL and submit new batch job upstream.
	newInputFileID, err := a.Readers.UploadRetryFile(r.Context(), adapter, target, "retry-"+rec.id.String()+".jsonl", retryContent)
	if err != nil {
		return httpkit.Reply{}, problem.Fail(http.StatusBadGateway, "upstream_error", "Could not upload filtered retry JSONL file to the upstream provider.")
	}
	endpointPath := rec.endpoint
	if endpointPath == "" {
		endpointPath = "/v1/chat/completions"
	}
	snapshot, err := a.Readers.SubmitRetryBatch(r.Context(), adapter, target, newInputFileID, endpointPath, rec.completionWindow)
	if err != nil {
		return httpkit.Reply{}, problem.Fail(http.StatusBadGateway, "upstream_error", "Could not submit retry batch job to the upstream provider.")
	}

	// 5. Persist linked retry resource + settlement row with idempotency key.
	newJobID := uuid.New()
	now := time.Now().UTC()
	newState := snapshot.Status
	if newState == "" {
		newState = "validating"
	}
	newMeta, _ := json.Marshal(map[string]any{
		"input_file_id":     newInputFileID,
		"endpoint":          endpointPath,
		"completion_window": rec.completionWindow,
		"upstream_model":    rec.upstreamModel,
		"parent_job_id":     rec.id.String(),
	})
	newSubmission, _ := json.Marshal(map[string]any{
		"type":              "files",
		"input_file_id":     newInputFileID,
		"endpoint":          endpointPath,
		"completion_window": rec.completionWindow,
	})
	var gsArg any
	if len(guardrailSummaryRaw) > 0 {
		gsArg = guardrailSummaryRaw
	}
	digest := batches.EvidenceDigest([]byte("retry:" + rec.id.String() + ":" + idempotencyKey))

	if _, err := access.Run(a.Access, r, access.Row("batch_jobs", newJobID.String()), func(tx pgx.Tx, _ authz.Principal) (struct{}, access.Event, error) {
		if _, execErr := tx.Exec(r.Context(), `INSERT INTO olp.provider_resources
			(id, kind, api_key_id, route_slug, route_revision_id, provider_id, provider_revision_id,
			 target_id, slot_id, credential_id, upstream_id, state, metadata, created_at, updated_at)
			VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$14)`,
			newJobID, rec.kind, rec.apiKeyID, rec.route, rec.routeRevisionID, rec.providerID, rec.providerRevisionID,
			rec.targetID, rec.slotID, rec.credentialID, snapshot.ID, newState, newMeta, now); execErr != nil {
			return struct{}{}, access.Event{}, execErr
		}
		if _, execErr := tx.Exec(r.Context(), `INSERT INTO olp.batch_settlements
			(resource_id, kind, adapter, api_key_id, route_slug, route_revision_id, provider_id, provider_revision_id,
			 target_id, slot_id, credential_id, upstream_id, surface, submission_digest, line_operation, template, state,
			 expected_results, settled_results, uncertain_results, submission, creator_deadline, close_after,
			 parent_resource_id, retry_idempotency_key, guardrail_summary)
			SELECT $1, kind, adapter, api_key_id, route_slug, route_revision_id, provider_id, provider_revision_id,
			 target_id, slot_id, credential_id, $2, surface, $3, line_operation, template, 'active',
			 $4, 0, 0, $5, $6, $7, $8, $9, $10
			FROM olp.batch_settlements WHERE resource_id = $8`,
			newJobID, snapshot.ID, digest, matchedCount, newSubmission, now.Add(5*time.Minute), now.Add(72*time.Hour),
			rec.id, idempotencyKey, gsArg); execErr != nil {
			return struct{}{}, access.Event{}, execErr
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
