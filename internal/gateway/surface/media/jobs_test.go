package media

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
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
	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/gateway/kernel"
	"github.com/tyk-swe/olp/internal/gateway/quota"
	"github.com/tyk-swe/olp/internal/media"
	"github.com/tyk-swe/olp/internal/media/jobs"
	"github.com/tyk-swe/olp/internal/media/transport"
	"github.com/tyk-swe/olp/internal/platform/egress"
	"github.com/tyk-swe/olp/internal/platform/staging"
	"github.com/tyk-swe/olp/internal/release"
	"github.com/tyk-swe/olp/internal/routing"
)

func TestVideoJobFailuresAndStates(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		kind   jobs.Kind
		status int
		code   string
	}{
		{jobs.KindInvalid, 400, "invalid_request"},
		{jobs.KindNotFound, 404, "media_job_not_found"},
		{jobs.KindChanged, 409, "media_job_changed"},
		{jobs.KindConflict, 409, "media_job_upstream_conflict"},
	} {
		got := jobError(fmt.Errorf("lookup: %w", &jobs.Error{Kind: tc.kind, Message: "bad cursor"}))
		if got.Status != tc.status || got.Code != tc.code {
			t.Errorf("%v mapped to %+v", tc.kind, got)
		}
	}
	for state, status := range map[jobs.State]string{jobs.Queued: "queued", jobs.Running: "in_progress", jobs.Succeeded: "completed", jobs.Failed: "failed", jobs.Cancelled: "cancelled"} {
		got := mediaJobResult(&jobs.Record{State: state, CreatedAt: time.Unix(100, 0), ExpiresAt: new(time.Unix(300, 0))})
		if got.Status != status || got.CreatedAt == nil || *got.CreatedAt != 100 || got.CompletedAt != nil ||
			got.ExpiresAt == nil || *got.ExpiresAt != 300 {
			t.Errorf("%s projected as %+v", state, got)
		}
	}
}

func TestStrictVideoPollRequiresPinnedIdentity(t *testing.T) {
	t.Parallel()
	job := media.VideoGet{ID: "native"}
	record := &jobs.Record{StrictContract: true, UpstreamJobID: new("native"), UpstreamModel: "served", ProviderID: "provider", ProviderRevisionID: "revision"}
	target := jobs.Resolved{Target: transport.Target{Config: connectors.Config{Kind: connectors.KindOpenAI, AuthMode: connectors.AuthAPIKey}}}
	template, err := videoJobContract(record, target, job)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"native", "another"} {
		doc, err := oif.ParseJSON([]byte(`{"object":"video","id":"`+id+`","model":"served","status":"queued"}`), oif.Limits{})
		if err != nil {
			t.Fatal(err)
		}
		if err := strictVideoResult(template, job, record, &transport.Result{Source: doc}); (err == nil) != (id == "native") {
			t.Errorf("poll %s %v", id, err)
		}
	}
	if err := strictVideoResult(template, job, record, &transport.Result{}); err == nil {
		t.Error("accepted poll with no native result")
	}
}

func TestShouldPollListRecord(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 5, 1, 12, 0, 10, 0, time.UTC)
	validID := "vid_123"
	withinGate := now.Add(-jobs.PollGate + time.Second)
	atGate := now.Add(-jobs.PollGate)
	pastGate := now.Add(-jobs.PollGate - time.Second)

	for _, tc := range []struct {
		name   string
		record jobs.Record
		want   bool
	}{
		{"queued with nil last_polled_at", jobs.Record{State: jobs.Queued, UpstreamJobID: &validID}, true},
		{"running at exact poll gate boundary", jobs.Record{State: jobs.Running, UpstreamJobID: &validID, LastPolledAt: &atGate}, true},
		{"running past poll gate", jobs.Record{State: jobs.Running, UpstreamJobID: &validID, LastPolledAt: &pastGate}, true},
		{"queued within poll gate", jobs.Record{State: jobs.Queued, UpstreamJobID: &validID, LastPolledAt: &withinGate}, false},
		{"succeeded state skipped", jobs.Record{State: jobs.Succeeded, UpstreamJobID: &validID, LastPolledAt: &pastGate}, false},
		{"failed state skipped", jobs.Record{State: jobs.Failed, UpstreamJobID: &validID, LastPolledAt: &pastGate}, false},
		{"missing upstream id skipped", jobs.Record{State: jobs.Queued, LastPolledAt: &pastGate}, false},
		{"invalid upstream id skipped", jobs.Record{State: jobs.Queued, UpstreamJobID: new(" bad id "), LastPolledAt: &pastGate}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			id, ok := shouldPollListRecord(tc.record, now)
			if ok != tc.want || (ok && id != validID) {
				t.Fatalf("shouldPollListRecord = (%q, %v), want (%v)", id, ok, tc.want)
			}
		})
	}
}

