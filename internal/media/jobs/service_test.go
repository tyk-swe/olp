package jobs

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/tyk-swe/olp/internal/connectors"
	connectortransport "github.com/tyk-swe/olp/internal/connectors/transport"
	"github.com/tyk-swe/olp/internal/media"
	"github.com/tyk-swe/olp/internal/media/transport"
	"github.com/tyk-swe/olp/internal/platform/egress"
	"github.com/tyk-swe/olp/internal/platform/staging"
	"github.com/tyk-swe/olp/internal/platform/upstream"
	"github.com/tyk-swe/olp/internal/release"
	"github.com/tyk-swe/olp/internal/routing"
)

type stubRow struct {
	err    error
	values []any
}

func (r stubRow) Scan(dest ...any) error {
	if r.err != nil {
		return r.err
	}
	for i := range dest {
		switch d := dest[i].(type) {
		case *string:
			*d = r.values[i].(string)
		case **string:
			*d = r.values[i].(*string)
		case *media.Operation:
			*d = r.values[i].(media.Operation)
		case *State:
			*d = r.values[i].(State)
		case *Lifecycle:
			*d = r.values[i].(Lifecycle)
		case **float32:
			*d = r.values[i].(*float32)
		case **time.Time:
			*d = r.values[i].(*time.Time)
		case *time.Time:
			*d = r.values[i].(time.Time)
		case *int:
			*d = r.values[i].(int)
		case *bool:
			*d = r.values[i].(bool)
		case *[]byte:
			*d = r.values[i].([]byte)
		default:
			return errors.New("unsupported scan type")
		}
	}
	return nil
}

func recordRow(r Record) stubRow {
	return stubRow{values: []any{
		r.ID, r.UpstreamJobID, r.APIKeyID, r.ProjectID, r.ProviderID,
		r.ProviderName, r.UpstreamModel, r.RouteSlug, r.Operation, r.Surface, r.State, r.Lifecycle,
		r.ProgressPercent, r.ExpiresAt, r.ErrorClass, r.CompletedAt, r.LastPolledAt,
		r.ReconciliationError, r.DeletedAt, r.RuntimeGenerationID, r.ProviderRevisionID,
		r.CredentialVersionID, r.SlotID, r.ReconciliationClaimID,
		r.ReconciliationAttempts, r.NextReconciliationAt, r.LastReconciliationAt, r.ETag,
		r.CreatedAt, r.UpdatedAt, r.StrictContract, r.CallerCredential,
	}}
}

type stubRows struct {
	pgx.Rows
	rows   [][]any
	idx    int
	closed bool
}

func (r *stubRows) Close()                                       { r.closed = true }
func (r *stubRows) Err() error                                   { return nil }
func (r *stubRows) CommandTag() pgconn.CommandTag                { return pgconn.CommandTag{} }
func (r *stubRows) FieldDescriptions() []pgconn.FieldDescription { return nil }
func (r *stubRows) RawValues() [][]byte                          { return nil }
func (r *stubRows) Conn() *pgx.Conn                              { return nil }
func (r *stubRows) Values() ([]any, error)                       { return r.rows[r.idx-1], nil }
func (r *stubRows) Next() bool {
	if r.closed || r.idx >= len(r.rows) {
		return false
	}
	r.idx++
	return true
}
func (r *stubRows) Scan(dest ...any) error {
	return stubRow{values: r.rows[r.idx-1]}.Scan(dest...)
}

type stubRoute struct {
	projectID *string
	fidelity  []byte
}

type stubDB struct {
	mu                sync.Mutex
	records           map[string]Record
	claimedUntil      map[string]*time.Time
	snapshots         map[string][]byte
	routes            map[string]stubRoute
	pinBatchQueries   int
	pinBatchKeys      int
	routeBatchQueries int
	routeBatchSlugs   int
	attachErr         error
	finalizeErr       error
	finishErr         error
	extendRefused     bool
}

func newStubDB() *stubDB {
	return &stubDB{
		records:      map[string]Record{},
		claimedUntil: map[string]*time.Time{},
		snapshots:    map[string][]byte{},
		routes:       map[string]stubRoute{},
	}
}

func (db *stubDB) put(r Record) {
	db.mu.Lock()
	defer db.mu.Unlock()
	db.records[r.ID] = r
}

func (db *stubDB) get(id string) Record {
	db.mu.Lock()
	defer db.mu.Unlock()
	return db.records[id]
}

