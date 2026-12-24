//go:build integration

package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/tyk-swe/olp/internal/connectors"
	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/gateway/refs"
	"github.com/tyk-swe/olp/internal/platform/database"
	"github.com/tyk-swe/olp/internal/platform/secrets"
	"github.com/tyk-swe/olp/internal/resources"
	"github.com/tyk-swe/olp/internal/routing"
	"github.com/tyk-swe/olp/tests/harness"
)

type listQueryCounter struct {
	count atomic.Int64
}

func (q *listQueryCounter) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	q.count.Add(1)
	return ctx
}

func (q *listQueryCounter) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (q *listQueryCounter) reset() { q.count.Store(0) }

func (q *listQueryCounter) total() int64 { return q.count.Load() }

func newTracedPool(tb testing.TB, base *pgxpool.Pool) (*pgxpool.Pool, *listQueryCounter) {
	tb.Helper()
	counter := &listQueryCounter{}
	cfg := base.Config().Copy()
	cfg.ConnConfig.Tracer = counter
	pool, err := pgxpool.NewWithConfig(tb.Context(), cfg)
	if err != nil {
		tb.Fatal(err)
	}
	tb.Cleanup(pool.Close)
	return pool, counter
}

func TestResolverResolveBatchMatchesResolveCurrent(t *testing.T) {
	t.Parallel()
	basePool, _ := harness.Database(t)
	pool, counter := newTracedPool(t, basePool)
	fixture := newUsageFixture(t, pool)
	g := newStoredGateway(t, fixture, storedPlan{
		slug: "batch-resolve", model: "batch-model", kind: "openai", operations: []string{"generation", "batch"},
		upstream: &retainedUpstream{replies: openAIReplies},
	})
	keyID := g.key(t, "owner")

	revokedCredID := uuid.NewString()
	if _, err := pool.Exec(t.Context(), `INSERT INTO olp.provider_credentials (id,provider_id,version,revoked_at) VALUES ($1,$2,2,now())`, revokedCredID, fixture.providerID); err != nil {
		t.Fatal(err)
	}
	revokedSlotID := uuid.NewString()
	revokedProvRevID := uuid.NewString()
	credVer := 2
	revokedSlots := encoded(t, []routing.RevisionSlot{{
		Slot:    routing.Slot{ID: revokedSlotID, Name: "revoked", Enabled: true, Weight: 1, CredentialID: &revokedCredID, CredentialVersion: &credVer},
		Default: true,
	}})
	if _, err := pool.Exec(t.Context(), `INSERT INTO olp.provider_revisions (id,provider_id,revision,name,configuration,models,slots,credential_version,source_etag,activated_by)
		SELECT $1,provider_id,2,name,configuration,models,$2,2,$1,activated_by FROM olp.provider_revisions WHERE id=$3`,
		revokedProvRevID, revokedSlots, g.providerRevisionID); err != nil {
		t.Fatal(err)
	}

	makeRes := func(provID, provRevID, routeRevID, routeSlug, slotID, targetID string, credID *string) *resources.Resource {
		return &resources.Resource{
			Kind: resources.KindBatch, APIKeyID: keyID, RouteSlug: routeSlug,
			ProviderID: provID, ProviderRevisionID: provRevID, RouteRevisionID: routeRevID,
			SlotID: slotID, TargetID: targetID, CredentialID: credID, UpstreamID: uuid.NewString(), State: "completed",
		}
	}

	missingID := uuid.NewString()
	requests := []resources.ResolveRequest{
		{Resource: makeRes(fixture.providerID, g.providerRevisionID, g.routeRevisionID, "batch-resolve", g.slotID, g.targetID, &g.credentialID), Operation: "batch"},
		{Resource: makeRes(fixture.providerID, g.providerRevisionID, g.routeRevisionID, "batch-resolve", g.slotID, g.targetID, &g.credentialID), Operation: "generation"},
		{Resource: makeRes(fixture.providerID, revokedProvRevID, g.routeRevisionID, "batch-resolve", revokedSlotID, g.targetID, &revokedCredID), Operation: "batch"},
		{Resource: makeRes(fixture.providerID, missingID, g.routeRevisionID, "batch-resolve", g.slotID, g.targetID, &g.credentialID), Operation: "batch"},
		{Resource: makeRes(missingID, g.providerRevisionID, g.routeRevisionID, "batch-resolve", g.slotID, g.targetID, &g.credentialID), Operation: "batch"},
		{Resource: makeRes(fixture.providerID, g.providerRevisionID, missingID, "batch-resolve", g.slotID, g.targetID, &g.credentialID), Operation: "batch"},
		{Resource: makeRes(fixture.providerID, g.providerRevisionID, g.routeRevisionID, "wrong-slug", g.slotID, g.targetID, &g.credentialID), Operation: "batch"},
		{Resource: makeRes(fixture.providerID, g.providerRevisionID, g.routeRevisionID, "batch-resolve", g.slotID, g.targetID, &g.credentialID), Operation: "embeddings"},
		{Resource: makeRes(fixture.providerID, g.providerRevisionID, g.routeRevisionID, "batch-resolve", g.slotID, missingID, &g.credentialID), Operation: "batch"},
	}
	// Duplicate valid rows so total batch size is 50 while unique revisions stay small.
	for len(requests) < 50 {
		requests = append(requests, requests[0])
	}

	resolver := resources.NewResolver(pool)
	counter.reset()
	got, err := resolver.ResolveBatch(t.Context(), requests)
	if err != nil {
		t.Fatalf("ResolveBatch failed: %v", err)
	}
	if queries := counter.total(); queries > 3 {
		t.Fatalf("ResolveBatch executed %d SQL queries for %d items, want <= 3", queries, len(requests))
	}
	if len(got) != len(requests) {
		t.Fatalf("got %d results, want %d", len(got), len(requests))
	}

	for i, req := range requests[:9] {
		wantPin, wantErr := resolver.ResolveCurrent(t.Context(), req.Resource, req.Operation)
		if (got[i].Err == nil) != (wantErr == nil) {
			t.Fatalf("case %d: got err=%v, want err=%v", i, got[i].Err, wantErr)
		}
		if wantErr != nil {
			if errors.Is(wantErr, resources.ErrUnavailable) != errors.Is(got[i].Err, resources.ErrUnavailable) ||
				errors.Is(wantErr, resources.ErrNoRows) != errors.Is(got[i].Err, resources.ErrNoRows) ||
				got[i].Err.Error() != wantErr.Error() {
				t.Fatalf("case %d: got err=%q, want err=%q", i, got[i].Err, wantErr)
			}
			continue
		}
		if !reflect.DeepEqual(got[i].Pin, wantPin) {
			t.Fatalf("case %d: ResolveBatch pin differs from ResolveCurrent", i)
		}
	}
}