func TestBoundedPoolParallelismCapAndCancellation(t *testing.T) {
	t.Parallel()

	t.Run("runs concurrently up to worker cap", func(t *testing.T) {
		t.Parallel()
		const total = 40
		const capWorkers = 8
		var inFlight, maxInFlight, done atomic.Int64

		boundedPool(t.Context(), total, capWorkers, func(_ context.Context, _ int) {
			cur := inFlight.Add(1)
			for {
				prev := maxInFlight.Load()
				if cur <= prev || maxInFlight.CompareAndSwap(prev, cur) {
					break
				}
			}
			time.Sleep(15 * time.Millisecond)
			inFlight.Add(-1)
			done.Add(1)
		})

		if done.Load() != total {
			t.Fatalf("completed %d items, want %d", done.Load(), total)
		}
		if maxInFlight.Load() < 2 {
			t.Fatalf("max in-flight = %d, expected parallel execution (>1)", maxInFlight.Load())
		}
		if maxInFlight.Load() > capWorkers {
			t.Fatalf("max in-flight = %d, exceeded worker cap %d", maxInFlight.Load(), capWorkers)
		}
	})

	t.Run("cancels remaining work immediately on error", func(t *testing.T) {
		t.Parallel()
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		var started atomic.Int64

		boundedPool(ctx, 200, 8, func(wctx context.Context, i int) {
			started.Add(1)
			if i == 0 {
				cancel()
				return
			}
			select {
			case <-wctx.Done():
			case <-time.After(2 * time.Second):
			}
		})

		if started.Load() >= 100 {
			t.Fatalf("started %d items after immediate cancel, expected early stop", started.Load())
		}
	})
}

type listStubRow struct {
	err    error
	values []any
}

func (r listStubRow) Scan(dest ...any) error {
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
		case *jobs.State:
			*d = r.values[i].(jobs.State)
		case *jobs.Lifecycle:
			*d = r.values[i].(jobs.Lifecycle)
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
			return fmt.Errorf("unsupported scan type %T", dest[i])
		}
	}
	return nil
}

type listStubRows struct {
	pgx.Rows
	rows   [][]any
	idx    int
	closed bool
}

func (r *listStubRows) Close()                                       { r.closed = true }
func (r *listStubRows) Err() error                                   { return nil }
func (r *listStubRows) CommandTag() pgconn.CommandTag                { return pgconn.CommandTag{} }
func (r *listStubRows) FieldDescriptions() []pgconn.FieldDescription { return nil }
func (r *listStubRows) RawValues() [][]byte                          { return nil }
func (r *listStubRows) Conn() *pgx.Conn                              { return nil }
func (r *listStubRows) Values() ([]any, error)                       { return r.rows[r.idx-1], nil }
func (r *listStubRows) Next() bool {
	if r.closed || r.idx >= len(r.rows) {
		return false
	}
	r.idx++
	return true
}
func (r *listStubRows) Scan(dest ...any) error {
	return listStubRow{values: r.rows[r.idx-1]}.Scan(dest...)
}

type listStubDB struct {
	mu               sync.Mutex
	records          map[string]jobs.Record
	snapshots        map[string][]byte
	routes           map[string][]byte
	singleRouteReads atomic.Int64
	batchRouteReads  atomic.Int64
	singlePinReads   atomic.Int64
	batchPinReads    atomic.Int64
	refreshUpdates   atomic.Int64
}