func (db *stubDB) Exec(_ context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	db.mu.Lock()
	defer db.mu.Unlock()
	switch {
	case strings.Contains(sql, "reconciliation_claimed_until = GREATEST"):
		id, claim, until := args[0].(string), args[1].(string), args[2].(time.Time)
		r, ok := db.records[id]
		if db.extendRefused || !ok || r.ReconciliationClaimID == nil || *r.ReconciliationClaimID != claim {
			return pgconn.NewCommandTag("UPDATE 0"), nil
		}
		r.NextReconciliationAt = until
		r.ETag = uuid.NewString()
		db.claimedUntil[id] = &until
		db.records[id] = r
		return pgconn.NewCommandTag("UPDATE 1"), nil
	case strings.Contains(sql, "reconciliation_claim_id = NULL"):
		if db.finishErr != nil {
			return pgconn.CommandTag{}, db.finishErr
		}
		id, claim, next, failure := args[0].(string), args[1].(string), args[2].(time.Time), args[3].(*string)
		r, ok := db.records[id]
		if !ok || r.ReconciliationClaimID == nil || *r.ReconciliationClaimID != claim {
			return pgconn.NewCommandTag("UPDATE 0"), nil
		}
		r.ReconciliationClaimID = nil
		db.claimedUntil[id] = nil
		r.NextReconciliationAt = next
		r.ReconciliationError = failure
		if failure == nil {
			r.ReconciliationAttempts = 0
		}
		r.ETag = uuid.NewString()
		db.records[id] = r
		return pgconn.NewCommandTag("UPDATE 1"), nil
	}
	return pgconn.NewCommandTag("UPDATE 0"), nil
}

func (db *stubDB) Query(_ context.Context, sql string, args ...any) (pgx.Rows, error) {
	db.mu.Lock()
	defer db.mu.Unlock()
	switch {
	case strings.Contains(sql, "FROM unnest($1::uuid[], $2::text[], $3::text[])"):
		db.pinBatchQueries++
		genIDs := args[0].([]string)
		providerIDs := args[1].([]string)
		routeSlugs := args[2].([]string)
		db.pinBatchKeys += len(genIDs)
		rows := make([][]any, 0, len(genIDs))
		for i := range genIDs {
			snap, ok := db.snapshots[genIDs[i]]
			if !ok {
				continue
			}
			rows = append(rows, []any{genIDs[i], providerIDs[i], routeSlugs[i], snap})
		}
		return &stubRows{rows: rows}, nil
	case strings.Contains(sql, "FROM olp.routes r") && strings.Contains(sql, "WHERE r.slug = ANY($1::text[])"):
		db.routeBatchQueries++
		slugs := args[0].([]string)
		db.routeBatchSlugs += len(slugs)
		rows := make([][]any, 0, len(slugs))
		for _, slug := range slugs {
			rt, ok := db.routes[slug]
			if !ok {
				continue
			}
			rows = append(rows, []any{slug, rt.projectID, rt.fidelity})
		}
		return &stubRows{rows: rows}, nil
	}
	return nil, errors.New("unexpected Query: " + sql)
}

func (db *stubDB) Begin(_ context.Context) (pgx.Tx, error) {
	return nil, errors.New("unexpected Begin")
}

