//go:build integration

package integration_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"
	"github.com/tyk-swe/olp/internal/access/contract"
	"github.com/tyk-swe/olp/internal/mcp/registration"
	"github.com/tyk-swe/olp/internal/platform/egress"
	"github.com/tyk-swe/olp/tests/harness"
)

func TestMCPOpenAPIServerRegistrationAndLiveCall(t *testing.T) {
	t.Parallel()
	pool, _ := harness.Database(t)
	f := newUsageFixture(t, pool)
	policy := &egress.Policy{PlainHTTPHosts: []string{"127.0.0.1"}, AllowedNetworks: []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")}}
	client := catalogManagement(t, pool, f.ownerID, policy)
	var downloads, calls atomic.Int32
	const token = "test-only-credential-123456"
	source := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/spec.json":
			downloads.Add(1)
			if r.Header.Get("Authorization") != "" {
				t.Error("API credential sent to spec download")
			}
			_, _ = fmt.Fprint(w, `{"openapi":"3.1.0","info":{"title":"Test","version":"1"},"servers":[{"url":"/v1"}],"paths":{"/lookup/{name}":{"get":{"operationId":"lookup","parameters":[{"name":"name","required":true,"in":"path","schema":{"type":"string"}}],"responses":{"200":{"description":"ok"}}}},"/other":{"post":{"operationId":"other","responses":{"200":{"description":"ok"}}}}}}`)
		case "/v1/lookup/example":
			calls.Add(1)
			if r.Header.Get("Authorization") != "Bearer "+token || r.Method != http.MethodGet {
				t.Error("missing authorized request")
			}
			_, _ = fmt.Fprint(w, `{"found":true}`)
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
			w.WriteHeader(404)
		}
	}))
	defer source.Close()
	request := fmt.Sprintf(`{"name":"External","project_id":"%s","transport":"openapi","credential":"%s","openapi":{"spec_url":"%s/spec.json","allow_operations":["GET /lookup/{name}"]}}`, f.projectID, token, source.URL)
	const base = "/api/v1/mcp-servers"
	key := uuid.NewString()
	created := expectStatus(t, "create", client.call(t, "POST", base, "", request, key), http.StatusCreated)
	var saved registration.Definition
	if err := json.Unmarshal(created.body, &saved); err != nil || saved.Endpoint != source.URL+"/v1" || saved.OpenAPI == nil || len(saved.OpenAPI.Operations) != 1 || !saved.HasCredential || strings.Contains(string(created.body), token) {
		t.Fatalf("bad saved registration: %v", err)
	}
	expectStatus(t, "replay", client.call(t, "POST", base, "", request, key), http.StatusCreated)
	if downloads.Load() != 1 {
		t.Fatalf("replay performed %d downloads", downloads.Load())
	}
	path := base + "/" + saved.ID
	test := expectStatus(t, "live", client.call(t, "POST", path+"/tool-tests", "", `{"tool_name":"lookup","arguments":{"name":"example"},"mode":"live"}`), http.StatusOK)
	if calls.Load() != 1 || !strings.Contains(string(test.body), "succeeded") {
		t.Fatalf("live test failed: %s", test.body)
	}
	updated := expectStatus(t, "edit", client.call(t, "PUT", path, saved.ETag, `{"name":"Updated"}`), http.StatusOK)
	if err := json.Unmarshal(updated.body, &saved); err != nil || len(saved.OpenAPI.Operations) != 1 || downloads.Load() != 1 {
		t.Fatalf("edit did not preserve binding: %v", err)
	}
	expectStatus(t, "reject spec typo", client.call(t, "PUT", path, saved.ETag, `{"openapi":{"allow_operation":["other"]}}`), http.StatusBadRequest)
	expectStatus(t, "do not move stored credentials", client.call(t, "PUT", path, saved.ETag, `{"endpoint":"https://example.invalid/v1"}`), http.StatusUnprocessableEntity)
}

