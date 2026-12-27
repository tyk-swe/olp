package providers

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/domain/ids"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/platform/egress"
	"github.com/tyk-swe/olp/internal/providers/connection"
	"github.com/tyk-swe/olp/internal/providers/probe"
)

func TestSetModelsRequiresExplicitEligibility(t *testing.T) {
	t.Parallel()

	for _, suffix := range []string{"", `,"enabled":null`} {
		body := `{"model_ids":["` + ids.New() + `"]` + suffix + `}`
		r := httptest.NewRequest("PATCH", "/", strings.NewReader(body))
		r.SetPathValue("provider_id", ids.New())
		_, err := (&Server{}).setModels(r, authz.Principal{})
		if p, ok := errors.AsType[*problem.Problem](err); !ok || p.Status != 422 || p.Field != "enabled" {
			t.Fatalf("expected an enabled validation error for %s, got %v", body, err)
		}
	}
}

func TestParseBatchModelIDs(t *testing.T) {
	t.Parallel()

	if _, err := parseBatchModelIDs(nil); err == nil {
		t.Fatal("expected error for empty model_ids")
	} else if p, ok := errors.AsType[*problem.Problem](err); !ok || p.Status != 422 {
		t.Fatalf("expected 422 problem, got %v", err)
	}

	tooMany := make([]string, maxBatchModelUpdates+1)
	for i := range tooMany {
		tooMany[i] = ids.New()
	}
	if _, err := parseBatchModelIDs(tooMany); err == nil {
		t.Fatal("expected error for >64 model_ids")
	}

	if _, err := parseBatchModelIDs([]string{"not-a-uuid"}); err == nil {
		t.Fatal("expected error for invalid UUID")
	}

	first, second := "aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee", ids.New()
	got, err := parseBatchModelIDs([]string{second, strings.ToUpper(first), first, second})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("expected 2 deduplicated IDs, got %d", len(got))
	}
	if !slices.Contains(got, first) {
		t.Fatalf("expected canonical model ID %s, got %v", first, got)
	}
	if got[0] > got[1] {
		t.Fatalf("expected sorted IDs, got %v", got)
	}
}

type batchModelStubTx struct {
	pgx.Tx
	models  map[string]storedModel
	updated map[string]struct {
		enabled      bool
		capabilities []storedCapability
	}
	discovered   map[string]storedModel
	lockQueries  int
	modelUpdates int
	modelInserts int
	draftUpdates int
	probeUpdates int
	touchCount   int
}

type stubModelRows struct {
	pgx.Rows
	rows []stubRow
	idx  int
}

func (r *stubModelRows) Next() bool {
	if r.idx >= len(r.rows) {
		return false
	}
	r.idx++
	return true
}

func (r *stubModelRows) Scan(dest ...any) error {
	return r.rows[r.idx-1].Scan(dest...)
}

func (r *stubModelRows) Close()     {}
func (r *stubModelRows) Err() error { return nil }

func (tx *batchModelStubTx) Query(_ context.Context, sql string, args ...any) (pgx.Rows, error) {
	if strings.Contains(sql, "FROM olp.provider_models") &&
		strings.Contains(sql, "id = ANY($2::uuid[])") &&
		strings.Contains(sql, "ORDER BY id FOR UPDATE") {
		tx.lockQueries++
		requested := slices.Clone(args[1].([]string))
		slices.Sort(requested)
		rows := make([]stubRow, 0, len(requested))
		for _, id := range requested {
			m, ok := tx.models[id]
			if !ok {
				continue
			}
			caps, _ := json.Marshal(m.Capabilities)
			var discovered any
			if m.DiscoveredAt != nil {
				discovered = *m.DiscoveredAt
			}
			rows = append(rows, stubRow{values: []any{m.ID, m.UpstreamModel, m.DisplayName, m.Enabled, caps, discovered}})
		}
		return &stubModelRows{rows: rows}, nil
	}
	return nil, errors.New("unexpected Query: " + sql)
}

func (tx *batchModelStubTx) QueryRow(_ context.Context, sql string, _ ...any) pgx.Row {
	if strings.Contains(sql, "UPDATE olp.providers SET etag=") {
		tx.touchCount++
		return stubRow{values: []any{"new-etag"}}
	}
	return errStubRow{err: errors.New("unexpected QueryRow: " + sql)}
}