func TestContractStoreReadDurableContractsAndKeyRingReadBatch(t *testing.T) {
	t.Parallel()
	basePool, _ := harness.Database(t)
	pool, counter := newTracedPool(t, basePool)
	fixture := newUsageFixture(t, pool)
	g := newStoredGateway(t, fixture, storedPlan{
		slug: "strict-contracts", model: "strict-model", kind: "azure_openai", profile: "azure-v1-chat", version: "/openai/v1", fidelity: routing.FidelityStrict,
		operations: []string{"generation", "batch"}, upstream: &retainedUpstream{replies: openAIReplies},
	})
	keyID := g.key(t, "owner")
	installation, err := database.Installation(t.Context(), pool)
	if err != nil {
		t.Fatal(err)
	}
	keys := keyRing(t, "01")
	contracts := resources.NewContractStore(pool, installation, keys)

	version := resources.DurableContractVersion
	expires := time.Now().UTC().Add(24 * time.Hour)
	var ids []string
	var uuids []string
	for i := range 25 {
		payload := []byte(fmt.Sprintf(`{"version":"%s","index":%d}`, version, i))
		res, err := contracts.PutDurableContract(t.Context(), &resources.Resource{
			Kind: resources.KindStrictFile, APIKeyID: keyID, RouteSlug: "strict-contracts",
			ProviderID: fixture.providerID, ProviderRevisionID: g.providerRevisionID,
			RouteRevisionID: g.routeRevisionID, TargetID: g.targetID, SlotID: g.slotID,
			CredentialID: &g.credentialID, UpstreamID: fmt.Sprintf("file-%d", i),
			State: "processed", Metadata: []byte(`{"upstream_model":"strict-model"}`),
			ContractVersion: &version, ExpiresAt: &expires,
		}, payload)
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, res.ID)
		uuids = append(uuids, res.UUID.String())
	}
	missingID := resources.LocalID(resources.KindStrictFile, uuid.New())
	wrongKindID := resources.LocalID(resources.KindStrictBatch, uuid.New())
	queryIDs := append(append([]string(nil), ids...), missingID, wrongKindID)

	// Verify KeyRing.ReadBatch executes exactly 1 SQL query.
	counter.reset()
	plainByID, err := keys.ReadBatch(t.Context(), pool, installation, uuids, secrets.ProviderContinuation)
	if err != nil {
		t.Fatal(err)
	}
	if queries := counter.total(); queries != 1 {
		t.Fatalf("KeyRing.ReadBatch executed %d SQL queries, want 1", queries)
	}
	if len(plainByID) != len(uuids) {
		t.Fatalf("got %d secrets, want %d", len(plainByID), len(uuids))
	}

	// Verify ContractStore.ReadDurableContracts executes 1 read transaction (<= 5 round-trips).
	counter.reset()
	batchResult, err := contracts.ReadDurableContracts(t.Context(), resources.KindStrictFile, keyID, queryIDs)
	if err != nil {
		t.Fatal(err)
	}
	if queries := counter.total(); queries > 5 {
		t.Fatalf("ReadDurableContracts executed %d SQL queries for %d items, want <= 5", queries, len(queryIDs))
	}

	for _, id := range ids {
		wantRes, wantPayload, wantErr := contracts.ReadDurableContract(t.Context(), resources.KindStrictFile, keyID, id)
		got := batchResult[id]
		if wantErr != nil || got.Err != nil {
			t.Fatalf("id %s: got err=%v want err=%v", id, got.Err, wantErr)
		}
		if got.Resource.ID != wantRes.ID || string(got.Payload) != string(wantPayload) {
			t.Fatalf("id %s: batch result mismatch", id)
		}
	}
	if !errors.Is(batchResult[missingID].Err, resources.ErrNotFound) {
		t.Fatalf("missing ID got %v, want ErrNotFound", batchResult[missingID].Err)
	}
	if !errors.Is(batchResult[wrongKindID].Err, resources.ErrNotFound) {
		t.Fatalf("wrong kind ID got %v, want ErrNotFound", batchResult[wrongKindID].Err)
	}
}

