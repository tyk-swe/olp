//go:build integration

package integration_test

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/tyk-swe/olp/internal/routing"
	"github.com/tyk-swe/olp/internal/usage/rates"
	"github.com/tyk-swe/olp/tests/harness"
)

func twoStoreReplies(request string, nth int) map[string]string {
	replies := map[string]string{
		"POST /files":         `{"id":"file-` + providerOwned + `","object":"file","bytes":5,"created_at":1,"filename":"a.txt","purpose":"assistants","status":"processed"}`,
		"POST /vector_stores": `{"id":"vs_` + providerOwned + strconv.Itoa(nth) + `","object":"vector_store","name":"notes","status":"completed","created_at":1,"file_counts":{"total":0}}`,
	}
	for _, n := range []string{"1", "2"} {
		store, path := `{"id":"vs_`+providerOwned+n+`","object":"vector_store","name":"notes","status":"completed","created_at":1,"file_counts":{"total":0}}`, "/vector_stores/vs_"+providerOwned+n
		file := `{"id":"file-` + providerOwned + `","object":"vector_store.file","vector_store_id":"vs_` + providerOwned + n + `","status":"completed","created_at":1}`
		replies["GET "+path], replies["POST "+path] = store, store
		replies["DELETE "+path] = `{"id":"vs_` + providerOwned + n + `","object":"vector_store.deleted","deleted":true}`
		replies["POST "+path+"/files"], replies["GET "+path+"/files/file-"+providerOwned] = file, file
	}
	return replies
}

func decodeStoreReply(t *testing.T, raw []byte) (retainedObject, string) {
	t.Helper()
	var reply struct {
		retainedObject
		Error struct{ Code string }
	}
	if err := json.Unmarshal(raw, &reply); err != nil {
		t.Fatalf("invalid vector store response %q: %v", raw, err)
	}
	return reply.retainedObject, reply.Error.Code
}

