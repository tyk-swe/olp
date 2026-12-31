package upstream

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/tyk-swe/olp/internal/mcp/openapi"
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

func boolPtr(v bool) *bool { return &v }

func TestOpenAPIReproSerialization(t *testing.T) {
	var gotPath, gotQuery, gotFlags string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotQuery = r.URL.RawQuery
		gotFlags = r.Header.Get("X-Flags")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer srv.Close()

	spec := `
openapi: 3.0.3
info:
  title: Repro API
  version: 1.0.0
servers:
  - url: ` + srv.URL + `
paths:
  /items/{ids}:
    get:
      operationId: get_items
      parameters:
        - name: ids
          in: path
          required: true
          schema:
            type: array
            items:
              type: integer
        - name: filter
          in: query
          schema:
            type: object
            properties:
              status:
                type: string
        - name: tags
          in: query
          style: form
          explode: false
          schema:
            type: array
            items:
              type: string
        - name: X-Flags
          in: header
          schema:
            type: array
            items:
              type: string
      responses:
        '200':
          description: OK
`
	compiled, err := openapi.CompileBytes([]byte(spec), testOpenAPIPolicy(), openapi.Options{})
	if err != nil {
		t.Fatalf("CompileBytes failed: %v", err)
	}

	peer, err := dialOpenAPI(testOpenAPIPolicy(), compiled.BaseURL, nil, TransportOptions{OpenAPI: compiled.Binding, Timeout: 5 * time.Second})
	if err != nil {
		t.Fatalf("dialOpenAPI failed: %v", err)
	}
	defer peer.Close(context.Background())

	res, err := peer.CallTool(context.Background(), "get_items", json.RawMessage(`{"ids":[1,2,3],"filter":{"status":"open"},"tags":["a","b"],"X-Flags":["f1","f2"]}`))
	if err != nil || res.IsError {
		t.Fatalf("CallTool failed: res=%+v err=%v", res, err)
	}
	if gotPath != "/items/1,2,3" {
		t.Errorf("path = %q, want /items/1,2,3", gotPath)
	}
	if gotQuery != "status=open&tags=a%2Cb" {
		t.Errorf("query = %q, want status=open&tags=a%%2Cb", gotQuery)
	}
	if gotFlags != "f1,f2" {
		t.Errorf("X-Flags = %q, want f1,f2", gotFlags)
	}
}

