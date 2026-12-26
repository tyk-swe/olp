package admin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/oapi-codegen/nullable"

	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/access/contract"
	"github.com/tyk-swe/olp/internal/access/httpkit"
	"github.com/tyk-swe/olp/internal/connectors"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/resources"
)

type listFilters struct {
	allProjects bool
	projects    []string
	apiKeyID    *uuid.UUID
	providerID  *uuid.UUID
	route       *string
	state       *string
}

type listQuery struct {
	filters listFilters
	cursor  *httpkit.TimeUUIDCursor
	limit   int
}

func parseListQuery(r *http.Request, p authz.Principal) (listQuery, error) {
	query := r.URL.Query()
	apiKey, err := httpkit.OptionalUUID(query.Get("api_key_id"), "api_key_id", "Use an API key identifier.")
	if err != nil {
		return listQuery{}, err
	}
	provider, err := httpkit.OptionalUUID(query.Get("provider_id"), "provider_id", "Use a provider identifier.")
	if err != nil {
		return listQuery{}, err
	}
	page, err := httpkit.TimeUUIDPage(r)
	if err != nil {
		return listQuery{}, err
	}
	filters := listFilters{
		allProjects: p.AllProjects,
		projects:    p.ProjectIDs(),
		apiKeyID:    apiKey,
		providerID:  provider,
		route:       nonemptyQueryValue(query.Get("route")),
		state:       nonemptyQueryValue(query.Get("state")),
	}
	return listQuery{filters: filters, cursor: page.Cursor, limit: page.Limit}, nil
}

func nonemptyQueryValue(value string) *string {
	if value == "" {
		return nil
	}
	return &value
}

type batchJobRecord struct {
	id                 uuid.UUID
	kind               string
	adapter            string
	surface            string
	lineOperation      string
	apiKeyID           uuid.UUID
	apiKeyName         string
	projectID          *uuid.UUID
	route              string
	routeRevisionID    uuid.UUID
	providerID         uuid.UUID
	providerRevisionID uuid.UUID
	providerName       string
	targetID           string
	slotID             uuid.UUID
	credentialID       *uuid.UUID
	upstreamID         string
	upstreamModel      string
	state              string
	settlementState    string
	expectedResults    *int64
	settledResults     int64
	uncertainResults   int64
	succeededCount     int64
	erroredCount       int64
	cancelledCount     int64
	expiredCount       int64
	lastErrorClass     *string
	expiresAt          *time.Time
	closeAfter         time.Time
	closedAt           *time.Time
	createdAt          time.Time
	updatedAt          time.Time
	parentJobID        *uuid.UUID
	retryJobIDs        []uuid.UUID
	guardrailSummary   json.RawMessage
	metadata           json.RawMessage
	submission         json.RawMessage

	inputFileID      *string
	outputFileID     *string
	errorFileID      *string
	localInputFileID string
	endpoint         string
	completionWindow string
}

func (a *API) list(r *http.Request, p authz.Principal) (httpkit.Reply, error) {
	q, err := parseListQuery(r, p)
	if err != nil {
		return httpkit.Reply{}, err
	}
	records, next, err := a.listPage(r.Context(), q)
	if err != nil {
		return httpkit.Reply{}, err
	}
	items := make([]contract.BatchJobItem, len(records))
	for i, rec := range records {
		items[i] = toBatchJobItem(rec)
	}
	return httpkit.OK(contract.BatchJobListResponse{
		Items:      items,
		NextCursor: httpkit.Nullable(next),
	}), nil
}

func (a *API) get(r *http.Request, p authz.Principal) (httpkit.Reply, error) {
	id, err := parseJobID(r)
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
	return httpkit.OK(toBatchJobItem(rec)), nil
}