func TestVectorStoreSubmissionScopeAndRouteRemoval(t *testing.T) {
	t.Parallel()
	pool, _ := harness.Database(t)
	fixture := newUsageFixture(t, pool)
	const slug, model = "stores", "stores-model"
	price := rates.NewRoutingPrice(rates.RoutingPrice{
		Price:       rates.Price{ProviderKind: "azure_openai", Model: model, Operation: "vector_store", StoragePerGiBDay: new("0.10"), Currency: "USD"},
		EffectiveAt: fixture.observedAt,
	})
	upstream := &retainedUpstream{replies: twoStoreReplies}
	g := newStoredGateway(t, fixture, storedPlan{
		slug: slug, model: model, kind: "azure_openai", operations: []string{"generation", "batch", "vector_store"},
		prices: []rates.RoutingPrice{*price}, upstream: upstream,
	})
	g.key(t, "owner")
	g.key(t, "stateless")
	g.key(t, "elsewhere")
	stateless, elsewhere := g.runtime.keys["stateless"], g.runtime.keys["elsewhere"]
	stateless.Policy.AllowProviderState, elsewhere.Policy.AllowedRoutes = false, []string{"another-route"}
	g.runtime.keys["stateless"], g.runtime.keys["elsewhere"] = stateless, elsewhere

	const stores, named, paid = "/v1/vector_stores", `{"name":"notes"}`, `{"expires_after":{"anchor":"last_active_at","days":1}}`
	ask := func(key, method, path, body string, headers map[string]string, want int) (http.Header, retainedObject, string) {
		t.Helper()
		sent := map[string]string{"Authorization": "Bearer " + key, "Content-Type": "application/json"}
		maps.Copy(sent, headers)
		header, raw := g.send(t, method, path, sent, body, want)
		object, code := decodeStoreReply(t, raw)
		return header, object, code
	}
	submitted := func() map[string]string { return map[string]string{"Idempotency-Key": uuid.NewString()} }
	refused := func(situation, key, method, path, body string, headers map[string]string, status int, code string) http.Header {
		t.Helper()
		header, _, got := ask(key, method, path, body, headers, status)
		if got != code {
			t.Fatalf("%s is refused with %q, want %q", situation, got, code)
		}
		return header
	}

	for situation, attempt := range map[string]struct {
		key     string
		headers map[string]string
		status  int
		code    string
	}{
		"a creation without a submission key":    {"owner", nil, 400, "missing_required_parameter"},
		"a key that may not keep provider state": {"stateless", submitted(), 403, "provider_state_forbidden"},
		"a key that may not use the route":       {"elsewhere", submitted(), 403, "route_forbidden"},
	} {
		if header := refused(situation, attempt.key, "POST", stores, named, attempt.headers, attempt.status, attempt.code); header.Get("X-Should-Retry") != "false" {
			t.Fatalf("%s carries retry hint %q, want a creation refusal that says not to retry", situation, header.Get("X-Should-Retry"))
		}
	}
	if created := upstream.sent("POST /vector_stores"); len(created) != 0 {
		t.Fatalf("refused creations reached the provider %d times", len(created))
	}

	_, file, _ := ask("owner", "POST", "/v1/files", assistantsUpload, map[string]string{"Content-Type": "multipart/form-data; boundary=b", "Idempotency-Key": uuid.NewString()}, 200)
	_, first, _ := ask("owner", "POST", stores, named, submitted(), 200)
	_, second, _ := ask("owner", "POST", stores, named, submitted(), 200)
	if created := upstream.sent("POST /vector_stores"); len(created) != 2 || !strings.Contains(created[0].body, `"olp_submission_id":"`) {
		t.Fatalf("the provider saw creations %+v, want two that carry the gateway's submission identifier", created)
	}

	inFirst, inSecond := stores+"/"+first.ID, stores+"/"+second.ID
	attachment := submitted()
	_, attached, _ := ask("owner", "POST", inFirst+"/files", `{"file_id":"`+file.ID+`"}`, attachment, 200)
	refused("the same submission key in another store", "owner", "POST", inSecond+"/files", `{"file_id":"`+file.ID+`"}`, attachment, 409, "idempotency_conflict")
	refused("an attachment read through another store", "owner", "GET", inSecond+"/files/"+attached.ID, "", nil, 404, "not_found")
	if _, other, _ := ask("owner", "POST", inSecond+"/files", `{"file_id":"`+file.ID+`"}`,
		map[string]string{"X-OLP-Route": "another-route", "Idempotency-Key": uuid.NewString()}, 200); other.VectorStoreID != second.ID {
		t.Fatalf("an attachment under a foreign route header landed in %q, want its store %q whatever the header says", other.VectorStoreID, second.ID)
	}

	g.republish(t, func(route *routing.Route) { route.Operations = []string{"generation", "batch"} })
	if header := refused("a creation on a route without the operation", "owner", "POST", stores, named, submitted(), 422, "operation_unavailable"); header.Get("X-Should-Retry") != "false" {
		t.Fatalf("a refused creation carries retry hint %q", header.Get("X-Should-Retry"))
	}
	refused("paid work on a store whose route dropped the operation", "owner", "POST", inFirst, paid, submitted(), 409, "provider_resource_credential_unavailable")
	if _, read, _ := ask("owner", "GET", inFirst, "", nil, 200); read.ID != first.ID {
		t.Fatalf("a store whose route dropped the operation reads as %q, want %q", read.ID, first.ID)
	}
	if _, renamed, _ := ask("owner", "POST", inFirst, `{"name":"renamed"}`, nil, 200); renamed.ID != first.ID {
		t.Fatalf("renaming a store whose route dropped the operation returned %q, want %q", renamed.ID, first.ID)
	}
	g.republish(t, func(route *routing.Route) { route.Operations = []string{"generation", "batch", "vector_store"} })
	refused("paid work without a submission key", "owner", "POST", inFirst, paid, nil, 400, "invalid_idempotency_key")
	if _, worked, _ := ask("owner", "POST", inFirst, paid, submitted(), 200); worked.ID != first.ID {
		t.Fatalf("paid work on a store returned %q, want %q", worked.ID, first.ID)
	}

	before := len(upstream.sent("GET /vector_stores/vs_" + providerOwned + "2"))
	if _, err := pool.Exec(t.Context(), `UPDATE olp.provider_resources SET state='submission_unknown' WHERE replace(id::text,'-','')=$1`,
		strings.TrimPrefix(second.ID, "vector_store_")); err != nil {
		t.Fatal(err)
	}
	refused("a store whose creation was never reconciled", "owner", "GET", inSecond, "", nil, 409, "submission_unknown")
	if after := len(upstream.sent("GET /vector_stores/vs_" + providerOwned + "2")); after != before {
		t.Fatalf("a refused read reached the provider %d times", after-before)
	}
}

