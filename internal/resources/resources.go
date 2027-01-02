package resources

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/tyk-swe/olp/internal/domain/retained"
	"github.com/tyk-swe/olp/internal/platform/database"
	"github.com/tyk-swe/olp/internal/platform/secrets"
	"github.com/tyk-swe/olp/internal/usage"
)

const (
	KindFile           = "file"
	KindBatch          = "batch"
	KindResponse       = "response"
	KindContinuation   = "continuation"
	KindStrictResponse = "strict_response"
	KindInteraction    = "interaction"
	KindStrictFile     = "strict_file"
	KindStrictBatch    = "strict_batch"
	KindAnthropicFile  = "anthropic_file"
	KindAnthropicBatch = "anthropic_batch"
	KindGeminiUpload   = "gemini_upload"
	KindGeminiFile     = "gemini_file"
	KindGeminiBatch    = "gemini_batch"
	KindCloudBatch     = "cloud_batch"
)

const StateDeleted = "deleted"

func ownsPendingUsage(kind string) bool {
	return kind == KindResponse || kind == KindStrictResponse || kind == KindInteraction
}

var (
	ErrNotFound         = errors.New("provider resource not found")
	ErrMetadataTooLarge = errors.New("provider resource metadata exceeds 16 KiB")
)

const metadataLimit = 16384

// MetadataFits reports whether metadata stays within the limit both as encoded
// and as jsonb renders it, with a space after each separator.
func MetadataFits(metadata []byte) bool {
	return len(metadata)+bytes.Count(metadata, []byte{','})+bytes.Count(metadata, []byte{':'}) <= metadataLimit
}

type Resource struct {
	RetainedAccounting *RetainedAccounting `json:"-"`
	ID                 string              `json:"id"`

	UUID               uuid.UUID       `json:"-"`
	Kind               string          `json:"kind"`
	APIKeyID           string          `json:"api_key_id"`
	RouteSlug          string          `json:"route_slug"`
	ProviderID         string          `json:"provider_id"`
	ProviderRevisionID string          `json:"provider_revision_id"`
	RouteRevisionID    string          `json:"route_revision_id"`
	TargetID           string          `json:"target_id,omitempty"`
	SlotID             string          `json:"slot_id"`
	CredentialID       *string         `json:"credential_id,omitempty"`
	UpstreamID         string          `json:"upstream_id"`
	State              string          `json:"state"`
	Metadata           json.RawMessage `json:"metadata"`
	ExpiresAt          *time.Time      `json:"expires_at,omitempty"`
	CreatedAt          time.Time       `json:"created_at"`
	UpdatedAt          time.Time       `json:"updated_at"`
	MutationVersion    int64           `json:"-"`
	ContractVersion    *string         `json:"contract_version,omitempty"`
	ParentID           *uuid.UUID      `json:"-"`
	SubmissionID       *string         `json:"-"`
}

func LocalID(kind string, id uuid.UUID) string {
	return kind + "_" + strings.ReplaceAll(id.String(), "-", "")
}

func ValidLocalID(kind, value string) bool {
	raw, ok := strings.CutPrefix(value, kind+"_")
	if !ok || len(raw) != 32 {
		return false
	}
	id, err := uuid.Parse(raw[:8] + "-" + raw[8:12] + "-" + raw[12:16] + "-" + raw[16:20] + "-" + raw[20:])
	return err == nil && LocalID(kind, id) == value
}

type Store struct {
	pool *pgxpool.Pool
}

func New(pool *pgxpool.Pool) *Store { return &Store{pool: pool} }

func (s *Store) Begin(ctx context.Context) (pgx.Tx, error) {
	return s.pool.Begin(ctx)
}

const columns = `id,kind,api_key_id,route_slug,provider_id,provider_revision_id,route_revision_id,slot_id,credential_id,upstream_id,state,metadata,expires_at,created_at,updated_at,contract_version,parent_id,submission_id,target_id,mutation_version`