const batchJobSelectSQL = `
	SELECT
		bs.resource_id,
		bs.kind,
		bs.adapter,
		bs.surface,
		bs.line_operation,
		bs.api_key_id,
		k.name AS api_key_name,
		k.project_id,
		bs.route_slug,
		bs.route_revision_id,
		bs.provider_id,
		bs.provider_revision_id,
		p.name AS provider_name,
		bs.target_id,
		bs.slot_id,
		bs.credential_id,
		COALESCE(NULLIF(r.upstream_id, ''), bs.upstream_id, '') AS upstream_id,
		COALESCE(NULLIF(r.metadata->>'upstream_model', ''), bs.template->>'upstream_model', '') AS upstream_model,
		COALESCE(r.state, bs.state) AS state,
		bs.state AS settlement_state,
		bs.expected_results,
		bs.settled_results,
		bs.uncertain_results,
		COALESCE(rc.succeeded, 0) AS succeeded_count,
		COALESCE(rc.errored, 0) AS errored_count,
		COALESCE(rc.cancelled, 0) AS cancelled_count,
		COALESCE(rc.expired, 0) AS expired_count,
		bs.last_error_class,
		r.expires_at,
		bs.close_after,
		bs.closed_at,
		bs.created_at,
		GREATEST(bs.updated_at, COALESCE(r.updated_at, bs.updated_at)) AS updated_at,
		bs.parent_resource_id,
		COALESCE(retries.retry_ids, ARRAY[]::uuid[]) AS retry_job_ids,
		bs.guardrail_summary,
		COALESCE(r.metadata, '{}'::jsonb) AS metadata,
		COALESCE(bs.submission->'identity', '{}'::jsonb) AS submission
	FROM olp.batch_settlements bs
	LEFT JOIN olp.provider_resources r ON r.id = bs.resource_id
	JOIN olp.providers p ON p.id = bs.provider_id
	JOIN olp.api_keys k ON k.id = bs.api_key_id
	LEFT JOIN LATERAL (
		SELECT
			COUNT(*) FILTER (WHERE result_kind IN ('succeeded', 'aggregate')) AS succeeded,
			COUNT(*) FILTER (WHERE result_kind = 'errored') AS errored,
			COUNT(*) FILTER (WHERE result_kind = 'cancelled') AS cancelled,
			COUNT(*) FILTER (WHERE result_kind = 'expired') AS expired
		FROM olp.batch_settlement_results bsr
		WHERE bsr.resource_id = bs.resource_id
	) rc ON TRUE
	LEFT JOIN LATERAL (
		SELECT ARRAY_AGG(child.resource_id ORDER BY child.created_at ASC) AS retry_ids
		FROM olp.batch_settlements child
		WHERE child.parent_resource_id = bs.resource_id
	) retries ON TRUE
`

func (a *API) loadJob(ctx context.Context, id uuid.UUID) (batchJobRecord, error) {
	row := a.Access.Pool.QueryRow(ctx, batchJobSelectSQL+` WHERE bs.resource_id = $1`, id)
	rec, err := scanBatchJobRecord(row)
	if errors.Is(err, pgx.ErrNoRows) {
		return batchJobRecord{}, errBatchNotFound
	}
	if err != nil {
		return batchJobRecord{}, err
	}
	return rec, nil
}

func (a *API) listPage(ctx context.Context, q listQuery) ([]batchJobRecord, *string, error) {
	var b strings.Builder
	b.WriteString(batchJobSelectSQL)
	b.WriteString(" WHERE TRUE")
	var args []any
	push := func(clause string, value any) {
		args = append(args, value)
		fmt.Fprintf(&b, clause, len(args))
	}
	f := q.filters
	if !f.allProjects {
		push(" AND k.project_id = ANY($%d::uuid[])", f.projects)
	}
	if f.apiKeyID != nil {
		push(" AND bs.api_key_id = $%d", *f.apiKeyID)
	}
	if f.providerID != nil {
		push(" AND bs.provider_id = $%d", *f.providerID)
	}
	if f.route != nil {
		push(" AND bs.route_slug = $%d", *f.route)
	}
	if f.state != nil {
		push(" AND COALESCE(r.state, bs.state) = $%d", *f.state)
	}
	if q.cursor != nil {
		args = append(args, q.cursor.At, q.cursor.ID)
		fmt.Fprintf(&b, " AND (bs.created_at, bs.resource_id) < ($%d, $%d)", len(args)-1, len(args))
	}
	args = append(args, q.limit+1)
	fmt.Fprintf(&b, " ORDER BY bs.created_at DESC, bs.resource_id DESC LIMIT $%d", len(args))

	rows, err := a.Access.Pool.Query(ctx, b.String(), args...)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	records := make([]batchJobRecord, 0, q.limit)
	for rows.Next() {
		rec, err := scanBatchJobRecord(rows)
		if err != nil {
			return nil, nil, err
		}
		records = append(records, rec)
	}
	if err := rows.Err(); err != nil {
		return nil, nil, err
	}
	if len(records) <= q.limit {
		return records, nil, nil
	}
	last := records[q.limit-1]
	next := httpkit.FormatTimeUUIDCursor(last.createdAt, last.id.String())
	return records[:q.limit], &next, nil
}

