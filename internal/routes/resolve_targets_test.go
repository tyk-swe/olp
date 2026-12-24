package routes

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/platform/database"
	"github.com/tyk-swe/olp/internal/providers/catalog"
	"github.com/tyk-swe/olp/internal/routing"
)

type resolvedRow struct {
	id         string
	providerID string
	name       string
	upstream   string
	state      string
	published  bool
	operations []string
	vendorID   string
	kind       string
	canonical  string
}

type fakeResolvedRows struct {
	pgx.Rows
	rows []resolvedRow
	idx  int
}

func (r *fakeResolvedRows) Next() bool {
	if r.idx >= len(r.rows) {
		return false
	}
	r.idx++
	return true
}

func (r *fakeResolvedRows) Close()     {}
func (r *fakeResolvedRows) Err() error { return nil }

func (r *fakeResolvedRows) Scan(dest ...any) error {
	row := r.rows[r.idx-1]
	*dest[0].(*string) = row.id
	*dest[1].(*string) = row.providerID
	*dest[2].(*string) = row.name
	*dest[3].(*string) = row.upstream
	*dest[4].(*string) = row.state
	*dest[5].(*bool) = row.published
	*dest[6].(*[]string) = row.operations
	*dest[7].(*string) = row.vendorID
	*dest[8].(*string) = row.kind
	*dest[9].(*string) = row.canonical
	return nil
}

type targetLookupQueryer struct {
	database.Queryer
	rowsByID map[string]resolvedRow
	calls    int
	lastSQL  string
	lastIDs  []string
}

func (q *targetLookupQueryer) Query(_ context.Context, sql string, args ...any) (pgx.Rows, error) {
	q.calls++
	q.lastSQL = sql
	var ids []string
	if len(args) > 0 {
		ids, _ = args[0].([]string)
	}
	q.lastIDs = slices.Clone(ids)
	rows := make([]resolvedRow, 0, len(ids))
	for _, id := range ids {
		if row, ok := q.rowsByID[id]; ok {
			rows = append(rows, row)
		}
	}
	return &fakeResolvedRows{rows: rows}, nil
}

func TestResolveTargetsEmptySkipsQuery(t *testing.T) {
	t.Parallel()
	for _, targets := range [][]routing.PublishedTarget{nil, {}} {
		q := &targetLookupQueryer{}
		got, err := resolveTargets(t.Context(), q, targets, nil)
		if err != nil {
			t.Fatalf("resolveTargets(%v) error = %v", targets, err)
		}
		if len(got) != 0 {
			t.Fatalf("resolveTargets(%v) returned %d entries, want 0", targets, len(got))
		}
		if q.calls != 0 {
			t.Fatalf("resolveTargets(%v) executed %d queries, want 0", targets, q.calls)
		}
	}
}

