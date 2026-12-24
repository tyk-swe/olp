//go:build integration

package integration_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/tyk-swe/olp/internal/domain/retained"
	"github.com/tyk-swe/olp/internal/resources"
	"github.com/tyk-swe/olp/internal/routing"
	"github.com/tyk-swe/olp/internal/usage/rates"
	"github.com/tyk-swe/olp/tests/harness"
)

type parallelUpstream struct {
	delay       time.Duration
	inFlight    atomic.Int64
	maxInFlight atomic.Int64
	total       atomic.Int64
	handler     func(w http.ResponseWriter, r *http.Request)
}

func (u *parallelUpstream) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	cur := u.inFlight.Add(1)
	for {
		prev := u.maxInFlight.Load()
		if cur <= prev || u.maxInFlight.CompareAndSwap(prev, cur) {
			break
		}
	}
	u.total.Add(1)
	defer u.inFlight.Add(-1)

	if u.delay > 0 {
		timer := time.NewTimer(u.delay)
		defer timer.Stop()
		select {
		case <-r.Context().Done():
			http.Error(w, "cancelled", http.StatusRequestTimeout)
			return
		case <-timer.C:
		}
	}
	u.handler(w, r)
}

func seedProviderResources(t *testing.T, g *storedGateway, keyID, kind string, count int, upstreamPrefix string) []string {
	t.Helper()
	ctx := t.Context()
	ids := make([]string, count)
	baseTime := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

	metadata := fmt.Sprintf(`{"upstream_model":%q}`, g.plan.model)
	batch := &pgx.Batch{}
	for i := range count {
		uid := uuid.New()
		ids[i] = resources.LocalID(kind, uid)
		upstreamID := fmt.Sprintf("%s%d", upstreamPrefix, i+1)
		createdAt := baseTime.Add(time.Duration(i+1) * time.Millisecond)
		batch.Queue(`INSERT INTO olp.provider_resources
			(id,kind,api_key_id,route_slug,provider_id,provider_revision_id,route_revision_id,slot_id,credential_id,upstream_id,state,metadata,target_id,contract_version,created_at)
			VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,'active',$11::jsonb,$12,$13,$14)`,
			uid, kind, keyID, g.plan.slug, g.fixture.providerID, g.providerRevisionID, g.routeRevisionID,
			g.slotID, g.credentialID, upstreamID, metadata, g.targetID, retained.Revision, createdAt)
	}
	br := g.fixture.pool.SendBatch(ctx, batch)
	defer func() { _ = br.Close() }()
	for i := range count {
		if _, err := br.Exec(); err != nil {
			t.Fatalf("seed %s[%d]: %v", kind, i, err)
		}
	}
	if err := br.Close(); err != nil {
		t.Fatalf("close seed %s batch: %v", kind, err)
	}
	// Return newest-first order matching default DESC listing.
	slices.Reverse(ids)
	return ids
}

