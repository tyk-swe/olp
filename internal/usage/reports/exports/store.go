package exports

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/domain/ids"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/usage/reports"
)

const (
	MaxExportRows = 50000

	DefaultMaxActivePerPrincipal    = 3
	DefaultMaxActivePerInstallation = 10
	DefaultArtifactTTL              = 24 * time.Hour
)

var ErrExportStateChanged = errors.New("export job state changed")

type Status string

const (
	StatusQueued    Status = "queued"
	StatusRunning   Status = "running"
	StatusCompleted Status = "completed"
	StatusFailed    Status = "failed"
	StatusCancelled Status = "cancelled"
	StatusExpired   Status = "expired"
)

func (s Status) Terminal() bool {
	switch s {
	case StatusCompleted, StatusFailed, StatusCancelled, StatusExpired:
		return true
	default:
		return false
	}
}

// AttributionFilterSnapshot is the JSON-persisted form of reports.AttributionFilter.
type AttributionFilterSnapshot struct {
	Key   string  `json:"key"`
	Value *string `json:"value,omitempty"`
}

// FilterSnapshot is the JSON-persisted snapshot of reports.RequestFilters.
type FilterSnapshot struct {
	Route            *string                     `json:"route,omitempty"`
	ProviderID       *string                     `json:"provider_id,omitempty"`
	Model            *string                     `json:"model,omitempty"`
	APIKeyID         *string                     `json:"api_key_id,omitempty"`
	Operation        *string                     `json:"operation,omitempty"`
	StatusCode       *int                        `json:"status_code,omitempty"`
	StatusClass      *string                     `json:"status_class,omitempty"`
	CacheResult      *string                     `json:"cache_result,omitempty"`
	TraceID          *string                     `json:"trace_id,omitempty"`
	RequestID        *string                     `json:"request_id,omitempty"`
	ErrorClass       *string                     `json:"error_class,omitempty"`
	AttributionKey   *string                     `json:"attribution_key,omitempty"`
	AttributionValue *string                     `json:"attribution_value,omitempty"`
	Attributions     []AttributionFilterSnapshot `json:"attributions,omitempty"`
	AttributionMatch string                      `json:"attribution_match,omitempty"`
	SessionID        *string                     `json:"session_id,omitempty"`
	StartedAfter     *time.Time                  `json:"started_after,omitempty"`
	StartedBefore    *time.Time                  `json:"started_before,omitempty"`
	HasFeedback      *bool                       `json:"has_feedback,omitempty"`
	FeedbackMin      *float64                    `json:"feedback_min,omitempty"`
	FeedbackMax      *float64                    `json:"feedback_max,omitempty"`
	Search           *string                     `json:"search,omitempty"`
	HasPayload       *bool                       `json:"has_payload,omitempty"`
	GuardrailID      *string                     `json:"guardrail_id,omitempty"`
	GuardrailOutcome *string                     `json:"guardrail_outcome,omitempty"`
	ProjectID        *string                     `json:"project_id,omitempty"`
}

func SnapshotFromFilters(f reports.RequestFilters) FilterSnapshot {
	snap := FilterSnapshot{
		Route:            f.Route,
		ProviderID:       f.ProviderID,
		Model:            f.Model,
		APIKeyID:         f.APIKey,
		Operation:        f.Operation,
		StatusCode:       f.StatusCode,
		StatusClass:      f.StatusClass,
		CacheResult:      f.CacheResult,
		RequestID:        f.RequestID,
		ErrorClass:       f.ErrorClass,
		AttributionKey:   f.AttributionKey,
		AttributionValue: f.AttributionValue,
		AttributionMatch: f.AttributionMatch,
		SessionID:        f.SessionID,
		StartedAfter:     f.StartedAfter,
		StartedBefore:    f.StartedBefore,
		HasFeedback:      f.HasFeedback,
		FeedbackMin:      f.FeedbackMin,
		FeedbackMax:      f.FeedbackMax,
		Search:           f.Search,
		HasPayload:       f.HasPayload,
		GuardrailID:      f.GuardrailID,
		GuardrailOutcome: f.GuardrailOutcome,
		ProjectID:        f.ProjectID,
	}
	if len(f.TraceID) > 0 {
		encoded := hex.EncodeToString(f.TraceID)
		snap.TraceID = &encoded
	}
	if len(f.Attributions) > 0 {
		snap.Attributions = make([]AttributionFilterSnapshot, len(f.Attributions))
		for i, a := range f.Attributions {
			snap.Attributions[i] = AttributionFilterSnapshot{Key: a.Key, Value: a.Value}
		}
	}
	return snap
}