func scan(row pgx.Row) (*Resource, error) {
	var r Resource
	var metadata []byte
	var targetID *string
	err := row.Scan(&r.UUID, &r.Kind, &r.APIKeyID, &r.RouteSlug, &r.ProviderID,
		&r.ProviderRevisionID, &r.RouteRevisionID, &r.SlotID, &r.CredentialID, &r.UpstreamID,
		&r.State, &metadata, &r.ExpiresAt, &r.CreatedAt, &r.UpdatedAt, &r.ContractVersion, &r.ParentID, &r.SubmissionID, &targetID, &r.MutationVersion)
	if err != nil {
		return nil, err
	}
	r.ID = LocalID(r.Kind, r.UUID)
	r.Metadata = metadata
	if targetID != nil {
		r.TargetID = *targetID
	}
	return &r, nil
}

func (s *Store) Put(ctx context.Context, r *Resource) (*Resource, error) {
	return putResource(ctx, s.pool, r)
}

func (s *Store) PutTx(ctx context.Context, tx pgx.Tx, r *Resource) (*Resource, error) {
	return putResource(ctx, tx, r)
}

type resourceRowQuerier interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}

func putResource(ctx context.Context, query resourceRowQuerier, r *Resource) (*Resource, error) {
	prepared, err := prepareResourceForPut(r, time.Now())
	if err != nil {
		return nil, err
	}
	out, err := insertResource(ctx, query, &prepared)
	if err != nil {
		return nil, fmt.Errorf("provider resource put: %w", err)
	}
	return out, nil
}

func prepareResourceForPut(r *Resource, now time.Time) (Resource, error) {
	if r == nil || r.TargetID == "" {
		return Resource{}, ErrContract
	}
	switch r.Kind {
	case KindContinuation, KindStrictResponse, KindStrictFile, KindStrictBatch:
		return Resource{}, ErrContract
	}
	prepared := *r
	if len(prepared.Metadata) == 0 {
		prepared.Metadata = json.RawMessage(`{}`)
	}
	if len(prepared.Metadata) > metadataLimit {
		return Resource{}, ErrMetadataTooLarge
	}
	if prepared.ExpiresAt == nil && ownsPendingUsage(prepared.Kind) {
		hasPending, err := metadataHasPendingUsage(prepared.Metadata)
		if err != nil {
			return Resource{}, err
		}
		if hasPending {
			expires := now.Add(ContinuationLifetime)
			prepared.ExpiresAt = &expires
		}
	}
	if prepared.UUID == uuid.Nil {
		id, err := newUUIDv7()
		if err != nil {
			return Resource{}, err
		}
		prepared.UUID = id
	}
	return prepared, nil
}

func metadataHasPendingUsage(raw json.RawMessage) (bool, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return false, err
	}
	return hasPendingUsage(fields["pending_usage"]), nil
}

func insertResource(ctx context.Context, query resourceRowQuerier, r *Resource) (*Resource, error) {
	return scan(query.QueryRow(ctx, `INSERT INTO olp.provider_resources
		(id,kind,api_key_id,route_slug,provider_id,provider_revision_id,route_revision_id,slot_id,credential_id,upstream_id,state,metadata,expires_at,target_id,parent_id,contract_version)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16)
		RETURNING `+columns,
		r.UUID, r.Kind, r.APIKeyID, r.RouteSlug, r.ProviderID, r.ProviderRevisionID,
		r.RouteRevisionID, r.SlotID, r.CredentialID, r.UpstreamID, r.State, r.Metadata, r.ExpiresAt, r.TargetID, r.ParentID, r.ContractVersion))
}

func (s *Store) Get(ctx context.Context, kind, apiKeyID, localID string) (*Resource, error) {
	return getResource(ctx, s.pool, kind, apiKeyID, localID)
}

type LocalLookup struct {
	Kind    string
	LocalID string
}

type resourceRowsQuerier interface {
	Query(context.Context, string, ...any) (pgx.Rows, error)
}