func TestResolveTargetsDeduplicatesIDsAndOmitsUnusedColumns(t *testing.T) {
	t.Parallel()
	reference, err := catalog.Embedded()
	if err != nil {
		t.Fatal(err)
	}

	activePubID := uuid.NewString()
	activeEmptyOpsID := uuid.NewString()
	activeUnpubID := uuid.NewString()
	inactiveID := uuid.NewString()
	noRevisionID := uuid.NewString()
	providerID := uuid.NewString()

	q := &targetLookupQueryer{
		rowsByID: map[string]resolvedRow{
			activePubID: {
				id: activePubID, providerID: providerID, name: "openai-main", upstream: "gpt-4o",
				state: "active", published: true, operations: []string{"generation", "embeddings"},
				vendorID: "", kind: "openai",
			},
			activeEmptyOpsID: {
				id: activeEmptyOpsID, providerID: providerID, name: "openai-main", upstream: "gpt-empty",
				state: "active", published: true, operations: []string{},
				vendorID: "openai", kind: "openai",
			},
			activeUnpubID: {
				id: activeUnpubID, providerID: providerID, name: "openai-main", upstream: "gpt-unpub",
				state: "active", published: false, operations: []string{},
				vendorID: "openai", kind: "openai",
			},
			inactiveID: {
				id: inactiveID, providerID: uuid.NewString(), name: "openai-disabled", upstream: "gpt-4o",
				state: "disabled", published: true, operations: []string{"generation"},
				vendorID: "openai", kind: "openai",
			},
			noRevisionID: {
				id: noRevisionID, providerID: uuid.NewString(), name: "openai-draft", upstream: "gpt-4o",
				state: "active", published: false, operations: []string{},
				vendorID: "", kind: "openai",
			},
		},
	}

	targets := []routing.PublishedTarget{
		{ID: uuid.NewString(), ProviderModelID: activePubID},
		{ID: uuid.NewString(), ProviderModelID: activeEmptyOpsID},
		{ID: uuid.NewString(), ProviderModelID: activePubID}, // duplicate
		{ID: uuid.NewString(), ProviderModelID: activeUnpubID},
		{ID: uuid.NewString(), ProviderModelID: inactiveID},
		{ID: uuid.NewString(), ProviderModelID: noRevisionID},
		{ID: uuid.NewString(), ProviderModelID: activeEmptyOpsID}, // duplicate
	}

	got, err := resolveTargets(t.Context(), q, targets, reference)
	if err != nil {
		t.Fatalf("resolveTargets error = %v", err)
	}
	if q.calls != 1 {
		t.Fatalf("resolveTargets made %d queries, want 1", q.calls)
	}
	wantIDs := []string{activePubID, activeEmptyOpsID, activeUnpubID, inactiveID, noRevisionID}
	if !slices.Equal(q.lastIDs, wantIDs) {
		t.Fatalf("queried IDs = %v, want deduplicated %v", q.lastIDs, wantIDs)
	}
	lowerSQL := strings.ToLower(q.lastSQL)
	for _, forbidden := range []string{"r.slots", "auth_mode", "provider_credentials"} {
		if strings.Contains(lowerSQL, forbidden) {
			t.Errorf("SQL query must not reference %q: %s", forbidden, q.lastSQL)
		}
	}

	if r := got[activePubID]; !r.available() || !r.Published || !r.Operations["generation"] || !r.Operations["embeddings"] || len(r.Operations) != 2 {
		t.Errorf("active published target = %+v, want available with generation & embeddings", r)
	}
	if r := got[activeEmptyOpsID]; r.available() || !r.Published || len(r.Operations) != 0 {
		t.Errorf("empty-ops target = %+v, want published=true, available=false", r)
	}
	if r := got[activeUnpubID]; r.available() || r.Published || len(r.Operations) != 0 {
		t.Errorf("unpublished target = %+v, want published=false, available=false", r)
	}
	if r := got[inactiveID]; r.available() || !r.Published || !r.Operations["generation"] {
		t.Errorf("inactive provider target = %+v, want published=true, available=false", r)
	}
	if r := got[noRevisionID]; r.available() || r.Published || len(r.Operations) != 0 {
		t.Errorf("no-revision target = %+v, want published=false, available=false", r)
	}
}

