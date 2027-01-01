package logs

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/tyk-swe/olp/internal/agents/runs"
	"github.com/tyk-swe/olp/internal/export/capture"
	keyauthority "github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/limits/admission"
	"github.com/tyk-swe/olp/internal/platform/secrets"
	"github.com/tyk-swe/olp/internal/usage"
	"github.com/tyk-swe/olp/internal/usage/ingest"
)

// Store holds the backing dependencies for external log ingestion.
type Store struct {
	Pool              *pgxpool.Pool
	Limiter           *admission.Limiter
	Auth              *secrets.AuthKey
	Log               *slog.Logger
	Capture           *capture.Manager
	RuntimeGeneration func() string
}

type resolvedProvider struct {
	ID               string
	ActiveRevisionID string
}

type spanAttributes struct {
	InputTokens  *int64 `json:"gen_ai.usage.input_tokens,omitempty"`
	OutputTokens *int64 `json:"gen_ai.usage.output_tokens,omitempty"`
	HTTPStatus   *int64 `json:"http.response.status_code,omitempty"`
}

type spanRecord struct {
	TraceID    string         `json:"trace_id"`
	SpanID     string         `json:"span_id"`
	ParentID   string         `json:"parent_id"`
	StartNanos uint64         `json:"started_nanos"`
	EndNanos   uint64         `json:"ended_nanos"`
	Category   string         `json:"category"`
	Status     int32          `json:"status"`
	Attributes spanAttributes `json:"attributes"`
}

type buildEntry func() (usage.Event, *spanRecord)

type logStore interface {
	reserve(context.Context, keyauthority.Authority) ([]*admission.Lease, error)
	record(ctx context.Context, authority keyauthority.Authority, key, requestID string, build buildEntry) (logResult, error)
	resolveProvider(ctx context.Context, projectID, provider string) (resolvedProvider, error)
	captureManager() *capture.Manager
	runtimeGenerationID() string
}

func (s *Store) reserve(ctx context.Context, authority keyauthority.Authority) ([]*admission.Lease, error) {
	limit := int64(60)
	hash := sha256.Sum256([]byte(authority.ID))
	logLease, err := s.Limiter.Reserve(ctx, rateRequest("lg_"+hex.EncodeToString(hash[:16]), &limit, nil))
	if err != nil {
		return nil, err
	}
	applicable := authority.LimitsFor("")
	keyLease, err := s.reserveRate(ctx, rateRequest(applicable.Rate(keyauthority.Key)))
	if err != nil {
		_ = logLease.Refund(ctx)
		return nil, err
	}
	groupLease, err := s.reserveRate(ctx, rateRequest(applicable.Rate(keyauthority.Group)))
	if err != nil {
		_ = keyLease.Refund(ctx)
		_ = logLease.Refund(ctx)
		return nil, err
	}
	return []*admission.Lease{logLease, keyLease, groupLease}, nil
}

func (s *Store) reserveRate(ctx context.Context, req admission.Request) (*admission.Lease, error) {
	if !req.Rate.Limited() {
		return nil, nil
	}
	return s.Limiter.Reserve(ctx, req)
}

func rateRequest(lookup string, requests, concurrency *int64) admission.Request {
	return admission.Request{
		Lookup:   lookup,
		LeaseTTL: time.Minute,
		Rate:     admission.RateLimits{RequestsPerMinute: requests, MaxConcurrency: concurrency},
	}
}

func releaseLeases(ctx context.Context, leases []*admission.Lease) {
	for _, lease := range leases {
		_ = lease.Settle(ctx, nil)
	}
}

const claimIdempotencySQL = `INSERT INTO olp.external_log_idempotency (project_id, idempotency_key, request_id)
VALUES ($1::uuid, $2, $3::uuid)
ON CONFLICT (project_id, idempotency_key) DO NOTHING
RETURNING request_id::text`

const readIdempotencySQL = `SELECT request_id::text
FROM olp.external_log_idempotency
WHERE project_id = $1::uuid AND idempotency_key = $2`