// GetMany fetches multiple local IDs for one owner in a single PostgreSQL
// round trip. Per-item results and errors match Get semantics, including
// ErrNotFound for malformed, mismatched-kind, missing, deleted, expired, or
// wrong-owner IDs.
func (s *Store) GetMany(ctx context.Context, apiKeyID string, lookups []LocalLookup) ([]*Resource, []error, error) {
	return getManyResources(ctx, s.pool, apiKeyID, lookups)
}

func getManyResources(ctx context.Context, q resourceRowsQuerier, apiKeyID string, lookups []LocalLookup) ([]*Resource, []error, error) {
	if len(lookups) == 0 {
		return nil, nil, nil
	}
	out := make([]*Resource, len(lookups))
	errs := make([]error, len(lookups))
	parsedIDs := make([]uuid.UUID, len(lookups))
	uuids := make([]uuid.UUID, 0, len(lookups))
	seen := make(map[uuid.UUID]struct{}, len(lookups))
	for i, lookup := range lookups {
		parsedKind, id, err := ParseLocalID(lookup.LocalID)
		if err != nil || parsedKind != lookup.Kind {
			errs[i] = ErrNotFound
			continue
		}
		parsedIDs[i] = id
		if _, ok := seen[id]; !ok {
			seen[id] = struct{}{}
			uuids = append(uuids, id)
		}
	}
	if len(uuids) == 0 {
		return out, errs, nil
	}
	rows, err := q.Query(ctx, `SELECT `+columns+` FROM olp.provider_resources
		WHERE id=ANY($1::uuid[]) AND api_key_id=$2 AND state<>$3 AND (expires_at IS NULL OR expires_at>now())`,
		uuids, apiKeyID, StateDeleted)
	if err != nil {
		return nil, nil, fmt.Errorf("provider resource get many: %w", err)
	}
	found, err := scanResourceRows(rows, "provider resource get many")
	if err != nil {
		return nil, nil, err
	}
	byUUID := make(map[uuid.UUID]*Resource, len(found))
	for _, r := range found {
		byUUID[r.UUID] = r
	}
	for i, lookup := range lookups {
		if errs[i] != nil {
			continue
		}
		r, ok := byUUID[parsedIDs[i]]
		if !ok || r.Kind != lookup.Kind {
			errs[i] = ErrNotFound
			continue
		}
		out[i] = r
	}
	return out, errs, nil
}

func getResource(ctx context.Context, q resourceRowQuerier, kind, apiKeyID, localID string) (*Resource, error) {
	parsedKind, id, err := ParseLocalID(localID)
	if err != nil || parsedKind != kind {
		return nil, ErrNotFound
	}
	r, err := scan(q.QueryRow(ctx, `SELECT `+columns+` FROM olp.provider_resources
		WHERE kind=$1 AND id=$2 AND api_key_id=$3 AND state<>$4 AND (expires_at IS NULL OR expires_at>now())`,
		kind, id, apiKeyID, StateDeleted))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("provider resource get: %w", err)
	}
	return r, nil
}

func (s *Store) GetByUUID(ctx context.Context, id uuid.UUID, owner string) (*Resource, error) {
	r, err := scan(s.pool.QueryRow(ctx, `SELECT `+columns+` FROM olp.provider_resources WHERE id=$1 AND api_key_id=$2`, id, owner))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	return r, err
}

type NativeIdentity struct {
	Kind, APIKeyID, RouteSlug, ProviderID, ProviderRevisionID, RouteRevisionID, TargetID, SlotID, UpstreamID string
	CredentialID                                                                                             *string
	ParentID                                                                                                 *uuid.UUID
}

func (r *Resource) NativeIdentity() NativeIdentity {
	return NativeIdentity{Kind: r.Kind, APIKeyID: r.APIKeyID, RouteSlug: r.RouteSlug,
		ProviderID: r.ProviderID, ProviderRevisionID: r.ProviderRevisionID,
		RouteRevisionID: r.RouteRevisionID, TargetID: r.TargetID, SlotID: r.SlotID,
		CredentialID: r.CredentialID, UpstreamID: r.UpstreamID, ParentID: r.ParentID}
}