func TestRetainedListParallelFanoutVectorStores(t *testing.T) {
	t.Parallel()
	pool, _ := harness.Database(t)
	fixture := newUsageFixture(t, pool)
	const slug, model = "stores-par", "stores-par-model"
	price := rates.NewRoutingPrice(rates.RoutingPrice{
		Price:       rates.Price{ProviderKind: "azure_openai", Model: model, Operation: "vector_store", StoragePerGiBDay: new("0.10"), Currency: "USD"},
		EffectiveAt: fixture.observedAt,
	})

	upstream := &parallelUpstream{
		delay: 25 * time.Millisecond,
		handler: func(w http.ResponseWriter, r *http.Request) {
			path := providerPrefix.ReplaceAllString(r.URL.Path, "")
			id := strings.TrimPrefix(path, "/vector_stores/")
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprintf(w, `{"id":%q,"object":"vector_store","name":"notes","status":"completed","created_at":1,"file_counts":{"total":0}}`, id)
		},
	}

	g := newStoredGateway(t, fixture, storedPlan{
		slug: slug, model: model, kind: "azure_openai", operations: []string{"generation", "batch", "vector_store"},
		prices: []rates.RoutingPrice{*price}, upstream: upstream,
	})
	keyID := g.key(t, "owner")
	wantDesc := seedProviderResources(t, g, keyID, "vector_store", 30, "vs_par_")

	_, raw := g.send(t, "GET", "/v1/vector_stores?limit=24", map[string]string{"Authorization": "Bearer owner"}, "", http.StatusOK)
	var page1 struct {
		Data    []struct{ ID string } `json:"data"`
		HasMore bool                  `json:"has_more"`
		FirstID string                `json:"first_id"`
		LastID  string                `json:"last_id"`
	}
	if err := json.Unmarshal(raw, &page1); err != nil {
		t.Fatalf("decode page1: %v", err)
	}
	if len(page1.Data) != 24 || !page1.HasMore {
		t.Fatalf("page1 len=%d has_more=%v, want 24 true", len(page1.Data), page1.HasMore)
	}
	for i, item := range page1.Data {
		if item.ID != wantDesc[i] {
			t.Fatalf("page1[%d] = %s, want %s", i, item.ID, wantDesc[i])
		}
	}
	if page1.FirstID != wantDesc[0] || page1.LastID != wantDesc[23] {
		t.Fatalf("page1 cursors first=%s last=%s, want %s %s", page1.FirstID, page1.LastID, wantDesc[0], wantDesc[23])
	}

	// Regression guard: fails if upstream fetches serialize or exceed the worker cap.
	maxConc := upstream.maxInFlight.Load()
	if maxConc < 2 {
		t.Fatalf("vector_stores list serialized upstream calls: maxInFlight=%d, want >= 2", maxConc)
	}
	if maxConc > 12 {
		t.Fatalf("vector_stores list exceeded bounded worker cap: maxInFlight=%d, want <= 12", maxConc)
	}

	// Verify second page continuation token matches exact remaining items.
	_, raw2 := g.send(t, "GET", "/v1/vector_stores?limit=24&after="+page1.LastID, map[string]string{"Authorization": "Bearer owner"}, "", http.StatusOK)
	var page2 struct {
		Data    []struct{ ID string } `json:"data"`
		HasMore bool                  `json:"has_more"`
		FirstID string                `json:"first_id"`
		LastID  string                `json:"last_id"`
	}
	if err := json.Unmarshal(raw2, &page2); err != nil {
		t.Fatalf("decode page2: %v", err)
	}
	if len(page2.Data) != 6 || page2.HasMore {
		t.Fatalf("page2 len=%d has_more=%v, want 6 false", len(page2.Data), page2.HasMore)
	}
	for i, item := range page2.Data {
		if item.ID != wantDesc[24+i] {
			t.Fatalf("page2[%d] = %s, want %s", i, item.ID, wantDesc[24+i])
		}
	}
}

func TestRetainedListParallelFanoutGeminiAgents(t *testing.T) {
	t.Parallel()
	pool, _ := harness.Database(t)

	upstream := &parallelUpstream{
		delay: 25 * time.Millisecond,
		handler: func(w http.ResponseWriter, r *http.Request) {
			path := providerPrefix.ReplaceAllString(r.URL.Path, "")
			id := strings.TrimPrefix(path, "/agents/")
			w.Header().Set("Content-Type", "application/json")
			if id == "agent-par-1" {
				_, _ = fmt.Fprintf(w, `{"id":%q,"description":"root"}`, id)
				return
			}
			_, _ = fmt.Fprintf(w, `{"id":%q,"description":"child","base_agent":"agent-par-1"}`, id)
		},
	}

	g := newStoredGateway(t, newUsageFixture(t, pool), storedPlan{
		slug: "agents-par", model: "agents-par-model", kind: "gemini", surface: "gemini", profile: "gemini-agents", version: "/v1beta", secure: true,
		fidelity: routing.FidelityStrict, operations: []string{"agent_resource"}, upstream: upstream,
	})
	keyID := g.key(t, "owner")
	wantDesc := seedProviderResources(t, g, keyID, "agent_resource", 24, "agent-par-")
	rootLocalID := wantDesc[len(wantDesc)-1] // agent-par-1 is oldest

	_, raw := g.send(t, "GET", "/gemini/v1beta/agents?page_size=20", map[string]string{"x-goog-api-key": "owner"}, "", http.StatusOK)
	var page struct {
		Agents []struct {
			ID        string `json:"id"`
			BaseAgent string `json:"base_agent"`
		} `json:"agents"`
		NextPageToken string `json:"next_page_token"`
	}
	if err := json.Unmarshal(raw, &page); err != nil {
		t.Fatalf("decode agents page: %v", err)
	}
	if len(page.Agents) != 20 || page.NextPageToken != wantDesc[19] {
		t.Fatalf("agents page len=%d next_page_token=%q, want 20 %q", len(page.Agents), page.NextPageToken, wantDesc[19])
	}
	for i, agent := range page.Agents {
		if agent.ID != wantDesc[i] {
			t.Fatalf("agents[%d].ID = %s, want %s", i, agent.ID, wantDesc[i])
		}
		if agent.BaseAgent != rootLocalID {
			t.Fatalf("agents[%d].BaseAgent = %q, want %q", i, agent.BaseAgent, rootLocalID)
		}
	}

	maxConc := upstream.maxInFlight.Load()
	if maxConc < 2 {
		t.Fatalf("gemini agents list serialized upstream calls: maxInFlight=%d, want >= 2", maxConc)
	}
	if maxConc > 12 {
		t.Fatalf("gemini agents list exceeded bounded worker cap: maxInFlight=%d, want <= 12", maxConc)
	}
}

