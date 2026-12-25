package jobs

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/tyk-swe/olp/internal/media"
	"github.com/tyk-swe/olp/internal/platform/worker"
	"github.com/tyk-swe/olp/internal/routing"
)

type Querier interface {
	Exec(ctx context.Context, sql string, arguments ...any) (pgconn.CommandTag, error)
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
	Begin(ctx context.Context) (pgx.Tx, error)
}

type Store struct{ db Querier }

func NewStore(db Querier) *Store { return &Store{db: db} }

func (s *Store) Health() worker.Execer { return s.db }

// readPin keeps old releases usable without rewriting their authoritative
// JSON. Even the fallback sends only the named provider and route to Go.
func readPin(ctx context.Context, q Querier, generationID string, identity routing.ReleasePinIdentity) (routing.ReleasePin, error) {
	var raw []byte
	err := q.QueryRow(ctx, `SELECT json_build_object(
 'providers',json_build_object($2::text, COALESCE(p.document, r.snapshot->'providers'->$2::text)),
 'routes',json_build_object($3::text, COALESCE(t.document, r.snapshot->'routes'->$3::text)))
 FROM olp.runtime_releases r
 LEFT JOIN olp.runtime_media_entries p ON p.release_id=r.id AND p.kind='provider' AND p.entry_id=$2
 LEFT JOIN olp.runtime_media_entries t ON t.release_id=r.id AND t.kind='route' AND t.entry_id=$3
 WHERE r.id=$1`, generationID, identity.ProviderID, identity.RouteSlug).Scan(&raw)
	if err != nil {
		return routing.ReleasePin{}, storeError(err)
	}
	return routing.DecodeReleasePin(raw, identity)
}

type pinKey struct {
	generationID string
	providerID   string
	routeSlug    string
}

// readPins loads deduplicated historical release pins in a single query using
// the same runtime_media_entries join and snapshot JSON fallback as readPin.
func readPins(ctx context.Context, q Querier, keys []pinKey) (map[pinKey][]byte, error) {
	if len(keys) == 0 {
		return map[pinKey][]byte{}, nil
	}
	seen := make(map[pinKey]struct{}, len(keys))
	generationIDs := make([]string, 0, len(keys))
	providerIDs := make([]string, 0, len(keys))
	routeSlugs := make([]string, 0, len(keys))
	for _, key := range keys {
		if key.providerID == "" || key.routeSlug == "" {
			continue
		}
		if _, err := uuid.Parse(key.generationID); err != nil {
			continue
		}
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		generationIDs = append(generationIDs, key.generationID)
		providerIDs = append(providerIDs, key.providerID)
		routeSlugs = append(routeSlugs, key.routeSlug)
	}
	if len(generationIDs) == 0 {
		return map[pinKey][]byte{}, nil
	}
	rows, err := q.Query(ctx, `SELECT q.generation_id::text, q.provider_id, q.route_slug,
 json_build_object(
  'providers', json_build_object(q.provider_id, COALESCE(p.document, r.snapshot->'providers'->q.provider_id)),
  'routes', json_build_object(q.route_slug, COALESCE(t.document, r.snapshot->'routes'->q.route_slug)))
 FROM unnest($1::uuid[], $2::text[], $3::text[]) AS q(generation_id, provider_id, route_slug)
 JOIN olp.runtime_releases r ON r.id = q.generation_id
 LEFT JOIN olp.runtime_media_entries p ON p.release_id = r.id AND p.kind = 'provider' AND p.entry_id = q.provider_id
 LEFT JOIN olp.runtime_media_entries t ON t.release_id = r.id AND t.kind = 'route' AND t.entry_id = q.route_slug`,
		generationIDs, providerIDs, routeSlugs)
	if err != nil {
		return nil, storeError(err)
	}
	defer rows.Close()

	pins := make(map[pinKey][]byte, len(generationIDs))
	for rows.Next() {
		var key pinKey
		var raw []byte
		if err := rows.Scan(&key.generationID, &key.providerID, &key.routeSlug, &raw); err != nil {
			return nil, storeError(err)
		}
		pins[key] = raw
	}
	if err := rows.Err(); err != nil {
		return nil, storeError(err)
	}
	return pins, nil
}