func (db *listStubDB) Exec(_ context.Context, _ string, _ ...any) (pgconn.CommandTag, error) {
	return pgconn.CommandTag{}, errors.New("unexpected Exec")
}

func (db *listStubDB) Begin(_ context.Context) (pgx.Tx, error) {
	return nil, errors.New("unexpected Begin")
}

func (db *listStubDB) Query(_ context.Context, sql string, args ...any) (pgx.Rows, error) {
	db.mu.Lock()
	defer db.mu.Unlock()
	switch {
	case strings.Contains(sql, "FROM unnest($1::uuid[], $2::text[], $3::text[])"):
		db.batchPinReads.Add(1)
		genIDs := args[0].([]string)
		providerIDs := args[1].([]string)
		routeSlugs := args[2].([]string)
		rows := make([][]any, 0, len(genIDs))
		for i := range genIDs {
			snap, ok := db.snapshots[genIDs[i]]
			if !ok {
				continue
			}
			rows = append(rows, []any{genIDs[i], providerIDs[i], routeSlugs[i], snap})
		}
		return &listStubRows{rows: rows}, nil
	case strings.Contains(sql, "FROM olp.routes r") && strings.Contains(sql, "WHERE r.slug = ANY($1::text[])"):
		db.batchRouteReads.Add(1)
		slugs := args[0].([]string)
		rows := make([][]any, 0, len(slugs))
		for _, slug := range slugs {
			fidelity, ok := db.routes[slug]
			if !ok {
				continue
			}
			var proj *string
			rows = append(rows, []any{slug, proj, fidelity})
		}
		return &listStubRows{rows: rows}, nil
	}
	return nil, errors.New("unexpected Query: " + sql)
}