func (s FilterSnapshot) ToRequestFilters(scope reports.ProjectScope) (reports.RequestFilters, error) {
	f := reports.RequestFilters{
		Route:            s.Route,
		ProviderID:       s.ProviderID,
		Model:            s.Model,
		APIKey:           s.APIKeyID,
		Operation:        s.Operation,
		StatusCode:       s.StatusCode,
		StatusClass:      s.StatusClass,
		CacheResult:      s.CacheResult,
		RequestID:        s.RequestID,
		ErrorClass:       s.ErrorClass,
		AttributionKey:   s.AttributionKey,
		AttributionValue: s.AttributionValue,
		AttributionMatch: s.AttributionMatch,
		SessionID:        s.SessionID,
		StartedAfter:     s.StartedAfter,
		StartedBefore:    s.StartedBefore,
		HasFeedback:      s.HasFeedback,
		FeedbackMin:      s.FeedbackMin,
		FeedbackMax:      s.FeedbackMax,
		Search:           s.Search,
		HasPayload:       s.HasPayload,
		GuardrailID:      s.GuardrailID,
		GuardrailOutcome: s.GuardrailOutcome,
		ProjectID:        s.ProjectID,
		Projects:         scope,
	}
	if s.TraceID != nil && *s.TraceID != "" {
		decoded, err := hex.DecodeString(*s.TraceID)
		if err != nil {
			return reports.RequestFilters{}, fmt.Errorf("decode trace_id snapshot: %w", err)
		}
		f.TraceID = decoded
	}
	if len(s.Attributions) > 0 {
		f.Attributions = make([]reports.AttributionFilter, len(s.Attributions))
		for i, a := range s.Attributions {
			f.Attributions[i] = reports.AttributionFilter{Key: a.Key, Value: a.Value}
		}
	}
	return f, nil
}

// Job is the persisted state of an asynchronous request log export job.
type Job struct {
	ID                  string               `json:"id"`
	PrincipalKey        string               `json:"-"`
	CreatedByUserID     *string              `json:"created_by_user_id,omitempty"`
	CreatedByTokenID    *string              `json:"created_by_token_id,omitempty"`
	AllProjects         bool                 `json:"-"`
	ProjectIDs          []string             `json:"-"`
	CanReadPayloads     bool                 `json:"-"`
	Format              reports.ExportFormat `json:"format"`
	JSONLFormat         *reports.JSONLFormat `json:"jsonl_format,omitempty"`
	Filters             FilterSnapshot       `json:"filters"`
	RequestedFields     []string             `json:"requested_fields,omitempty"`
	EffectiveFields     []string             `json:"effective_fields"`
	Status              Status               `json:"status"`
	RowCount            int64                `json:"row_count"`
	MaxRows             int                  `json:"max_rows"`
	CancelRequested     bool                 `json:"cancel_requested"`
	ArtifactStorage     *string              `json:"-"`
	ArtifactRef         *string              `json:"-"`
	ArtifactContentType *string              `json:"artifact_content_type,omitempty"`
	ArtifactFilename    *string              `json:"artifact_filename,omitempty"`
	ArtifactBytes       *int64               `json:"artifact_bytes,omitempty"`
	ArtifactSHA256      *string              `json:"artifact_sha256,omitempty"`
	ErrorCode           *string              `json:"error_code,omitempty"`
	ErrorMessage        *string              `json:"error_message,omitempty"`
	StartedAt           *time.Time           `json:"started_at,omitempty"`
	CompletedAt         *time.Time           `json:"completed_at,omitempty"`
	ExpiresAt           *time.Time           `json:"expires_at,omitempty"`
	CreatedAt           time.Time            `json:"created_at"`
	UpdatedAt           time.Time            `json:"updated_at"`
}

