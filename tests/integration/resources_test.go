//go:build integration

package integration_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/tyk-swe/olp/internal/domain/retained"
	keyauthority "github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/limits"
	"github.com/tyk-swe/olp/internal/limits/ledger"
	"github.com/tyk-swe/olp/internal/resources"
	"github.com/tyk-swe/olp/internal/routing"
	"github.com/tyk-swe/olp/internal/usage/rates"
	"github.com/tyk-swe/olp/tests/harness"
)

func TestListedResourcesSkipStaleRowsAndRefillPages(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool, _ := harness.Database(t)
	fixture := newUsageFixture(t, pool)

	const (
		slug          = "stored-listed"
		forbiddenSlug = "stored-hidden"
		model         = "listed-model"
		tunedModel    = "discovered-tuning-model"
		upstreamJob   = "ftjob-observed"
		tuningPath    = "/v1/fine_tuning/jobs"
	)
	price := rates.NewRoutingPrice(rates.RoutingPrice{
		Price:       rates.Price{ProviderKind: "openai", Model: model, Operation: "fine_tuning", PerRequest: new("0.60"), Currency: "USD"},
		EffectiveAt: fixture.observedAt,
	})
	stored := newStoredGateway(t, fixture, storedPlan{
		slug: slug, model: model, operations: []string{"batch", "fine_tuning"}, prices: []rates.RoutingPrice{*price},
		upstream: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != tuningPath+"/"+upstreamJob {
				http.NotFound(w, r)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprintf(w, `{"id":%q,"created_at":%d,"status":"succeeded","trained_tokens":12,"fine_tuned_model":%q,"training_file":"file-unbound"}`, upstreamJob, fixture.observedAt.Unix(), tunedModel)
		}),
	})
	store, runtime, mux, httpServer := stored.store, stored.runtime, stored.mux, stored.server
	providerRevisionID, routeRevisionID, slotID, targetID, credentialID := stored.providerRevisionID, stored.routeRevisionID, stored.slotID, stored.targetID, stored.credentialID
	_, forbiddenRevisionID := stored.seedRoute(forbiddenSlug)
	newKey := stored.key
	put := func(t *testing.T, keyID, kind, upstream string, revise func(*resources.Resource)) *resources.Resource {
		t.Helper()
		resource := fixture.resource(kind, keyID, upstream)
		if revise != nil {
			revise(resource)
		}
		stored, err := store.Put(ctx, resource)
		if err != nil {
			t.Fatal(err)
		}
		return stored
	}
	pin := func(resource *resources.Resource) {
		resource.RouteSlug = slug
		resource.ProviderRevisionID = providerRevisionID
		resource.RouteRevisionID = routeRevisionID
		resource.SlotID = slotID
		resource.TargetID = targetID
		resource.CredentialID = &credentialID
	}
	valid := func(t *testing.T, keyID, kind, upstream string) *resources.Resource {
		return put(t, keyID, kind, upstream, pin)
	}
	stale := func(t *testing.T, keyID, kind, upstream string) *resources.Resource {
		return put(t, keyID, kind, upstream, nil)
	}
	get := func(t *testing.T, secret, path string) map[string]json.RawMessage {
		t.Helper()
		request, err := http.NewRequestWithContext(ctx, http.MethodGet, httpServer.URL+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		request.Header.Set("Authorization", "Bearer "+secret)
		response, err := httpServer.Client().Do(request)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = response.Body.Close() }()
		body, err := io.ReadAll(response.Body)
		if err != nil {
			t.Fatal(err)
		}
		if response.StatusCode != http.StatusOK {
			t.Fatalf("GET %s = %d %s, want 200", path, response.StatusCode, body)
		}
		var decoded map[string]json.RawMessage
		if err := json.Unmarshal(body, &decoded); err != nil {
			t.Fatalf("GET %s body %s: %v", path, body, err)
		}
		return decoded
	}
	geminiNames := func(t *testing.T, body map[string]json.RawMessage) []string {
		t.Helper()
		var files []struct {
			Name string `json:"name"`
		}
		if err := json.Unmarshal(body["files"], &files); err != nil {
			t.Fatalf("files %s: %v", body["files"], err)
		}
		names := make([]string, len(files))
		for i, file := range files {
			names[i] = file.Name
		}
		return names
	}
	sameStrings := func(t *testing.T, what string, got []string, want ...string) {
		t.Helper()
		if len(got) != len(want) {
			t.Fatalf("%s: got %v, want %v", what, got, want)
		}
		for i := range want {
			if got[i] != want[i] {
				t.Fatalf("%s: got %v, want %v", what, got, want)
			}
		}
	}

	t.Run("stale and hidden rows are skipped", func(t *testing.T) {
		keyID := newKey(t, "mixed")
		oldest := valid(t, keyID, resources.KindGeminiFile, "mixed-oldest")
		stale(t, keyID, resources.KindGeminiFile, "mixed-stale")
		put(t, keyID, resources.KindGeminiFile, "mixed-hidden", func(resource *resources.Resource) {
			resource.RouteSlug = forbiddenSlug
			resource.ProviderRevisionID = providerRevisionID
			resource.RouteRevisionID = forbiddenRevisionID
			resource.SlotID = slotID
			resource.TargetID = targetID
			resource.CredentialID = &credentialID
		})
		newest := valid(t, keyID, resources.KindGeminiFile, "mixed-newest")
		body := get(t, "mixed", "/gemini/v1beta/files?pageSize=10")
		sameStrings(t, "listed files", geminiNames(t, body), "files/"+newest.ID, "files/"+oldest.ID)
		if _, ok := body["nextPageToken"]; ok {
			t.Fatalf("nextPageToken = %s, want none", body["nextPageToken"])
		}
	})

	t.Run("a full page of stale rows refills from later valid rows", func(t *testing.T) {
		keyID := newKey(t, "refill")
		oldest := valid(t, keyID, resources.KindGeminiFile, "refill-oldest")
		middle := valid(t, keyID, resources.KindGeminiFile, "refill-middle")
		newest := valid(t, keyID, resources.KindGeminiFile, "refill-newest")
		for _, upstream := range []string{"refill-stale-1", "refill-stale-2", "refill-stale-3", "refill-stale-4"} {
			stale(t, keyID, resources.KindGeminiFile, upstream)
		}
		body := get(t, "refill", "/gemini/v1beta/files?pageSize=2")
		sameStrings(t, "first page", geminiNames(t, body), "files/"+newest.ID, "files/"+middle.ID)
		var token string
		if err := json.Unmarshal(body["nextPageToken"], &token); err != nil || token != middle.ID {
			t.Fatalf("nextPageToken = %s, want %q", body["nextPageToken"], middle.ID)
		}
		body = get(t, "refill", "/gemini/v1beta/files?pageSize=2&pageToken="+token)
		sameStrings(t, "second page", geminiNames(t, body), "files/"+oldest.ID)
		if _, ok := body["nextPageToken"]; ok {
			t.Fatalf("nextPageToken = %s, want none", body["nextPageToken"])
		}
	})

	t.Run("an all stale list is empty with no cursor", func(t *testing.T) {
		keyID := newKey(t, "empty")
		for _, upstream := range []string{"empty-stale-1", "empty-stale-2", "empty-stale-3"} {
			stale(t, keyID, resources.KindGeminiFile, upstream)
		}
		body := get(t, "empty", "/gemini/v1beta/files?pageSize=2")
		sameStrings(t, "listed files", geminiNames(t, body))
		if _, ok := body["nextPageToken"]; ok {
			t.Fatalf("nextPageToken = %s, want none", body["nextPageToken"])
		}
	})

	t.Run("continues after the hidden anchor expires", func(t *testing.T) {
		keyID := newKey(t, "expired-anchor")
		oldest := valid(t, keyID, resources.KindGeminiFile, "oldest")
		anchor := stale(t, keyID, resources.KindGeminiFile, "expired")
		for range 399 {
			stale(t, keyID, resources.KindGeminiFile, uuid.NewString())
		}
		newest := valid(t, keyID, resources.KindGeminiFile, "newest")
		const path = "/gemini/v1beta/files?pageSize=1"
		first := get(t, "expired-anchor", path)
		sameStrings(t, "first page", geminiNames(t, first), "files/"+newest.ID)
		var token string
		if err := json.Unmarshal(first["nextPageToken"], &token); err != nil || token == "" || token == newest.ID || strings.Contains(token, anchor.ID) {
			t.Fatalf("nextPageToken = %s, want an opaque continuation", first["nextPageToken"])
		}
		if err := store.Update(ctx, anchor.ID, "", nil, new(time.Now().Add(-time.Minute))); err != nil {
			t.Fatal(err)
		}
		second := get(t, "expired-anchor", path+"&pageToken="+token)
		sameStrings(t, "page after expiry", geminiNames(t, second), "files/"+oldest.ID)
		if _, ok := second["nextPageToken"]; ok {
			t.Fatalf("nextPageToken = %s, want none", second["nextPageToken"])
		}
	})

	anthropicIDs := func(t *testing.T, body map[string]json.RawMessage) ([]string, bool) {
		t.Helper()
		var data []struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal(body["data"], &data); err != nil {
			t.Fatalf("data %s: %v", body["data"], err)
		}
		var hasMore bool
		if err := json.Unmarshal(body["has_more"], &hasMore); err != nil {
			t.Fatalf("has_more %s: %v", body["has_more"], err)
		}
		ids := make([]string, len(data))
		for i, entry := range data {
			ids[i] = entry.ID
		}
		return ids, hasMore
	}
	t.Run("anthropic backward pages refill past stale rows", func(t *testing.T) {
		keyID := newKey(t, "backward")
		anchor := valid(t, keyID, resources.KindAnthropicFile, "backward-anchor")
		next := valid(t, keyID, resources.KindAnthropicFile, "backward-next")
		stale(t, keyID, resources.KindAnthropicFile, "backward-stale")
		newest := valid(t, keyID, resources.KindAnthropicFile, "backward-newest")
		ids, hasMore := anthropicIDs(t, get(t, "backward", "/anthropic/v1/files?limit=1&before_id="+anchor.ID))
		sameStrings(t, "first backward page", ids, next.ID)
		if !hasMore {
			t.Fatal("first backward page has_more = false, want true")
		}
		ids, hasMore = anthropicIDs(t, get(t, "backward", "/anthropic/v1/files?limit=1&before_id="+next.ID))
		sameStrings(t, "second backward page", ids, newest.ID)
		if hasMore {
			t.Fatal("second backward page has_more = true, want false")
		}
	})

	t.Run("anthropic batch pages skip a full scan of stale bindings", func(t *testing.T) {
		const secret = "batch-pages"
		keyID := newKey(t, secret)
		oldest := valid(t, keyID, resources.KindAnthropicBatch, "batch-oldest")
		for range 405 {
			stale(t, keyID, resources.KindAnthropicBatch, uuid.NewString())
		}
		newest := valid(t, keyID, resources.KindAnthropicBatch, "batch-newest")
		const path = "/anthropic/v1/messages/batches?limit=1"
		for _, tc := range []struct{ cursorParam, anchor, want string }{
			{"after_id", newest.ID, oldest.ID},
			{"before_id", oldest.ID, newest.ID},
		} {
			ids, more := anthropicIDs(t, get(t, secret, path+"&"+tc.cursorParam+"="+tc.anchor))
			sameStrings(t, tc.cursorParam, ids, tc.want)
			if more {
				t.Fatalf("%s has_more = true after the last batch", tc.cursorParam)
			}
		}
	})

	seedTuningJob := func(t *testing.T, keyID string) *resources.Resource {
		t.Helper()
		return put(t, keyID, "fine_tuning_job", upstreamJob, func(resource *resources.Resource) {
			pin(resource)
			resource.State = "running"
			resource.ContractVersion = new(retained.Revision)
			resource.Metadata = json.RawMessage(fmt.Sprintf(`{"upstream_model":%q}`, model))
		})
	}
	expect := func(t *testing.T, secret, path string, status int, code string) {
		t.Helper()
		request := httptest.NewRequestWithContext(t.Context(), http.MethodGet, path, nil)
		request.Header.Set("Authorization", "Bearer "+secret)
		writer := httptest.NewRecorder()
		mux.ServeHTTP(writer, request)
		if writer.Code != status || !strings.Contains(writer.Body.String(), code) {
			t.Fatalf("GET %s returned %d %s, want %d %s", path, writer.Code, writer.Body, status, code)
		}
	}
	t.Run("failed file binding keeps verified tuning results", func(t *testing.T) {
		const secret = "tuning-get"
		keyID := newKey(t, secret)
		job := seedTuningJob(t, keyID)
		expect(t, secret, tuningPath+"/"+job.ID, http.StatusBadGateway, "provider_protocol_error")
		saved, err := store.Get(ctx, job.Kind, keyID, job.ID)
		if err != nil {
			t.Fatal(err)
		}
		if saved.State != "succeeded" {
			t.Fatalf("job state = %q after failed file binding", saved.State)
		}
		var enabled bool
		if err := pool.QueryRow(ctx, `SELECT enabled FROM olp.provider_models WHERE provider_id=$1 AND upstream_model=$2`, fixture.providerID, tunedModel).Scan(&enabled); err != nil || enabled {
			t.Fatalf("discovered model enabled = %v, err = %v", enabled, err)
		}
	})
	t.Run("unresolved priced read keeps the route cost hold", func(t *testing.T) {
		const secret = "tuning-list"
		keyID := newKey(t, secret)
		authority := runtime.keys[secret]
		authority.Policy.RouteLimits = keyauthority.RouteLimits{slug: {DailyCostLimit: new("1.00"), MaxConcurrency: new(int64(1))}}
		runtime.keys[secret] = authority
		tx, err := pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		if err := ledger.EnsureKeyRouteBudget(ctx, tx, keyID, slug); err != nil {
			t.Fatal(err)
		}
		if err := ledger.OpenFreshOwner(ctx, tx, limits.OwnerAggregate, limits.KeyRouteBudgetID(keyID, slug)); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		seedTuningJob(t, keyID)
		expect(t, secret, tuningPath, http.StatusBadGateway, "provider_protocol_error")
		expect(t, secret, tuningPath, http.StatusTooManyRequests, "budget_exhausted")
	})
}