func TestResolveTargetsCallersPreserveAvailabilityAndValidation(t *testing.T) {
	t.Parallel()
	live := map[string]*resolved{
		"ok": {
			ProviderID: "p1", ProviderName: "Live Provider", ProviderModel: "gpt-4o",
			ProviderState: "active", Published: true, Operations: map[string]bool{"generation": true},
		},
		"inactive": {
			ProviderID: "p2", ProviderName: "Paused", ProviderModel: "gpt-4o",
			ProviderState: "disabled", Published: true, Operations: map[string]bool{"generation": true},
		},
		"unpublished": {
			ProviderID: "p1", ProviderName: "Live Provider", ProviderModel: "gpt-old",
			ProviderState: "active", Published: false, Operations: map[string]bool{},
		},
		"no-cap": {
			ProviderID: "p1", ProviderName: "Live Provider", ProviderModel: "embed-only",
			ProviderState: "active", Published: true, Operations: map[string]bool{"embeddings": true},
		},
	}

	view := targetJSON(routing.PublishedTarget{
		ID: "t1", ProviderModelID: "ok", ProviderID: "stale", ProviderName: "Stale", ProviderModel: "stale",
	}, live["ok"])
	if !view.Available || view.ProviderID != "p1" || view.ProviderName != "Live Provider" || view.ProviderModel != "gpt-4o" {
		t.Fatalf("unexpected targetJSON for live target: %+v", view)
	}
	missingView := targetJSON(routing.PublishedTarget{
		ID: "t2", ProviderModelID: "missing", ProviderID: "orig", ProviderName: "Orig", ProviderModel: "orig-model",
	}, live["missing"])
	if missingView.Available || missingView.ProviderID != "orig" || missingView.ProviderName != "Orig" || missingView.ProviderModel != "orig-model" {
		t.Fatalf("unexpected targetJSON for missing target: %+v", missingView)
	}

	route := routing.Route{Operations: []string{"generation"}}
	published, err := publicationTargets(route, []routing.PublishedTarget{{ID: "t1", ProviderModelID: "ok"}}, live)
	if err != nil || len(published) != 1 || published[0].ProviderName != "Live Provider" || published[0].ProviderModel != "gpt-4o" {
		t.Fatalf("publicationTargets(ok) = %+v, %v", published, err)
	}

	for _, tc := range []struct {
		modelID  string
		wantCode string
	}{
		{"missing", "target_unknown"},
		{"inactive", "provider_not_active"},
		{"unpublished", "model_not_published"},
		{"no-cap", "capability_not_published"},
	} {
		_, err := publicationTargets(route, []routing.PublishedTarget{{ID: "t", ProviderModelID: tc.modelID}}, live)
		if p, ok := errors.AsType[*problem.Problem](err); !ok || p.Code != tc.wantCode {
			t.Errorf("publicationTargets(%s) err = %v, want problem %q", tc.modelID, err, tc.wantCode)
		}
	}
}

func BenchmarkResolveTargets100Targets2000ModelCatalog(b *testing.B) {
	providerID := uuid.NewString()
	catalogModels := make([]routing.RevisionModel, 2000)
	for i := range catalogModels {
		catalogModels[i] = routing.RevisionModel{
			ID:            uuid.NewString(),
			UpstreamModel: fmt.Sprintf("model-%04d", i),
			DisplayName:   fmt.Sprintf("Model %04d", i),
			Capabilities: []routing.RevisionCapability{
				{Operation: "generation", Surface: "openai", Mode: "unary", Source: "certified"},
				{Operation: "generation", Surface: "openai", Mode: "streaming", Source: "certified"},
			},
		}
	}

	targets := make([]routing.PublishedTarget, 100)
	rows := make([]resolvedRow, 100)
	var bytesPerQuery int64
	for i := range targets {
		m := catalogModels[i*20]
		targets[i] = routing.PublishedTarget{
			ID:              uuid.NewString(),
			ProviderModelID: m.ID,
			ProviderID:      providerID,
			ProviderName:    "openai-shared",
			ProviderModel:   m.UpstreamModel,
		}
		rows[i] = resolvedRow{
			id:         m.ID,
			providerID: providerID,
			name:       "openai-shared",
			upstream:   m.UpstreamModel,
			state:      "active",
			published:  true,
			operations: []string{"generation"},
			vendorID:   "openai",
			kind:       "openai",
		}
		bytesPerQuery += int64(1 + len("generation"))
	}
	q := &fixedResolvedQueryer{rows: rows}

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		got, err := resolveTargets(b.Context(), q, targets, nil)
		if err != nil || len(got) != 100 {
			b.Fatalf("got %d, err %v", len(got), err)
		}
	}
	b.ReportMetric(float64(bytesPerQuery), "query-bytes/op")
}

type fixedResolvedQueryer struct {
	database.Queryer
	rows []resolvedRow
}

func (q *fixedResolvedQueryer) Query(_ context.Context, _ string, _ ...any) (pgx.Rows, error) {
	return &fakeResolvedRows{rows: q.rows}, nil
}