func TestRetainedListParallelPartialNotFoundAndRefill(t *testing.T) {
	t.Parallel()
	pool, _ := harness.Database(t)
	fixture := newUsageFixture(t, pool)
	const slug, model = "stores-404", "stores-404-model"
	price := rates.NewRoutingPrice(rates.RoutingPrice{
		Price:       rates.Price{ProviderKind: "azure_openai", Model: model, Operation: "vector_store", StoragePerGiBDay: new("0.10"), Currency: "USD"},
		EffectiveAt: fixture.observedAt,
	})

	missing := map[string]bool{
		"vs_miss_19": true,
		"vs_miss_17": true,
		"vs_miss_14": true,
		"vs_miss_11": true,
	}
	upstream := &parallelUpstream{
		delay: 10 * time.Millisecond,
		handler: func(w http.ResponseWriter, r *http.Request) {
			path := providerPrefix.ReplaceAllString(r.URL.Path, "")
			id := strings.TrimPrefix(path, "/vector_stores/")
			w.Header().Set("Content-Type", "application/json")
			if missing[id] {
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write([]byte(`{"error":{"message":"not found","type":"invalid_request_error"}}`))
				return
			}
			_, _ = fmt.Fprintf(w, `{"id":%q,"object":"vector_store","name":"notes","status":"completed","created_at":1,"file_counts":{"total":0}}`, id)
		},
	}

	g := newStoredGateway(t, fixture, storedPlan{
		slug: slug, model: model, kind: "azure_openai", operations: []string{"generation", "batch", "vector_store"},
		prices: []rates.RoutingPrice{*price}, upstream: upstream,
	})
	keyID := g.key(t, "owner")
	// 20 items: vs_miss_20 .. vs_miss_1 (newest first).
	wantAll := seedProviderResources(t, g, keyID, "vector_store", 20, "vs_miss_")
	wantLive := make([]string, 0, 16)
	for i, id := range wantAll {
		num := 20 - i
		if !missing["vs_miss_"+strconv.Itoa(num)] {
			wantLive = append(wantLive, id)
		}
	}

	_, raw := g.send(t, "GET", "/v1/vector_stores?limit=12", map[string]string{"Authorization": "Bearer owner"}, "", http.StatusOK)
	var page struct {
		Data    []struct{ ID string } `json:"data"`
		HasMore bool                  `json:"has_more"`
	}
	if err := json.Unmarshal(raw, &page); err != nil {
		t.Fatalf("decode page: %v", err)
	}
	if len(page.Data) != 12 || !page.HasMore {
		t.Fatalf("page len=%d has_more=%v, want 12 true", len(page.Data), page.HasMore)
	}
	for i, item := range page.Data {
		if item.ID != wantLive[i] {
			t.Fatalf("page[%d] = %s, want %s", i, item.ID, wantLive[i])
		}
	}

	// Verify the 4 missing stores were reconciled to deleted in Postgres.
	var deletedCount int
	if err := pool.QueryRow(t.Context(), `SELECT count(*) FROM olp.provider_resources WHERE api_key_id=$1 AND state='deleted'`, keyID).Scan(&deletedCount); err != nil {
		t.Fatal(err)
	}
	if deletedCount != 4 {
		t.Fatalf("reconciled deleted count = %d, want 4", deletedCount)
	}
}