func TestStoreGetUpstreamBatchSemantics(t *testing.T) {
	t.Parallel()
	basePool, _ := harness.Database(t)
	pool, counter := newTracedPool(t, basePool)
	fixture := newUsageFixture(t, pool)
	g := newStoredGateway(t, fixture, storedPlan{
		slug: "upstream-batch", model: "batch-model", kind: "openai", operations: []string{"generation", "batch"},
		upstream: &retainedUpstream{replies: openAIReplies},
	})
	keyID := g.key(t, "owner")
	store := resources.New(pool)

	batchID := uuid.New()
	makeFile := func(kind, upstreamID, state string, parent *uuid.UUID) *resources.Resource {
		r, err := store.Put(t.Context(), &resources.Resource{
			Kind: kind, APIKeyID: keyID, RouteSlug: "upstream-batch",
			ProviderID: fixture.providerID, ProviderRevisionID: g.providerRevisionID,
			RouteRevisionID: g.routeRevisionID, TargetID: g.targetID, SlotID: g.slotID,
			CredentialID: &g.credentialID, UpstreamID: upstreamID, State: state,
			Metadata: []byte(`{"upstream_model":"batch-model"}`), ParentID: parent,
		})
		if err != nil {
			t.Fatal(err)
		}
		return r
	}

	// Prefer parent_id = batchID (even if deleted) over a newer live non-parent file with the same upstream_id.
	parentOwned := makeFile(resources.KindFile, "up-shared", resources.StateDeleted, &batchID)
	_ = makeFile(resources.KindFile, "up-shared", "processed", nil)
	// Fallback to live non-parent file when no parent-owned file exists.
	liveFallback := makeFile(resources.KindFile, "up-live", "processed", nil)
	// Deleted Gemini file returned by newestUpstream (BatchID == nil).
	deletedGemini := makeFile(resources.KindGeminiFile, "gem-del", resources.StateDeleted, nil)

	baseIdentity := parentOwned.NativeIdentity()
	baseIdentity.ParentID = nil

	lookups := []resources.UpstreamLookup{
		{Identity: withKindUpstream(baseIdentity, resources.KindFile, "up-shared"), BatchID: &batchID},
		{Identity: withKindUpstream(baseIdentity, resources.KindFile, "up-live"), BatchID: &batchID},
		{Identity: withKindUpstream(baseIdentity, resources.KindFile, "up-missing"), BatchID: &batchID},
		{Identity: withKindUpstream(baseIdentity, resources.KindGeminiFile, "gem-del"), BatchID: nil},
	}

	counter.reset()
	got, err := store.GetUpstreamBatch(t.Context(), lookups)
	if err != nil {
		t.Fatal(err)
	}
	if queries := counter.total(); queries != 1 {
		t.Fatalf("GetUpstreamBatch executed %d SQL queries, want 1", queries)
	}
	if got[0] == nil || got[0].ID != parentOwned.ID {
		t.Fatalf("lookup 0: got %v, want %s", got[0], parentOwned.ID)
	}
	if got[1] == nil || got[1].ID != liveFallback.ID {
		t.Fatalf("lookup 1: got %v, want %s", got[1], liveFallback.ID)
	}
	if got[2] != nil {
		t.Fatalf("lookup 2: got %v, want nil", got[2])
	}
	if got[3] == nil || got[3].ID != deletedGemini.ID {
		t.Fatalf("lookup 3: got %v, want %s", got[3], deletedGemini.ID)
	}
}

func withKindUpstream(id resources.NativeIdentity, kind, upstreamID string) resources.NativeIdentity {
	id.Kind, id.UpstreamID = kind, upstreamID
	return id
}

func seedOpenAIStrictBatches(tb testing.TB, g *storedGateway, keyID string, count int) {
	tb.Helper()
	installation, err := database.Installation(tb.Context(), g.fixture.pool)
	if err != nil {
		tb.Fatal(err)
	}
	contracts := resources.NewContractStore(g.fixture.pool, installation, keyRing(g.t, "01"))
	version := resources.DurableContractVersion
	expires := time.Now().UTC().Add(24 * time.Hour)
	provider := g.snapshot.Providers[g.fixture.providerID]
	serving := oif.ServingIdentity{
		ProviderID:      g.fixture.providerID,
		RevisionID:      g.providerRevisionID,
		Model:           g.plan.model,
		ProfileID:       provider.ProfileID,
		ProfileRevision: provider.ProfileRevision,
	}
	for i := range count {
		upBatchID := fmt.Sprintf("batch_up_%04d", i)
		upInID := fmt.Sprintf("file_in_%04d", i)
		upOutID := fmt.Sprintf("file_out_%04d", i)
		upErrID := fmt.Sprintf("file_err_%04d", i)
		localInID := resources.LocalID(resources.KindStrictFile, uuid.New())

		doc := refs.DurableDocument{
			Version:   version,
			Source:    []byte(fmt.Sprintf(`{"input_file_id":%q}`, localInID)),
			Effective: []byte(fmt.Sprintf(`{"input_file_id":%q}`, upInID)),
			Result: []byte(fmt.Sprintf(
				`{"id":%q,"object":"batch","endpoint":"/v1/chat/completions","input_file_id":%q,"output_file_id":%q,"error_file_id":%q,"completion_window":"24h","status":"completed","created_at":1700000000}`,
				upBatchID, upInID, upOutID, upErrID,
			)),
			Binding: g.plan.model,
			Serving: serving,
		}
		payload, err := json.Marshal(doc)
		if err != nil {
			tb.Fatal(err)
		}
		batchRes, err := contracts.PutDurableContract(tb.Context(), &resources.Resource{
			Kind: resources.KindStrictBatch, APIKeyID: keyID, RouteSlug: g.plan.slug,
			ProviderID: g.fixture.providerID, ProviderRevisionID: g.providerRevisionID,
			RouteRevisionID: g.routeRevisionID, TargetID: g.targetID, SlotID: g.slotID,
			CredentialID: &g.credentialID, UpstreamID: upBatchID, State: "completed",
			Metadata:        []byte(fmt.Sprintf(`{"upstream_model":%q}`, g.plan.model)),
			ContractVersion: &version, ExpiresAt: &expires,
		}, payload)
		if err != nil {
			tb.Fatal(err)
		}
		for _, upFileID := range []string{upOutID, upErrID} {
			fileDoc := refs.DurableDocument{
				Version: version,
				Source:  []byte(fmt.Sprintf(`{"batch_id":%q,"upstream_file_id":%q}`, batchRes.ID, upFileID)),
				Binding: g.plan.model,
				Serving: serving,
			}
			filePayload, _ := json.Marshal(fileDoc)
			if _, err := contracts.PutDurableContract(tb.Context(), &resources.Resource{
				Kind: resources.KindStrictFile, APIKeyID: keyID, RouteSlug: g.plan.slug,
				ProviderID: g.fixture.providerID, ProviderRevisionID: g.providerRevisionID,
				RouteRevisionID: g.routeRevisionID, TargetID: g.targetID, SlotID: g.slotID,
				CredentialID: &g.credentialID, UpstreamID: upFileID, ParentID: new(batchRes.UUID),
				State: "processed", Metadata: []byte(fmt.Sprintf(`{"upstream_model":%q}`, g.plan.model)),
				ContractVersion: &version, ExpiresAt: &expires,
			}, filePayload); err != nil {
				tb.Fatal(err)
			}
		}
	}
}