func providerStore(n string) string {
	return `{"id":"vs_` + providerOwned + n + `","object":"vector_store","name":"notes","status":"completed","created_at":1,"file_counts":{"total":0}}`
}

func providerStorePath(n string) string { return "/vector_stores/vs_" + providerOwned + n }

func storeObjects(issues string) map[string]string {
	replies := map[string]string{"POST /vector_stores": providerStore(issues)}
	for _, n := range []string{"1", "2", "3", "4", "5"} {
		replies["GET "+providerStorePath(n)], replies["POST "+providerStorePath(n)] = providerStore(n), providerStore(n)
		replies["DELETE "+providerStorePath(n)] = `{"id":"vs_` + providerOwned + n + `","object":"vector_store.deleted","deleted":true}`
	}
	return replies
}

type storePage struct {
	status      int
	stores      string
	more        bool
	first, last string
	code        string
	reads       int
	attempts    string
}

func TestVectorStorePaginationSkipsLostStores(t *testing.T) {
	t.Parallel()
	pool, _ := harness.Database(t)
	fixture := newUsageFixture(t, pool)
	const slug, model = "stores", "stores-model"
	price := rates.NewRoutingPrice(rates.RoutingPrice{
		Price:       rates.Price{ProviderKind: "azure_openai", Model: model, Operation: "vector_store", StoragePerGiBDay: new("0.10"), Currency: "USD"},
		EffectiveAt: fixture.observedAt,
	})
	provider := &storeProvider{issues: "1", objects: storeObjects, scripted: map[string]string{}, statuses: map[string]int{}}
	upstream := &retainedUpstream{replies: provider.replies, status: provider.status}
	sink := &terminals{}
	g := newStoredGateway(t, fixture, storedPlan{
		slug: slug, model: model, kind: "azure_openai", operations: []string{"generation", "batch", "vector_store"},
		prices: []rates.RoutingPrice{*price}, upstream: upstream, sink: sink,
	})
	g.key(t, "owner")
	numbered, issued := map[string]string{}, map[string]string{}
	for _, n := range []string{"1", "2", "3", "4", "5"} {
		provider.creates(n)
		_, raw := g.send(t, "POST", "/v1/vector_stores", map[string]string{"Authorization": "Bearer owner", "Content-Type": "application/json", "Idempotency-Key": "store-" + n}, `{"name":"notes"}`, http.StatusOK)
		var store retainedObject
		if err := json.Unmarshal(raw, &store); err != nil || store.ID == "" {
			t.Fatalf("create store %s answered %s: %v", n, raw, err)
		}
		numbered[store.ID], issued[n] = n, store.ID
	}
	reads := func() int {
		upstream.mu.Lock()
		defer upstream.mu.Unlock()
		return len(slices.DeleteFunc(slices.Clone(upstream.calls), func(call upstreamCall) bool { return !strings.HasPrefix(call.request, "GET ") }))
	}
	list := func(query, route string, want int) storePage {
		t.Helper()
		recorded, read := len(sink.all()), reads()
		_, raw := g.send(t, "GET", "/v1/vector_stores"+query, map[string]string{"Authorization": "Bearer owner", "X-OLP-Route": route}, "", want)
		var reply struct {
			Data    []struct{ ID string }
			HasMore bool   `json:"has_more"`
			FirstID string `json:"first_id"`
			LastID  string `json:"last_id"`
			Error   struct{ Code string }
		}
		if err := json.Unmarshal(raw, &reply); err != nil {
			t.Fatalf("list %s answered %s: %v", query, raw, err)
		}
		page := storePage{status: want, more: reply.HasMore, first: numbered[reply.FirstID], last: numbered[reply.LastID], code: reply.Error.Code, reads: reads() - read}
		for _, store := range reply.Data {
			page.stores += numbered[store.ID]
		}
		seen := sink.all()
		if len(seen) != recorded+1 {
			t.Fatalf("list %s recorded %d requests, want one", query, len(seen)-recorded)
		}
		for _, attempt := range seen[recorded].Attempts {
			page.attempts += fmt.Sprintf("%s:%v ", attempt.Class, attempt.Committed)
		}
		return page
	}
	delivered := func(n int) string { return strings.Repeat("success:true ", n) }
	refused := storePage{status: http.StatusBadRequest, code: "invalid_parameter"}

	for _, page := range []struct {
		name, query string
		want        storePage
	}{
		{"the whole list, newest first", "", storePage{status: 200, stores: "54321", first: "5", last: "1", reads: 5, attempts: delivered(5)}},
		{"a first page", "?limit=2", storePage{status: 200, stores: "54", more: true, first: "5", last: "4", reads: 2, attempts: delivered(2)}},
		{"the page after a store", "?limit=2&after=" + issued["4"], storePage{status: 200, stores: "32", more: true, first: "3", last: "2", reads: 2, attempts: delivered(2)}},
		{"the last page", "?limit=2&after=" + issued["2"], storePage{status: 200, stores: "1", first: "1", last: "1", reads: 1, attempts: delivered(1)}},
		{"a page that ends with the list", "?limit=5", storePage{status: 200, stores: "54321", first: "5", last: "1", reads: 5, attempts: delivered(5)}},
		{"oldest first", "?order=asc&limit=3", storePage{status: 200, stores: "123", more: true, first: "1", last: "3", reads: 3, attempts: delivered(3)}},
		{"an unknown parameter is passed through", "?filter=notes", storePage{status: 200, stores: "54321", first: "5", last: "1", reads: 5, attempts: delivered(5)}},
		{"an unknown order", "?order=sideways", refused},
		{"an empty page", "?limit=0", refused},
		{"a page over the largest size", "?limit=1001", refused},
		{"a cursor that is no store of this key", "?after=vector_store_00000000000000000000000000000000", refused},
	} {
		if got := list(page.query, slug, page.want.status); got != page.want {
			t.Fatalf("%s is %+v, want %+v", page.name, got, page.want)
		}
	}
	if got, want := list("", "another-route", 200), (storePage{status: 200}); got != want {
		t.Fatalf("the stores of another route are %+v, want none and no provider read", got)
	}

	for _, n := range []string{"3", "4"} {
		provider.answers("GET "+providerStorePath(n), http.StatusNotFound, `{"error":{"message":"No such store.","type":"invalid_request_error"}}`)
	}
	lost := storePage{status: 200, stores: "52", more: true, first: "5", last: "2", reads: 4, attempts: "success:true upstream_client:false upstream_client:false success:true "}
	if got := list("?limit=2", slug, 200); got != lost {
		t.Fatalf("a page over two stores the provider lost is %+v, want %+v", got, lost)
	}
	forgotten := storePage{status: 200, stores: "52", more: true, first: "5", last: "2", reads: 2, attempts: delivered(2)}
	if got := list("?limit=2", slug, 200); got != forgotten {
		t.Fatalf("the page after the lost stores were forgotten is %+v, want %+v", got, forgotten)
	}

	for _, broken := range []struct {
		name, body, class string
		status            int
		want              storePage
	}{
		{"another store", providerStore("1"), "protocol", 0, storePage{status: http.StatusBadGateway, code: "provider_protocol_error"}},
		{"an outage", `{"error":{"message":"The provider broke.","type":"server_error"}}`, "upstream_server", http.StatusInternalServerError, storePage{status: http.StatusInternalServerError, code: "provider_resource_error"}},
	} {
		provider.answers("GET "+providerStorePath("2"), broken.status, broken.body)
		got := list("", slug, broken.want.status)
		if got.status != broken.want.status || got.stores != "" || got.more || got.first != "" || got.last != "" || got.code != broken.want.code ||
			got.reads < 1 || got.reads > 3 || strings.Count(got.attempts, ":false ") < got.reads ||
			strings.Contains(got.attempts, ":true ") || !strings.Contains(got.attempts, broken.class+":false ") {
			t.Fatalf("a list whose second store is answered with %s is %+v", broken.name, got)
		}
	}
	provider.recovers("GET " + providerStorePath("2"))

	if _, err := pool.Exec(t.Context(), `UPDATE olp.provider_resources SET state='submission_unknown' WHERE 'vector_store_'||replace(id::text,'-','')=$1`, issued["2"]); err != nil {
		t.Fatal(err)
	}
	unsettled := storePage{status: 200, stores: "51", first: "5", last: "1", reads: 2, attempts: delivered(2)}
	if got := list("", slug, 200); got != unsettled {
		t.Fatalf("a list over a store whose creation is unknown is %+v, want %+v", got, unsettled)
	}
}