func TestStoreGetManyMatchesGetSemantics(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool, _ := harness.Database(t)
	fixture := newUsageFixture(t, pool)
	store := resources.New(pool)

	ownerA := fixture.keyID
	ownerB := uuid.NewString()
	fixture.addKey(t, ownerB)

	put := func(r *resources.Resource) *resources.Resource {
		t.Helper()
		saved, err := store.Put(ctx, r)
		if err != nil {
			t.Fatalf("Put(%s): %v", r.Kind, err)
		}
		return saved
	}

	validFile := put(fixture.resource(resources.KindFile, ownerA, "up-valid-file"))
	validStore := put(fixture.resource("vector_store", ownerA, "up-valid-vs"))

	expiredRes := fixture.resource(resources.KindFile, ownerA, "up-expired-file")
	past := time.Now().Add(-time.Hour)
	expiredRes.ExpiresAt = &past
	expiredFile := put(expiredRes)

	deletedFile := put(fixture.resource(resources.KindFile, ownerA, "up-deleted-file"))
	if err := store.Tombstone(ctx, deletedFile.ID); err != nil {
		t.Fatalf("Tombstone: %v", err)
	}

	otherOwnerFile := put(fixture.resource(resources.KindFile, ownerB, "up-other-owner"))
	missingID := resources.LocalID(resources.KindFile, uuid.MustParse("0195b6e8-4f20-7c10-a91b-ffffffffffff"))

	lookups := []resources.LocalLookup{
		{Kind: resources.KindFile, LocalID: validFile.ID},
		{Kind: "vector_store", LocalID: validStore.ID},
		{Kind: resources.KindFile, LocalID: validFile.ID}, // duplicate
		{Kind: resources.KindFile, LocalID: missingID},
		{Kind: resources.KindFile, LocalID: expiredFile.ID},
		{Kind: resources.KindFile, LocalID: deletedFile.ID},
		{Kind: resources.KindFile, LocalID: otherOwnerFile.ID},
		{Kind: resources.KindFile, LocalID: "not_a_valid_local_id"},
		{Kind: resources.KindBatch, LocalID: validFile.ID}, // kind mismatch
	}

	got, errs, err := store.GetMany(ctx, ownerA, lookups)
	if err != nil {
		t.Fatalf("GetMany failed: %v", err)
	}
	if len(got) != len(lookups) || len(errs) != len(lookups) {
		t.Fatalf("GetMany len = (%d, %d), want %d", len(got), len(errs), len(lookups))
	}

	for i, l := range lookups {
		wantRes, wantErr := store.Get(ctx, l.Kind, ownerA, l.LocalID)
		if wantErr != nil {
			if got[i] != nil || !errors.Is(errs[i], wantErr) {
				t.Errorf("lookup[%d] (%s, %s): GetMany = (%+v, %v), Get = (%+v, %v)", i, l.Kind, l.LocalID, got[i], errs[i], wantRes, wantErr)
			}
			continue
		}
		if errs[i] != nil || got[i] == nil || got[i].ID != wantRes.ID || got[i].UpstreamID != wantRes.UpstreamID || got[i].Kind != wantRes.Kind {
			t.Errorf("lookup[%d] (%s, %s): GetMany = (%+v, %v), Get = (%+v, %v)", i, l.Kind, l.LocalID, got[i], errs[i], wantRes, wantErr)
		}
	}
}