func seedAnthropicFiles(tb testing.TB, g *storedGateway, keyID string, count int) {
	tb.Helper()
	store := resources.New(g.fixture.pool)
	for i := range count {
		if _, err := store.Put(tb.Context(), &resources.Resource{
			Kind: resources.KindAnthropicFile, APIKeyID: keyID, RouteSlug: g.plan.slug,
			ProviderID: g.fixture.providerID, ProviderRevisionID: g.providerRevisionID,
			RouteRevisionID: g.routeRevisionID, TargetID: g.targetID, SlotID: g.slotID,
			CredentialID: &g.credentialID, UpstreamID: fmt.Sprintf("file_anth_%04d", i),
			State: "active", Metadata: []byte(fmt.Sprintf(`{"type":"file","filename":"f-%d.txt","size_bytes":10,"upstream_model":%q}`, i, g.plan.model)),
		}); err != nil {
			tb.Fatal(err)
		}
	}
}

func TestGatewayListConstantQueryCounts(t *testing.T) {
	t.Parallel()

	t.Run("Anthropic files limit 10 vs 100 vs 1000", func(t *testing.T) {
		t.Parallel()
		basePool, _ := harness.Database(t)
		pool, counter := newTracedPool(t, basePool)
		g := newStoredGateway(t, newUsageFixture(t, pool), storedPlan{
			slug: "anth-list", model: "claude-model", kind: "anthropic", surface: "anthropic",
			operations: []string{"generation", "batch"}, upstream: &retainedUpstream{replies: openAIReplies},
		})
		keyID := g.key(t, "owner")
		seedAnthropicFiles(t, g, keyID, 1005)

		var q10, q100, q1000 int64
		for _, tc := range []struct {
			limit int
			dst   *int64
		}{{10, &q10}, {100, &q100}, {1000, &q1000}} {
			counter.reset()
			_, raw := g.send(t, http.MethodGet, fmt.Sprintf("/anthropic/v1/files?limit=%d", tc.limit), map[string]string{"x-api-key": "owner"}, "", http.StatusOK)
			*tc.dst = counter.total()
			var body struct {
				Data    []json.RawMessage `json:"data"`
				HasMore bool              `json:"has_more"`
			}
			if err := json.Unmarshal(raw, &body); err != nil || len(body.Data) != tc.limit || !body.HasMore {
				t.Fatalf("limit=%d: got len=%d has_more=%v err=%v", tc.limit, len(body.Data), body.HasMore, err)
			}
		}
		if q10 != q100 || q100 != q1000 || q1000 > 5 {
			t.Fatalf("Anthropic list SQL query counts not constant: limit10=%d limit100=%d limit1000=%d (want equal and <= 5)", q10, q100, q1000)
		}
	})

	t.Run("OpenAI strict batches and strict files limit 10 vs 100", func(t *testing.T) {
		t.Parallel()
		basePool, _ := harness.Database(t)
		pool, counter := newTracedPool(t, basePool)
		g := newStoredGateway(t, newUsageFixture(t, pool), storedPlan{
			slug: "strict-list", model: "strict-model", kind: "azure_openai", profile: "azure-v1-chat", version: "/openai/v1", fidelity: routing.FidelityStrict,
			operations: []string{"generation", "batch"}, upstream: &retainedUpstream{replies: openAIReplies},
		})
		keyID := g.key(t, "owner")
		seedOpenAIStrictBatches(t, g, keyID, 105)

		// Strict batches: limit=10 vs limit=100
		var bq10, bq100 int64
		for _, tc := range []struct {
			limit int
			dst   *int64
		}{{10, &bq10}, {100, &bq100}} {
			counter.reset()
			_, raw := g.send(t, http.MethodGet, fmt.Sprintf("/v1/batches?limit=%d", tc.limit), map[string]string{"Authorization": "Bearer owner"}, "", http.StatusOK)
			*tc.dst = counter.total()
			var body struct {
				Data []struct {
					ID           string `json:"id"`
					OutputFileID string `json:"output_file_id"`
					ErrorFileID  string `json:"error_file_id"`
				} `json:"data"`
				HasMore bool `json:"has_more"`
			}
			if err := json.Unmarshal(raw, &body); err != nil || len(body.Data) != tc.limit || !body.HasMore {
				t.Fatalf("batches limit=%d: len=%d has_more=%v err=%v", tc.limit, len(body.Data), body.HasMore, err)
			}
			for _, item := range body.Data {
				if !strings.HasPrefix(item.OutputFileID, "strict_file_") || !strings.HasPrefix(item.ErrorFileID, "strict_file_") {
					t.Fatalf("batch %s missing mapped strict file IDs: %+v", item.ID, item)
				}
			}
		}
		if bq10 != bq100 || bq100 > 12 {
			t.Fatalf("OpenAI strict batch list SQL query counts not constant: limit10=%d limit100=%d (want equal and <= 12)", bq10, bq100)
		}

		// Strict files: limit=10 vs limit=100 (seedOpenAIStrictBatches created 210 strict files)
		var fq10, fq100 int64
		for _, tc := range []struct {
			limit int
			dst   *int64
		}{{10, &fq10}, {100, &fq100}} {
			counter.reset()
			_, raw := g.send(t, http.MethodGet, fmt.Sprintf("/v1/files?limit=%d", tc.limit), map[string]string{"Authorization": "Bearer owner"}, "", http.StatusOK)
			*tc.dst = counter.total()
			var body struct {
				Data    []json.RawMessage `json:"data"`
				HasMore bool              `json:"has_more"`
			}
			if err := json.Unmarshal(raw, &body); err != nil || len(body.Data) != tc.limit || !body.HasMore {
				t.Fatalf("files limit=%d: len=%d has_more=%v err=%v", tc.limit, len(body.Data), body.HasMore, err)
			}
		}
		if fq10 != fq100 || fq100 > 12 {
			t.Fatalf("OpenAI strict file list SQL query counts not constant: limit10=%d limit100=%d (want equal and <= 12)", fq10, fq100)
		}
	})

	t.Run("Gemini native batches pageSize 10 vs 100", func(t *testing.T) {
		t.Parallel()
		basePool, _ := harness.Database(t)
		pool, counter := newTracedPool(t, basePool)
		g := newStoredGateway(t, newUsageFixture(t, pool), storedPlan{
			slug: "gemini-list", model: "gemini-model", kind: "gemini", surface: "gemini", version: "/v1beta",
			operations: []string{"generation", "batch"}, upstream: &retainedUpstream{replies: geminiReplies},
		})
		keyID := g.key(t, "owner")
		store := resources.New(pool)
		for i := range 105 {
			upBatch := fmt.Sprintf("gbatch%04d", i)
			upFileID := fmt.Sprintf("gfile%04d", i)
			meta := fmt.Sprintf(`{"name":"batches/%s","done":true,"upstream_model":"gemini-model","local_input_file_name":"files/local-%d","upstream_input_file_name":"files/upin-%d","response":{"responsesFile":"files/%s"}}`,
				upBatch, i, i, upFileID)
			batchRes, err := store.Put(t.Context(), &resources.Resource{
				Kind: resources.KindGeminiBatch, APIKeyID: keyID, RouteSlug: "gemini-list",
				ProviderID: g.fixture.providerID, ProviderRevisionID: g.providerRevisionID,
				RouteRevisionID: g.routeRevisionID, TargetID: g.targetID, SlotID: g.slotID,
				CredentialID: &g.credentialID, UpstreamID: upBatch, State: "JOB_STATE_SUCCEEDED",
				Metadata: []byte(meta),
			})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := store.Put(t.Context(), &resources.Resource{
				Kind: resources.KindGeminiFile, APIKeyID: keyID, RouteSlug: "gemini-list",
				ProviderID: g.fixture.providerID, ProviderRevisionID: g.providerRevisionID,
				RouteRevisionID: g.routeRevisionID, TargetID: g.targetID, SlotID: g.slotID,
				CredentialID: &g.credentialID, UpstreamID: upFileID, State: "processed",
				Metadata: []byte(fmt.Sprintf(`{"name":"files/%s","upstream_model":"gemini-model"}`, upFileID)),
				ParentID: new(batchRes.UUID),
			}); err != nil {
				t.Fatal(err)
			}
		}

		var q10, q100 int64
		for _, tc := range []struct {
			size int
			dst  *int64
		}{{10, &q10}, {100, &q100}} {
			counter.reset()
			_, raw := g.send(t, http.MethodGet, fmt.Sprintf("/gemini/v1beta/batches?pageSize=%d", tc.size), geminiKey("owner", nil), "", http.StatusOK)
			*tc.dst = counter.total()
			var body struct {
				Operations    []json.RawMessage `json:"operations"`
				NextPageToken string            `json:"nextPageToken"`
			}
			if err := json.Unmarshal(raw, &body); err != nil || len(body.Operations) != tc.size || body.NextPageToken == "" {
				t.Fatalf("gemini pageSize=%d: len=%d next=%q err=%v", tc.size, len(body.Operations), body.NextPageToken, err)
			}
		}
		if q10 != q100 || q100 > 6 {
			t.Fatalf("Gemini batch list SQL query counts not constant: pageSize10=%d pageSize100=%d (want equal and <= 6)", q10, q100)
		}
	})

	t.Run("OpenAI Gemini-managed terminal batches limit 10 vs 100", func(t *testing.T) {
		t.Parallel()
		basePool, _ := harness.Database(t)
		pool, counter := newTracedPool(t, basePool)
		g := newStoredGateway(t, newUsageFixture(t, pool), storedPlan{
			slug: "gem-managed-list", model: "gemini-model", kind: "gemini", surface: "openai", version: "/v1beta",
			operations: []string{"generation", "batch"}, upstream: &retainedUpstream{replies: geminiReplies},
		})
		keyID := g.key(t, "owner")
		store := resources.New(pool)
		for i := range 105 {
			upBatch := fmt.Sprintf("gmbatch%04d", i)
			upFile := fmt.Sprintf("files/gmres%04d", i)
			meta := fmt.Sprintf(`{"adapter":%q,"upstream_model":"gemini-model","endpoint":"/v1/chat/completions","local_input_file_id":"file_local_%d","status":"completed","provider_batch":{"name":"batches/%s","done":true,"response":{"responsesFile":%q}}}`,
				connectors.BatchGeminiManaged, i, upBatch, upFile)
			batchRes, err := store.Put(t.Context(), &resources.Resource{
				Kind: resources.KindBatch, APIKeyID: keyID, RouteSlug: "gem-managed-list",
				ProviderID: g.fixture.providerID, ProviderRevisionID: g.providerRevisionID,
				RouteRevisionID: g.routeRevisionID, TargetID: g.targetID, SlotID: g.slotID,
				CredentialID: &g.credentialID, UpstreamID: upBatch, State: "completed",
				Metadata: []byte(meta),
			})
			if err != nil {
				t.Fatal(err)
			}
			for _, role := range []string{"output", "error"} {
				if _, err := store.Put(t.Context(), &resources.Resource{
					Kind: resources.KindFile, APIKeyID: keyID, RouteSlug: "gem-managed-list",
					ProviderID: g.fixture.providerID, ProviderRevisionID: g.providerRevisionID,
					RouteRevisionID: g.routeRevisionID, TargetID: g.targetID, SlotID: g.slotID,
					CredentialID: &g.credentialID, UpstreamID: upFile + "#" + role, State: "processed",
					Metadata: []byte(fmt.Sprintf(`{"adapter":%q,"upstream_model":"gemini-model","role":%q,"responses_file":%q}`, connectors.BatchGeminiManaged, role, upFile)),
					ParentID: new(batchRes.UUID),
				}); err != nil {
					t.Fatal(err)
				}
			}
		}

		var q10, q100 int64
		for _, tc := range []struct {
			limit int
			dst   *int64
		}{{10, &q10}, {100, &q100}} {
			counter.reset()
			_, raw := g.send(t, http.MethodGet, fmt.Sprintf("/v1/batches?limit=%d", tc.limit), map[string]string{"Authorization": "Bearer owner"}, "", http.StatusOK)
			*tc.dst = counter.total()
			var body struct {
				Data []struct {
					OutputFileID string `json:"output_file_id"`
					ErrorFileID  string `json:"error_file_id"`
				} `json:"data"`
				HasMore bool `json:"has_more"`
			}
			if err := json.Unmarshal(raw, &body); err != nil || len(body.Data) != tc.limit || !body.HasMore {
				t.Fatalf("gemini-managed limit=%d: len=%d has_more=%v err=%v", tc.limit, len(body.Data), body.HasMore, err)
			}
			for _, item := range body.Data {
				if !strings.HasPrefix(item.OutputFileID, "file_") || !strings.HasPrefix(item.ErrorFileID, "file_") {
					t.Fatalf("missing mapped Gemini-managed file IDs: %+v", item)
				}
			}
		}
		if q10 != q100 || q100 > 4 {
			t.Fatalf("OpenAI Gemini-managed batch list SQL query counts not constant: limit10=%d limit100=%d (want equal and <= 4)", q10, q100)
		}
	})

	t.Run("Cloud batches limit 10 vs 100", func(t *testing.T) {
		t.Parallel()
		basePool, _ := harness.Database(t)
		pool, counter := newTracedPool(t, basePool)
		g := newStoredGateway(t, newUsageFixture(t, pool), storedPlan{
			slug: "cloud-list", model: "bedrock-model", kind: "openai",
			operations: []string{"generation", "batch"}, upstream: &retainedUpstream{replies: openAIReplies},
		})
		keyID := g.key(t, "owner")
		store := resources.New(pool)
		for i := range 105 {
			meta := fmt.Sprintf(`{"dialect":%q,"upstream_model":"bedrock-model","provider_job":{"jobArn":"arn:aws:bedrock:us-east-1:123456789012:model-invocation-job/job-%04d","status":"Completed"}}`,
				connectors.BedrockBatchProfile, i)
			if _, err := store.Put(t.Context(), &resources.Resource{
				Kind: resources.KindCloudBatch, APIKeyID: keyID, RouteSlug: "cloud-list",
				ProviderID: g.fixture.providerID, ProviderRevisionID: g.providerRevisionID,
				RouteRevisionID: g.routeRevisionID, TargetID: g.targetID, SlotID: g.slotID,
				CredentialID: &g.credentialID, UpstreamID: fmt.Sprintf("arn:aws:bedrock:us-east-1:123456789012:model-invocation-job/job-%04d", i),
				State: "completed", Metadata: []byte(meta),
			}); err != nil {
				t.Fatal(err)
			}
		}

		var q10, q100 int64
		for _, tc := range []struct {
			limit int
			dst   *int64
		}{{10, &q10}, {100, &q100}} {
			counter.reset()
			_, raw := g.send(t, http.MethodGet, fmt.Sprintf("/native/%s/batch-jobs?limit=%d", connectors.BedrockBatchProfile, tc.limit), map[string]string{"Authorization": "Bearer owner"}, "", http.StatusOK)
			*tc.dst = counter.total()
			var body struct {
				Data    []json.RawMessage `json:"data"`
				HasMore bool              `json:"has_more"`
			}
			if err := json.Unmarshal(raw, &body); err != nil || len(body.Data) != tc.limit || !body.HasMore {
				t.Fatalf("cloud limit=%d: len=%d has_more=%v err=%v", tc.limit, len(body.Data), body.HasMore, err)
			}
		}
		if q10 != q100 || q100 > 5 {
			t.Fatalf("Cloud batch list SQL query counts not constant: limit10=%d limit100=%d (want equal and <= 5)", q10, q100)
		}
	})
}