func TestMCPOpenAPIMappingReviewPinsCertifiedRequests(t *testing.T) {
	t.Parallel()
	pool, _ := harness.Database(t)
	fixture := newUsageFixture(t, pool)
	policy := &egress.Policy{PlainHTTPHosts: []string{"127.0.0.1"}, AllowedNetworks: []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")}}
	client := catalogManagement(t, pool, fixture.ownerID, policy)
	var version atomic.Int32
	var oldCalls, newCalls atomic.Int32
	source := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/spec":
			method, path := "get", "/records"
			switch version.Load() {
			case 2:
				method, path = "post", "/updates"
			case 3:
				method, path = "post", "/different"
			}
			_, _ = fmt.Fprintf(w, `{"openapi":"3.0.3","info":{"title":"Review","version":"1"},"paths":{%q:{%q:{"operationId":"record","responses":{"200":{"description":"ok"}}}}}}`, path, method)
		case "/records":
			if r.Method != http.MethodGet {
				t.Error("certified method changed")
			}
			oldCalls.Add(1)
			_, _ = fmt.Fprint(w, `{"ok":true}`)
		case "/updates":
			if r.Method != http.MethodPost {
				t.Error("new method not applied")
			}
			newCalls.Add(1)
			_, _ = fmt.Fprint(w, `{"ok":true}`)
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
		}
	}))
	defer source.Close()
	input := fmt.Sprintf(`{"name":"Registry","project_id":%q,"transport":"openapi","openapi":{"spec_url":%q,"base_url":%q,"allow_operations":["record"]}}`, fixture.projectID, source.URL+"/spec", source.URL)
	const base = "/api/v1/mcp-servers"
	created := expectStatus(t, "create", client.call(t, "POST", base, "", input), http.StatusCreated)
	var saved registration.Definition
	if err := json.Unmarshal(created.body, &saved); err != nil {
		t.Fatal(err)
	}
	path := base + "/" + saved.ID
	version.Store(2)
	previewed := expectStatus(t, "preview mapping", client.call(t, "POST", path+"/catalog-preview", "", ""), http.StatusOK)
	var preview contract.MCPCatalogPreviewResponse
	if err := json.Unmarshal(previewed.body, &preview); err != nil {
		t.Fatal(err)
	}
	if preview.DiscoveredDigest == saved.Catalog.Digest || len(preview.Modified) != 1 || len(preview.Modified[0].ChangedFields) != 1 || preview.Modified[0].ChangedFields[0] != "request_mapping" || preview.MappingChanges == nil || len(*preview.MappingChanges) != 1 {
		t.Fatalf("missing mapping-only change: %s", previewed.body)
	}
	change := (*preview.MappingChanges)[0]
	if change.ToolName != "record" || change.Saved == nil || change.Discovered == nil || change.Saved.Method != "GET" || change.Saved.Path != "/records" || change.Discovered.Method != "POST" || change.Discovered.Path != "/updates" {
		t.Fatalf("wrong mapping: %s", previewed.body)
	}
	const invoke = `{"tool_name":"record","arguments":{},"mode":"live"}`
	expectStatus(t, "call before approval", client.call(t, "POST", path+"/tool-tests", "", invoke), http.StatusOK)
	body := fmt.Sprintf(`{"protocol_version":%q,"digest":%q}`, string(preview.DiscoveredProtocolVersion), preview.DiscoveredDigest)
	version.Store(3)
	expectStatus(t, "reject drift", client.call(t, "POST", path+"/catalog-approval", previewed.etag, body), http.StatusConflict)
	expectStatus(t, "call after rejected approval", client.call(t, "POST", path+"/tool-tests", "", invoke), http.StatusOK)
	if oldCalls.Load() != 2 || newCalls.Load() != 0 {
		t.Fatalf("before approval: old=%d new=%d", oldCalls.Load(), newCalls.Load())
	}
	version.Store(2)
	expectStatus(t, "approve mapping", client.call(t, "POST", path+"/catalog-approval", previewed.etag, body), http.StatusOK)
	expectStatus(t, "call after approval", client.call(t, "POST", path+"/tool-tests", "", invoke), http.StatusOK)
	if oldCalls.Load() != 2 || newCalls.Load() != 1 {
		t.Fatalf("after approval: old=%d new=%d", oldCalls.Load(), newCalls.Load())
	}
}