func (tx *batchModelStubTx) Exec(_ context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	if strings.Contains(sql, "UPDATE olp.providers SET etag=") {
		tx.touchCount++
		return pgconn.NewCommandTag("UPDATE 1"), nil
	}
	if strings.Contains(sql, "UPDATE olp.providers SET name=") {
		tx.draftUpdates++
		return pgconn.NewCommandTag("UPDATE 1"), nil
	}
	if strings.Contains(sql, "UPDATE olp.providers SET last_probe_at=") {
		tx.probeUpdates++
		return pgconn.NewCommandTag("UPDATE 1"), nil
	}
	if strings.Contains(sql, "UPDATE olp.provider_models AS m") && strings.Contains(sql, "FROM unnest($3::uuid[],$4::jsonb[])") {
		tx.modelUpdates++
		enabled := args[1].(bool)
		modelIDs := args[2].([]string)
		encodedCaps := args[3].([][]byte)
		if len(modelIDs) != len(encodedCaps) {
			return pgconn.CommandTag{}, fmt.Errorf("mismatched unnest lengths: %d != %d", len(modelIDs), len(encodedCaps))
		}
		for i, modelID := range modelIDs {
			var caps []storedCapability
			if err := json.Unmarshal(encodedCaps[i], &caps); err != nil {
				return pgconn.CommandTag{}, err
			}
			tx.updated[modelID] = struct {
				enabled      bool
				capabilities []storedCapability
			}{enabled: enabled, capabilities: caps}
		}
		return pgconn.NewCommandTag(fmt.Sprintf("UPDATE %d", len(modelIDs))), nil
	}
	if strings.Contains(sql, "INSERT INTO olp.provider_models") && strings.Contains(sql, "FROM unnest($2::uuid[],$3::text[],$4::text[])") {
		tx.modelInserts++
		modelIDs := args[1].([]string)
		upstreams := args[2].([]string)
		displays := args[3].([]string)
		at := args[4].(time.Time)
		if len(modelIDs) != len(upstreams) || len(modelIDs) != len(displays) {
			return pgconn.CommandTag{}, fmt.Errorf("mismatched unnest lengths: %d/%d/%d", len(modelIDs), len(upstreams), len(displays))
		}
		if tx.discovered == nil {
			tx.discovered = map[string]storedModel{}
		}
		seen := make(map[string]struct{}, len(upstreams))
		for i, upstream := range upstreams {
			if _, dup := seen[upstream]; dup {
				return pgconn.CommandTag{}, fmt.Errorf("ON CONFLICT DO UPDATE command cannot affect row a second time: %q", upstream)
			}
			seen[upstream] = struct{}{}
			ts := at
			if existing, ok := tx.discovered[upstream]; ok {
				existing.DisplayName = displays[i]
				existing.DiscoveredAt = &ts
				tx.discovered[upstream] = existing
			} else {
				tx.discovered[upstream] = storedModel{
					ID:            modelIDs[i],
					UpstreamModel: upstream,
					DisplayName:   displays[i],
					Enabled:       false,
					Capabilities:  []storedCapability{},
					DiscoveredAt:  &ts,
				}
			}
		}
		return pgconn.NewCommandTag(fmt.Sprintf("INSERT 0 %d", len(modelIDs))), nil
	}
	return pgconn.CommandTag{}, errors.New("unexpected Exec: " + sql)
}

type errStubRow struct {
	err error
}

func (r errStubRow) Scan(...any) error { return r.err }

func testOpenAIRecord(tb testing.TB) *record {
	tb.Helper()
	conn, err := connection.Load([]byte(`{"kind":"openai","auth_mode":"api_key","profile_id":"openai-chat","profile_revision":"1","endpoint":"https://api.openai.com/v1","options":{}}`), nil)
	if err != nil {
		tb.Fatal(err)
	}
	return &record{
		ID:         ids.New(),
		Name:       "OpenAI",
		Kind:       "openai",
		State:      stateActive,
		ETag:       "etag-1",
		Connection: conn,
	}
}

func TestSetDraftModelsUpdatesAtomicallyAndTouchesOnce(t *testing.T) {
	t.Parallel()

	m1, m2 := ids.New(), ids.New()
	now := time.Now().UTC()
	existingCap := storedCapability{
		Capability: connection.Capability{Operation: "generation", Surface: "openai", Mode: "unary"},
		Source:     "certified",
	}
	tx := &batchModelStubTx{
		models: map[string]storedModel{
			m1: {ID: m1, UpstreamModel: "gpt-4o", DisplayName: "GPT-4o", Enabled: false, Capabilities: nil, DiscoveredAt: &now},
			m2: {ID: m2, UpstreamModel: "gpt-4o-mini", DisplayName: "GPT-4o Mini", Enabled: false, Capabilities: []storedCapability{existingCap}, DiscoveredAt: &now},
		},
		updated: map[string]struct {
			enabled      bool
			capabilities []storedCapability
		}{},
	}

	rec := testOpenAIRecord(t)
	if err := setDraftModels(t.Context(), tx, rec, []string{m1, m2}, setModelRequest{Enabled: true}); err != nil {
		t.Fatalf("setDraftModels failed: %v", err)
	}

	if tx.lockQueries != 1 || tx.modelUpdates != 1 || tx.touchCount != 1 {
		t.Fatalf("expected 1 lock query, 1 bulk update, and 1 touch, got lock=%d update=%d touch=%d", tx.lockQueries, tx.modelUpdates, tx.touchCount)
	}
	if len(tx.updated) != 2 {
		t.Fatalf("expected 2 models updated, got %d", len(tx.updated))
	}
	if !tx.updated[m1].enabled || len(tx.updated[m1].capabilities) == 0 {
		t.Fatalf("expected m1 to be enabled with initial capabilities, got %+v", tx.updated[m1])
	}
	if !tx.updated[m2].enabled || len(tx.updated[m2].capabilities) != 1 || tx.updated[m2].capabilities[0].Source != "certified" {
		t.Fatalf("expected m2 to preserve certified capability, got %+v", tx.updated[m2])
	}
}