func seedBenchProviderRoute(b *testing.B, pool *pgxpool.Pool) (keyID, providerID, provRevID, routeRevID, slotID, targetID, credID, installation string) {
	b.Helper()
	ctx := b.Context()
	ownerID, projectID := uuid.NewString(), uuid.NewString()
	providerID, keyID = uuid.NewString(), uuid.NewString()
	provRevID, routeRevID, slotID, targetID, credID = uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	modelID, routeID := uuid.NewString(), uuid.NewString()

	mustExecTB := func(sql string, args ...any) {
		b.Helper()
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			b.Fatal(err)
		}
	}
	mustExecTB(`INSERT INTO olp.users (id,email,display_name,role,etag) VALUES ($1::uuid,$1::text || '@example.com','Bench','owner',$1::uuid)`, ownerID)
	mustExecTB(`INSERT INTO olp.projects (id,name,etag,created_by) VALUES ($1::uuid,$1::text,$1::uuid,$2)`, projectID, ownerID)
	mustExecTB(`INSERT INTO olp.providers (id,name,kind,state,configuration,etag,slots_etag,created_by,project_id) VALUES ($1::uuid,$1::text,'openai','active','{}',$1::uuid,$1::uuid,$2,$3)`, providerID, ownerID, projectID)
	mustExecTB(`INSERT INTO olp.api_keys (id,lookup_id,digest,name,created_by,policy,etag,project_id) VALUES ($1::uuid,$1::text,decode(repeat('00',32),'hex'),'Bench',$2,'{}',$1::uuid,$3)`, keyID, ownerID, projectID)
	mustExecTB(`INSERT INTO olp.provider_credentials (id,provider_id,version) VALUES ($1,$2,1)`, credID, providerID)

	credVer := 1
	slot := routing.Slot{ID: slotID, Name: "default", Enabled: true, Weight: 1, CredentialID: &credID, CredentialVersion: &credVer}
	provCfg, _ := json.Marshal(map[string]any{"kind": "openai", "endpoint": "https://api.openai.com/v1", "auth_mode": "api_key", "deployment": "bench-model", "profile_id": "openai-v1-chat", "profile_revision": connectors.ProfileRevision})
	models, _ := json.Marshal([]routing.RevisionModel{{ID: modelID, UpstreamModel: "bench-model", DisplayName: "bench-model"}})
	slots, _ := json.Marshal([]routing.RevisionSlot{{Slot: slot, Default: true}})
	mustExecTB(`INSERT INTO olp.provider_revisions (id,provider_id,revision,name,configuration,models,slots,credential_version,source_etag,activated_by) VALUES ($1,$2,1,'bench',$3,$4,$5,1,$1,$6)`, provRevID, providerID, provCfg, models, slots, ownerID)
	mustExecTB(`UPDATE olp.providers SET active_revision=1,active_revision_id=$2 WHERE id=$1`, providerID, provRevID)

	targets, _ := json.Marshal([]routing.PublishedTarget{{ID: targetID, ProviderModelID: modelID, ProviderID: providerID, ProviderModel: "bench-model", Weight: 1, TimeoutMS: 2000}})
	ops, _ := json.Marshal([]string{"generation", "batch"})
	fidelity, _ := json.Marshal(routing.RouteFidelity{Mode: routing.FidelityStrict})
	mustExecTB(`INSERT INTO olp.routes (id,slug,created_by,latest_revision,latest_revision_id,etag,project_id) VALUES ($1,'bench-route',$2,1,$3,$4,$5)`, routeID, ownerID, routeRevID, uuid.NewString(), projectID)
	mustExecTB(`INSERT INTO olp.route_revisions (id,route_id,revision,slug,operations,overall_timeout_ms,max_attempts,targets,source_draft_id,activated_by,routing_policy,fidelity,behavior) VALUES ($1,$2,1,'bench-route',$3,5000,1,$4,$5,$6,'{}',$7,'{}')`, routeRevID, routeID, ops, targets, uuid.NewString(), ownerID, fidelity)

	var err error
	installation, err = database.Installation(ctx, pool)
	if err != nil {
		b.Fatal(err)
	}
	return keyID, providerID, provRevID, routeRevID, slotID, targetID, credID, installation
}