// The claim, trace span and accounting receipt share one commit. In particular,
// a queued in-memory delivery cannot be the basis for acknowledging a retry.
func (s *Store) record(ctx context.Context, authority keyauthority.Authority, key, requestID string, build buildEntry) (logResult, error) {
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return logResult{}, err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if key != "" {
		var claimed string
		err := tx.QueryRow(ctx, claimIdempotencySQL, *authority.ProjectID, key, requestID).Scan(&claimed)
		if errors.Is(err, pgx.ErrNoRows) {
			if err := tx.QueryRow(ctx, readIdempotencySQL, *authority.ProjectID, key).Scan(&claimed); err != nil {
				return logResult{}, err
			}
			return logResult{RequestID: claimed, Status: "deduplicated"}, nil
		}
		if err != nil {
			return logResult{}, err
		}
	}
	event, span := build()
	accepted, err := usage.NewAccountingEvent(&event)
	if err != nil {
		return logResult{}, err
	}
	if span != nil {
		if err := s.insertExternalSpan(ctx, tx, authority, *span); err != nil {
			return logResult{}, err
		}
	}
	persisted, err := ingest.PersistEventTx(ctx, tx, accepted)
	if err != nil {
		return logResult{}, err
	}
	if persisted.Outcome == ingest.PersistOutcomeRejectedOutsideReplayWindow {
		return logResult{}, errOutsideWindow
	}
	if err := tx.Commit(ctx); err != nil {
		return logResult{}, err
	}
	if err := s.Limiter.InstallSnapshots(ctx, persisted.CostSnapshots); err != nil {
		s.Log.Warn("external log cost snapshot application failed; reconciliation will repair it", "error", err)
	}
	return logResult{RequestID: requestID, Status: "accepted"}, nil
}

const resolveProviderSQL = `SELECT id::text, COALESCE(active_revision_id::text, '')
FROM olp.providers
WHERE (project_id = $1::uuid OR project_id IS NULL)
  AND state <> 'disabled'
  AND (
    id::text = $2
    OR lower(name) = lower($2)
    OR lower(kind) = lower($2)
    OR ($3 <> '' AND lower(kind) = $3)
  )
ORDER BY (project_id = $1::uuid) DESC NULLS LAST,
         (id::text = $2) DESC,
         (lower(name) = lower($2)) DESC,
         (lower(kind) = lower($2)) DESC,
         (state = 'active') DESC,
         created_at ASC
LIMIT 1`

func canonicalProviderKind(provider string) string {
	switch strings.ToLower(strings.TrimSpace(provider)) {
	case "openai", "openai-compatible", "openai_compatible":
		return "openai_compatible"
	case "anthropic", "claude":
		return "anthropic"
	case "google", "gemini", "vertex", "vertex-ai":
		return "gemini"
	case "bedrock", "aws-bedrock", "amazon-bedrock":
		return "bedrock"
	default:
		return ""
	}
}

func (s *Store) resolveProvider(ctx context.Context, projectID, provider string) (resolvedProvider, error) {
	if provider == "" {
		return resolvedProvider{}, nil
	}
	var resolved resolvedProvider
	err := s.Pool.QueryRow(ctx, resolveProviderSQL, projectID, provider, canonicalProviderKind(provider)).Scan(&resolved.ID, &resolved.ActiveRevisionID)
	if errors.Is(err, pgx.ErrNoRows) {
		return resolvedProvider{}, nil
	}
	if err != nil {
		return resolvedProvider{}, err
	}
	return resolved, nil
}

const insertExternalSpanSQL = `INSERT INTO olp.trace_spans
    (project_id, api_key_id, principal_digest, trace_id, span_id, parent_span_id, started_nanos, ended_nanos, category, status, attributes)
VALUES ($1::uuid, $2::uuid, $3, decode($4, 'hex'), decode($5, 'hex'), decode(NULLIF($6, ''), 'hex'), $7, $8, $9, $10, $11::jsonb)
ON CONFLICT (project_id, api_key_id, principal_digest, trace_id, span_id) DO NOTHING`

func (s *Store) insertExternalSpan(ctx context.Context, tx pgx.Tx, authority keyauthority.Authority, record spanRecord) error {
	attrs, err := json.Marshal(record.Attributes)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, insertExternalSpanSQL,
		*authority.ProjectID,
		authority.ID,
		runs.PrincipalDigest(s.Auth, authority),
		record.TraceID,
		record.SpanID,
		record.ParentID,
		record.StartNanos,
		record.EndNanos,
		record.Category,
		record.Status,
		string(attrs),
	)
	return err
}

func (s *Store) captureManager() *capture.Manager {
	return s.Capture
}

func (s *Store) runtimeGenerationID() string {
	if s.RuntimeGeneration != nil {
		if id := s.RuntimeGeneration(); id != "" {
			return id
		}
	}
	return ""
}