func TestAnthropicFilesAndBatchesMergeBetaHeaders(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool, _ := harness.Database(t)
	const (
		slug          = "anthropic-beta-merge"
		model         = "claude-3-5-sonnet-20241022"
		filesBeta     = "files-api-2025-04-14"
		upstreamFile  = "file_" + providerOwned
		upstreamBatch = "msgbatch_" + providerOwned
	)
	upstream := &retainedUpstream{
		replies: func(request string, nth int) map[string]string {
			fileJSON := func(id string) string {
				return fmt.Sprintf(`{"id":%q,"type":"file","filename":"notes.txt","mime_type":"text/plain","size_bytes":5,"created_at":"2026-01-01T00:00:00Z","downloadable":true}`, id)
			}
			batchJSON := func(id, status, resultsURL string) string {
				return fmt.Sprintf(`{"id":%q,"type":"message_batch","processing_status":%q,"request_counts":{"processing":1,"succeeded":0,"errored":0,"canceled":0,"expired":0},"created_at":"2026-01-01T00:00:00Z","expires_at":"2026-01-02T00:00:00Z","results_url":%s}`, id, status, resultsURL)
			}
			file1 := upstreamFile + "-1"
			file2 := upstreamFile + "-2"
			batch3 := upstreamBatch + "-3"
			return map[string]string{
				"POST /files":                                  fileJSON(fmt.Sprintf("%s-%d", upstreamFile, nth)),
				"GET /files/" + file1:                          fileJSON(file1),
				"GET /files/" + file1 + "/content":             "hello",
				"DELETE /files/" + file2:                       fmt.Sprintf(`{"id":%q,"type":"file_deleted"}`, file2),
				"POST /messages/batches":                       batchJSON(fmt.Sprintf("%s-%d", upstreamBatch, nth), "in_progress", "null"),
				"GET /messages/batches/" + batch3:              batchJSON(batch3, "ended", fmt.Sprintf("%q", "https://provider.invalid/v1/messages/batches/"+batch3+"/results")),
				"POST /messages/batches/" + batch3 + "/cancel": batchJSON(batch3, "canceling", "null"),
				"GET /messages/batches/" + batch3 + "/results": `{"custom_id":"req-1","result":{"type":"succeeded"}}` + "\n",
				"DELETE /messages/batches/" + batch3:           fmt.Sprintf(`{"id":%q,"type":"message_batch_deleted"}`, batch3),
			}
		},
		headers: func(r *http.Request) map[string]string {
			if strings.HasSuffix(r.URL.Path, "/content") {
				return map[string]string{"Content-Type": "text/plain"}
			}
			if strings.HasSuffix(r.URL.Path, "/results") {
				return map[string]string{"Content-Type": "application/jsonl"}
			}
			return nil
		},
	}
	g := newStoredGateway(t, newUsageFixture(t, pool), storedPlan{
		slug: slug, model: model, kind: "anthropic", surface: "anthropic",
		operations: []string{"generation", "batch"}, upstream: upstream,
	})
	g.key(t, "owner")

	doRequest := func(t *testing.T, method, path, contentType string, body []byte, betas []string, want int) []byte {
		t.Helper()
		req, err := http.NewRequestWithContext(ctx, method, g.server.URL+path, bytes.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("X-Api-Key", "owner")
		req.Header.Set("X-OLP-Route", slug)
		if contentType != "" {
			req.Header.Set("Content-Type", contentType)
		}
		for _, beta := range betas {
			req.Header.Add("Anthropic-Beta", beta)
		}
		resp, err := g.server.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		raw, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		if resp.StatusCode != want {
			t.Fatalf("%s %s betas=%v = %d, want %d: %s", method, path, betas, resp.StatusCode, want, raw)
		}
		return raw
	}

	uploadMultipart := func(t *testing.T, betas ...string) string {
		t.Helper()
		var buf bytes.Buffer
		mw := multipart.NewWriter(&buf)
		part, err := mw.CreateFormFile("file", "notes.txt")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(part, "hello"); err != nil {
			t.Fatal(err)
		}
		if err := mw.Close(); err != nil {
			t.Fatal(err)
		}
		raw := doRequest(t, http.MethodPost, "/anthropic/v1/files", mw.FormDataContentType(), buf.Bytes(), betas, http.StatusOK)
		return decodeRetained(t, raw).ID
	}

	lastBeta := func(t *testing.T, request string) string {
		t.Helper()
		calls := upstream.sent(request)
		if len(calls) == 0 {
			t.Fatalf("no upstream call recorded for %s", request)
		}
		return calls[len(calls)-1].beta
	}

	// File endpoints: upload (caller token merged + duplicate files-api deduplicated), get, content, delete.
	fileID := uploadMultipart(t, "prompt-caching-2024-07-31, extended-cache-ttl-2025-04-11")
	if got, want := lastBeta(t, "POST /files"), "prompt-caching-2024-07-31,extended-cache-ttl-2025-04-11,"+filesBeta; got != want {
		t.Fatalf("POST /files Anthropic-Beta = %q, want %q", got, want)
	}
	dupFileID := uploadMultipart(t, filesBeta+", custom-beta", "custom-beta")
	if got, want := lastBeta(t, "POST /files"), filesBeta+",custom-beta"; got != want {
		t.Fatalf("POST /files (dedup) Anthropic-Beta = %q, want %q", got, want)
	}

	file1 := upstreamFile + "-1"
	file2 := upstreamFile + "-2"
	batch3 := upstreamBatch + "-3"

	doRequest(t, http.MethodGet, "/anthropic/v1/files/"+fileID, "", nil, []string{"file-get-beta"}, http.StatusOK)
	if got, want := lastBeta(t, "GET /files/"+file1), "file-get-beta,"+filesBeta; got != want {
		t.Fatalf("GET /files Anthropic-Beta = %q, want %q", got, want)
	}

	content := doRequest(t, http.MethodGet, "/anthropic/v1/files/"+fileID+"/content", "", nil, []string{"file-content-beta"}, http.StatusOK)
	if string(content) != "hello" {
		t.Fatalf("GET /files/content body = %q, want %q", content, "hello")
	}
	if got, want := lastBeta(t, "GET /files/"+file1+"/content"), "file-content-beta,"+filesBeta; got != want {
		t.Fatalf("GET /files/content Anthropic-Beta = %q, want %q", got, want)
	}

	doRequest(t, http.MethodDelete, "/anthropic/v1/files/"+dupFileID, "", nil, []string{"file-delete-beta"}, http.StatusOK)
	if got, want := lastBeta(t, "DELETE /files/"+file2), "file-delete-beta,"+filesBeta; got != want {
		t.Fatalf("DELETE /files Anthropic-Beta = %q, want %q", got, want)
	}

	// Fileless batch creation: no beta header omits Anthropic-Beta; caller tokens forwarded without filesBeta.
	filelessBody := []byte(fmt.Sprintf(`{"requests":[{"custom_id":"req-1","params":{"model":%q,"max_tokens":16,"messages":[{"role":"user","content":"hi"}]}}]}`, slug))
	doRequest(t, http.MethodPost, "/anthropic/v1/messages/batches", "application/json", filelessBody, nil, http.StatusOK)
	if got := lastBeta(t, "POST /messages/batches"); got != "" {
		t.Fatalf("POST /messages/batches (fileless, empty) Anthropic-Beta = %q, want empty", got)
	}

	doRequest(t, http.MethodPost, "/anthropic/v1/messages/batches", "application/json", filelessBody, []string{"batch-beta-1, batch-beta-2", "batch-beta-2, batch-beta-3"}, http.StatusOK)
	if got, want := lastBeta(t, "POST /messages/batches"), "batch-beta-1,batch-beta-2,batch-beta-3"; got != want {
		t.Fatalf("POST /messages/batches (fileless, multi-line) Anthropic-Beta = %q, want %q", got, want)
	}

	// File-backed batch creation: merges caller tokens with filesBeta and deduplicates filesBeta.
	fileBackedBody := []byte(fmt.Sprintf(`{"requests":[{"custom_id":"req-1","params":{"model":%q,"max_tokens":16,"messages":[{"role":"user","content":[{"type":"document","source":{"type":"file","file_id":%q}}]}]}}]}`, slug, fileID))
	batchRaw := doRequest(t, http.MethodPost, "/anthropic/v1/messages/batches", "application/json", fileBackedBody, []string{"batch-file-beta"}, http.StatusOK)
	batchID := decodeRetained(t, batchRaw).ID
	if got, want := lastBeta(t, "POST /messages/batches"), "batch-file-beta,"+filesBeta; got != want {
		t.Fatalf("POST /messages/batches (file-backed) Anthropic-Beta = %q, want %q", got, want)
	}

	doRequest(t, http.MethodPost, "/anthropic/v1/messages/batches", "application/json", fileBackedBody, []string{filesBeta + ", batch-dedup-beta"}, http.StatusOK)
	if got, want := lastBeta(t, "POST /messages/batches"), filesBeta+",batch-dedup-beta"; got != want {
		t.Fatalf("POST /messages/batches (file-backed, dedup) Anthropic-Beta = %q, want %q", got, want)
	}

	// Overflow after appending filesBeta must be rejected before reaching upstream.
	beforeOverflow := len(upstream.sent("POST /messages/batches"))
	doRequest(t, http.MethodPost, "/anthropic/v1/messages/batches", "application/json", fileBackedBody, []string{strings.Repeat("x", 2040)}, http.StatusBadRequest)
	if afterOverflow := len(upstream.sent("POST /messages/batches")); afterOverflow != beforeOverflow {
		t.Fatalf("overflowing file-backed batch reached upstream (%d -> %d)", beforeOverflow, afterOverflow)
	}

	// Batch lifecycle calls: get, cancel, results, delete all preserve caller Anthropic-Beta tokens.
	doRequest(t, http.MethodGet, "/anthropic/v1/messages/batches/"+batchID, "", nil, []string{"batch-get-beta"}, http.StatusOK)
	if got, want := lastBeta(t, "GET /messages/batches/"+batch3), "batch-get-beta"; got != want {
		t.Fatalf("GET /messages/batches Anthropic-Beta = %q, want %q", got, want)
	}

	doRequest(t, http.MethodPost, "/anthropic/v1/messages/batches/"+batchID+"/cancel", "", nil, []string{"batch-cancel-beta"}, http.StatusOK)
	if got, want := lastBeta(t, "POST /messages/batches/"+batch3+"/cancel"), "batch-cancel-beta"; got != want {
		t.Fatalf("POST /messages/batches/cancel Anthropic-Beta = %q, want %q", got, want)
	}

	doRequest(t, http.MethodGet, "/anthropic/v1/messages/batches/"+batchID+"/results", "", nil, []string{"batch-results-beta"}, http.StatusOK)
	if got, want := lastBeta(t, "GET /messages/batches/"+batch3+"/results"), "batch-results-beta"; got != want {
		t.Fatalf("GET /messages/batches/results Anthropic-Beta = %q, want %q", got, want)
	}

	// Clear pending batch settlement so DELETE /messages/batches/{id} can reach upstream.
	if _, err := pool.Exec(ctx, `DELETE FROM olp.batch_settlements`); err != nil {
		t.Fatal(err)
	}
	doRequest(t, http.MethodDelete, "/anthropic/v1/messages/batches/"+batchID, "", nil, []string{"batch-delete-beta"}, http.StatusOK)
	if got, want := lastBeta(t, "DELETE /messages/batches/"+batch3), "batch-delete-beta"; got != want {
		t.Fatalf("DELETE /messages/batches Anthropic-Beta = %q, want %q", got, want)
	}

	// A caller must not displace the beta tokens set by the published provider.
	provider := g.snapshot.Providers[g.fixture.providerID]
	provider.Options.SemanticHeaders = map[string]string{"Anthropic-Beta": "published-beta,shared-beta"}
	g.snapshot.Providers[g.fixture.providerID] = provider
	g.republish(t, func(*routing.Route) {})
	doRequest(t, http.MethodPost, "/anthropic/v1/messages/batches", "application/json", filelessBody, []string{"caller-beta,shared-beta"}, http.StatusOK)
	if got, want := lastBeta(t, "POST /messages/batches"), "published-beta,shared-beta,caller-beta"; got != want {
		t.Fatalf("POST /messages/batches (configured) Anthropic-Beta = %q, want %q", got, want)
	}
	beforeOverflow = len(upstream.sent("POST /messages/batches"))
	doRequest(t, http.MethodPost, "/anthropic/v1/messages/batches", "application/json", filelessBody, []string{strings.Repeat("x", 2040)}, http.StatusBadRequest)
	if len(upstream.sent("POST /messages/batches")) != beforeOverflow {
		t.Fatal("overflowing configured batch reached upstream")
	}
}