// PrincipalKey returns the stable ownership key for a management principal.
func PrincipalKey(p authz.Principal) string {
	if p.Kind == "machine" {
		if p.ID != "" {
			return "token:" + p.ID
		}
		return "token:" + p.Token
	}
	return "user:" + p.ID
}

type CreateParams struct {
	Principal       authz.Principal
	CanReadPayloads bool
	Format          reports.ExportFormat
	JSONLFormat     *reports.JSONLFormat
	Filters         FilterSnapshot
	RequestedFields []string
	EffectiveFields []string
	MaxRows         int
}

type Store struct {
	Pool                     *pgxpool.Pool
	MaxActivePerPrincipal    int
	MaxActivePerInstallation int
}

func NewStore(pool *pgxpool.Pool) *Store {
	return &Store{
		Pool:                     pool,
		MaxActivePerPrincipal:    DefaultMaxActivePerPrincipal,
		MaxActivePerInstallation: DefaultMaxActivePerInstallation,
	}
}

func (s *Store) maxPerPrincipal() int {
	if s.MaxActivePerPrincipal > 0 {
		return s.MaxActivePerPrincipal
	}
	return DefaultMaxActivePerPrincipal
}

func (s *Store) maxPerInstallation() int {
	if s.MaxActivePerInstallation > 0 {
		return s.MaxActivePerInstallation
	}
	return DefaultMaxActivePerInstallation
}

const jobSelectColumns = `
	id::text, principal_key, created_by_user_id::text, created_by_token_id::text,
	all_projects, COALESCE(project_ids::text[], '{}'), can_read_payloads,
	format, jsonl_format, filters, requested_fields, effective_fields,
	status, row_count, max_rows, cancel_requested,
	artifact_storage, artifact_ref, artifact_content_type, artifact_filename, artifact_bytes, artifact_sha256,
	error_code, error_message, started_at, completed_at, expires_at, created_at, updated_at`

func scanJob(row pgx.Row) (Job, error) {
	var j Job
	var formatStr string
	var jsonlFormatStr *string
	var filtersRaw []byte
	var statusStr string
	err := row.Scan(
		&j.ID, &j.PrincipalKey, &j.CreatedByUserID, &j.CreatedByTokenID,
		&j.AllProjects, &j.ProjectIDs, &j.CanReadPayloads,
		&formatStr, &jsonlFormatStr, &filtersRaw, &j.RequestedFields, &j.EffectiveFields,
		&statusStr, &j.RowCount, &j.MaxRows, &j.CancelRequested,
		&j.ArtifactStorage, &j.ArtifactRef, &j.ArtifactContentType, &j.ArtifactFilename, &j.ArtifactBytes, &j.ArtifactSHA256,
		&j.ErrorCode, &j.ErrorMessage, &j.StartedAt, &j.CompletedAt, &j.ExpiresAt, &j.CreatedAt, &j.UpdatedAt,
	)
	if err != nil {
		return Job{}, err
	}
	j.Format = reports.ExportFormat(formatStr)
	if jsonlFormatStr != nil {
		jf := reports.JSONLFormat(*jsonlFormatStr)
		j.JSONLFormat = &jf
	}
	j.Status = Status(statusStr)
	if len(filtersRaw) > 0 {
		if err := json.Unmarshal(filtersRaw, &j.Filters); err != nil {
			return Job{}, fmt.Errorf("unmarshal export job filters: %w", err)
		}
	}
	if j.EffectiveFields == nil {
		j.EffectiveFields = []string{}
	}
	if j.ProjectIDs == nil {
		j.ProjectIDs = []string{}
	}
	j.CreatedAt = j.CreatedAt.UTC()
	j.UpdatedAt = j.UpdatedAt.UTC()
	if j.StartedAt != nil {
		t := j.StartedAt.UTC()
		j.StartedAt = &t
	}
	if j.CompletedAt != nil {
		t := j.CompletedAt.UTC()
		j.CompletedAt = &t
	}
	if j.ExpiresAt != nil {
		t := j.ExpiresAt.UTC()
		j.ExpiresAt = &t
	}
	return j, nil
}