func (s *Store) GetByUpstream(ctx context.Context, identity NativeIdentity) (*Resource, error) {
	return getByUpstream(ctx, s.pool, identity, liveUpstream())
}

func (s *Store) GetByUpstreamIncludingDeleted(ctx context.Context, identity NativeIdentity) (*Resource, error) {
	return getByUpstream(ctx, s.pool, identity, newestUpstream())
}

// GetByUpstreamsIncludingDeleted pipelines multiple upstream reference lookups
// in a single PostgreSQL batch round trip. Missing items have a nil entry and
// ErrNotFound in the returned parallel slice.
func (s *Store) GetByUpstreamsIncludingDeleted(ctx context.Context, identities []NativeIdentity) ([]*Resource, []error, error) {
	if len(identities) == 0 {
		return nil, nil, nil
	}
	if len(identities) == 1 {
		r, err := s.GetByUpstreamIncludingDeleted(ctx, identities[0])
		return []*Resource{r}, []error{err}, nil
	}
	choice := newestUpstream()
	var batch pgx.Batch
	for _, identity := range identities {
		if identity.TargetID == "" {
			return nil, nil, ErrContract
		}
		statement, args := upstreamQuery(identity, choice)
		batch.Queue(statement, args...)
	}
	return s.sendUpstreamBatch(ctx, &batch)
}

func (s *Store) GetBatchFileByUpstream(ctx context.Context, identity NativeIdentity, batchID uuid.UUID) (*Resource, error) {
	return getByUpstream(ctx, s.pool, identity, batchUpstream(batchID))
}

type UpstreamLookup struct {
	Identity NativeIdentity
	BatchID  *uuid.UUID
}