func (db *listStubDB) QueryRow(_ context.Context, sql string, args ...any) pgx.Row {
	db.mu.Lock()
	defer db.mu.Unlock()
	switch {
	case strings.Contains(sql, "FROM olp.routes r"):
		db.singleRouteReads.Add(1)
		return listStubRow{err: errors.New("unexpected single RouteAuthority query")}
	case strings.Contains(sql, "FROM olp.runtime_releases"):
		db.singlePinReads.Add(1)
		return listStubRow{err: errors.New("unexpected single readPin query")}
	case strings.Contains(sql, "progress_percent = CASE"):
		db.refreshUpdates.Add(1)
		id, nextState := args[0].(string), jobs.State(args[1].(string))
		progress, expires := args[2].(*float32), args[3].(*time.Time)
		failure, polled := args[4].(*string), args[5].(time.Time)
		r, ok := db.records[id]
		if !ok {
			return listStubRow{err: pgx.ErrNoRows}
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
		db.records[id] = r
		return listStubRow{values: []any{
			r.ID, r.UpstreamJobID, r.APIKeyID, r.ProjectID, r.ProviderID,
			r.ProviderName, r.UpstreamModel, r.RouteSlug, r.Operation, r.Surface, r.State, r.Lifecycle,
			r.ProgressPercent, r.ExpiresAt, r.ErrorClass, r.CompletedAt, r.LastPolledAt,
			r.ReconciliationError, r.DeletedAt, r.RuntimeGenerationID, r.ProviderRevisionID,
			r.CredentialVersionID, r.SlotID, r.ReconciliationClaimID,
			r.ReconciliationAttempts, r.NextReconciliationAt, r.LastReconciliationAt, r.ETag,
			r.CreatedAt, r.UpdatedAt, r.StrictContract, r.CallerCredential,
		}}
	}
	return listStubRow{err: errors.New("unexpected QueryRow: " + sql)}
}

type listStubCreds struct{}

func (listStubCreds) Eligibility(string) routing.Eligibility { return routing.Eligible }
func (listStubCreds) Secret(context.Context, *release.Release, string) ([]byte, int64, error) {
	return []byte("sk-test"), 1, nil
}
func (listStubCreds) NetworkSecret(context.Context, *release.Release, string, string) ([]byte, error) {
	return nil, nil
}

type listStubRuntime struct {
	stubRuntime
	rel *release.Release
}

func (r listStubRuntime) Release() *release.Release { return r.rel }

type listRefreshHarness struct {
	surface    surface
	entry      *kernel.Admission
	db         *listStubDB
	now        time.Time
	genID      string
	providerID string
	revID      string
	credID     string
	slotID     string
	limitedID  string
}

func newListRefreshHarness(t testing.TB, handler http.HandlerFunc) *listRefreshHarness {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)

	log := slog.New(slog.DiscardHandler)
	spool, err := staging.NewSpool(t.TempDir(), staging.MinCapacityBytes, log)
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
		Log:              log,
	})

	now := time.Date(2026, 5, 1, 12, 0, 10, 0, time.UTC)
	db := &listStubDB{
		records:   map[string]jobs.Record{},
		snapshots: map[string][]byte{},
		routes: map[string][]byte{
			"studio":            []byte(`{"mode":"transformed"}`),
			"studio-strict":     []byte(`{"mode":"strict"}`),
			"studio-downgraded": []byte(`{"mode":"transformed"}`),
		},
	}
	h := &listRefreshHarness{
		db:         db,
		now:        now,
		genID:      uuid.NewString(),
		providerID: uuid.NewString(),
		revID:      uuid.NewString(),
		credID:     uuid.NewString(),
		slotID:     uuid.NewString(),
		limitedID:  uuid.NewString(),
	}
	snap, err := json.Marshal(map[string]any{
		"providers": map[string]any{h.providerID: map[string]any{
			"id":                h.providerID,
			"revision_id":       h.revID,
			"name":              "video",
			"vendor_id":         "openai",
			"kind":              "openai_compatible",
			"profile_id":        "compatible-chat",
			"profile_revision":  "1",
			"active_credential": h.credID,
			"endpoint":          srv.URL,
			"slots": []map[string]any{
				{"id": h.slotID, "credential_id": h.credID},
				{"id": h.limitedID, "credential_id": h.credID, "requests_per_minute": 1},
			},
		}},
		"routes": map[string]any{
			"studio": map[string]any{
				"slug": "studio", "revision_id": uuid.NewString(), "overall_timeout": 5000,
				"targets": []routing.Target{{ProviderID: h.providerID, ProviderModel: "sora-2"}},
			},
			"studio-strict": map[string]any{
				"slug": "studio-strict", "revision_id": uuid.NewString(), "overall_timeout": 5000,
				"targets": []routing.Target{{ProviderID: h.providerID, ProviderModel: "sora-2"}},
			},
			"studio-downgraded": map[string]any{
				"slug": "studio-downgraded", "revision_id": uuid.NewString(), "overall_timeout": 5000,
				"targets": []routing.Target{{ProviderID: h.providerID, ProviderModel: "sora-2"}},
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	db.snapshots[h.genID] = snap

	store := jobs.NewStore(db)
	svc := jobs.New(jobs.Deps{
		Store:       store,
		Transport:   mt,
		Credentials: listStubCreds{},
		Now:         func() time.Time { return h.now },
	})
	rel, err := release.NewRelease(h.genID, 1, &routing.Snapshot{Generation: routing.Generation{ID: h.genID, Ordinal: 1}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	gw := kernel.New(kernel.Options{
		Runtime: listStubRuntime{rel: rel},
		Egress:  policy,
		Log:     log,
		Now:     func() time.Time { return h.now },
		Getenv:  func(string) string { return "" },
	}, kernel.Config{})
	h.entry = gw.Entry
	h.surface = surface{
		kernel: Dependencies{
			Entry: gw.Entry, Plan: gw.Plan, Execute: gw.Execute,
			Settle: gw.Settle, ResolveSlotSecrets: gw.Services.ResolveSlotSecrets, Log: log,
		},
		deps:      &Deps{Transport: mt, Jobs: svc, Store: store},
		spool:     spool,
		admission: quota.NewAdmission(nil, nil, nil, log),
	}
	return h
}

func (h *listRefreshHarness) makeRecord(upstreamID, routeSlug string, strict bool, state jobs.State, lastPolled *time.Time) jobs.Record {
	r := jobs.Record{
		ID:                  uuid.NewString(),
		UpstreamJobID:       &upstreamID,
		APIKeyID:            uuid.NewString(),
		ProviderID:          h.providerID,
		ProviderName:        "video",
		UpstreamModel:       "sora-2",
		RouteSlug:           routeSlug,
		Operation:           media.OpVideoCreate,
		Surface:             "openai",
		State:               state,
		Lifecycle:           jobs.Active,
		LastPolledAt:        lastPolled,
		RuntimeGenerationID: h.genID,
		ProviderRevisionID:  h.revID,
		CredentialVersionID: &h.credID,
		SlotID:              h.slotID,
		ETag:                uuid.NewString(),
		CreatedAt:           h.now.Add(-time.Minute),
		UpdatedAt:           h.now.Add(-time.Minute),
	}
	r.StrictContract = strict
	h.db.mu.Lock()
	h.db.records[r.ID] = r
	h.db.mu.Unlock()
	return r
}

func TestRefreshListRecordsBatchingConcurrencyOrderAndCancellation(t *testing.T) {
	t.Parallel()

	t.Run("batches queries, honors poll gate and strict contract, preserves order, bounds concurrency", func(t *testing.T) {
		t.Parallel()
		var inFlight, maxInFlight, upstreamCalls atomic.Int64
		h := newListRefreshHarness(t, func(w http.ResponseWriter, r *http.Request) {
			cur := inFlight.Add(1)
			for {
				prev := maxInFlight.Load()
				if cur <= prev || maxInFlight.CompareAndSwap(prev, cur) {
					break
				}
			}
			upstreamCalls.Add(1)
			time.Sleep(15 * time.Millisecond)
			inFlight.Add(-1)
			id := strings.TrimPrefix(r.URL.Path, "/videos/")
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"id":"`+id+`","object":"video","status":"completed","model":"sora-2","progress":100}`)
		})

		stale := h.now.Add(-jobs.PollGate - time.Second)
		fresh := h.now.Add(-time.Second)

		items := make([]jobs.Record, 0, 24)
		// 18 stale polling jobs (mix of non-strict and valid strict)
		for i := range 18 {
			route, strict := "studio", false
			if i%3 == 0 {
				route, strict = "studio-strict", true
			}
			items = append(items, h.makeRecord(fmt.Sprintf("vid_%02d", i), route, strict, jobs.Queued, &stale))
		}
		// 2 fresh polling jobs within PollGate (must be skipped)
		items = append(items, h.makeRecord("vid_fresh_1", "studio", false, jobs.Queued, &fresh))
		items = append(items, h.makeRecord("vid_fresh_2", "studio-strict", true, jobs.Running, &fresh))
		// 1 strict job whose route was downgraded to transformed (must be skipped)
		items = append(items, h.makeRecord("vid_downgraded", "studio-downgraded", true, jobs.Queued, &stale))
		// 1 already completed job (must be skipped)
		items = append(items, h.makeRecord("vid_done", "studio", false, jobs.Succeeded, &stale))

		wantOrder := make([]string, len(items))
		for i, r := range items {
			wantOrder[i] = r.ID
		}

		w := httptest.NewRecorder()
		x := h.entry.SessionCall(w, httptest.NewRequest(http.MethodGet, "/v1/videos", nil), wire.VideoList, "unary")
		refreshed, err := h.surface.refreshListRecords(t.Context(), x, items, 6)
		if err != nil {
			t.Fatalf("refreshListRecords error: %+v", err)
		}

		// Verify exact page order preserved.
		gotOrder := make([]string, len(refreshed))
		for i, r := range refreshed {
			gotOrder[i] = r.ID
		}
		if !slices.Equal(gotOrder, wantOrder) {
			t.Fatalf("page order changed: got %v, want %v", gotOrder, wantOrder)
		}
		for i := range 18 {
			if refreshed[i].State != jobs.Succeeded {
				t.Fatalf("refreshed[%d].State = %q, want succeeded", i, refreshed[i].State)
			}
		}
		for i := 18; i < 21; i++ {
			if refreshed[i].State == jobs.Succeeded {
				t.Fatalf("skipped item %d unexpectedly transitioned to succeeded", i)
			}
		}

		// Assert batched DB query counts: 1 route query, 1 pin query, 0 single queries.
		if h.db.singleRouteReads.Load() != 0 || h.db.singlePinReads.Load() != 0 {
			t.Fatalf("unexpected single queries: route=%d pin=%d", h.db.singleRouteReads.Load(), h.db.singlePinReads.Load())
		}
		if h.db.batchRouteReads.Load() != 1 {
			t.Fatalf("batchRouteReads = %d, want 1", h.db.batchRouteReads.Load())
		}
		if h.db.batchPinReads.Load() != 1 {
			t.Fatalf("batchPinReads = %d, want 1", h.db.batchPinReads.Load())
		}
		if upstreamCalls.Load() != 18 || h.db.refreshUpdates.Load() != 18 {
			t.Fatalf("upstreamCalls=%d refreshUpdates=%d, want 18 each", upstreamCalls.Load(), h.db.refreshUpdates.Load())
		}
		if maxInFlight.Load() < 2 || maxInFlight.Load() > 6 {
			t.Fatalf("maxInFlight = %d, want in [2, 6]", maxInFlight.Load())
		}
	})

	t.Run("cancels wave early on fatal limits error and records sibling attempts", func(t *testing.T) {
		t.Parallel()
		var upstreamCalls atomic.Int64
		h := newListRefreshHarness(t, func(w http.ResponseWriter, r *http.Request) {
			upstreamCalls.Add(1)
			select {
			case <-r.Context().Done():
				return
			case <-time.After(150 * time.Millisecond):
			}
			id := strings.TrimPrefix(r.URL.Path, "/videos/")
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"id":"`+id+`","object":"video","status":"completed","model":"sora-2","progress":100}`)
		})

		stale := h.now.Add(-jobs.PollGate - time.Second)
		items := make([]jobs.Record, 20)
		for i := range items {
			items[i] = h.makeRecord(fmt.Sprintf("vid_%02d", i), "studio", false, jobs.Queued, &stale)
		}
		// Item 2 uses the rate-limited slot on an unready Admission -> triggers fatal ClassLimitsUnavailable.
		items[2].SlotID = h.limitedID

		w := httptest.NewRecorder()
		x := h.entry.SessionCall(w, httptest.NewRequest(http.MethodGet, "/v1/videos", nil), wire.VideoList, "unary")
		_, refreshErr := h.surface.refreshListRecords(t.Context(), x, items, 4)
		if refreshErr == nil || refreshErr.Code != "distributed_limits_unavailable" {
			t.Fatalf("refreshErr = %+v, want distributed_limits_unavailable", refreshErr)
		}
		if upstreamCalls.Load() >= 20 {
			t.Fatalf("upstreamCalls = %d, expected early cancellation before all 20 items", upstreamCalls.Load())
		}
	})
}

func BenchmarkVideoListRefreshFanout(b *testing.B) {
	const simulatedLatency = 2 * time.Millisecond
	for _, count := range []int{20, 100} {
		for _, workers := range []int{1, videoListWorkers} {
			name := fmt.Sprintf("items=%d/workers=%d", count, workers)
			b.Run(name, func(b *testing.B) {
				h := newListRefreshHarness(b, func(w http.ResponseWriter, r *http.Request) {
					time.Sleep(simulatedLatency)
					id := strings.TrimPrefix(r.URL.Path, "/videos/")
					w.Header().Set("Content-Type", "application/json")
					_, _ = io.WriteString(w, `{"id":"`+id+`","object":"video","status":"in_progress","model":"sora-2","progress":50}`)
				})
				stale := h.now.Add(-jobs.PollGate - time.Second)
				items := make([]jobs.Record, count)
				for i := range count {
					items[i] = h.makeRecord(fmt.Sprintf("vid_%03d", i), "studio", false, jobs.Running, &stale)
				}
				b.ResetTimer()
				for b.Loop() {
					w := httptest.NewRecorder()
					x := h.entry.SessionCall(w, httptest.NewRequest(http.MethodGet, "/v1/videos", nil), wire.VideoList, "unary")
					if _, err := h.surface.refreshListRecords(b.Context(), x, items, workers); err != nil {
						b.Fatalf("refreshListRecords failed: %+v", err)
					}
				}
			})
		}
	}
}
