package registration

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"sync/atomic"
	"testing"

	"github.com/tyk-swe/olp/internal/platform/egress"
	"github.com/tyk-swe/olp/internal/routing"
)

func openAPITestPolicy() *egress.Policy {
	return &egress.Policy{
		AllowedNetworks: []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")},
		PlainHTTPHosts:  []string{"127.0.0.1", "localhost"},
	}
}

func TestPrepareAcceptsOpenAPIAndRejectsMismatchedTransport(t *testing.T) {
	in := validInput()
	in.Transport = string(routing.MCPOpenAPI)
	in.OpenAPI = &OpenAPIInput{Spec: "openapi: 3.0.3"}
	prepared, err := Prepare(in, openAPITestPolicy())
	if err != nil {
		t.Fatalf("Prepare rejected openapi input: %v", err)
	}
	if prepared.Transport != string(routing.MCPOpenAPI) || prepared.OpenAPI == nil {
		t.Fatalf("unexpected prepared input: %+v", prepared)
	}

	mismatch := validInput()
	mismatch.Transport = string(routing.MCPStreamableHTTP)
	mismatch.Endpoint = "https://example.com/mcp"
	mismatch.OpenAPI = &OpenAPIInput{Spec: "openapi: 3.0.3"}
	if _, err := Prepare(mismatch, openAPITestPolicy()); err == nil {
		t.Fatal("expected Prepare to reject openapi config with streamable_http transport")
	}
}

func TestOpenAPICompileDiscoverAndToolTestLive(t *testing.T) {
	var specVersion atomic.Int32
	specVersion.Store(1)

	apiSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/openapi.yaml":
			w.Header().Set("Content-Type", "application/yaml")
			if specVersion.Load() == 1 {
				_, _ = w.Write([]byte(`
openapi: 3.0.3
info: { title: Billing, version: "1.0" }
paths:
  /invoices/{id}:
    get:
      operationId: get_invoice
      summary: Get an invoice
      parameters:
        - name: id
          in: path
          required: true
          schema: { type: string }
      responses:
        "200": { description: OK }
`))
			} else {
				_, _ = w.Write([]byte(`
openapi: 3.0.3
info: { title: Billing, version: "2.0" }
paths:
  /invoices/{id}:
    get:
      operationId: get_invoice
      summary: Get an invoice with details
      parameters:
        - name: id
          in: path
          required: true
          schema: { type: string }
      responses:
        "200": { description: OK }
  /invoices:
    post:
      operationId: create_invoice
      summary: Create an invoice
      responses:
        "201": { description: Created }
`))
			}
		case "/invoices/inv-42":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"id":"inv-42","amount":1250}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer apiSrv.Close()

	srv := &Server{egress: openAPITestPolicy()}
	enabled := true
	in := Input{
		Name:      "Billing REST API",
		Transport: string(routing.MCPOpenAPI),
		Enabled:   &enabled,
		OpenAPI: &OpenAPIInput{
			SpecURL: apiSrv.URL + "/openapi.yaml",
			BaseURL: apiSrv.URL,
		},
	}

	endpoint, binding, catalog, err := srv.compileOpenAPIForWrite(context.Background(), in, nil, nil)
	if err != nil {
		t.Fatalf("compileOpenAPIForWrite failed: %v", err)
	}
	if endpoint != apiSrv.URL || len(catalog.Tools) != 1 || catalog.Tools[0].Name != "get_invoice" {
		t.Fatalf("unexpected compiled result: endpoint=%q tools=%+v", endpoint, catalog.Tools)
	}

	saved := &Definition{
		ID:         "019a0000-0000-7000-8000-000000000001",
		RevisionID: "019a0000-0000-7000-8000-000000000002",
		Revision:   1,
		Transport:  string(routing.MCPOpenAPI),
		Endpoint:   endpoint,
		Enabled:    true,
		OpenAPI:    binding,
		Catalog:    catalog,
	}

	// Validate mode rejects missing required path param.
	invalidRes, err := srv.ExecuteCertifiedTool(context.Background(), saved, "get_invoice", json.RawMessage(`{}`), toolTestModeValidate)
	if err != nil {
		t.Fatalf("validate mode failed: %v", err)
	}
	if invalidRes.Valid || invalidRes.Status != "invalid_arguments" {
		t.Fatalf("expected invalid_arguments, got %+v", invalidRes)
	}

	// Live mode executes the REST request and returns structured JSON.
	liveRes, err := srv.ExecuteCertifiedTool(context.Background(), saved, "get_invoice", json.RawMessage(`{"id":"inv-42"}`), toolTestModeLive)
	if err != nil {
		t.Fatalf("live mode failed: %v", err)
	}
	if !liveRes.Valid || !liveRes.Executed || liveRes.Status != "succeeded" || liveRes.IsError {
		t.Fatalf("unexpected live test result: %+v", liveRes)
	}
	if string(liveRes.StructuredContent) != `{"id":"inv-42","amount":1250}` {
		t.Fatalf("unexpected structured content: %s", string(liveRes.StructuredContent))
	}

	// Spec updates on upstream -> discoverSaved detects added & modified tools with a new digest.
	specVersion.Store(2)
	discovered, updatedBinding, _, err := srv.discoverSaved(context.Background(), saved)
	if err != nil {
		t.Fatalf("discoverSaved failed: %v", err)
	}
	if discovered.Digest == saved.Catalog.Digest {
		t.Fatal("expected catalog digest to change after upstream OpenAPI spec changed")
	}
	added, removed, modified := diffCatalogs(saved.Catalog.Tools, discovered.Tools, diffMappings(saved.OpenAPI, updatedBinding))
	if len(added) != 1 || added[0].Name != "create_invoice" || len(removed) != 0 || len(modified) != 1 || modified[0].Name != "get_invoice" {
		t.Fatalf("unexpected diff: added=%+v removed=%+v modified=%+v", added, removed, modified)
	}
	if len(updatedBinding.Operations) != 2 {
		t.Fatalf("expected 2 operations in updated binding, got %d", len(updatedBinding.Operations))
	}
}