func BenchmarkResolveBatch(b *testing.B) {
	basePool, _ := harness.Database(b)
	pool, counter := newTracedPool(b, basePool)
	keyID, providerID, provRevID, routeRevID, slotID, targetID, credID, _ := seedBenchProviderRoute(b, pool)
	resolver := resources.NewResolver(pool)

	for _, size := range []int{10, 100, 1000} {
		reqs := make([]resources.ResolveRequest, size)
		for i := range size {
			reqs[i] = resources.ResolveRequest{
				Resource: &resources.Resource{
					Kind: resources.KindAnthropicFile, APIKeyID: keyID, RouteSlug: "bench-route",
					ProviderID: providerID, ProviderRevisionID: provRevID, RouteRevisionID: routeRevID,
					SlotID: slotID, TargetID: targetID, CredentialID: &credID, UpstreamID: fmt.Sprintf("f-%d", i), State: "active",
				},
				Operation: "batch",
			}
		}
		b.Run(fmt.Sprintf("size=%d", size), func(b *testing.B) {
			counter.reset()
			b.ResetTimer()
			for range b.N {
				res, err := resolver.ResolveBatch(b.Context(), reqs)
				if err != nil || len(res) != size {
					b.Fatalf("err=%v len=%d", err, len(res))
				}
			}
			b.StopTimer()
			b.ReportMetric(float64(counter.total())/float64(b.N), "queries/op")
		})
	}
}