func TestSetDraftModelsFailsWithoutTouchOnMissingModel(t *testing.T) {
	t.Parallel()

	m1, missing := ids.New(), ids.New()
	tx := &batchModelStubTx{
		models: map[string]storedModel{
			m1: {ID: m1, UpstreamModel: "gpt-4o", DisplayName: "GPT-4o", Enabled: true},
		},
		updated: map[string]struct {
			enabled      bool
			capabilities []storedCapability
		}{},
	}

	rec := testOpenAIRecord(t)
	err := setDraftModels(t.Context(), tx, rec, []string{m1, missing}, setModelRequest{Enabled: false})
	if !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("expected pgx.ErrNoRows, got %v", err)
	}
	if tx.lockQueries != 1 || tx.modelUpdates != 0 || tx.touchCount != 0 {
		t.Fatalf("expected 1 lock query, 0 model updates, and 0 touches on missing model, got lock=%d update=%d touch=%d", tx.lockQueries, tx.modelUpdates, tx.touchCount)
	}
}

func TestSetDraftModelsConstantQueryCountFor64Models(t *testing.T) {
	t.Parallel()

	now := time.Now().UTC()
	models := make(map[string]storedModel, maxBatchModelUpdates)
	modelIDs := make([]string, maxBatchModelUpdates)
	for i := range maxBatchModelUpdates {
		id := ids.New()
		modelIDs[i] = id
		models[id] = storedModel{
			ID:            id,
			UpstreamModel: fmt.Sprintf("model-%02d", i),
			DisplayName:   fmt.Sprintf("Model %02d", i),
			Enabled:       false,
			DiscoveredAt:  &now,
		}
	}
	slices.Sort(modelIDs)

	tx := &batchModelStubTx{
		models: models,
		updated: map[string]struct {
			enabled      bool
			capabilities []storedCapability
		}{},
	}

	rec := testOpenAIRecord(t)
	if err := setDraftModels(t.Context(), tx, rec, modelIDs, setModelRequest{Enabled: true}); err != nil {
		t.Fatalf("setDraftModels failed: %v", err)
	}
	if tx.lockQueries != 1 || tx.modelUpdates != 1 || tx.touchCount != 1 {
		t.Fatalf("expected constant 3 SQL statements for 64 models, got lock=%d update=%d touch=%d", tx.lockQueries, tx.modelUpdates, tx.touchCount)
	}
	if len(tx.updated) != maxBatchModelUpdates {
		t.Fatalf("expected %d models updated, got %d", maxBatchModelUpdates, len(tx.updated))
	}
}

func TestSetDraftModelsAbortsBeforeWritesOnCapabilityError(t *testing.T) {
	t.Parallel()

	m1 := ids.New()
	tx := &batchModelStubTx{
		models: map[string]storedModel{
			m1: {ID: m1, UpstreamModel: "gpt-4o", DisplayName: "GPT-4o", Enabled: false},
		},
		updated: map[string]struct {
			enabled      bool
			capabilities []storedCapability
		}{},
	}

	rec := testOpenAIRecord(t)
	invalidCaps := []connection.Capability{{Operation: "invalid", Surface: "openai", Mode: "unary"}}
	err := setDraftModels(t.Context(), tx, rec, []string{m1}, setModelRequest{Enabled: true, Capabilities: &invalidCaps})
	if err == nil {
		t.Fatal("expected error for invalid capability")
	}
	if tx.lockQueries != 1 || tx.modelUpdates != 0 || tx.touchCount != 0 {
		t.Fatalf("expected no writes or touch on capability error, got lock=%d update=%d touch=%d", tx.lockQueries, tx.modelUpdates, tx.touchCount)
	}
}

