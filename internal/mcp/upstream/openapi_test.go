package upstream

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"testing"
	"time"

	"github.com/tyk-swe/olp/internal/platform/egress"
	"github.com/tyk-swe/olp/internal/routing"
)

func testOpenAPIPolicy() *egress.Policy {
	return &egress.Policy{
		AllowedNetworks: []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")},
		PlainHTTPHosts:  []string{"127.0.0.1", "localhost"},
	}
}

func TestOpenAPITransportListAndCall(t *testing.T) {
	var gotMethod, gotPath, gotQuery, gotTenant, gotAuth, gotBody string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod = r.Method
		gotPath = r.URL.Path
		gotQuery = r.URL.RawQuery
		gotTenant = r.Header.Get("X-Tenant")
		gotAuth = r.Header.Get("Authorization")
		b, _ := io.ReadAll(r.Body)
		gotBody = string(b)

		if r.URL.Path == "/v2/fail" {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":"bad_request"}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"invoice_id":"inv_123","status":"paid"}`))
	}))
	defer srv.Close()

	binding := &routing.MCPOpenAPIBinding{
		Operations: []routing.MCPOpenAPIOperation{
			{
				ToolName:    "update_invoice",
				Method:      http.MethodPost,
				Path:        "/v2/invoices/{id}",
				Description: "Update an invoice",
				InputSchema: json.RawMessage(`{"type":"object","properties":{"id":{"type":"string"},"dry_run":{"type":"boolean"},"X-Tenant":{"type":"string"},"amount":{"type":"number"}},"required":["id","amount"]}`),
				Parameters: []routing.MCPOpenAPIParameter{
					{PropertyName: "id", Name: "id", In: "path", Required: true},
					{PropertyName: "dry_run", Name: "dry_run", In: "query"},
					{PropertyName: "X-Tenant", Name: "X-Tenant", In: "header"},
				},
				BodyMediaType: "application/json",
				BodyIsRoot:    true,
			},
			{
				ToolName:    "trigger_fail",
				Method:      http.MethodGet,
				Path:        "/v2/fail",
				Description: "Returns 400",
				InputSchema: json.RawMessage(`{"type":"object","properties":{}}`),
			},
		},
	}

	dialer := NewDialer(testOpenAPIPolicy(), nil)
	peer, err := dialer(context.Background(), srv.URL, []byte("secret-token"), TransportOptions{
		ClientName: "test-client",
		Timeout:    5 * time.Second,
		Transport:  routing.MCPOpenAPI,
		OpenAPI:    binding,
	})
	if err != nil {
		t.Fatalf("dial OpenAPI failed: %v", err)
	}
	defer peer.Close(context.Background())

	// CertifyCatalog works without any MCP initialize handshake.
	catalog, err := CertifyCatalog(context.Background(), peer, []byte("secret-token"))
	if err != nil {
		t.Fatalf("CertifyCatalog failed: %v", err)
	}
	if len(catalog.Tools) != 2 || catalog.Digest == "" {
		t.Fatalf("unexpected catalog: %+v", catalog)
	}

	// CallTool executes direct REST request.
	res, err := peer.CallTool(context.Background(), "update_invoice", json.RawMessage(`{"id":"inv/42","dry_run":true,"X-Tenant":"acme","amount":99.5}`))
	if err != nil {
		t.Fatalf("CallTool failed: %v", err)
	}
	if res.IsError || len(res.Content) != 1 || len(res.StructuredContent) == 0 {
		t.Fatalf("unexpected ToolResult: %+v", res)
	}
	if gotMethod != http.MethodPost || gotPath != "/v2/invoices/inv/42" || gotQuery != "dry_run=true" || gotTenant != "acme" || gotAuth != "Bearer secret-token" || gotBody != `{"amount":99.5}` {
		t.Fatalf("unexpected upstream request: method=%q path=%q query=%q tenant=%q auth=%q body=%q", gotMethod, gotPath, gotQuery, gotTenant, gotAuth, gotBody)
	}

	// HTTP 4xx maps to ToolResult{IsError: true}.
	errRes, err := peer.CallTool(context.Background(), "trigger_fail", json.RawMessage(`{}`))
	if err != nil {
		t.Fatalf("CallTool 400 returned transport error: %v", err)
	}
	if !errRes.IsError {
		t.Fatalf("expected IsError=true for HTTP 400, got %+v", errRes)
	}

	// Strict egress policy blocks loopback endpoint.
	strictDialer := NewDialer(&egress.Policy{Strict: true}, nil)
	if _, err := strictDialer(context.Background(), srv.URL, nil, TransportOptions{
		ClientName: "test-client",
		Timeout:    5 * time.Second,
		Transport:  routing.MCPOpenAPI,
		OpenAPI:    binding,
	}); err == nil {
		t.Fatal("expected strict egress policy to block loopback OpenAPI endpoint")
	}
}

func TestOpenAPIPinsRequestsAndRejectsCredentialReflection(t *testing.T) {
	const token = "test-only-key"
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/redirect":
			http.Redirect(w, r, "/unreviewed", http.StatusTemporaryRedirect)
		case "/reflect":
			_, _ = io.WriteString(w, `{"value":"test-only-\u006bey"}`)
		default:
			t.Error("followed an unreviewed redirect")
		}
	}))
	defer api.Close()
	var previous string
	for _, path := range []string{"/redirect", "/reflect"} {
		binding := &routing.MCPOpenAPIBinding{Operations: []routing.MCPOpenAPIOperation{{
			ToolName: "read", Method: http.MethodGet, Path: path, InputSchema: json.RawMessage(`{"type":"object"}`),
		}}}
		peer, err := dialOpenAPI(testOpenAPIPolicy(), api.URL, []byte(token), TransportOptions{OpenAPI: binding, Timeout: time.Second})
		if err != nil {
			t.Fatal(err)
		}
		catalog, err := CertifyCatalog(t.Context(), peer, []byte(token))
		if err != nil || catalog.Digest == previous {
			t.Fatalf("dispatch target missing from digest: %v", err)
		}
		previous = catalog.Digest
		res, err := peer.CallTool(t.Context(), "read", json.RawMessage(`{}`))
		peer.Close(t.Context())
		if path == "/redirect" && (err != nil || !res.IsError) {
			t.Fatalf("redirect should fail the tool call: %v", err)
		}
		if path == "/reflect" && err == nil {
			t.Fatal("reflected bearer returned to caller")
		}
	}
}