const (
	pollGateSeconds = 5
	PollGate        = pollGateSeconds * time.Second
)

func callerCredential(job string) string {
	return `EXISTS (SELECT 1 FROM olp.provider_revisions revision
		WHERE revision.id = ` + job + `.provider_revision_id AND revision.configuration->>'credential_source' = 'caller')`
}

var columns = `j.id::text, j.upstream_job_id, j.api_key_id::text, k.project_id::text, j.provider_id::text,
	p.name, j.provider_model, j.route_slug, j.operation, j.surface, j.state, j.lifecycle_state,
	j.progress_percent::real, j.expires_at, j.error_class, j.completed_at, j.last_polled_at,
	j.reconciliation_error, j.deleted_at, j.runtime_generation_id::text, j.provider_revision_id::text,
	j.credential_version_id::text, j.slot_id::text, j.reconciliation_claim_id::text,
	j.reconciliation_attempts, j.next_reconciliation_at, j.last_reconciliation_at, j.etag::text,
	j.created_at, j.updated_at, j.strict_contract, ` + callerCredential("j")

func from(source string) string {
	return "SELECT " + columns + " FROM " + source +
		" j JOIN olp.providers p ON p.id = j.provider_id JOIN olp.api_keys k ON k.id = j.api_key_id"
}

func returning(mutation string) string {
	return "WITH changed AS (" + mutation + " RETURNING *) " + from("changed")
}

var selectJobs = from("olp.media_jobs")

var ownedCredential = "NOT " + callerCredential("media_jobs")

const claimSet = `reconciliation_claim_id = gen_random_uuid(),
	reconciliation_claimed_until = $1 + interval '2 minutes',
	last_reconciliation_at = $1,
	next_reconciliation_at = $1 + interval '2 minutes',
	reconciliation_attempts = reconciliation_attempts + 1,
	etag = gen_random_uuid()`

func scan(row pgx.Row) (Record, error) {
	var j Record
	err := row.Scan(&j.ID, &j.UpstreamJobID, &j.APIKeyID, &j.ProjectID, &j.ProviderID,
		&j.ProviderName, &j.UpstreamModel, &j.RouteSlug, &j.Operation, &j.Surface, &j.State, &j.Lifecycle,
		&j.ProgressPercent, &j.ExpiresAt, &j.ErrorClass, &j.CompletedAt, &j.LastPolledAt,
		&j.ReconciliationError, &j.DeletedAt, &j.RuntimeGenerationID, &j.ProviderRevisionID,
		&j.CredentialVersionID, &j.SlotID, &j.ReconciliationClaimID,
		&j.ReconciliationAttempts, &j.NextReconciliationAt, &j.LastReconciliationAt, &j.ETag,
		&j.CreatedAt, &j.UpdatedAt, &j.StrictContract, &j.CallerCredential)
	return j, err
}

func scanClaimed(row pgx.Row) (Claimed, error) {
	record, err := scan(row)
	if err != nil {
		return Claimed{}, err
	}
	if record.ReconciliationClaimID == nil {
		return Claimed{}, errors.New("claimed media job has no claim")
	}
	return Claimed{Record: record, claim: *record.ReconciliationClaimID}, nil
}

func storeError(err error) error {
	if errors.Is(err, pgx.ErrNoRows) {
		return errNotFound
	}
	return &Error{Kind: KindDatabase, Message: "media job store unavailable", Err: err}
}

func text[T ~string](value *T) *string {
	if value == nil {
		return nil
	}
	converted := string(*value)
	return &converted
}

func (s *Store) Get(ctx context.Context, id string) (Record, error) {
	record, err := scan(s.db.QueryRow(ctx, selectJobs+" WHERE j.id = $1", id))
	if err != nil {
		return Record{}, storeError(err)
	}
	return record, nil
}