func TestStoreDiscoveredModelsBulkUpsert(t *testing.T) {
	t.Parallel()

	at := time.Now().UTC()
	existingID := ids.New()
	existingCap := storedCapability{
		Capability: connection.Capability{Operation: "generation", Surface: "openai", Mode: "unary"},
		Source:     "certified",
	}
	tx := &batchModelStubTx{
		discovered: map[string]storedModel{
			"model-0000": {
				ID:            existingID,
				UpstreamModel: "model-0000",
				DisplayName:   "Old Name",
				Enabled:       true,
				Capabilities:  []storedCapability{existingCap},
			},
		},
	}
	discovered := make([]probe.DiscoveredModel, 2000)
	for i := range discovered {
		discovered[i] = probe.DiscoveredModel{
			Name:    fmt.Sprintf("model-%04d", i),
			Display: fmt.Sprintf("Model %04d", i),
		}
	}

	rec := testOpenAIRecord(t)
	if err := (&Drafts{egress: &egress.Policy{}}).storeDiscoveredModels(t.Context(), tx, rec, discovered, true, at); err != nil {
		t.Fatalf("storeDiscoveredModels failed: %v", err)
	}
	if tx.modelInserts != 1 {
		t.Fatalf("expected 1 bulk upsert for 2000 models, got %d", tx.modelInserts)
	}
	if tx.probeUpdates != 1 || tx.touchCount != 1 {
		t.Fatalf("expected 1 probe update and 1 touch, got probe=%d touch=%d", tx.probeUpdates, tx.touchCount)
	}
	if len(tx.discovered) != 2000 {
		t.Fatalf("expected 2000 stored models, got %d", len(tx.discovered))
	}
	existing := tx.discovered["model-0000"]
	if existing.ID != existingID || !existing.Enabled || len(existing.Capabilities) != 1 || existing.DisplayName != "Model 0000" {
		t.Fatalf("expected conflict update to preserve id/enabled/capabilities and refresh display_name, got %+v", existing)
	}
}

func TestStoreDiscoveredModelsEmptySkipsModelWrites(t *testing.T) {
	t.Parallel()

	at := time.Now().UTC()
	tx := &batchModelStubTx{}
	rec := testOpenAIRecord(t)
	if err := (&Drafts{egress: &egress.Policy{}}).storeDiscoveredModels(t.Context(), tx, rec, nil, true, at); err != nil {
		t.Fatalf("storeDiscoveredModels failed: %v", err)
	}
	if tx.modelInserts != 0 {
		t.Fatalf("expected 0 model inserts for empty discovery, got %d", tx.modelInserts)
	}
	if tx.probeUpdates != 1 || tx.touchCount != 1 {
		t.Fatalf("expected 1 probe update and 1 touch, got probe=%d touch=%d", tx.probeUpdates, tx.touchCount)
	}
}

func BenchmarkSetDraftModels64(b *testing.B) {
	now := time.Now().UTC()
	models := make(map[string]storedModel, maxBatchModelUpdates)
	modelIDs := make([]string, maxBatchModelUpdates)
	for i := range maxBatchModelUpdates {
		id := ids.New()
		modelIDs[i] = id
		models[id] = storedModel{
			ID:            id,
			UpstreamModel: fmt.Sprintf("model-%02d", i),
			DisplayName:   fmt.Sprintf("Model %02d", i),
			Enabled:       false,
			DiscoveredAt:  &now,
		}
	}
	slices.Sort(modelIDs)
	rec := testOpenAIRecord(b)
	ctx := b.Context()
	b.ResetTimer()
	var lastStmts int
	for b.Loop() {
		tx := &batchModelStubTx{
			models: models,
			updated: make(map[string]struct {
				enabled      bool
				capabilities []storedCapability
			}, maxBatchModelUpdates),
		}
		if err := setDraftModels(ctx, tx, rec, modelIDs, setModelRequest{Enabled: true}); err != nil {
			b.Fatal(err)
		}
		lastStmts = tx.lockQueries + tx.modelUpdates + tx.touchCount
	}
	b.ReportMetric(float64(lastStmts), "sql_stmts/op")
}

func BenchmarkStoreDiscoveredModels2000(b *testing.B) {
	at := time.Now().UTC()
	discovered := make([]probe.DiscoveredModel, 2000)
	for i := range discovered {
		discovered[i] = probe.DiscoveredModel{
			Name:    fmt.Sprintf("model-%04d", i),
			Display: fmt.Sprintf("Model %04d", i),
		}
	}
	rec := testOpenAIRecord(b)
	drafts := &Drafts{egress: &egress.Policy{}}
	ctx := b.Context()
	b.ResetTimer()
	var lastInserts int
	for b.Loop() {
		tx := &batchModelStubTx{}
		if err := drafts.storeDiscoveredModels(ctx, tx, rec, discovered, true, at); err != nil {
			b.Fatal(err)
		}
		lastInserts = tx.modelInserts
	}
	b.ReportMetric(float64(lastInserts), "sql_inserts/op")
}