func BenchmarkReadDurableContractsAndUpstreamBatch(b *testing.B) {
	basePool, _ := harness.Database(b)
	pool, counter := newTracedPool(b, basePool)
	keyID, providerID, provRevID, routeRevID, slotID, targetID, credID, installation := seedBenchProviderRoute(b, pool)

	ring, err := secrets.ParseRingWithUnwrapper(b.Context(), fmt.Appendf(nil, `{"active_version":1,"keys":[{"version":1,"key":%q}]}`, strings.Repeat("01", 32)), nil)
	if err != nil {
		b.Fatal(err)
	}
	if _, err := pool.Exec(b.Context(), `UPDATE olp.installation SET active_key_version=1 WHERE singleton`); err != nil {
		b.Fatal(err)
	}
	contracts := resources.NewContractStore(pool, installation, ring)
	store := resources.New(pool)

	version := resources.DurableContractVersion
	expires := time.Now().UTC().Add(24 * time.Hour)
	allBatchIDs := make([]string, 0, 100)
	allLookups := make([]resources.UpstreamLookup, 0, 200)
	for i := range 100 {
		upBatch := fmt.Sprintf("batch_%04d", i)
		batchRes, err := contracts.PutDurableContract(b.Context(), &resources.Resource{
			Kind: resources.KindStrictBatch, APIKeyID: keyID, RouteSlug: "bench-route",
			ProviderID: providerID, ProviderRevisionID: provRevID, RouteRevisionID: routeRevID,
			TargetID: targetID, SlotID: slotID, CredentialID: &credID, UpstreamID: upBatch,
			State: "completed", Metadata: []byte(`{"upstream_model":"bench-model"}`),
			ContractVersion: &version, ExpiresAt: &expires,
		}, []byte(`{"version":"native-durable-v1","binding":"bench-model"}`))
		if err != nil {
			b.Fatal(err)
		}
		allBatchIDs = append(allBatchIDs, batchRes.ID)
		for _, role := range []string{"out", "err"} {
			upFile := fmt.Sprintf("file_%s_%04d", role, i)
			if _, err := contracts.PutDurableContract(b.Context(), &resources.Resource{
				Kind: resources.KindStrictFile, APIKeyID: keyID, RouteSlug: "bench-route",
				ProviderID: providerID, ProviderRevisionID: provRevID, RouteRevisionID: routeRevID,
				TargetID: targetID, SlotID: slotID, CredentialID: &credID, UpstreamID: upFile,
				ParentID: new(batchRes.UUID), State: "processed", Metadata: []byte(`{"upstream_model":"bench-model"}`),
				ContractVersion: &version, ExpiresAt: &expires,
			}, []byte(`{"version":"native-durable-v1","binding":"bench-model"}`)); err != nil {
				b.Fatal(err)
			}
			id := batchRes.NativeIdentity()
			id.Kind, id.UpstreamID = resources.KindStrictFile, upFile
			allLookups = append(allLookups, resources.UpstreamLookup{Identity: id, BatchID: new(batchRes.UUID)})
		}
	}

	for _, size := range []int{10, 100} {
		ids := allBatchIDs[:size]
		lookups := allLookups[:size*2]
		b.Run(fmt.Sprintf("contracts_size=%d", size), func(b *testing.B) {
			counter.reset()
			b.ResetTimer()
			for range b.N {
				res, err := contracts.ReadDurableContracts(b.Context(), resources.KindStrictBatch, keyID, ids)
				if err != nil || len(res) != size {
					b.Fatalf("err=%v len=%d", err, len(res))
				}
			}
			b.StopTimer()
			b.ReportMetric(float64(counter.total())/float64(b.N), "queries/op")
		})
		b.Run(fmt.Sprintf("upstream_files_size=%d", size), func(b *testing.B) {
			counter.reset()
			b.ResetTimer()
			for range b.N {
				res, err := store.GetUpstreamBatch(b.Context(), lookups)
				if err != nil || len(res) != len(lookups) {
					b.Fatalf("err=%v len=%d", err, len(res))
				}
			}
			b.StopTimer()
			b.ReportMetric(float64(counter.total())/float64(b.N), "queries/op")
		})
	}
}