const listFilter = ` WHERE ($1::uuid[] IS NULL OR k.project_id = ANY($1::uuid[]))
	AND ($2::text[] IS NULL OR j.route_slug = ANY($2::text[]))
	AND ($3::uuid IS NULL OR j.api_key_id = $3::uuid)
	AND ($4::uuid IS NULL OR j.provider_id = $4::uuid)
	AND ($5::text IS NULL OR j.operation = $5::text)
	AND ($6::text IS NULL OR j.surface = $6::text)
	AND ($7::text IS NULL OR j.state = $7::text)
	AND ($8::text IS NULL OR j.lifecycle_state = $8::text)
	AND ($9::timestamptz IS NULL OR j.created_at >= $9::timestamptz)
	AND ($10::timestamptz IS NULL OR j.created_at < $10::timestamptz)`

var (
	listAscending = selectJobs + listFilter +
		` AND ($11::timestamptz IS NULL OR (j.created_at, j.id) > ($11::timestamptz, $12::uuid))
		ORDER BY j.created_at, j.id LIMIT $13`
	listDescending = selectJobs + listFilter +
		` AND ($11::timestamptz IS NULL OR (j.created_at, j.id) < ($11::timestamptz, $12::uuid))
		ORDER BY j.created_at DESC, j.id DESC LIMIT $13`
)

func (s *Store) List(ctx context.Context, q Query) (Page, error) {
	sql := listDescending
	if q.Order == media.OrderAscending {
		sql = listAscending
	}
	var afterAt *time.Time
	var afterID *string
	if q.After != nil {
		afterAt, afterID = &q.After.CreatedAt, &q.After.ID
	}
	rows, err := s.db.Query(ctx, sql, q.Projects.param(), q.Routes.param(), q.APIKeyID, q.ProviderID,
		text(q.Operation), q.Surface, text(q.State), text(q.Lifecycle), q.CreatedAfter, q.CreatedBefore,
		afterAt, afterID, q.Limit+1)
	if err != nil {
		return Page{}, storeError(err)
	}
	records, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (Record, error) { return scan(row) })
	if err != nil {
		return Page{}, storeError(err)
	}
	if len(records) > q.Limit {
		return Page{Items: records[:q.Limit], More: true}, nil
	}
	return Page{Items: records}, nil
}

func (s *Store) Position(ctx context.Context, id *string, q Query) (*Position, error) {
	if id == nil {
		return nil, nil
	}
	var position Position
	err := s.db.QueryRow(ctx, `SELECT created_at, id::text FROM olp.media_jobs
		WHERE id = $1
		  AND ($2::uuid IS NULL OR api_key_id = $2::uuid)
		  AND ($3::text[] IS NULL OR route_slug = ANY($3::text[]))
		  AND ($4::text IS NULL OR operation = $4::text)
		  AND ($5::text IS NULL OR surface = $5::text)`,
		*id, q.APIKeyID, q.Routes.param(), text(q.Operation), q.Surface).Scan(&position.CreatedAt, &position.ID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, invalid("video cursor is invalid")
	}
	if err != nil {
		return nil, storeError(err)
	}
	return &position, nil
}

func (s *Store) MarkAmbiguous(ctx context.Context, id string, fence Fence, reason string) (Record, error) {
	return s.mark(ctx, id, fence, CreateAmbiguous, nil, reason, Creating, CreateAmbiguous)
}

func (s *Store) MarkCleanup(ctx context.Context, id string, fence Fence, upstream, reason string) (Record, error) {
	if strings.TrimSpace(upstream) == "" {
		return Record{}, invalid("upstream job ID cannot be empty")
	}
	return s.mark(ctx, id, fence, CleanupPending, &upstream, reason, Creating, CreateAmbiguous, CleanupPending)
}

func (s *Store) settled(ctx context.Context, id string, fence Fence, accept func(Record) bool) (Record, error) {
	current, err := s.Get(ctx, id)
	if err != nil {
		return Record{}, err
	}
	owned := fence.claim == nil || current.ReconciliationClaimID != nil && *current.ReconciliationClaimID == *fence.claim
	if owned && accept(current) {
		return current, nil
	}
	if fence.claim != nil {
		return Record{}, errClaimLost
	}
	return Record{}, errChanged
}