func TestRetainedListParallelErrorCancelsAndSettlesHolds(t *testing.T) {
	t.Parallel()
	pool, _ := harness.Database(t)
	fixture := newUsageFixture(t, pool)
	const slug, model = "stores-err", "stores-err-model"
	price := rates.NewRoutingPrice(rates.RoutingPrice{
		Price:       rates.Price{ProviderKind: "azure_openai", Model: model, Operation: "vector_store", StoragePerGiBDay: new("0.10"), Currency: "USD"},
		EffectiveAt: fixture.observedAt,
	})

	sink := &terminals{}
	startedNext := make(chan struct{})
	var failMode atomic.Bool
	failMode.Store(true)
	var cancelledCount atomic.Int64

	upstream := &parallelUpstream{
		handler: func(w http.ResponseWriter, r *http.Request) {
			path := providerPrefix.ReplaceAllString(r.URL.Path, "")
			id := strings.TrimPrefix(path, "/vector_stores/")
			w.Header().Set("Content-Type", "application/json")
			if failMode.Load() {
				// Hold the first result until a worker completes another request
				// and starts item 13, beyond the initial 12-worker wave.
				if id == "vs_err_20" {
					select {
					case <-startedNext:
					case <-r.Context().Done():
						return
					}

					w.WriteHeader(http.StatusInternalServerError)
					_, _ = w.Write([]byte(`{"error":{"message":"upstream failure","type":"server_error"}}`))
					return
				}
				if id == "vs_err_8" {
					close(startedNext)
				}
				if id != "vs_err_19" {
					timer := time.NewTimer(250 * time.Millisecond)
					defer timer.Stop()
					select {
					case <-r.Context().Done():
						cancelledCount.Add(1)
						return
					case <-timer.C:
					}
				}
			}
			_, _ = fmt.Fprintf(w, `{"id":%q,"object":"vector_store","name":"notes","status":"completed","created_at":1,"file_counts":{"total":0}}`, id)
		},
	}

	g := newStoredGateway(t, fixture, storedPlan{
		slug: slug, model: model, kind: "azure_openai", operations: []string{"generation", "batch", "vector_store"},
		prices: []rates.RoutingPrice{*price}, upstream: upstream, sink: sink,
	})
	keyID := g.key(t, "owner")
	seedProviderResources(t, g, keyID, "vector_store", 20, "vs_err_")

	g.send(t, "GET", "/v1/vector_stores?limit=20", map[string]string{"Authorization": "Bearer owner"}, "", http.StatusInternalServerError)

	records := sink.all()
	if len(records) != 1 {
		t.Fatalf("got %d terminal records for failed page", len(records))
	}
	attempts := records[0].Attempts
	if len(attempts) == 0 || int64(len(attempts)) < upstream.total.Load() || attempts[0].Class != "upstream_server" {
		t.Fatalf("failed page recorded %d attempts, want the first error and every dispatched sibling", len(attempts))
	}
	observed := 0
	for _, attempt := range attempts {
		if attempt.Committed {
			t.Fatal("failed page committed a partial response")
		}
		if attempt.Class == "success" {
			observed++
			if !attempt.UsageObserved || !attempt.TokenlessUsage || attempt.BillingUncertain {
				t.Fatal("successful sibling lacked completed request usage")
			}
		}
	}
	if observed == 0 {
		t.Fatal("successful sibling missing from failed page accounting")
	}

	var persisted int
	if err := pool.QueryRow(t.Context(), "SELECT count(*) FROM olp.provider_resources WHERE api_key_id=$1 AND kind='vector_store' AND metadata->>'native_status'='completed'", keyID).Scan(&persisted); err != nil {
		t.Fatal(err)
	}
	if persisted != observed {
		t.Fatalf("persisted %d resource observations for %d successful reads on failed page", persisted, observed)
	}

	// Recover upstream and confirm a subsequent list succeeds cleanly (no leaked holds/quota locks).
	failMode.Store(false)
	_, raw := g.send(t, "GET", "/v1/vector_stores?limit=20", map[string]string{"Authorization": "Bearer owner"}, "", http.StatusOK)
	var page struct {
		Data []struct{ ID string } `json:"data"`
	}
	if err := json.Unmarshal(raw, &page); err != nil {
		t.Fatalf("decode recovery page: %v", err)
	}
	if len(page.Data) != 20 {
		t.Fatalf("recovery page len = %d, want 20", len(page.Data))
	}
	if cancelledCount.Load() == 0 {
		t.Logf("note: all in-flight siblings completed before cancel observed; total upstream calls=%d", upstream.total.Load())
	}
}