func (s *Store) Create(ctx context.Context, params CreateParams) (Job, error) {
	maxRows := params.MaxRows
	if maxRows <= 0 || maxRows > MaxExportRows {
		maxRows = MaxExportRows
	}
	filtersJSON, err := json.Marshal(params.Filters)
	if err != nil {
		return Job{}, fmt.Errorf("marshal export filters: %w", err)
	}
	pKey := PrincipalKey(params.Principal)
	var userID, tokenID *string
	switch params.Principal.Kind {
	case "machine":
		if params.Principal.ID == "" {
			return Job{}, problem.Forbidden()
		}
		id := params.Principal.ID
		tokenID = &id
	case "user":
		if params.Principal.ID == "" {
			return Job{}, problem.Forbidden()
		}
		id := params.Principal.ID
		userID = &id
	default:
		return Job{}, problem.Forbidden()
	}
	projectIDs := params.Principal.ProjectIDs()
	if projectIDs == nil {
		projectIDs = []string{}
	}
	var jsonlFormat *string
	if params.JSONLFormat != nil {
		v := string(*params.JSONLFormat)
		jsonlFormat = &v
	}

	tx, err := s.Pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return Job{}, err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()

	// Serialize concurrency cap checks with a transaction-scoped advisory lock.
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext('olp.request_export_jobs.create'))`); err != nil {
		return Job{}, err
	}
	var principalActive, totalActive int
	if err := tx.QueryRow(
		ctx,
		`SELECT
			COUNT(*) FILTER (WHERE principal_key = $1),
			COUNT(*)
		 FROM olp.request_export_jobs
		 WHERE status IN ('queued', 'running')`,
		pKey,
	).Scan(&principalActive, &totalActive); err != nil {
		return Job{}, err
	}
	if principalActive >= s.maxPerPrincipal() {
		return Job{}, problem.Fail(http.StatusTooManyRequests, "too_many_exports", "You already have the maximum number of active export jobs. Wait for an existing export to finish or cancel it.")
	}
	if totalActive >= s.maxPerInstallation() {
		return Job{}, problem.Fail(http.StatusTooManyRequests, "too_many_exports", "The installation has reached the maximum number of concurrent export jobs. Try again shortly.")
	}

	jobID := ids.New()
	job, err := scanJob(tx.QueryRow(
		ctx,
		`INSERT INTO olp.request_export_jobs (
			id, principal_key, created_by_user_id, created_by_token_id,
			all_projects, project_ids, can_read_payloads,
			format, jsonl_format, filters, requested_fields, effective_fields,
			status, row_count, max_rows
		) VALUES (
			$1::uuid, $2, $3::uuid, $4::uuid,
			$5, $6::uuid[], $7,
			$8, $9, $10::jsonb, $11::text[], $12::text[],
			'queued', 0, $13
		) RETURNING `+jobSelectColumns,
		jobID, pKey, userID, tokenID,
		params.Principal.AllProjects, projectIDs, params.CanReadPayloads,
		string(params.Format), jsonlFormat, filtersJSON, params.RequestedFields, params.EffectiveFields,
		maxRows,
	))
	if err != nil {
		return Job{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return Job{}, err
	}
	return job, nil
}

func (s *Store) List(ctx context.Context, principalKey string, limit int) ([]Job, error) {
	if limit <= 0 || limit > 100 {
		limit = 50
	}
	rows, err := s.Pool.Query(
		ctx,
		`SELECT `+jobSelectColumns+`
		 FROM olp.request_export_jobs
		 WHERE principal_key = $1
		 ORDER BY created_at DESC, id DESC
		 LIMIT $2`,
		principalKey, limit,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []Job{}
	for rows.Next() {
		job, err := scanJob(rows)
		if err != nil {
			return nil, err
		}
		items = append(items, job)
	}
	return items, rows.Err()
}

func (s *Store) Get(ctx context.Context, id, principalKey string) (Job, error) {
	job, err := scanJob(s.Pool.QueryRow(
		ctx,
		`SELECT `+jobSelectColumns+`
		 FROM olp.request_export_jobs
		 WHERE id = $1::uuid AND principal_key = $2`,
		id, principalKey,
	))
	if errors.Is(err, pgx.ErrNoRows) {
		return Job{}, problem.Fail(http.StatusNotFound, "not_found", "The export job does not exist.")
	}
	return job, err
}

func (s *Store) RequestCancel(ctx context.Context, id, principalKey string) (Job, error) {
	job, err := scanJob(s.Pool.QueryRow(
		ctx,
		`UPDATE olp.request_export_jobs
		 SET cancel_requested = true,
		     status = CASE WHEN status = 'queued' THEN 'cancelled' ELSE status END,
		     completed_at = CASE WHEN status = 'queued' THEN now() ELSE completed_at END,
		     updated_at = now()
		 WHERE id = $1::uuid AND principal_key = $2 AND status IN ('queued', 'running')
		 RETURNING `+jobSelectColumns,
		id, principalKey,
	))
	if errors.Is(err, pgx.ErrNoRows) {
		existing, getErr := s.Get(ctx, id, principalKey)
		if getErr != nil {
			return Job{}, getErr
		}
		return Job{}, problem.Fail(http.StatusConflict, "invalid_state", fmt.Sprintf("Cannot cancel an export job with status %s.", existing.Status))
	}
	return job, err
}

// Delete removes a non-running job and its PostgreSQL artifact in a single
// transaction, returning the deleted job metadata.
func (s *Store) Delete(ctx context.Context, id, principalKey string) (Job, error) {
	job, err := scanJob(s.Pool.QueryRow(
		ctx,
		`WITH removed_job AS (
			DELETE FROM olp.request_export_jobs
			WHERE id = $1::uuid AND principal_key = $2 AND status <> 'running'
			RETURNING *
		), removed_artifact AS (
			DELETE FROM olp.request_export_artifacts a
			USING removed_job j
			WHERE a.ref = j.artifact_ref
		)
		SELECT `+jobSelectColumns+` FROM removed_job`,
		id, principalKey,
	))
	if errors.Is(err, pgx.ErrNoRows) {
		existing, getErr := s.Get(ctx, id, principalKey)
		if getErr != nil {
			return Job{}, getErr
		}
		return Job{}, problem.Fail(http.StatusConflict, "invalid_state", fmt.Sprintf("Cancel the %s export job before deleting it.", existing.Status))
	}
	return job, err
}

// RecoverStale marks running jobs whose progress lease has expired as terminal
// so crashed workers cannot hold concurrency slots indefinitely.
func (s *Store) RecoverStale(ctx context.Context, staleAfter time.Duration) (int64, error) {
	tag, err := s.Pool.Exec(
		ctx,
		`UPDATE olp.request_export_jobs
		 SET status = CASE WHEN cancel_requested THEN 'cancelled' ELSE 'failed' END,
		     error_code = CASE WHEN cancel_requested THEN NULL ELSE 'export_interrupted' END,
		     error_message = CASE WHEN cancel_requested THEN NULL ELSE 'The export worker stopped before this job finished.' END,
		     completed_at = now(),
		     updated_at = now()
		 WHERE status = 'running'
		   AND updated_at < now() - make_interval(secs => $1)`,
		staleAfter.Seconds(),
	)
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}

func (s *Store) ClaimNext(ctx context.Context) (Job, bool, error) {
	job, err := scanJob(s.Pool.QueryRow(
		ctx,
		`WITH next_job AS (
			SELECT id AS next_id
			FROM olp.request_export_jobs
			WHERE status = 'queued' AND NOT cancel_requested
			ORDER BY created_at ASC, id ASC
			FOR UPDATE SKIP LOCKED
			LIMIT 1
		)
		UPDATE olp.request_export_jobs j
		SET status = 'running',
		    started_at = now(),
		    updated_at = now()
		FROM next_job
		WHERE j.id = next_job.next_id
		RETURNING `+jobSelectColumns,
	))
	if errors.Is(err, pgx.ErrNoRows) {
		return Job{}, false, nil
	}
	if err != nil {
		return Job{}, false, err
	}
	return job, true, nil
}

func (s *Store) UpdateProgress(ctx context.Context, id string, rowCount int64, effectiveFields []string) error {
	_, err := s.Pool.Exec(
		ctx,
		`UPDATE olp.request_export_jobs
		 SET row_count = $2,
		     effective_fields = COALESCE($3::text[], effective_fields),
		     updated_at = now()
		 WHERE id = $1::uuid AND status = 'running'`,
		id, rowCount, effectiveFields,
	)
	return err
}

func (s *Store) IsCancelRequested(ctx context.Context, id string) (bool, error) {
	var cancelled bool
	err := s.Pool.QueryRow(
		ctx,
		`SELECT cancel_requested FROM olp.request_export_jobs WHERE id = $1::uuid`,
		id,
	).Scan(&cancelled)
	if errors.Is(err, pgx.ErrNoRows) {
		return true, nil
	}
	return cancelled, err
}

func (s *Store) MarkCompleted(ctx context.Context, id string, rowCount int64, effectiveFields []string, artifact StoredArtifact, expiresAt time.Time) error {
	tag, err := s.Pool.Exec(
		ctx,
		`UPDATE olp.request_export_jobs
		 SET status = 'completed',
		     row_count = $2,
		     effective_fields = $3::text[],
		     artifact_storage = $4,
		     artifact_ref = $5,
		     artifact_content_type = $6,
		     artifact_filename = $7,
		     artifact_bytes = $8,
		     artifact_sha256 = $9,
		     error_code = NULL,
		     error_message = NULL,
		     completed_at = now(),
		     expires_at = $10,
		     updated_at = now()
		 WHERE id = $1::uuid AND status = 'running' AND NOT cancel_requested`,
		id, rowCount, effectiveFields,
		artifact.Storage, artifact.Ref, artifact.ContentType, artifact.Filename, artifact.ContentLength, artifact.SHA256,
		expiresAt.UTC(),
	)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrExportStateChanged
	}
	return nil
}

func (s *Store) MarkCancelled(ctx context.Context, id string, rowCount int64) error {
	_, err := s.Pool.Exec(
		ctx,
		`UPDATE olp.request_export_jobs
		 SET status = 'cancelled',
		     row_count = $2,
		     artifact_storage = NULL,
		     artifact_ref = NULL,
		     artifact_bytes = NULL,
		     artifact_sha256 = NULL,
		     completed_at = now(),
		     updated_at = now()
		 WHERE id = $1::uuid AND status = 'running'`,
		id, rowCount,
	)
	return err
}

func (s *Store) MarkFailed(ctx context.Context, id string, rowCount int64, code, message string) error {
	_, err := s.Pool.Exec(
		ctx,
		`UPDATE olp.request_export_jobs
		 SET status = CASE WHEN cancel_requested THEN 'cancelled' ELSE 'failed' END,
		     row_count = $2,
		     error_code = CASE WHEN cancel_requested THEN NULL ELSE $3 END,
		     error_message = CASE WHEN cancel_requested THEN NULL ELSE $4 END,
		     completed_at = now(),
		     updated_at = now()
		 WHERE id = $1::uuid AND status = 'running'`,
		id, rowCount, code, message,
	)
	return err
}

type ExpiredJob struct {
	ID              string
	ArtifactStorage *string
	ArtifactRef     *string
}

func (s *Store) ListExpired(ctx context.Context, now time.Time, limit int) ([]ExpiredJob, error) {
	if limit <= 0 {
		limit = 200
	}
	rows, err := s.Pool.Query(
		ctx,
		`SELECT id::text, artifact_storage, artifact_ref
		 FROM olp.request_export_jobs
		 WHERE status = 'completed' AND expires_at IS NOT NULL AND expires_at <= $1
		 ORDER BY expires_at ASC
		 LIMIT $2`,
		now.UTC(), limit,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var items []ExpiredJob
	for rows.Next() {
		var item ExpiredJob
		if err := rows.Scan(&item.ID, &item.ArtifactStorage, &item.ArtifactRef); err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	return items, rows.Err()
}

func (s *Store) MarkExpired(ctx context.Context, id string) error {
	_, err := s.Pool.Exec(
		ctx,
		`UPDATE olp.request_export_jobs
		 SET status = 'expired',
		     artifact_storage = NULL,
		     artifact_ref = NULL,
		     updated_at = now()
		 WHERE id = $1::uuid AND status = 'completed'`,
		id,
	)
	return err
}