func (s *Store) BeginDeletion(ctx context.Context, id string, fence Fence) (Record, error) {
	record, err := scan(s.db.QueryRow(ctx, returning(`UPDATE olp.media_jobs SET lifecycle_state = 'delete_pending',
			reconciliation_error = NULL, next_reconciliation_at = now(), etag = gen_random_uuid()
		WHERE id = $1 AND lifecycle_state = 'active' AND ($2::uuid IS NULL OR reconciliation_claim_id = $2::uuid)`),
		id, fence.claim))
	if errors.Is(err, pgx.ErrNoRows) {
		return s.settled(ctx, id, fence, func(current Record) bool {
			return current.Lifecycle == DeletePending || current.Lifecycle == Deleted
		})
	}
	if err != nil {
		return Record{}, storeError(err)
	}
	return record, nil
}

func (s *Store) Refresh(ctx context.Context, id string, fence Fence, update Update) (Record, error) {
	record, err := scan(s.db.QueryRow(ctx, returning(`UPDATE olp.media_jobs SET
			state = $2::text,
			progress_percent = CASE
				WHEN $3::real IS NULL THEN progress_percent
				WHEN progress_percent IS NULL THEN $3::real::numeric
				ELSE GREATEST(progress_percent, $3::real::numeric)
			END,
			expires_at = COALESCE($4, expires_at),
			error_class = COALESCE($5, error_class),
			last_polled_at = $6,
			completed_at = CASE WHEN $2::text IN ('succeeded','failed','cancelled')
				THEN COALESCE(completed_at, $6) ELSE completed_at END,
			next_reconciliation_at = GREATEST(next_reconciliation_at, $6 + $7::int * interval '1 second'),
			etag = gen_random_uuid()
		WHERE id = $1 AND lifecycle_state = 'active'
		  AND ($8::uuid IS NULL OR reconciliation_claim_id = $8::uuid)
		  AND (last_polled_at IS NULL OR last_polled_at <= $6)
		  AND (state = 'queued' OR (state = 'running' AND $2::text <> 'queued') OR state = $2::text)`),
		id, string(update.state), update.progress, update.expires, update.failure, update.polled,
		pollGateSeconds, fence.claim))
	if errors.Is(err, pgx.ErrNoRows) {
		return s.settled(ctx, id, fence, func(current Record) bool {
			return fence.claim == nil || current.Lifecycle == Active
		})
	}
	if err != nil {
		return Record{}, storeError(err)
	}
	return record, nil
}

func (s *Store) Finalize(ctx context.Context, id string, fence Fence) (Record, error) {
	record, err := scan(s.db.QueryRow(ctx, returning(`UPDATE olp.media_jobs
		SET lifecycle_state = 'deleted', deleted_at = COALESCE(deleted_at, now()),
			reconciliation_error = NULL, etag = gen_random_uuid()
		WHERE id = $1 AND ($2::uuid IS NULL OR reconciliation_claim_id = $2::uuid)
		  AND lifecycle_state IN ('creating','create_ambiguous','create_cleanup_pending','delete_pending')`),
		id, fence.claim))
	if errors.Is(err, pgx.ErrNoRows) {
		return s.settled(ctx, id, fence, func(current Record) bool {
			return fence.claim == nil || current.Lifecycle == Deleted
		})
	}
	if err != nil {
		return Record{}, storeError(err)
	}
	return record, nil
}

func (s *Store) Claim(ctx context.Context, now time.Time, limit int) ([]Claimed, error) {
	rows, err := s.db.Query(ctx, `WITH candidates AS (
			SELECT id FROM olp.media_jobs
			WHERE lifecycle_state <> 'deleted'
			  AND `+ownedCredential+`
			  AND next_reconciliation_at <= $1
			  AND (reconciliation_claimed_until IS NULL OR reconciliation_claimed_until <= $1)
			  AND (
			    lifecycle_state IN ('creating','create_ambiguous','create_cleanup_pending','delete_pending')
			    OR (lifecycle_state = 'active'
			        AND upstream_job_id IS NOT NULL
			        AND (
			          (state IN ('queued','running')
			           AND (last_polled_at IS NULL OR last_polled_at <= $1 - $3::int * interval '1 second'))
			          OR expires_at <= $1
			          OR created_at <= $1 - interval '30 days')))
			ORDER BY CASE WHEN lifecycle_state = 'active' THEN 1 ELSE 0 END,
				next_reconciliation_at, created_at, id
			FOR UPDATE SKIP LOCKED
			LIMIT $2
		), claimed AS (
			UPDATE olp.media_jobs SET `+claimSet+`
			FROM candidates c WHERE media_jobs.id = c.id
			RETURNING media_jobs.*
		) `+from("claimed")+` ORDER BY j.created_at, j.id`,
		now, limit, pollGateSeconds)
	if err != nil {
		return nil, storeError(err)
	}
	claimed, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (Claimed, error) { return scanClaimed(row) })
	if err != nil {
		return nil, storeError(err)
	}
	return claimed, nil
}

