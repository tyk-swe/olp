package providers

import (
	"context"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/domain/ids"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/providers/connection"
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

	first, second := ids.New(), ids.New()
	got, err := parseBatchModelIDs([]string{second, first, second})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("expected 2 deduplicated IDs, got %d", len(got))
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
	touchCount int
}

func (tx *batchModelStubTx) QueryRow(_ context.Context, sql string, args ...any) pgx.Row {
	if strings.Contains(sql, "FROM olp.provider_models") {
		modelID := args[1].(string)
		m, ok := tx.models[modelID]
		if !ok {
			return errStubRow{err: pgx.ErrNoRows}
		}
		caps, _ := json.Marshal(m.Capabilities)
		var discovered any
		if m.DiscoveredAt != nil {
			discovered = *m.DiscoveredAt
		}
		return stubRow{values: []any{m.ID, m.UpstreamModel, m.DisplayName, m.Enabled, caps, discovered}}
	}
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
	if strings.Contains(sql, "UPDATE olp.provider_models SET enabled=") {
		modelID := args[1].(string)
		enabled := args[2].(bool)
		encoded := args[3].([]byte)
		var caps []storedCapability
		if err := json.Unmarshal(encoded, &caps); err != nil {
			return pgconn.CommandTag{}, err
		}
		tx.updated[modelID] = struct {
			enabled      bool
			capabilities []storedCapability
		}{enabled: enabled, capabilities: caps}
		return pgconn.NewCommandTag("UPDATE 1"), nil
	}
	return pgconn.CommandTag{}, errors.New("unexpected Exec: " + sql)
}

type errStubRow struct {
	err error
}

func (r errStubRow) Scan(...any) error { return r.err }

func testOpenAIRecord(t *testing.T) *record {
	t.Helper()
	conn, err := connection.Load([]byte(`{"kind":"openai","auth_mode":"api_key","profile_id":"openai-chat","profile_revision":"1","endpoint":"https://api.openai.com/v1","options":{}}`), nil)
	if err != nil {
		t.Fatal(err)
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

	if tx.touchCount != 1 {
		t.Fatalf("expected touch to be called once per batch, got %d", tx.touchCount)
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
	if tx.touchCount != 0 {
		t.Fatalf("expected touch not to be called on error, got %d", tx.touchCount)
	}
}

func TestInventoryRejectsInvalidProviderID(t *testing.T) {
	t.Parallel()

	for _, raw := range []string{"not-a-uuid", "123", "%20"} {
		r := httptest.NewRequest("GET", "/api/v1/provider-models?provider_id="+raw, nil)
		_, err := (&Server{}).inventory(r, authz.Principal{})
		p, ok := errors.AsType[*problem.Problem](err)
		if !ok || p.Status != 400 || p.Code != "invalid_query" {
			t.Fatalf("expected 400 invalid_query for provider_id=%q, got %v", raw, err)
		}
	}
}