func TestOpenAPIParameterStylesMatrix(t *testing.T) {
	var gotPath, gotQuery, gotHeader string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotQuery = r.URL.RawQuery
		gotHeader = r.Header.Get("X-Color")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer srv.Close()

	t.Run("path styles", func(t *testing.T) {
		cases := []struct {
			name     string
			style    string
			explode  *bool
			args     string
			wantPath string
		}{
			{"simple primitive", "", nil, `{"color":"blue"}`, "/p/blue"},
			{"simple array", "", nil, `{"color":["blue","black","brown"]}`, "/p/blue,black,brown"},
			{"simple object", "", nil, `{"color":{"R":100,"G":200,"B":150}}`, "/p/B,150,G,200,R,100"},
			{"simple object explode", "", boolPtr(true), `{"color":{"R":100,"G":200,"B":150}}`, "/p/B=150,G=200,R=100"},
			{"label primitive", "label", nil, `{"color":"blue"}`, "/p/.blue"},
			{"label array", "label", nil, `{"color":["blue","black","brown"]}`, "/p/.blue,black,brown"},
			{"label array explode", "label", boolPtr(true), `{"color":["blue","black","brown"]}`, "/p/.blue.black.brown"},
			{"label object", "label", nil, `{"color":{"R":100,"G":200,"B":150}}`, "/p/.B,150,G,200,R,100"},
			{"label object explode", "label", boolPtr(true), `{"color":{"R":100,"G":200,"B":150}}`, "/p/.B=150.G=200.R=100"},
			{"matrix primitive", "matrix", nil, `{"color":"blue"}`, "/p/;color=blue"},
			{"matrix array", "matrix", nil, `{"color":["blue","black","brown"]}`, "/p/;color=blue,black,brown"},
			{"matrix array explode", "matrix", boolPtr(true), `{"color":["blue","black","brown"]}`, "/p/;color=blue;color=black;color=brown"},
			{"matrix object", "matrix", nil, `{"color":{"R":100,"G":200,"B":150}}`, "/p/;color=B,150,G,200,R,100"},
			{"matrix object explode", "matrix", boolPtr(true), `{"color":{"R":100,"G":200,"B":150}}`, "/p/;B=150;G=200;R=100"},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				binding := &routing.MCPOpenAPIBinding{
					Operations: []routing.MCPOpenAPIOperation{{
						ToolName:    "op",
						Method:      http.MethodGet,
						Path:        "/p/{color}",
						InputSchema: json.RawMessage(`{"type":"object"}`),
						Parameters:  []routing.MCPOpenAPIParameter{{PropertyName: "color", Name: "color", In: "path", Required: true, Style: tc.style, Explode: tc.explode}},
					}},
				}
				peer, err := dialOpenAPI(testOpenAPIPolicy(), srv.URL, nil, TransportOptions{OpenAPI: binding, Timeout: 5 * time.Second})
				if err != nil {
					t.Fatalf("dialOpenAPI failed: %v", err)
				}
				defer peer.Close(context.Background())
				res, err := peer.CallTool(context.Background(), "op", json.RawMessage(tc.args))
				if err != nil || res.IsError {
					t.Fatalf("CallTool failed: res=%+v err=%v", res, err)
				}
				if gotPath != tc.wantPath {
					t.Fatalf("path = %q, want %q", gotPath, tc.wantPath)
				}
			})
		}
	})

	t.Run("query styles", func(t *testing.T) {
		cases := []struct {
			name      string
			style     string
			explode   *bool
			args      string
			wantQuery string
		}{
			{"form array explode default", "", nil, `{"color":["blue","black"]}`, "color=blue&color=black"},
			{"form array no explode", "", boolPtr(false), `{"color":["blue","black"]}`, "color=blue%2Cblack"},
			{"form object explode default", "", nil, `{"color":{"R":100,"G":200,"B":150}}`, "B=150&G=200&R=100"},
			{"form object no explode", "", boolPtr(false), `{"color":{"R":100,"G":200,"B":150}}`, "color=B%2C150%2CG%2C200%2CR%2C100"},
			{"spaceDelimited array", "spaceDelimited", nil, `{"color":["blue","black"]}`, "color=blue+black"},
			{"spaceDelimited array explode", "spaceDelimited", boolPtr(true), `{"color":["blue","black"]}`, "color=blue&color=black"},
			{"pipeDelimited array", "pipeDelimited", nil, `{"color":["blue","black"]}`, "color=blue%7Cblack"},
			{"pipeDelimited array explode", "pipeDelimited", boolPtr(true), `{"color":["blue","black"]}`, "color=blue&color=black"},
			{"pipeDelimited object", "pipeDelimited", nil, `{"color":{"R":100,"B":150}}`, "color=B%7C150%7CR%7C100"},
			{"deepObject object", "deepObject", nil, `{"color":{"R":100,"G":200,"B":150}}`, "color%5BB%5D=150&color%5BG%5D=200&color%5BR%5D=100"},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				binding := &routing.MCPOpenAPIBinding{
					Operations: []routing.MCPOpenAPIOperation{{
						ToolName:    "op",
						Method:      http.MethodGet,
						Path:        "/q",
						InputSchema: json.RawMessage(`{"type":"object"}`),
						Parameters:  []routing.MCPOpenAPIParameter{{PropertyName: "color", Name: "color", In: "query", Style: tc.style, Explode: tc.explode}},
					}},
				}
				peer, err := dialOpenAPI(testOpenAPIPolicy(), srv.URL, nil, TransportOptions{OpenAPI: binding, Timeout: 5 * time.Second})
				if err != nil {
					t.Fatalf("dialOpenAPI failed: %v", err)
				}
				defer peer.Close(context.Background())
				res, err := peer.CallTool(context.Background(), "op", json.RawMessage(tc.args))
				if err != nil || res.IsError {
					t.Fatalf("CallTool failed: res=%+v err=%v", res, err)
				}
				if gotQuery != tc.wantQuery {
					t.Fatalf("query = %q, want %q", gotQuery, tc.wantQuery)
				}
			})
		}
	})

	t.Run("header styles", func(t *testing.T) {
		cases := []struct {
			name       string
			explode    *bool
			args       string
			wantHeader string
		}{
			{"simple array", nil, `{"X-Color":["blue","black"]}`, "blue,black"},
			{"simple object", nil, `{"X-Color":{"R":100,"G":200,"B":150}}`, "B,150,G,200,R,100"},
			{"simple object explode", boolPtr(true), `{"X-Color":{"R":100,"G":200,"B":150}}`, "B=150,G=200,R=100"},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				binding := &routing.MCPOpenAPIBinding{
					Operations: []routing.MCPOpenAPIOperation{{
						ToolName:    "op",
						Method:      http.MethodGet,
						Path:        "/h",
						InputSchema: json.RawMessage(`{"type":"object"}`),
						Parameters:  []routing.MCPOpenAPIParameter{{PropertyName: "X-Color", Name: "X-Color", In: "header", Explode: tc.explode}},
					}},
				}
				peer, err := dialOpenAPI(testOpenAPIPolicy(), srv.URL, nil, TransportOptions{OpenAPI: binding, Timeout: 5 * time.Second})
				if err != nil {
					t.Fatalf("dialOpenAPI failed: %v", err)
				}
				defer peer.Close(context.Background())
				res, err := peer.CallTool(context.Background(), "op", json.RawMessage(tc.args))
				if err != nil || res.IsError {
					t.Fatalf("CallTool failed: res=%+v err=%v", res, err)
				}
				if gotHeader != tc.wantHeader {
					t.Fatalf("X-Color = %q, want %q", gotHeader, tc.wantHeader)
				}
			})
		}
	})
}