func (s *Store) ClaimOne(ctx context.Context, id string, now time.Time) (Claimed, bool, error) {
	claimed, err := scanClaimed(s.db.QueryRow(ctx, returning(`UPDATE olp.media_jobs SET `+claimSet+`
		WHERE id = $2 AND lifecycle_state <> 'deleted'
		  AND (reconciliation_claimed_until IS NULL OR reconciliation_claimed_until <= $1)`), now, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return Claimed{}, false, nil
	}
	if err != nil {
		return Claimed{}, false, storeError(err)
	}
	return claimed, true, nil
}

func (s *Store) ClaimForDelete(ctx context.Context, id, expectedETag string, now time.Time) (Claimed, bool, error) {
	if _, err := uuid.Parse(expectedETag); err != nil {
		return Claimed{}, false, errChanged
	}
	claimed, err := scanClaimed(s.db.QueryRow(ctx, returning(`UPDATE olp.media_jobs SET
			lifecycle_state = CASE WHEN lifecycle_state = 'active' THEN 'delete_pending' ELSE lifecycle_state END,
			reconciliation_error = CASE WHEN lifecycle_state = 'active' THEN NULL ELSE reconciliation_error END,
			`+claimSet+`
		WHERE id = $2
		  AND etag = $3::uuid
		  AND lifecycle_state NOT IN ('creating', 'deleted')
		  AND `+ownedCredential+`
		  AND (reconciliation_claimed_until IS NULL OR reconciliation_claimed_until <= $1)`),
		now, id, expectedETag))
	if err == nil {
		return claimed, true, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return Claimed{}, false, storeError(err)
	}
	current, err := s.Get(ctx, id)
	if err != nil {
		return Claimed{}, false, err
	}
	if current.ETag != expectedETag {
		return Claimed{}, false, errChanged
	}
	switch {
	case current.Lifecycle == Deleted:
		return Claimed{Record: current}, false, nil
	case current.Lifecycle == Creating:
		return Claimed{}, false, busy("media job create is still in flight")
	case current.CallerCredential:
		return Claimed{}, false, errCallerCredential
	default:
		return Claimed{}, false, busy("media job is being reconciled by another worker")
	}
}

func (s *Store) Extend(ctx context.Context, job Claimed, until time.Time) (bool, error) {
	tag, err := s.db.Exec(ctx, `UPDATE olp.media_jobs SET
			reconciliation_claimed_until = GREATEST(reconciliation_claimed_until, $3),
			next_reconciliation_at = GREATEST(next_reconciliation_at, $3),
			etag = gen_random_uuid()
		WHERE id = $1 AND reconciliation_claim_id = $2`, job.ID, job.claim, until)
	if err != nil {
		return false, storeError(err)
	}
	return tag.RowsAffected() == 1, nil
}

func (s *Store) Finish(ctx context.Context, job Claimed, next time.Time, failure *string) error {
	if failure != nil && (*failure == "" || len(*failure) > 120) {
		return invalid("reconciliation error class must contain 1-120 bytes")
	}
	tag, err := s.db.Exec(ctx, `UPDATE olp.media_jobs SET
			reconciliation_claim_id = NULL,
			reconciliation_claimed_until = NULL,
			next_reconciliation_at = $3,
			reconciliation_error = $4,
			reconciliation_attempts = CASE WHEN $4::text IS NULL THEN 0 ELSE reconciliation_attempts END,
			etag = gen_random_uuid()
		WHERE id = $1 AND reconciliation_claim_id = $2`, job.ID, job.claim, next, failure)
	if err != nil {
		return storeError(err)
	}
	if tag.RowsAffected() != 1 {
		return s.refusal(ctx, job.ID, Unfenced)
	}
	return nil
}

func (s *Store) Summary(ctx context.Context, now time.Time) (Summary, error) {
	var summary Summary
	err := s.db.QueryRow(ctx, `SELECT
			COUNT(*) FILTER (WHERE lifecycle_state NOT IN ('active','deleted'))::bigint,
			COUNT(*) FILTER (
				WHERE (lifecycle_state = 'creating' AND next_reconciliation_at < $1::timestamptz)
				   OR (lifecycle_state NOT IN ('creating','active','deleted')
				       AND next_reconciliation_at < $1::timestamptz - interval '1 minute')
				   OR (lifecycle_state = 'active'
				       AND state IN ('queued','running')
				       AND next_reconciliation_at < $1::timestamptz - interval '1 minute'
				       AND (last_polled_at IS NULL
				            OR last_polled_at <= $1::timestamptz - $2::int * interval '1 second')))::bigint,
			COUNT(*) FILTER (WHERE reconciliation_error IS NOT NULL)::bigint,
			MIN(created_at) FILTER (WHERE lifecycle_state NOT IN ('active','deleted'))
		FROM olp.media_jobs WHERE lifecycle_state <> 'deleted' AND `+ownedCredential,
		now, pollGateSeconds).Scan(&summary.Pending, &summary.Stale, &summary.Failed, &summary.OldestPendingAt)
	if err != nil {
		return Summary{}, storeError(err)
	}
	return summary, nil
}

type RouteInfo struct {
	ProjectID *string
	Fidelity  routing.RouteFidelity
}

func (s *Store) RouteAuthority(ctx context.Context, slug string) (*string, routing.RouteFidelity, error) {
	var project *string
	var fidelity []byte
	if err := s.db.QueryRow(ctx, `SELECT r.project_id::text, v.fidelity FROM olp.routes r
		JOIN olp.route_revisions v ON v.id = r.latest_revision_id WHERE r.slug = $1`, slug).Scan(&project, &fidelity); err != nil {
		return nil, routing.RouteFidelity{}, storeError(err)
	}
	current, err := routing.DecodeFidelity(fidelity)
	if err != nil {
		return nil, routing.RouteFidelity{}, err
	}
	return project, current, nil
}

func (s *Store) RouteAuthorities(ctx context.Context, slugs []string) (map[string]RouteInfo, error) {
	if len(slugs) == 0 {
		return map[string]RouteInfo{}, nil
	}
	seen := make(map[string]struct{}, len(slugs))
	unique := make([]string, 0, len(slugs))
	for _, slug := range slugs {
		if slug == "" {
			continue
		}
		if _, ok := seen[slug]; ok {
			continue
		}
		seen[slug] = struct{}{}
		unique = append(unique, slug)
	}
	if len(unique) == 0 {
		return map[string]RouteInfo{}, nil
	}
	rows, err := s.db.Query(ctx, `SELECT r.slug, r.project_id::text, v.fidelity FROM olp.routes r
		JOIN olp.route_revisions v ON v.id = r.latest_revision_id WHERE r.slug = ANY($1::text[])`, unique)
	if err != nil {
		return nil, storeError(err)
	}
	defer rows.Close()

	authorities := make(map[string]RouteInfo, len(unique))
	for rows.Next() {
		var slug string
		var project *string
		var fidelity []byte
		if err := rows.Scan(&slug, &project, &fidelity); err != nil {
			return nil, storeError(err)
		}
		current, err := routing.DecodeFidelity(fidelity)
		if err != nil {
			return nil, err
		}
		authorities[slug] = RouteInfo{ProjectID: project, Fidelity: current}
	}
	if err := rows.Err(); err != nil {
		return nil, storeError(err)
	}
	return authorities, nil
}