func (db *stubDB) QueryRow(_ context.Context, sql string, args ...any) pgx.Row {
	db.mu.Lock()
	defer db.mu.Unlock()

	switch {
	case strings.Contains(sql, "FROM olp.runtime_releases"):
		snap, ok := db.snapshots[args[0].(string)]
		if !ok {
			return stubRow{err: pgx.ErrNoRows}
		}
		return stubRow{values: []any{snap}}

	case strings.Contains(sql, "SELECT EXISTS(SELECT 1 FROM olp.media_jobs"):
		_, ok := db.records[args[0].(string)]
		return stubRow{values: []any{ok}}

	case strings.Contains(sql, "WHERE j.id = $1"):
		r, ok := db.records[args[0].(string)]
		if !ok {
			return stubRow{err: pgx.ErrNoRows}
		}
		return recordRow(r)

	case strings.Contains(sql, "lifecycle_state = CASE WHEN lifecycle_state = 'active' THEN 'delete_pending'"):
		now, id, etag := args[0].(time.Time), args[1].(string), args[2].(string)
		r, ok := db.records[id]
		if !ok || r.ETag != etag || r.Lifecycle == Creating || r.Lifecycle == Deleted || r.CallerCredential {
			return stubRow{err: pgx.ErrNoRows}
		}
		if until := db.claimedUntil[id]; until != nil && until.After(now) {
			return stubRow{err: pgx.ErrNoRows}
		}
		if r.Lifecycle == Active {
			r.Lifecycle = DeletePending
			r.ReconciliationError = nil
		}
		return db.applyClaim(r, now)

	case strings.Contains(sql, "WHERE id = $2 AND lifecycle_state <> 'deleted'"):
		now, id := args[0].(time.Time), args[1].(string)
		r, ok := db.records[id]
		if !ok || r.Lifecycle == Deleted {
			return stubRow{err: pgx.ErrNoRows}
		}
		if until := db.claimedUntil[id]; until != nil && until.After(now) {
			return stubRow{err: pgx.ErrNoRows}
		}
		return db.applyClaim(r, now)

	case strings.Contains(sql, "lifecycle_state = 'active'") && strings.Contains(sql, "WHERE id = $1 AND lifecycle_state = 'creating'"):
		if db.attachErr != nil {
			return stubRow{err: db.attachErr}
		}
		id, upstreamID := args[0].(string), args[1].(string)
		r, ok := db.records[id]
		if !ok || r.Lifecycle != Creating {
			return stubRow{err: pgx.ErrNoRows}
		}
		r.UpstreamJobID = &upstreamID
		r.State = State(args[2].(string))
		r.Lifecycle = Active
		r.ProgressPercent = args[3].(*float32)
		r.ExpiresAt = args[4].(*time.Time)
		r.ErrorClass = args[5].(*string)
		polled := args[6].(time.Time)
		r.LastPolledAt = &polled
		r.ReconciliationError = nil
		r.ETag = uuid.NewString()
		db.records[id] = r
		return recordRow(r)

	case strings.Contains(sql, "SET lifecycle_state = $2"):
		id, lifecycle := args[0].(string), Lifecycle(args[1].(string))
		upstreamPtr, reason := args[2].(*string), args[3].(string)
		allowed, claim := args[4].([]Lifecycle), args[5].(*string)
		r, ok := db.records[id]
		if !ok || !containsLifecycle(allowed, r.Lifecycle) || !fenceMatches(r, claim) {
			return stubRow{err: pgx.ErrNoRows}
		}
		r.Lifecycle = lifecycle
		if upstreamPtr != nil {
			r.UpstreamJobID = upstreamPtr
		}
		r.ReconciliationError = &reason
		r.ETag = uuid.NewString()
		db.records[id] = r
		return recordRow(r)

	case strings.Contains(sql, "SET lifecycle_state = 'delete_pending'"):
		id, claim := args[0].(string), args[1].(*string)
		r, ok := db.records[id]
		if !ok || r.Lifecycle != Active || !fenceMatches(r, claim) {
			return stubRow{err: pgx.ErrNoRows}
		}
		r.Lifecycle = DeletePending
		r.ReconciliationError = nil
		r.ETag = uuid.NewString()
		db.records[id] = r
		return recordRow(r)

	case strings.Contains(sql, "SET lifecycle_state = 'deleted'"):
		if db.finalizeErr != nil {
			return stubRow{err: db.finalizeErr}
		}
		id, claim := args[0].(string), args[1].(*string)
		r, ok := db.records[id]
		allowed := []Lifecycle{Creating, CreateAmbiguous, CleanupPending, DeletePending}
		if !ok || !containsLifecycle(allowed, r.Lifecycle) || !fenceMatches(r, claim) {
			return stubRow{err: pgx.ErrNoRows}
		}
		r.Lifecycle = Deleted
		if r.DeletedAt == nil {
			r.DeletedAt = new(time.Now().UTC())
		}
		r.ReconciliationError = nil
		r.ETag = uuid.NewString()
		db.records[id] = r
		return recordRow(r)

	case strings.Contains(sql, "progress_percent = CASE"):
		id, nextState := args[0].(string), State(args[1].(string))
		progress, expires := args[2].(*float32), args[3].(*time.Time)
		failure, polled, claim := args[4].(*string), args[5].(time.Time), args[7].(*string)
		r, ok := db.records[id]
		if !ok || r.Lifecycle != Active || !fenceMatches(r, claim) {
			return stubRow{err: pgx.ErrNoRows}
		}
		r.State = nextState
		if progress != nil {
			r.ProgressPercent = progress
		}
		if expires != nil {
			r.ExpiresAt = expires
		}
		if failure != nil {
			r.ErrorClass = failure
		}
		r.LastPolledAt = &polled
		if !nextState.Polling() && r.CompletedAt == nil {
			r.CompletedAt = &polled
		}
		r.ETag = uuid.NewString()
		db.records[id] = r
		return recordRow(r)
	}
	return stubRow{err: errors.New("unexpected QueryRow: " + sql)}
}

func (db *stubDB) applyClaim(r Record, now time.Time) stubRow {
	claimID := uuid.NewString()
	until := now.Add(2 * time.Minute)
	r.ReconciliationClaimID = &claimID
	r.LastReconciliationAt = &now
	r.NextReconciliationAt = until
	r.ReconciliationAttempts++
	r.ETag = uuid.NewString()
	db.claimedUntil[r.ID] = &until
	db.records[r.ID] = r
	return recordRow(r)
}

func containsLifecycle(allowed []Lifecycle, got Lifecycle) bool {
	return slices.Contains(allowed, got)
}