func scanBatchJobRecord(row pgx.Row) (batchJobRecord, error) {
	var rec batchJobRecord
	err := row.Scan(
		&rec.id, &rec.kind, &rec.adapter, &rec.surface, &rec.lineOperation,
		&rec.apiKeyID, &rec.apiKeyName, &rec.projectID, &rec.route, &rec.routeRevisionID,
		&rec.providerID, &rec.providerRevisionID, &rec.providerName, &rec.targetID,
		&rec.slotID, &rec.credentialID, &rec.upstreamID, &rec.upstreamModel,
		&rec.state, &rec.settlementState, &rec.expectedResults, &rec.settledResults,
		&rec.uncertainResults, &rec.succeededCount, &rec.erroredCount, &rec.cancelledCount,
		&rec.expiredCount, &rec.lastErrorClass, &rec.expiresAt, &rec.closeAfter, &rec.closedAt,
		&rec.createdAt, &rec.updatedAt, &rec.parentJobID, &rec.retryJobIDs,
		&rec.guardrailSummary, &rec.metadata, &rec.submission,
	)
	if err != nil {
		return batchJobRecord{}, err
	}
	extractFileLinks(&rec)
	return rec, nil
}

func extractFileLinks(rec *batchJobRecord) {
	var meta struct {
		InputFileID      string `json:"input_file_id"`
		OutputFileID     string `json:"output_file_id"`
		ErrorFileID      string `json:"error_file_id"`
		LocalInputFileID string `json:"local_input_file_id"`
		Endpoint         string `json:"endpoint"`
		CompletionWindow string `json:"completion_window"`
	}
	if len(rec.metadata) > 0 && json.Unmarshal(rec.metadata, &meta) == nil {
		if meta.InputFileID != "" {
			rec.inputFileID = &meta.InputFileID
		}
		if meta.OutputFileID != "" {
			rec.outputFileID = &meta.OutputFileID
		}
		if meta.ErrorFileID != "" {
			rec.errorFileID = &meta.ErrorFileID
		}
		rec.localInputFileID = meta.LocalInputFileID
		rec.endpoint = meta.Endpoint
		rec.completionWindow = meta.CompletionWindow
	}
	var sub struct {
		InputFileID      string `json:"input_file_id"`
		LocalInputFileID string `json:"local_input_file_id"`
		Endpoint         string `json:"endpoint"`
		CompletionWindow string `json:"completion_window"`
		GeminiFile       string `json:"gemini_file"`
	}
	if len(rec.submission) > 0 && json.Unmarshal(rec.submission, &sub) == nil {
		if rec.inputFileID == nil && sub.InputFileID != "" {
			rec.inputFileID = &sub.InputFileID
		}
		if rec.inputFileID == nil && sub.GeminiFile != "" {
			rec.inputFileID = &sub.GeminiFile
		}
		if rec.localInputFileID == "" {
			rec.localInputFileID = sub.LocalInputFileID
		}
		if rec.endpoint == "" {
			rec.endpoint = sub.Endpoint
		}
		if rec.completionWindow == "" {
			rec.completionWindow = sub.CompletionWindow
		}
	}
	// Anthropic exposes results under the batch ID once ended.
	if rec.adapter == string(connectors.BatchAnthropic) && rec.outputFileID == nil && rec.upstreamID != "" && rec.state == "ended" {
		id := rec.upstreamID
		rec.outputFileID = &id
	}
}