func TestOpenAPIRejectsPathTraversalAndInvalidHeaders(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		t.Error("upstream request should not have been sent")
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	binding := &routing.MCPOpenAPIBinding{
		Operations: []routing.MCPOpenAPIOperation{{
			ToolName:    "op",
			Method:      http.MethodGet,
			Path:        "/items/{id}",
			InputSchema: json.RawMessage(`{"type":"object"}`),
			Parameters: []routing.MCPOpenAPIParameter{
				{PropertyName: "id", Name: "id", In: "path", Required: true},
				{PropertyName: "X-Flags", Name: "X-Flags", In: "header"},
			},
		}},
	}
	peer, err := dialOpenAPI(testOpenAPIPolicy(), srv.URL, nil, TransportOptions{OpenAPI: binding, Timeout: 5 * time.Second})
	if err != nil {
		t.Fatalf("dialOpenAPI failed: %v", err)
	}
	defer peer.Close(context.Background())

	for _, args := range []string{
		`{"id":".."}`,
		`{"id":"../admin"}`,
		`{"id":"."}`,
		`{"id":["ok",".."]}`,
		`{"id":"ok","X-Flags":["good","bad\r\nInjected: 1"]}`,
	} {
		if _, err := peer.CallTool(context.Background(), "op", json.RawMessage(args)); err == nil {
			t.Errorf("CallTool(%s) succeeded, want error", args)
		}
	}
}