func (s *Store) GetUpstreamBatch(ctx context.Context, lookups []UpstreamLookup) ([]*Resource, error) {
	if len(lookups) == 0 {
		return nil, nil
	}
	n := len(lookups)
	ords := make([]int32, n)
	kinds := make([]string, n)
	apiKeyIDs := make([]string, n)
	providerIDs := make([]string, n)
	providerRevIDs := make([]string, n)
	routeSlugs := make([]string, n)
	routeRevIDs := make([]string, n)
	targetIDs := make([]string, n)
	slotIDs := make([]string, n)
	credIDs := make([]*string, n)
	upstreamIDs := make([]string, n)
	parentIDs := make([]*uuid.UUID, n)
	matchParents := make([]bool, n)
	batchIDs := make([]*uuid.UUID, n)

	retainedKinds := retained.Kinds()
	for i, l := range lookups {
		if l.Identity.TargetID == "" {
			return nil, ErrContract
		}
		ords[i] = int32(i)
		kinds[i] = l.Identity.Kind
		apiKeyIDs[i] = l.Identity.APIKeyID
		providerIDs[i] = l.Identity.ProviderID
		providerRevIDs[i] = l.Identity.ProviderRevisionID
		routeSlugs[i] = l.Identity.RouteSlug
		routeRevIDs[i] = l.Identity.RouteRevisionID
		targetIDs[i] = l.Identity.TargetID
		slotIDs[i] = l.Identity.SlotID
		credIDs[i] = l.Identity.CredentialID
		upstreamIDs[i] = l.Identity.UpstreamID
		parentIDs[i] = l.Identity.ParentID
		matchParents[i] = slices.Contains(retainedKinds, l.Identity.Kind)
		batchIDs[i] = l.BatchID
	}

	rows, err := s.pool.Query(ctx, `WITH req AS (
		SELECT * FROM unnest(
			$1::int[], $2::text[], $3::uuid[], $4::uuid[], $5::uuid[],
			$6::text[], $7::uuid[], $8::uuid[], $9::uuid[], $10::uuid[],
			$11::text[], $12::uuid[], $13::boolean[], $14::uuid[]
		) AS t(ord, kind, api_key_id, provider_id, provider_revision_id,
		       route_slug, route_revision_id, target_id, slot_id, credential_id,
		       upstream_id, parent_id, match_parent, batch_id)
	)
	SELECT DISTINCT ON (req.ord) req.ord, r.id, r.kind, r.api_key_id, r.route_slug,
	       r.provider_id, r.provider_revision_id, r.route_revision_id, r.slot_id,
	       r.credential_id, r.upstream_id, r.state, r.metadata, r.expires_at,
	       r.created_at, r.updated_at, r.contract_version, r.parent_id,
	       r.submission_id, r.target_id, r.mutation_version
	FROM req
	JOIN olp.provider_resources r
	  ON r.kind = req.kind
	 AND r.api_key_id = req.api_key_id
	 AND r.provider_id = req.provider_id
	 AND r.provider_revision_id = req.provider_revision_id
	 AND r.route_slug = req.route_slug
	 AND r.route_revision_id = req.route_revision_id
	 AND r.target_id = req.target_id
	 AND r.slot_id = req.slot_id
	 AND r.credential_id IS NOT DISTINCT FROM req.credential_id
	 AND r.upstream_id = req.upstream_id
	 AND (NOT req.match_parent OR r.parent_id IS NOT DISTINCT FROM req.parent_id)
	 AND (req.batch_id IS NULL OR r.parent_id = req.batch_id OR (r.state <> $15 AND (r.expires_at IS NULL OR r.expires_at > now())))
	ORDER BY req.ord,
	         (req.batch_id IS NOT NULL AND r.parent_id IS NOT DISTINCT FROM req.batch_id) DESC,
	         (r.state = $15) ASC,
	         r.updated_at DESC,
	         r.id DESC`,
		ords, kinds, apiKeyIDs, providerIDs, providerRevIDs,
		routeSlugs, routeRevIDs, targetIDs, slotIDs, credIDs,
		upstreamIDs, parentIDs, matchParents, batchIDs, StateDeleted)
	if err != nil {
		return nil, fmt.Errorf("provider resource get by upstream batch: %w", err)
	}
	defer rows.Close()

	out := make([]*Resource, n)
	for rows.Next() {
		var ord int32
		var r Resource
		var metadata []byte
		var targetID *string
		if err := rows.Scan(&ord, &r.UUID, &r.Kind, &r.APIKeyID, &r.RouteSlug, &r.ProviderID,
			&r.ProviderRevisionID, &r.RouteRevisionID, &r.SlotID, &r.CredentialID, &r.UpstreamID,
			&r.State, &metadata, &r.ExpiresAt, &r.CreatedAt, &r.UpdatedAt, &r.ContractVersion, &r.ParentID, &r.SubmissionID, &targetID, &r.MutationVersion); err != nil {
			return nil, fmt.Errorf("provider resource get by upstream batch scan: %w", err)
		}
		r.ID = LocalID(r.Kind, r.UUID)
		r.Metadata = metadata
		if targetID != nil {
			r.TargetID = *targetID
		}
		if ord >= 0 && int(ord) < n {
			out[ord] = &r
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("provider resource get by upstream batch: %w", err)
	}
	return out, nil
}

func (s *Store) GetByUpstreamAsOf(ctx context.Context, identity NativeIdentity, at time.Time) (*Resource, error) {
	return getByUpstream(ctx, s.pool, identity, upstreamAsOf(at, nil))
}

func (s *Store) GetReferenceOf(ctx context.Context, owner *Resource, identity NativeIdentity) (*Resource, error) {
	return getByUpstream(ctx, s.pool, identity, upstreamAsOf(owner.CreatedAt, &owner.UUID))
}

type upstreamChoice struct {
	clause string
	args   []any
}

func liveUpstream() upstreamChoice {
	return upstreamChoice{` AND state<>$13 AND (expires_at IS NULL OR expires_at>now())`, []any{StateDeleted}}
}

func newestUpstream() upstreamChoice {
	return upstreamChoice{clause: ` ORDER BY (state='deleted') ASC,updated_at DESC,id DESC LIMIT 1`}
}

func batchUpstream(batchID uuid.UUID) upstreamChoice {
	return upstreamChoice{` AND (parent_id=$13 OR (state<>$14 AND (expires_at IS NULL OR expires_at>now())))
 ORDER BY (parent_id IS NOT DISTINCT FROM $13::uuid) DESC,(state=$14) ASC,updated_at DESC,id DESC LIMIT 1`, []any{batchID, StateDeleted}}
}

func upstreamAsOf(at time.Time, owner *uuid.UUID) upstreamChoice {
	return upstreamChoice{` ORDER BY coalesce(parent_id=$14::uuid,false) DESC,
 (created_at<=$13::timestamptz AND (state<>'deleted' OR updated_at>$13::timestamptz)) DESC,
 (state='deleted') ASC,updated_at DESC,id DESC LIMIT 1`, []any{at, owner}}
}

type ReferenceQuery struct {
	Owner    *Resource
	Identity NativeIdentity
}

func (s *Store) GetReferencesOf(ctx context.Context, queries []ReferenceQuery) ([]*Resource, []error, error) {
	if len(queries) == 0 {
		return nil, nil, nil
	}
	if len(queries) == 1 {
		r, err := s.GetReferenceOf(ctx, queries[0].Owner, queries[0].Identity)
		return []*Resource{r}, []error{err}, nil
	}
	var batch pgx.Batch
	for _, q := range queries {
		if q.Identity.TargetID == "" || q.Owner == nil {
			return nil, nil, ErrContract
		}
		statement, args := upstreamQuery(q.Identity, upstreamAsOf(q.Owner.CreatedAt, &q.Owner.UUID))
		batch.Queue(statement, args...)
	}
	return s.sendUpstreamBatch(ctx, &batch)
}

type resourceBatchSender interface {
	SendBatch(context.Context, *pgx.Batch) pgx.BatchResults
}

func (s *Store) sendUpstreamBatch(ctx context.Context, batch *pgx.Batch) ([]*Resource, []error, error) {
	return sendUpstreamBatch(ctx, s.pool, batch)
}

func sendUpstreamBatch(ctx context.Context, sender resourceBatchSender, batch *pgx.Batch) ([]*Resource, []error, error) {
	br := sender.SendBatch(ctx, batch)
	defer func() { _ = br.Close() }()
	n := batch.Len()
	out := make([]*Resource, n)
	errs := make([]error, n)
	for i := range n {
		r, err := scan(br.QueryRow())
		if errors.Is(err, pgx.ErrNoRows) {
			errs[i] = ErrNotFound
			continue
		}
		if err != nil {
			errs[i] = fmt.Errorf("provider resource get by upstream: %w", err)
			continue
		}
		out[i] = r
	}
	if err := br.Close(); err != nil {
		return nil, nil, err
	}
	return out, errs, nil
}

func upstreamQuery(identity NativeIdentity, choice upstreamChoice) (string, []any) {
	statement := `SELECT ` + columns + ` FROM olp.provider_resources
		WHERE kind=$1 AND api_key_id=$2 AND provider_id=$3 AND provider_revision_id=$4
		AND route_slug=$5 AND route_revision_id=$6 AND target_id=$7 AND slot_id=$8
		AND credential_id IS NOT DISTINCT FROM $9::uuid AND upstream_id=$10
		AND (NOT $12::boolean OR parent_id IS NOT DISTINCT FROM $11::uuid)` + choice.clause
	args := slices.Concat([]any{identity.Kind, identity.APIKeyID, identity.ProviderID, identity.ProviderRevisionID,
		identity.RouteSlug, identity.RouteRevisionID, identity.TargetID, identity.SlotID, identity.CredentialID, identity.UpstreamID, identity.ParentID, slices.Contains(retained.Kinds(), identity.Kind)}, choice.args)
	return statement, args
}

func getByUpstream(ctx context.Context, query resourceRowQuerier, identity NativeIdentity, choice upstreamChoice) (*Resource, error) {
	if identity.TargetID == "" {
		return nil, ErrContract
	}
	statement, args := upstreamQuery(identity, choice)
	r, err := scan(query.QueryRow(ctx, statement, args...))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("provider resource get by upstream: %w", err)
	}
	return r, nil
}