func fenceMatches(r Record, claim *string) bool {
	if claim == nil {
		return true
	}
	return r.ReconciliationClaimID != nil && *r.ReconciliationClaimID == *claim
}

type stubCredentials struct {
	eligibility routing.Eligibility
	secret      []byte
	secretErr   error
}

func (c stubCredentials) Eligibility(string) routing.Eligibility {
	if c.eligibility == "" {
		return routing.Eligible
	}
	return c.eligibility
}

func (c stubCredentials) Secret(context.Context, *release.Release, string) ([]byte, int64, error) {
	if c.secretErr != nil {
		return nil, 0, c.secretErr
	}
	return c.secret, 1, nil
}

func (c stubCredentials) NetworkSecret(context.Context, *release.Release, string, string) ([]byte, error) {
	return nil, nil
}

type testEnv struct {
	db         *stubDB
	store      *Store
	service    *Service
	spool      *staging.Spool
	gaps       *atomic.Uint64
	now        time.Time
	genID      string
	providerID string
	revID      string
	credID     string
	slotID     string
	baseURL    string
}

func newTestEnv(t *testing.T, handler http.HandlerFunc) *testEnv {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)

	spool, err := staging.NewSpool(t.TempDir(), 256<<20, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = spool.Close() })

	policy := &egress.Policy{
		AllowedNetworks: []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8"), netip.MustParsePrefix("::1/128")},
		PlainHTTPHosts:  []string{"127.0.0.1", "localhost"},
	}
	mt := transport.New(transport.Deps{
		Client:           srv.Client(),
		Auth:             connectortransport.NewAuth(policy, func(string) string { return "" }),
		Egress:           policy,
		Spool:            spool,
		MaxResponseBytes: 1 << 20,
		Log:              slog.New(slog.DiscardHandler),
	})

	db := newStubDB()
	env := &testEnv{
		db:         db,
		store:      NewStore(db),
		spool:      spool,
		gaps:       &atomic.Uint64{},
		now:        time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC),
		genID:      uuid.NewString(),
		providerID: uuid.NewString(),
		revID:      uuid.NewString(),
		credID:     uuid.NewString(),
		slotID:     uuid.NewString(),
		baseURL:    srv.URL,
	}

	snap, err := json.Marshal(map[string]any{
		"providers": map[string]any{env.providerID: map[string]any{
			"id":                env.providerID,
			"revision_id":       env.revID,
			"name":              "video",
			"kind":              "openai_compatible",
			"profile_id":        "compatible-chat",
			"profile_revision":  "1",
			"active_credential": env.credID,
			"endpoint":          srv.URL,
			"bindings":          map[string]connectors.Binding{"video-tier": {Model: "video-native"}},
			"slots":             []map[string]any{{"id": env.slotID, "credential_id": env.credID}},
		}},
		"routes": map[string]any{"studio": map[string]any{
			"slug":            "studio",
			"revision_id":     uuid.NewString(),
			"overall_timeout": 5000,
			"targets": []routing.Target{
				{ProviderID: env.providerID, ProviderModel: "sora-2"},
				{ProviderID: env.providerID, ProviderModel: "video-tier"},
			},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	db.snapshots[env.genID] = snap
	env.service = New(Deps{
		Store:       env.store,
		Transport:   mt,
		Credentials: stubCredentials{secret: []byte("sk-test")},
		Gaps:        env.gaps,
		Now:         func() time.Time { return env.now },
	})
	return env
}

func (e *testEnv) record(state State, lifecycle Lifecycle, upstreamID string) Record {
	var upstream *string
	if upstreamID != "" {
		upstream = &upstreamID
	}
	return Record{
		ID:                  uuid.NewString(),
		UpstreamJobID:       upstream,
		APIKeyID:            uuid.NewString(),
		ProjectID:           new(uuid.NewString()),
		ProviderID:          e.providerID,
		ProviderName:        "video",
		UpstreamModel:       "sora-2",
		RouteSlug:           "studio",
		Operation:           media.OpVideoCreate,
		Surface:             "openai",
		State:               state,
		Lifecycle:           lifecycle,
		RuntimeGenerationID: e.genID,
		ProviderRevisionID:  e.revID,
		CredentialVersionID: &e.credID,
		SlotID:              e.slotID,
		ETag:                uuid.NewString(),
		CreatedAt:           e.now.Add(-time.Minute),
		UpdatedAt:           e.now.Add(-time.Minute),
	}
}

func TestNewDefaultsAndNilGuards(t *testing.T) {
	t.Parallel()
	db := newStubDB()
	svc := New(Deps{Store: NewStore(db)})

	if svc.Store() == nil {
		t.Fatal("Store() returned nil")
	}
	if svc.Now().IsZero() {
		t.Fatal("default Now() returned zero time")
	}
	svc.RecordGap()

	genID := uuid.NewString()
	providerID := uuid.NewString()
	revID := uuid.NewString()
	credID := uuid.NewString()
	slotID := uuid.NewString()
	snap, _ := json.Marshal(map[string]any{
		"providers": map[string]any{providerID: map[string]any{
			"id": providerID, "revision_id": revID, "name": "video", "kind": "openai_compatible",
			"active_credential": credID,
			"endpoint":          "https://example.test",
			"slots":             []map[string]any{{"id": slotID, "credential_id": credID}},
		}},
		"routes": map[string]any{"studio": map[string]any{
			"slug": "studio", "revision_id": uuid.NewString(), "overall_timeout": 5000,
			"targets": []map[string]any{{"provider_id": providerID, "provider_model": "sora-2"}},
		}},
	})
	db.snapshots[genID] = snap
	_, err := svc.Target(t.Context(), Record{
		RuntimeGenerationID: genID, ProviderID: providerID, ProviderRevisionID: revID,
		RouteSlug: "studio", UpstreamModel: "sora-2", SlotID: slotID, CredentialVersionID: &credID,
	})
	var unavailable *Unavailable
	if !errors.As(err, &unavailable) || unavailable.Code != "media_job_runtime_unavailable" {
		t.Fatalf("Target with nil credentials = %v, want media_job_runtime_unavailable", err)
	}
}

func TestServiceAttachAbandonFinalize(t *testing.T) {
	t.Parallel()
	var deletedPaths []string
	var mu sync.Mutex
	env := newTestEnv(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		deletedPaths = append(deletedPaths, r.Method+" "+r.URL.Path)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"vid_comp","object":"video.deleted","deleted":true}`)
	})
	ctx := t.Context()

	rNil := env.record(Queued, Creating, "")
	env.db.put(rNil)
	var rejected *Rejected
	if err := env.service.Attach(ctx, rNil, nil, nil); !errors.As(err, &rejected) {
		t.Fatalf("Attach(nil) = %v, want *Rejected", err)
	}
	if env.db.get(rNil.ID).Lifecycle != CreateAmbiguous {
		t.Fatalf("Attach(nil) lifecycle = %q, want create_ambiguous", env.db.get(rNil.ID).Lifecycle)
	}

	rBadID := env.record(Queued, Creating, "")
	env.db.put(rBadID)
	if err := env.service.Attach(ctx, rBadID, &media.VideoJobResult{ID: " bad ", Status: "queued"}, nil); !errors.As(err, &rejected) {
		t.Fatalf("Attach(bad id) = %v, want *Rejected", err)
	}
	if env.db.get(rBadID.ID).Lifecycle != CreateAmbiguous {
		t.Fatalf("Attach(bad id) lifecycle = %q, want create_ambiguous", env.db.get(rBadID.ID).Lifecycle)
	}

	rBadStatus := env.record(Queued, Creating, "")
	env.db.put(rBadStatus)
	if err := env.service.Attach(ctx, rBadStatus, &media.VideoJobResult{ID: "vid_bad_status", Status: "weird"}, nil); !errors.As(err, &rejected) {
		t.Fatalf("Attach(bad status) = %v, want *Rejected", err)
	}
	if got := env.db.get(rBadStatus.ID); got.Lifecycle != CleanupPending || got.UpstreamJobID == nil || *got.UpstreamJobID != "vid_bad_status" {
		t.Fatalf("Attach(bad status) record = %+v", got)
	}

	rOK := env.record(Queued, Creating, "")
	env.db.put(rOK)
	if err := env.service.Attach(ctx, rOK, &media.VideoJobResult{ID: "vid_ok", Status: "queued"}, nil); err != nil {
		t.Fatalf("Attach(valid) = %v", err)
	}
	if got := env.db.get(rOK.ID); got.Lifecycle != Active || *got.UpstreamJobID != "vid_ok" {
		t.Fatalf("Attach(valid) record = %+v", got)
	}

	rComp := env.record(Queued, Creating, "")
	env.db.put(rComp)
	env.db.attachErr = errors.New("temporary db outage")
	if err := env.service.Attach(ctx, rComp, &media.VideoJobResult{ID: "vid_comp", Status: "queued"}, nil); !errors.Is(err, ErrReconciling) {
		t.Fatalf("Attach(compensated) = %v, want ErrReconciling", err)
	}
	if env.db.get(rComp.ID).Lifecycle != Deleted || env.gaps.Load() != 0 {
		t.Fatalf("compensated record = %+v, gaps=%d", env.db.get(rComp.ID), env.gaps.Load())
	}

	rConflict := env.record(Queued, Creating, "")
	env.db.put(rConflict)
	env.db.attachErr = &pgconn.PgError{ConstraintName: "media_jobs_upstream_unique_idx"}
	if err := env.service.Attach(ctx, rConflict, &media.VideoJobResult{ID: "vid_conflict", Status: "queued"}, nil); !errors.Is(err, ErrReconciling) {
		t.Fatalf("Attach(conflict) = %v, want ErrReconciling", err)
	}
	if env.gaps.Load() != 1 {
		t.Fatalf("conflict gaps = %d, want 1", env.gaps.Load())
	}
	env.db.attachErr = nil

	rAbandonAmbig := env.record(Queued, Creating, "")
	env.db.put(rAbandonAmbig)
	env.service.Abandon(ctx, rAbandonAmbig.ID, true)
	if env.db.get(rAbandonAmbig.ID).Lifecycle != CreateAmbiguous {
		t.Fatalf("Abandon(ambiguous) lifecycle = %q", env.db.get(rAbandonAmbig.ID).Lifecycle)
	}

	rAbandonClean := env.record(Queued, Creating, "")
	env.db.put(rAbandonClean)
	env.service.Abandon(ctx, rAbandonClean.ID, false)
	if env.db.get(rAbandonClean.ID).Lifecycle != Deleted {
		t.Fatalf("Abandon(clean) lifecycle = %q", env.db.get(rAbandonClean.ID).Lifecycle)
	}

	env.db.finalizeErr = errors.New("db error")
	if env.service.Finalize(ctx, rAbandonAmbig.ID) {
		t.Fatal("Finalize on db error returned true")
	}
	if env.gaps.Load() != 2 {
		t.Fatalf("finalize failure gaps = %d, want 2", env.gaps.Load())
	}
}

func TestServiceRefreshVideoModelBinding(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, model, responseModel string
		strict                     bool
		wantState                  State
		wantError                  string
	}{
		{"strict bound model", "video-tier", "video-native", true, Succeeded, ""},
		{"strict logical model", "video-tier", "video-tier", true, Running, "provider_protocol_error"},
		{"strict unbound model", "sora-2", "sora-2", true, Succeeded, ""},
		{"transformed bound model", "video-tier", "video-native", false, Succeeded, ""},
		{"transformed logical model", "video-tier", "video-tier", false, Running, "provider_protocol_error"},
		{"strict different model with same prefix", "video-tier", "video-native-pro", true, Running, "provider_protocol_error"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			env := newTestEnv(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || r.URL.Path != "/videos/vid_poll" {
					http.NotFound(w, r)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, `{"id":"vid_poll","object":"video","status":"completed","model":"`+tc.responseModel+`","progress":100}`)
			})
			job := env.record(Running, Active, "vid_poll")
			job.UpstreamModel = tc.model
			job.StrictContract = tc.strict
			env.db.put(job)

			got, err := env.service.Refresh(t.Context(), job.ID)
			if err != nil {
				t.Fatal(err)
			}
			var failure string
			if got.ReconciliationError != nil {
				failure = *got.ReconciliationError
			}
			if got.State != tc.wantState || failure != tc.wantError || got.UpstreamModel != tc.model {
				t.Fatalf("Refresh = (%q, %q, %q), want (%q, %q, %q)", got.State, failure, got.UpstreamModel, tc.wantState, tc.wantError, tc.model)
			}
		})
	}
}

func TestServiceReconcileStateMachine(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/videos/vid_poll":
			_, _ = io.WriteString(w, `{"id":"vid_poll","object":"video","status":"completed","model":"sora-2","progress":100}`)
		case r.Method == http.MethodDelete && r.URL.Path == "/videos/vid_gone":
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{"error":{"message":"gone"}}`)
		case r.Method == http.MethodDelete && r.URL.Path == "/videos/vid_mismatch":
			_, _ = io.WriteString(w, `{"id":"vid_other","object":"video.deleted","deleted":true}`)
		case r.Method == http.MethodDelete && r.URL.Path == "/videos/vid_declined":
			_, _ = io.WriteString(w, `{"id":"vid_declined","object":"video.deleted","deleted":false}`)
		case r.Method == http.MethodDelete && r.URL.Path == "/videos/vid_500":
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = io.WriteString(w, `{"error":{"message":"down"}}`)
		case r.Method == http.MethodDelete:
			id := strings.TrimPrefix(r.URL.Path, "/videos/")
			_, _ = io.WriteString(w, `{"id":"`+id+`","object":"video.deleted","deleted":true}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})
	ctx := t.Context()

	polling := env.record(Running, Active, "vid_poll")
	env.db.put(polling)
	refreshed, err := env.service.Refresh(ctx, polling.ID)
	if err != nil || refreshed.State != Succeeded || refreshed.ProgressPercent == nil || *refreshed.ProgressPercent != 100 || refreshed.ReconciliationClaimID != nil {
		t.Fatalf("Refresh(active) = (%+v, %v)", refreshed, err)
	}

	retired := env.record(Succeeded, Active, "vid_expired")
	retired.ExpiresAt = new(env.now.Add(-time.Minute))
	env.db.put(retired)
	claimedRetired, ok, err := env.store.ClaimOne(ctx, retired.ID, env.now)
	if err != nil || !ok {
		t.Fatalf("ClaimOne(retired) = (%v, %v)", ok, err)
	}
	settledRetired, err := env.service.ReconcileClaimed(ctx, claimedRetired)
	if err != nil || settledRetired.Lifecycle != Deleted {
		t.Fatalf("ReconcileClaimed(retired) = (%+v, %v)", settledRetired, err)
	}

	creatingNoID := env.record(Queued, Creating, "")
	creatingNoID.NextReconciliationAt = env.now.Add(-time.Second)
	env.db.put(creatingNoID)
	afterCreating, err := env.service.Refresh(ctx, creatingNoID.ID)
	if err != nil || afterCreating.Lifecycle != CreateAmbiguous || afterCreating.ReconciliationError == nil || *afterCreating.ReconciliationError != "upstream_create_outcome_unknown" {
		t.Fatalf("Refresh(stale creating) = (%+v, %v)", afterCreating, err)
	}

	creatingWithID := env.record(Queued, Creating, "vid_stale_create")
	creatingWithID.NextReconciliationAt = env.now.Add(-time.Second)
	env.db.put(creatingWithID)
	cleaned, err := env.service.Refresh(ctx, creatingWithID.ID)
	if err != nil || cleaned.Lifecycle != Deleted {
		t.Fatalf("Refresh(stale creating with upstream) = (%+v, %v)", cleaned, err)
	}

	ambigWithID := env.record(Queued, CreateAmbiguous, "vid_gone")
	env.db.put(ambigWithID)
	cleanedAmbig, err := env.service.Refresh(ctx, ambigWithID.ID)
	if err != nil || cleanedAmbig.Lifecycle != Deleted {
		t.Fatalf("Refresh(ambiguous with 404 delete) = (%+v, %v)", cleanedAmbig, err)
	}

	deleteManaged := func(record Record) (Record, error) {
		claimed, needsReconcile, err := env.store.ClaimForDelete(ctx, record.ID, record.ETag, env.now)
		if err != nil || !needsReconcile {
			return claimed.Record, err
		}
		return env.service.ReconcileClaimed(ctx, claimed)
	}

	mismatch := env.record(Succeeded, Active, "vid_mismatch")
	env.db.put(mismatch)
	afterMismatch, mismatchErr := deleteManaged(mismatch)
	if mismatchErr != nil || afterMismatch.Lifecycle != DeletePending || afterMismatch.ReconciliationError == nil || *afterMismatch.ReconciliationError != "provider_protocol_error" {
		t.Errorf("deletion receipt for another video left lifecycle %q (%v)", afterMismatch.Lifecycle, mismatchErr)
	}

	declined := env.record(Succeeded, Active, "vid_declined")
	env.db.put(declined)
	afterDeclined, declinedErr := deleteManaged(declined)
	if declinedErr != nil || afterDeclined.Lifecycle != DeletePending || afterDeclined.ReconciliationError == nil || *afterDeclined.ReconciliationError != "video_delete_not_confirmed" {
		t.Fatalf("managed delete declined = (%+v, %v)", afterDeclined, declinedErr)
	}

	serverErr := env.record(Succeeded, Active, "vid_500")
	env.db.put(serverErr)
	after500, providerErr := deleteManaged(serverErr)
	if providerErr != nil || after500.Lifecycle != DeletePending || after500.ReconciliationError == nil || *after500.ReconciliationError != string(upstream.ServerError) {
		t.Fatalf("managed delete hit a provider 500 = (%+v, %v)", after500, providerErr)
	}

	repeat := env.record(Succeeded, Active, "vid_repeat")
	env.db.put(repeat)
	deletedRepeat, deleteErr := deleteManaged(repeat)
	if deleteErr != nil || deletedRepeat.Lifecycle != Deleted {
		t.Fatalf("managed delete = (%+v, %v)", deletedRepeat, deleteErr)
	}
	repeated, repeatErr := deleteManaged(deletedRepeat)
	if repeatErr != nil || repeated.Lifecycle != Deleted {
		t.Fatalf("repeated managed delete = (%+v, %v)", repeated, repeatErr)
	}
}

func TestServiceContent(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/videos/vid_media/content" || r.URL.Query().Get("variant") != "thumbnail" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write([]byte("PNGDATA"))
	})
	ctx := t.Context()

	running := env.record(Running, Active, "vid_media")
	if _, err := env.service.Content(ctx, running, "video"); !errors.Is(err, ErrNoContent) {
		t.Fatalf("Content(running) = %v, want ErrNoContent", err)
	}
	deleted := env.record(Succeeded, Deleted, "vid_media")
	if _, err := env.service.Content(ctx, deleted, "video"); !errors.Is(err, ErrNoContent) {
		t.Fatalf("Content(deleted) = %v, want ErrNoContent", err)
	}

	ready := env.record(Succeeded, Active, "vid_media")
	artifact, err := env.service.Content(ctx, ready, "thumbnail")
	if err != nil {
		t.Fatalf("Content(ready) = %v", err)
	}
	defer func() { _ = env.spool.Remove(artifact.Handle) }()
	opened, err := env.spool.Open(artifact.Handle)
	if err != nil {
		t.Fatalf("Open artifact = %v", err)
	}
	defer func() { _ = opened.File.Close() }()
	data, err := io.ReadAll(opened.File)
	if err != nil || string(data) != "PNGDATA" || artifact.ContentType != "image/png" {
		t.Fatalf("artifact = (%q, %q, %v), want (PNGDATA, image/png, nil)", string(data), artifact.ContentType, err)
	}
}

func TestStoreRouteAuthoritiesBatch(t *testing.T) {
	t.Parallel()
	db := newStubDB()
	store := NewStore(db)
	projA := uuid.NewString()
	db.routes["strict-a"] = stubRoute{projectID: &projA, fidelity: []byte(`{"mode":"strict"}`)}
	db.routes["transformed-b"] = stubRoute{fidelity: []byte(`{"mode":"transformed"}`)}

	empty, err := store.RouteAuthorities(t.Context(), nil)
	if err != nil || len(empty) != 0 || db.routeBatchQueries != 0 {
		t.Fatalf("empty RouteAuthorities = (%v, %v), queries=%d", empty, err, db.routeBatchQueries)
	}

	got, err := store.RouteAuthorities(t.Context(), []string{"strict-a", "transformed-b", "strict-a", "", "missing"})
	if err != nil {
		t.Fatalf("RouteAuthorities error: %v", err)
	}
	if db.routeBatchQueries != 1 || db.routeBatchSlugs != 3 {
		t.Fatalf("batch route queries = %d (slugs=%d), want 1 (slugs=3)", db.routeBatchQueries, db.routeBatchSlugs)
	}
	if len(got) != 2 {
		t.Fatalf("len(got) = %d, want 2", len(got))
	}
	if got["strict-a"].Fidelity.Mode != routing.FidelityStrict || got["strict-a"].ProjectID == nil || *got["strict-a"].ProjectID != projA {
		t.Fatalf("strict-a = %+v", got["strict-a"])
	}
	if got["transformed-b"].Fidelity.Mode != routing.FidelityTransformed || got["transformed-b"].ProjectID != nil {
		t.Fatalf("transformed-b = %+v", got["transformed-b"])
	}
}

func TestServiceTargetsBatchDeduplicationAndIsolation(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})

	if got := env.service.Targets(t.Context(), nil); len(got) != 0 || env.db.pinBatchQueries != 0 {
		t.Fatalf("empty Targets = %v, queries=%d", got, env.db.pinBatchQueries)
	}

	r1 := env.record(Queued, Active, "vid_1")
	r2 := env.record(Running, Active, "vid_2")
	r3 := env.record(Queued, Active, "vid_3")
	r3.SlotID = uuid.NewString() // invalid slot on same valid pin key
	r4 := env.record(Queued, Active, "vid_4")
	r4.RuntimeGenerationID = "not-a-uuid" // invalid UUID must not poison sibling lookup
	r5 := env.record(Queued, Active, "vid_5")
	r5.RuntimeGenerationID = uuid.NewString() // missing release

	results := env.service.Targets(t.Context(), []Record{r1, r2, r3, r4, r5})
	if len(results) != 5 {
		t.Fatalf("len(results) = %d, want 5", len(results))
	}
	// r1, r2, r3 share 1 unique pinKey; r4 is skipped (bad UUID); r5 has 1 unique pinKey -> 2 keys in 1 query.
	if env.db.pinBatchQueries != 1 || env.db.pinBatchKeys != 2 {
		t.Fatalf("pin batch queries = %d (keys=%d), want 1 (keys=2)", env.db.pinBatchQueries, env.db.pinBatchKeys)
	}
	for _, idx := range []int{0, 1} {
		if results[idx].Err != nil || results[idx].Resolved.Provider.ID != env.providerID || results[idx].Resolved.Slot.ID != env.slotID {
			t.Fatalf("results[%d] = %+v, want valid resolved target", idx, results[idx])
		}
	}
	for _, idx := range []int{2, 3, 4} {
		var unavailable *Unavailable
		if !errors.As(results[idx].Err, &unavailable) || unavailable.Code != "media_job_runtime_unavailable" {
			t.Fatalf("results[%d].Err = %v, want media_job_runtime_unavailable", idx, results[idx].Err)
		}
	}
}