func TestOpenAPIParameterizedBodyMediaTypes(t *testing.T) {
	var gotContentType, gotBody string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotContentType = r.Header.Get("Content-Type")
		b, _ := io.ReadAll(r.Body)
		gotBody = string(b)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer srv.Close()

	cases := []struct {
		name      string
		mediaType string
		args      string
		wantBody  string
	}{
		{"json charset", "application/json; charset=utf-8", `{"body":{"a":1}}`, `{"a":1}`},
		{"plus json charset", "application/merge-patch+json; charset=utf-8", `{"body":{"a":1}}`, `{"a":1}`},
		{"form charset", "application/x-www-form-urlencoded; charset=utf-8", `{"body":{"b":"2","a":"1"}}`, `a=1&b=2`},
		{"form nested values", "application/x-www-form-urlencoded; charset=utf-8", `{"body":{"a":"1","meta":{"a":"nested"},"empty":{},"tags":["x","y"]}}`, `a=1&empty=%7B%7D&meta=%7B%22a%22%3A%22nested%22%7D&tags=x&tags=y`},
		{"text plain charset", "text/plain; charset=utf-8", `{"body":"hello world"}`, `hello world`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			binding := &routing.MCPOpenAPIBinding{
				Operations: []routing.MCPOpenAPIOperation{{
					ToolName:      "submit",
					Method:        http.MethodPost,
					Path:          "/submit",
					InputSchema:   json.RawMessage(`{"type":"object"}`),
					BodyMediaType: tc.mediaType,
					BodyProperty:  "body",
				}},
			}
			peer, err := dialOpenAPI(testOpenAPIPolicy(), srv.URL, nil, TransportOptions{OpenAPI: binding, Timeout: 5 * time.Second})
			if err != nil {
				t.Fatalf("dialOpenAPI failed: %v", err)
			}
			defer peer.Close(context.Background())
			res, err := peer.CallTool(context.Background(), "submit", json.RawMessage(tc.args))
			if err != nil || res.IsError {
				t.Fatalf("CallTool failed: res=%+v err=%v", res, err)
			}
			if gotContentType != tc.mediaType {
				t.Errorf("Content-Type = %q, want %q", gotContentType, tc.mediaType)
			}
			if gotBody != tc.wantBody {
				t.Errorf("body = %q, want %q", gotBody, tc.wantBody)
			}
		})
	}
}