func isCancellable(state, upstreamID string) bool {
	if upstreamID == "" {
		return false
	}
	switch strings.ToLower(state) {
	case "completed", "failed", "expired", "cancelled", "canceled", "cancelling", "canceling", "ended", "settled", "uncertain":
		return false
	default:
		return wire.BatchStageOf(state) != wire.BatchTerminal && wire.BatchStageOf(state) != wire.BatchCancelling
	}
}

func isRetryable(rec batchJobRecord) bool {
	// Strict batches require a caller-owned durable input and encrypted contract.
	if rec.kind == resources.KindStrictBatch {
		return false
	}
	if wire.BatchStageOf(rec.state) != wire.BatchTerminal && strings.ToLower(rec.state) != "settled" {
		return false
	}
	if rec.inputFileID == nil || *rec.inputFileID == "" {
		return false
	}
	if rec.errorFileID == nil || *rec.errorFileID == "" {
		return false
	}
	adapter := connectors.BatchAdapter(rec.adapter)
	switch adapter {
	case connectors.BatchOpenAI, connectors.BatchTogether, connectors.BatchMistral:
		return rec.erroredCount > 0 || (rec.errorFileID != nil && *rec.errorFileID != "")
	default:
		return false
	}
}

func toBatchJobItem(rec batchJobRecord) contract.BatchJobItem {
	var upstreamID *string
	if rec.upstreamID != "" {
		id := rec.upstreamID
		upstreamID = &id
	}
	var guardSummary nullable.Nullable[contract.BatchJobGuardrailSummary]
	if len(rec.guardrailSummary) > 0 && string(rec.guardrailSummary) != "null" {
		var parsed contract.BatchJobGuardrailSummary
		if json.Unmarshal(rec.guardrailSummary, &parsed) == nil {
			guardSummary = nullable.NewNullableWithValue(parsed)
		}
	}
	retries := rec.retryJobIDs
	if retries == nil {
		retries = []uuid.UUID{}
	}
	return contract.BatchJobItem{
		Id:              rec.id,
		ResourceId:      resources.LocalID(rec.kind, rec.id),
		Kind:            rec.kind,
		Adapter:         rec.adapter,
		Surface:         rec.surface,
		LineOperation:   rec.lineOperation,
		ApiKeyId:        rec.apiKeyID,
		ApiKeyName:      rec.apiKeyName,
		Route:           rec.route,
		ProviderId:      rec.providerID,
		ProviderName:    rec.providerName,
		UpstreamId:      httpkit.Nullable(upstreamID),
		UpstreamModel:   rec.upstreamModel,
		State:           rec.state,
		SettlementState: rec.settlementState,
		Counts: contract.BatchJobCounts{
			Expected:  httpkit.Nullable(rec.expectedResults),
			Settled:   rec.settledResults,
			Uncertain: rec.uncertainResults,
			Succeeded: rec.succeededCount,
			Errored:   rec.erroredCount,
			Cancelled: rec.cancelledCount,
			Expired:   rec.expiredCount,
		},
		LastErrorClass:   httpkit.Nullable(rec.lastErrorClass),
		InputFileId:      httpkit.Nullable(rec.inputFileID),
		OutputFileId:     httpkit.Nullable(rec.outputFileID),
		ErrorFileId:      httpkit.Nullable(rec.errorFileID),
		ParentJobId:      httpkit.Nullable(rec.parentJobID),
		RetryJobIds:      &retries,
		GuardrailSummary: guardSummary,
		Cancellable:      isCancellable(rec.state, rec.upstreamID),
		Retryable:        isRetryable(rec),
		ExpiresAt:        httpkit.Nullable(rec.expiresAt),
		CloseAfter:       rec.closeAfter,
		ClosedAt:         httpkit.Nullable(rec.closedAt),
		CreatedAt:        rec.createdAt,
		UpdatedAt:        rec.updatedAt,
	}
}