func TestRetainedListParallelScaleAndTiming(t *testing.T) {
	t.Parallel()
	pool, _ := harness.Database(t)
	fixture := newUsageFixture(t, pool)
	const slug, model = "stores-scale", "stores-scale-model"
	price := rates.NewRoutingPrice(rates.RoutingPrice{
		Price:       rates.Price{ProviderKind: "azure_openai", Model: model, Operation: "vector_store", StoragePerGiBDay: new("0.10"), Currency: "USD"},
		EffectiveAt: fixture.observedAt,
	})

	// 10ms simulated upstream RTT per item:
	// Sequential 1,000 items would take > 10s + DB overhead; 12-worker parallel takes ~1s.
	const itemDelay = 10 * time.Millisecond
	upstream := &parallelUpstream{
		delay: itemDelay,
		handler: func(w http.ResponseWriter, r *http.Request) {
			path := providerPrefix.ReplaceAllString(r.URL.Path, "")
			id := strings.TrimPrefix(path, "/vector_stores/")
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprintf(w, `{"id":%q,"object":"vector_store","name":"notes","status":"completed","created_at":1,"file_counts":{"total":0}}`, id)
		},
	}

	g := newStoredGateway(t, fixture, storedPlan{
		slug: slug, model: model, kind: "azure_openai", operations: []string{"generation", "batch", "vector_store"},
		prices: []rates.RoutingPrice{*price}, upstream: upstream,
	})
	keyID := g.key(t, "owner")
	wantDesc := seedProviderResources(t, g, keyID, "vector_store", 1000, "vs_scale_")

	for _, limit := range []int{20, 100, 1000} {
		upstream.maxInFlight.Store(0)
		start := time.Now()
		ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
		req, err := http.NewRequestWithContext(ctx, "GET", fmt.Sprintf("%s/v1/vector_stores?limit=%d", g.server.URL, limit), nil)
		if err != nil {
			cancel()
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer owner")
		resp, err := g.server.Client().Do(req)
		if err != nil {
			cancel()
			t.Fatalf("limit=%d request failed: %v", limit, err)
		}
		var page struct {
			Data    []struct{ ID string } `json:"data"`
			HasMore bool                  `json:"has_more"`
			FirstID string                `json:"first_id"`
			LastID  string                `json:"last_id"`
		}
		if err := json.NewDecoder(resp.Body).Decode(&page); err != nil {
			_ = resp.Body.Close()
			cancel()
			t.Fatalf("limit=%d decode failed: %v", limit, err)
		}
		if err := resp.Body.Close(); err != nil {
			cancel()
			t.Fatalf("limit=%d close body failed: %v", limit, err)
		}
		cancel()
		elapsed := time.Since(start)

		if resp.StatusCode != http.StatusOK {
			t.Fatalf("limit=%d status=%d, want 200", limit, resp.StatusCode)
		}
		if len(page.Data) != limit {
			t.Fatalf("limit=%d got %d items, want %d", limit, len(page.Data), limit)
		}
		if page.FirstID != wantDesc[0] || page.LastID != wantDesc[limit-1] {
			t.Fatalf("limit=%d cursors mismatch", limit)
		}
		if page.HasMore != (limit < 1000) {
			t.Fatalf("limit=%d has_more=%v, want %v", limit, page.HasMore, limit < 1000)
		}
		maxConc := upstream.maxInFlight.Load()
		if maxConc < 2 || maxConc > 12 {
			t.Fatalf("limit=%d maxInFlight=%d, want in [2, 12]", limit, maxConc)
		}
		t.Logf("vector_stores limit=%d elapsed=%s maxInFlight=%d (sequential lower bound=%s)",
			limit, elapsed.Round(time.Millisecond), maxConc, time.Duration(limit)*itemDelay)
	}
}