func TestOpenAPICatalogDigestStabilityAndSensitivity(t *testing.T) {
	defaultOp := routing.MCPOpenAPIOperation{
		ToolName:    "get_item",
		Method:      http.MethodGet,
		Path:        "/items/{id}",
		InputSchema: json.RawMessage(`{"type":"object","properties":{"id":{"type":"string"},"tags":{"type":"array","items":{"type":"string"}}},"required":["id"]}`),
		Parameters: []routing.MCPOpenAPIParameter{
			{PropertyName: "id", Name: "id", In: "path", Required: true},
			{PropertyName: "tags", Name: "tags", In: "query"},
		},
	}
	raw, err := json.Marshal(defaultOp.Parameters)
	if err != nil {
		t.Fatal(err)
	}
	if string(raw) != `[{"property_name":"id","name":"id","in":"path","required":true},{"property_name":"tags","name":"tags","in":"query"}]` {
		t.Fatalf("default parameter JSON changed: %s", raw)
	}

	peerDefault, err := dialOpenAPI(testOpenAPIPolicy(), "http://127.0.0.1:8080", nil, TransportOptions{
		OpenAPI: &routing.MCPOpenAPIBinding{Operations: []routing.MCPOpenAPIOperation{defaultOp}},
		Timeout: time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer peerDefault.Close(context.Background())
	catDefault, err := CertifyCatalog(context.Background(), peerDefault, nil)
	if err != nil {
		t.Fatal(err)
	}

	nonDefaultOp := defaultOp
	nonDefaultOp.Parameters = routing.CloneOpenAPIParameters(defaultOp.Parameters)
	nonDefaultOp.Parameters[1].Explode = boolPtr(false)
	peerChanged, err := dialOpenAPI(testOpenAPIPolicy(), "http://127.0.0.1:8080", nil, TransportOptions{
		OpenAPI: &routing.MCPOpenAPIBinding{Operations: []routing.MCPOpenAPIOperation{nonDefaultOp}},
		Timeout: time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer peerChanged.Close(context.Background())
	catChanged, err := CertifyCatalog(context.Background(), peerChanged, nil)
	if err != nil {
		t.Fatal(err)
	}
	if catDefault.Digest == catChanged.Digest {
		t.Fatal("non-default explode value did not change certified catalog digest")
	}
}

func TestOpenAPITransportNestedBodySerialization(t *testing.T) {
	var gotPath, gotContentType, gotBody string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotContentType = r.Header.Get("Content-Type")
		b, _ := io.ReadAll(r.Body)
		gotBody = string(b)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer srv.Close()

	spec := `{
		"openapi": "3.1.0",
		"info": {"title": "Nested Bodies", "version": "1.0.0"},
		"servers": [{"url": "` + srv.URL + `"}],
		"paths": {
			"/metadata/{id}": {
				"post": {
					"operationId": "set_metadata",
					"parameters": [
						{"name": "id", "in": "path", "required": true, "schema": {"type": "string"}}
					],
					"requestBody": {
						"required": true,
						"content": {
							"application/json": {
								"schema": {
									"type": "object",
									"required": ["label"],
									"properties": {
										"label": {"type": "string"}
									},
									"additionalProperties": {"type": "string"}
								}
							}
						}
					},
					"responses": {"200": {"description": "OK"}}
				}
			},
			"/contacts": {
				"post": {
					"operationId": "create_contact",
					"requestBody": {
						"required": true,
						"content": {
							"application/json": {
								"schema": {
									"type": "object",
									"properties": {
										"name": {"type": "string"}
									},
									"oneOf": [
										{"required": ["email"], "properties": {"email": {"type": "string"}}},
										{"required": ["phone"], "properties": {"phone": {"type": "string"}}}
									]
								}
							}
						}
					},
					"responses": {"200": {"description": "OK"}}
				}
			}
		}
	}`

	compiled, err := openapi.CompileBytes([]byte(spec), testOpenAPIPolicy(), openapi.Options{})
	if err != nil {
		t.Fatalf("CompileBytes failed: %v", err)
	}
	opsByName := map[string]routing.MCPOpenAPIOperation{}
	for _, op := range compiled.Binding.Operations {
		opsByName[op.ToolName] = op
	}

	dialer := NewDialer(testOpenAPIPolicy(), nil)
	peer, err := dialer(context.Background(), compiled.BaseURL, nil, TransportOptions{
		ClientName: "test-client",
		Timeout:    5 * time.Second,
		Transport:  routing.MCPOpenAPI,
		OpenAPI:    compiled.Binding,
	})
	if err != nil {
		t.Fatalf("dial OpenAPI failed: %v", err)
	}
	defer peer.Close(context.Background())

	t.Run("dynamic map body", func(t *testing.T) {
		op := opsByName["set_metadata"]
		args := json.RawMessage(`{"id":"res-1","body":{"label":"primary","env":"prod","region":"eu"}}`)
		if err := routing.ValidateToolArguments(op.InputSchema, args); err != nil {
			t.Fatalf("ValidateToolArguments failed: %v", err)
		}
		res, err := peer.CallTool(context.Background(), "set_metadata", args)
		if err != nil || res.IsError {
			t.Fatalf("CallTool failed: res=%+v err=%v", res, err)
		}
		if gotPath != "/metadata/res-1" || gotContentType != "application/json" {
			t.Fatalf("unexpected request target: path=%q content-type=%q", gotPath, gotContentType)
		}
		if gotBody != `{"env":"prod","label":"primary","region":"eu"}` {
			t.Fatalf("got HTTP body %s, want exact JSON object with dynamic keys", gotBody)
		}
	})

	t.Run("composed oneOf body", func(t *testing.T) {
		op := opsByName["create_contact"]
		args := json.RawMessage(`{"body":{"name":"Ada","email":"ada@example.com"}}`)
		if err := routing.ValidateToolArguments(op.InputSchema, args); err != nil {
			t.Fatalf("ValidateToolArguments failed: %v", err)
		}
		res, err := peer.CallTool(context.Background(), "create_contact", args)
		if err != nil || res.IsError {
			t.Fatalf("CallTool failed: res=%+v err=%v", res, err)
		}
		if gotPath != "/contacts" || gotContentType != "application/json" {
			t.Fatalf("unexpected request target: path=%q content-type=%q", gotPath, gotContentType)
		}
		if gotBody != `{"email":"ada@example.com","name":"Ada"}` {
			t.Fatalf("got HTTP body %s, want exact composed JSON object", gotBody)
		}
	})
}

func makeBenchmarkOpenAPIBinding(opCount int) *routing.MCPOpenAPIBinding {
	padding := strings.Repeat("x", 4<<10)
	schema := json.RawMessage(fmt.Sprintf(`{"type":"object","description":%q,"properties":{"id":{"type":"string"},"tag":{"type":"string"}},"required":["id"],"additionalProperties":false}`, padding))
	explodeFalse := false
	ops := make([]routing.MCPOpenAPIOperation, opCount)
	for i := range opCount {
		name := fmt.Sprintf("op_%03d", i)
		ops[i] = routing.MCPOpenAPIOperation{
			ToolName:    name,
			OperationID: name,
			Method:      http.MethodGet,
			Path:        fmt.Sprintf("/v1/items/{id}/%03d", i),
			Description: "OpenAPI benchmark operation",
			InputSchema: schema,
			Parameters: []routing.MCPOpenAPIParameter{
				{PropertyName: "id", Name: "id", In: "path", Required: true},
				{PropertyName: "tag", Name: "tag", In: "query", Style: "form", Explode: &explodeFalse},
			},
		}
	}
	return &routing.MCPOpenAPIBinding{
		SpecURL:    "https://api.example.test/openapi.json",
		BaseURL:    "https://api.example.test",
		Operations: ops,
	}
}

func TestOpenAPICompiledHandleDialListCallAndCertify(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"path":%q,"query":%q}`, r.URL.Path, r.URL.RawQuery)
	}))
	defer srv.Close()

	raw := makeBenchmarkOpenAPIBinding(4)
	compiled, err := raw.Compile()
	if err != nil {
		t.Fatalf("Compile: %v", err)
	}

	// Zero-value compiled handle must be rejected.
	if _, err := dialOpenAPI(testOpenAPIPolicy(), srv.URL, nil, TransportOptions{
		CompiledOpenAPI: &routing.CompiledMCPOpenAPIBinding{},
		Timeout:         time.Second,
	}); !errors.Is(err, ErrTransport) {
		t.Fatalf("dialOpenAPI(empty compiled) err = %v, want ErrTransport", err)
	}

	rawPeer, err := dialOpenAPI(testOpenAPIPolicy(), srv.URL, nil, TransportOptions{
		OpenAPI: raw,
		Timeout: 5 * time.Second,
	})
	if err != nil {
		t.Fatalf("dialOpenAPI(raw): %v", err)
	}
	defer rawPeer.Close(context.Background())

	compiledPeer, err := dialOpenAPI(testOpenAPIPolicy(), srv.URL, nil, TransportOptions{
		CompiledOpenAPI: compiled,
		Timeout:         5 * time.Second,
	})
	if err != nil {
		t.Fatalf("dialOpenAPI(compiled): %v", err)
	}
	defer compiledPeer.Close(context.Background())

	// Catalog digest must be byte-for-byte identical between raw and compiled handles.
	rawCat, err := CertifyCatalog(context.Background(), rawPeer, nil)
	if err != nil {
		t.Fatalf("CertifyCatalog(raw): %v", err)
	}
	compiledCat, err := CertifyCatalog(context.Background(), compiledPeer, nil)
	if err != nil {
		t.Fatalf("CertifyCatalog(compiled): %v", err)
	}
	if rawCat.Digest != compiledCat.Digest {
		t.Fatalf("catalog digest mismatch: raw=%s compiled=%s", rawCat.Digest, compiledCat.Digest)
	}

	// CertifyOptions must also accept CompiledOpenAPI directly.
	viaOptsCat, err := CertifyOptions(context.Background(), testOpenAPIPolicy(), srv.URL, nil, TransportOptions{
		Transport:       routing.MCPOpenAPI,
		CompiledOpenAPI: compiled,
	})
	if err != nil {
		t.Fatalf("CertifyOptions(compiled): %v", err)
	}
	if viaOptsCat.Digest != rawCat.Digest {
		t.Fatalf("CertifyOptions digest mismatch: got=%s want=%s", viaOptsCat.Digest, rawCat.Digest)
	}

	// Mutating ListTools output must not corrupt the compiled handle or subsequent calls.
	listed, err := compiledPeer.ListTools(context.Background(), "")
	if err != nil || len(listed.Tools) != 4 {
		t.Fatalf("ListTools: len=%d err=%v", len(listed.Tools), err)
	}
	listed.Tools[0].InputSchema[0] = '['

	listedAgain, err := compiledPeer.ListTools(context.Background(), "")
	if err != nil || listedAgain.Tools[0].InputSchema[0] != '{' {
		t.Fatalf("ListTools mutated compiled handle backing bytes: err=%v firstByte=%q", err, listedAgain.Tools[0].InputSchema[0])
	}

	res, err := compiledPeer.CallTool(context.Background(), "op_003", json.RawMessage(`{"id":"item-1","tag":"alpha"}`))
	if err != nil || res.IsError {
		t.Fatalf("CallTool failed: res=%+v err=%v", res, err)
	}
	if len(res.Content) != 1 || res.Content[0].Text != `{"path":"/v1/items/item-1/003","query":"tag=alpha"}` {
		t.Fatalf("unexpected CallTool response: %+v", res.Content)
	}
}

func TestDialOpenAPICompiledHandleBoundedAllocs(t *testing.T) {
	const opCount = 128
	policy := testOpenAPIPolicy()
	compiled, err := makeBenchmarkOpenAPIBinding(opCount).Compile()
	if err != nil {
		t.Fatalf("Compile: %v", err)
	}
	allocs := testing.AllocsPerRun(100, func() {
		peer, err := dialOpenAPI(policy, "http://127.0.0.1:8080", nil, TransportOptions{
			CompiledOpenAPI: compiled,
			Timeout:         time.Second,
		})
		if err != nil {
			t.Fatalf("dialOpenAPI: %v", err)
		}
		peer.Close(context.Background())
	})
	// Raw 128-op binding dial allocates ~400+ objects (Clone + Valid + opsByKey map).
	if allocs > 60 {
		t.Fatalf("dialOpenAPI(compiled) allocated %.1f times per call on a %d-operation binding, want <= 60", allocs, opCount)
	}
}

func BenchmarkOpenAPIDialAndCallTool(b *testing.B) {
	const opCount = 128
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer srv.Close()

	policy := testOpenAPIPolicy()
	raw := makeBenchmarkOpenAPIBinding(opCount)
	compiled, err := raw.Compile()
	if err != nil {
		b.Fatal(err)
	}
	args := json.RawMessage(`{"id":"item-127","tag":"bench"}`)
	targetTool := fmt.Sprintf("op_%03d", opCount-1)

	b.Run("Dial/RawBinding", func(b *testing.B) {
		b.ReportAllocs()
		b.ResetTimer()
		for b.Loop() {
			peer, err := dialOpenAPI(policy, srv.URL, nil, TransportOptions{
				OpenAPI: raw,
				Timeout: 5 * time.Second,
			})
			if err != nil {
				b.Fatal(err)
			}
			peer.Close(context.Background())
		}
	})

	b.Run("Dial/CompiledHandle", func(b *testing.B) {
		b.ReportAllocs()
		b.ResetTimer()
		for b.Loop() {
			peer, err := dialOpenAPI(policy, srv.URL, nil, TransportOptions{
				CompiledOpenAPI: compiled,
				Timeout:         5 * time.Second,
			})
			if err != nil {
				b.Fatal(err)
			}
			peer.Close(context.Background())
		}
	})

	b.Run("DialAndCallTool/RawBinding", func(b *testing.B) {
		b.ReportAllocs()
		b.ResetTimer()
		for b.Loop() {
			peer, err := dialOpenAPI(policy, srv.URL, nil, TransportOptions{
				OpenAPI: raw,
				Timeout: 5 * time.Second,
			})
			if err != nil {
				b.Fatal(err)
			}
			res, err := peer.CallTool(context.Background(), targetTool, args)
			peer.Close(context.Background())
			if err != nil || res.IsError {
				b.Fatalf("CallTool failed: res=%+v err=%v", res, err)
			}
		}
	})

	b.Run("DialAndCallTool/CompiledHandle", func(b *testing.B) {
		b.ReportAllocs()
		b.ResetTimer()
		for b.Loop() {
			peer, err := dialOpenAPI(policy, srv.URL, nil, TransportOptions{
				CompiledOpenAPI: compiled,
				Timeout:         5 * time.Second,
			})
			if err != nil {
				b.Fatal(err)
			}
			res, err := peer.CallTool(context.Background(), targetTool, args)
			peer.Close(context.Background())
			if err != nil || res.IsError {
				b.Fatalf("CallTool failed: res=%+v err=%v", res, err)
			}
		}
	})
}