func (s *Store) Update(ctx context.Context, localID, state string, metadata json.RawMessage, expiresAt *time.Time) error {
	if len(metadata) > metadataLimit {
		return ErrMetadataTooLarge
	}
	_, id, err := ParseLocalID(localID)
	if err != nil {
		return ErrNotFound
	}
	tag, err := s.pool.Exec(ctx, `UPDATE olp.provider_resources
		SET state=COALESCE($2,state), metadata=metadata||COALESCE($3,'{}'::jsonb),
			expires_at=COALESCE($4,expires_at), updated_at=now()
		WHERE id=$1 AND state<>$5 AND (expires_at IS NULL OR expires_at>now())
 AND kind NOT IN ('continuation','strict_file','strict_batch') AND (kind<>'strict_response' OR ($3::jsonb IS NULL AND $4::timestamptz IS NULL))
 AND (kind<>'gemini_upload' OR state<>'cancelled')`,
		id, nilIfEmpty(state), nilIfEmpty(string(metadata)), expiresAt, StateDeleted)
	if err != nil {
		return fmt.Errorf("provider resource update: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *Store) Tombstone(ctx context.Context, localID string) error {
	_, id, err := ParseLocalID(localID)
	if err != nil {
		return ErrNotFound
	}
	return database.WithTx(ctx, s.pool, func(tx pgx.Tx) error {
		var kind string
		var pending []byte
		err := tx.QueryRow(ctx, `SELECT kind,metadata->'pending_usage' FROM olp.provider_resources WHERE id=$1 AND state<>$2 FOR UPDATE`, id, StateDeleted).Scan(&kind, &pending)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		if ownsPendingUsage(kind) {
			if _, err := persistPendingUsage(ctx, tx, pending, usage.AttemptUsage{Evidence: usage.EvidenceUnobservedUncertain}, time.Now(), false); err != nil {
				return err
			}
		}
		tag, err := tx.Exec(ctx, `UPDATE olp.provider_resources SET state=$2,
 metadata=CASE WHEN olp.resource_owns_pending_usage(kind) THEN metadata-'pending_usage' ELSE metadata END,
 updated_at=now() WHERE id=$1 AND state<>$2`, id, StateDeleted)
		if err != nil {
			return fmt.Errorf("provider resource tombstone: %w", err)
		}
		if tag.RowsAffected() == 0 {
			return ErrNotFound
		}
		return secrets.Delete(ctx, tx, secrets.ProviderContinuation, id.String())
	})
}

func nilIfEmpty(s string) any {
	if s == "" {
		return nil
	}
	return s
}

type tunedModel struct {
	ID            uuid.UUID
	UpstreamModel string
	JobID         uuid.UUID
	APIKeyID      string
	ProviderID    string
}

func recordTunedModel(ctx context.Context, tx pgx.Tx, model tunedModel) error {
	_, err := tx.Exec(ctx, `INSERT INTO olp.provider_models(id,provider_id,upstream_model,display_name,enabled,capabilities,discovered_at)
SELECT $1,provider_id,$2,$2,false,'[]',now() FROM olp.provider_resources
WHERE id=$3 AND api_key_id=$4 AND provider_id=$5 AND kind IN ('fine_tuning_job','vertex_tuning_job','fine_tuning_checkpoint')
ON CONFLICT(provider_id,upstream_model) DO NOTHING`, model.ID, model.UpstreamModel, model.JobID, model.APIKeyID, model.ProviderID)
	return err
}
