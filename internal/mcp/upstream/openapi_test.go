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

	"github.com/tyk-swe/olp/internal/domain/agent"
	"github.com/tyk-swe/olp/internal/domain/ids"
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
	if !errRes.IsError || len(errRes.StructuredContent) != 0 {
		t.Fatalf("expected IsError=true and empty StructuredContent for HTTP 400, got %+v", errRes)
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

func TestSerializePathParameterEdgeCases(t *testing.T) {
	t.Run("valid edge cases", func(t *testing.T) {
		cases := []struct {
			name    string
			param   string
			style   string
			explode bool
			val     any
			want    string
		}{
			{"simple empty slice", "color", "simple", false, []any{}, ""},
			{"simple empty slice explode", "color", "simple", true, []any{}, ""},
			{"simple empty map", "color", "simple", false, map[string]any{}, ""},
			{"simple empty map explode", "color", "simple", true, map[string]any{}, ""},
			{"label empty slice", "color", "label", false, []any{}, "."},
			{"label empty slice explode", "color", "label", true, []any{}, "."},
			{"label empty map", "color", "label", false, map[string]any{}, "."},
			{"label empty map explode", "color", "label", true, map[string]any{}, "."},
			{"matrix empty slice", "color", "matrix", false, []any{}, ";color"},
			{"matrix empty slice explode", "color", "matrix", true, []any{}, ";color"},
			{"matrix empty map", "color", "matrix", false, map[string]any{}, ";color"},
			{"matrix empty map explode", "color", "matrix", true, map[string]any{}, ";color"},
			{"matrix empty scalar", "color", "matrix", false, "", ";color"},
			{"matrix name escaped with empty slice", "a b", "matrix", false, []any{}, ";a%20b"},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				got, err := serializePathParameter(tc.param, tc.style, tc.explode, tc.val)
				if err != nil {
					t.Fatalf("serializePathParameter() unexpected error: %v", err)
				}
				if got != tc.want {
					t.Fatalf("serializePathParameter() = %q, want %q", got, tc.want)
				}
			})
		}
	})

	t.Run("errors and invalid tokens", func(t *testing.T) {
		cases := []struct {
			name    string
			param   string
			style   string
			explode bool
			val     any
			wantMsg string
		}{
			{"unsupported style", "color", "form", false, "blue", "Unsupported path parameter style."},
			{"simple map invalid key", "color", "simple", false, map[string]any{"..": "ok"}, "Invalid path parameter."},
			{"simple map invalid value explode", "color", "simple", true, map[string]any{"k": "../x"}, "Invalid path parameter."},
			{"label slice invalid item", "color", "label", false, []any{"ok", ".."}, "Invalid path parameter."},
			{"label slice invalid item explode", "color", "label", true, []any{"ok", "%2e%2e"}, "Invalid path parameter."},
			{"label map invalid key", "color", "label", false, map[string]any{"..": "ok"}, "Invalid path parameter."},
			{"label map invalid key explode", "color", "label", true, map[string]any{"bad\\key": "ok"}, "Invalid path parameter."},
			{"label map invalid value", "color", "label", false, map[string]any{"k": "."}, "Invalid path parameter."},
			{"label map invalid value explode", "color", "label", true, map[string]any{"k": "a\x00b"}, "Invalid path parameter."},
			{"label scalar invalid", "color", "label", false, "..", "Invalid path parameter."},
			{"matrix invalid name with empty slice", "..", "matrix", false, []any{}, "Invalid path parameter."},
			{"matrix invalid name with empty map", "..", "matrix", true, map[string]any{}, "Invalid path parameter."},
			{"matrix slice invalid item", "color", "matrix", false, []any{"ok", ".."}, "Invalid path parameter."},
			{"matrix slice invalid item explode", "color", "matrix", true, []any{"ok", "."}, "Invalid path parameter."},
			{"matrix map invalid key", "color", "matrix", false, map[string]any{"..": "ok"}, "Invalid path parameter."},
			{"matrix map invalid key explode", "color", "matrix", true, map[string]any{"%2E%2E": "ok"}, "Invalid path parameter."},
			{"matrix map invalid value", "color", "matrix", false, map[string]any{"k": "../admin"}, "Invalid path parameter."},
			{"matrix map invalid value explode", "color", "matrix", true, map[string]any{"k": "bad\\val"}, "Invalid path parameter."},
			{"matrix scalar invalid", "color", "matrix", false, "..", "Invalid path parameter."},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				got, err := serializePathParameter(tc.param, tc.style, tc.explode, tc.val)
				if err == nil {
					t.Fatalf("serializePathParameter() = %q, want error %q", got, tc.wantMsg)
				}
				var rpcErr *RPCError
				if !errors.As(err, &rpcErr) {
					t.Fatalf("error = %T (%v), want *RPCError", err, err)
				}
				if rpcErr.Code != -32602 || rpcErr.Message != tc.wantMsg {
					t.Fatalf("RPCError = {Code:%d Message:%q}, want {Code:-32602 Message:%q}", rpcErr.Code, rpcErr.Message, tc.wantMsg)
				}
			})
		}
	})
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

func TestOpenAPIVerifyCatalogDigestSnapshotPrecomputationAndErrors(t *testing.T) {
	const endpoint = "http://127.0.0.1:8080/"
	binding := &routing.MCPOpenAPIBinding{
		Operations: []routing.MCPOpenAPIOperation{
			{
				ToolName:    "get_item",
				Method:      http.MethodGet,
				Path:        "/items/{id}",
				Description: "Fetch an item",
				InputSchema: json.RawMessage(`{"type":"object","properties":{"id":{"type":"string"},"note":{"type":"string","default":"secret\u002dval"}},"required":["id"]}`),
				Parameters:  []routing.MCPOpenAPIParameter{{PropertyName: "id", Name: "id", In: "path", Required: true}},
			},
		},
	}

	// Compute reference digest via CertifyCatalog.
	directPeer, err := dialOpenAPI(testOpenAPIPolicy(), endpoint, nil, TransportOptions{OpenAPI: binding, Timeout: time.Second})
	if err != nil {
		t.Fatalf("dialOpenAPI: %v", err)
	}
	defer directPeer.Close(context.Background())
	cat, err := CertifyCatalog(context.Background(), directPeer, nil)
	if err != nil {
		t.Fatalf("CertifyCatalog: %v", err)
	}

	// Compile a routing.Snapshot so MCPOpenAPIBinding carries the precomputed digest.
	const (
		serverID   = "11111111-1111-1111-1111-111111111111"
		projectID  = "22222222-2222-2222-2222-222222222222"
		revisionID = "33333333-3333-3333-3333-333333333333"
		toolsetID  = "44444444-4444-4444-4444-444444444444"
		pubID      = "55555555-5555-5555-5555-555555555555"
		genID      = "0192cf87-d4ab-7f2e-a8b1-c2d3e4f50600"
	)
	alias := ids.ToolAlias(serverID, "get_item")
	draft := agent.Draft{
		ProjectID: projectID,
		Name:      "openapi-tools",
		Toolset: &agent.Toolset{
			Tools: []agent.Tool{{
				Alias:         alias,
				Name:          "get_item",
				ServerID:      serverID,
				RevisionID:    revisionID,
				CatalogDigest: cat.Digest,
			}},
		},
	}
	snap := routing.Snapshot{
		Generation: routing.Generation{ID: genID, Ordinal: 1},
		Providers:  map[string]routing.Provider{},
		Routes:     map[string]routing.Route{},
		MCPServers: []routing.MCPServer{{
			ID:         serverID,
			ProjectID:  projectID,
			RevisionID: revisionID,
			Endpoint:   endpoint,
			Transport:  routing.MCPOpenAPI,
			Protocol:   "2025-11-25",
			Digest:     cat.Digest,
			OpenAPI:    binding.Clone(),
			Tools:      cat.Tools,
		}},
		AgentPublications: []agent.Revision{{
			ID:            toolsetID,
			PublicationID: pubID,
			ProjectID:     projectID,
			Kind:          "toolset",
			Digest:        agent.DraftDigest(draft),
			Definition:    draft,
			Current:       true,
		}},
	}
	view, err := snap.CompiledView()
	if err != nil {
		t.Fatalf("Snapshot.CompiledView: %v", err)
	}
	tool, status, ok := view.MCPToolsetLookup(toolsetID, alias)
	if !ok || status != routing.MCPToolsetLookupFound {
		t.Fatalf("MCPToolsetLookup = (%v, %v), want Found", status, ok)
	}

	// Fresh dialOpenAPI using the snapshot's OpenAPI binding must perform zero schema compilations.
	before := routing.ToolSchemaCompileCount()
	snapPeer, err := dialOpenAPI(testOpenAPIPolicy(), tool.Endpoint, nil, TransportOptions{CompiledOpenAPI: tool.OpenAPI, Timeout: time.Second})
	if err != nil {
		t.Fatalf("dialOpenAPI(snapshot): %v", err)
	}
	defer snapPeer.Close(context.Background())
	if err := VerifyCatalogDigest(context.Background(), snapPeer, nil, tool.CatalogDigest); err != nil {
		t.Fatalf("VerifyCatalogDigest(snapshot): %v", err)
	}
	if after := routing.ToolSchemaCompileCount(); after != before {
		t.Fatalf("VerifyCatalogDigest on snapshot-precomputed OpenAPI compiled %d schemas, want 0", after-before)
	}

	// Mismatched pinned digest returns ErrCatalogDrifted.
	if err := VerifyCatalogDigest(context.Background(), snapPeer, nil, "0000000000000000000000000000000000000000000000000000000000000000"); !errors.Is(err, ErrCatalogDrifted) {
		t.Fatalf("VerifyCatalogDigest(drift) = %v, want ErrCatalogDrifted", err)
	}

	// Escaped credential reflection in OpenAPI schema is rejected with ErrCertification.
	if err := VerifyCatalogDigest(context.Background(), snapPeer, []byte("secret-val"), tool.CatalogDigest); !errors.Is(err, ErrCertification) {
		t.Fatalf("VerifyCatalogDigest(reflected credential) = %v, want ErrCertification", err)
	}

	// Invalid OpenAPI schema fails with ErrCertification.
	badBinding := &routing.MCPOpenAPIBinding{
		Operations: []routing.MCPOpenAPIOperation{{
			ToolName:    "bad_op",
			Method:      http.MethodGet,
			Path:        "/bad",
			InputSchema: json.RawMessage(`{"type":"object","properties":{"x":{"$ref":"https://example.com/remote.json"}}}`),
		}},
	}
	badPeer, err := dialOpenAPI(testOpenAPIPolicy(), endpoint, nil, TransportOptions{OpenAPI: badBinding, Timeout: time.Second})
	if err != nil {
		t.Fatalf("dialOpenAPI(bad): %v", err)
	}
	defer badPeer.Close(context.Background())
	if err := VerifyCatalogDigest(context.Background(), badPeer, nil, cat.Digest); !errors.Is(err, ErrCertification) {
		t.Fatalf("VerifyCatalogDigest(invalid schema) = %v, want ErrCertification", err)
	}
}

func TestOpenAPIExplicitNullAndOmittedRequestBodies(t *testing.T) {
	var gotContentType, gotBody string
	var gotHasContentType bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotContentType = r.Header.Get("Content-Type")
		_, gotHasContentType = r.Header["Content-Type"]
		b, _ := io.ReadAll(r.Body)
		gotBody = string(b)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer srv.Close()

	cases := []struct {
		name               string
		mediaType          string
		args               string
		wantHasContentType bool
		wantContentType    string
		wantBody           string
	}{
		{
			name:               "explicit null application/json",
			mediaType:          "application/json",
			args:               `{"body":null}`,
			wantHasContentType: true,
			wantContentType:    "application/json",
			wantBody:           "null",
		},
		{
			name:               "explicit null plus json with charset",
			mediaType:          "application/merge-patch+json; charset=utf-8",
			args:               `{"body":null}`,
			wantHasContentType: true,
			wantContentType:    "application/merge-patch+json; charset=utf-8",
			wantBody:           "null",
		},
		{
			name:               "omitted optional json body",
			mediaType:          "application/json",
			args:               `{}`,
			wantHasContentType: false,
			wantContentType:    "",
			wantBody:           "",
		},
		{
			name:               "explicit null form body omitted",
			mediaType:          "application/x-www-form-urlencoded",
			args:               `{"body":null}`,
			wantHasContentType: false,
			wantContentType:    "",
			wantBody:           "",
		},
		{
			name:               "explicit null text/plain body omitted",
			mediaType:          "text/plain",
			args:               `{"body":null}`,
			wantHasContentType: false,
			wantContentType:    "",
			wantBody:           "",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			gotContentType = ""
			gotBody = ""
			gotHasContentType = false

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
			if gotHasContentType != tc.wantHasContentType {
				t.Errorf("has Content-Type = %v, want %v (value=%q)", gotHasContentType, tc.wantHasContentType, gotContentType)
			}
			if gotContentType != tc.wantContentType {
				t.Errorf("Content-Type = %q, want %q", gotContentType, tc.wantContentType)
			}
			if gotBody != tc.wantBody {
				t.Errorf("body = %q, want %q", gotBody, tc.wantBody)
			}
		})
	}
}

func TestOpenAPIStructuredContentGating(t *testing.T) {
	cases := []struct {
		name           string
		statusCode     int
		contentType    string
		omitHeader     bool
		body           string
		wantIsError    bool
		wantStructured string
	}{
		{
			name:           "200 application/json object",
			statusCode:     http.StatusOK,
			contentType:    "application/json",
			body:           `{"ok":true}`,
			wantIsError:    false,
			wantStructured: `{"ok":true}`,
		},
		{
			name:           "200 vendor plus json with charset",
			statusCode:     http.StatusOK,
			contentType:    "application/vnd.api+json; charset=utf-8",
			body:           `{"data":{"id":"1"}}`,
			wantIsError:    false,
			wantStructured: `{"data":{"id":"1"}}`,
		},
		{
			name:        "200 application/json array",
			statusCode:  http.StatusOK,
			contentType: "application/json",
			body:        `[1,2,3]`,
			wantIsError: false,
		},
		{
			name:        "200 application/json scalar",
			statusCode:  http.StatusOK,
			contentType: "application/json",
			body:        `"ok"`,
			wantIsError: false,
		},
		{
			name:        "200 text/plain json-shaped body",
			statusCode:  http.StatusOK,
			contentType: "text/plain",
			body:        `{"ok":true}`,
			wantIsError: false,
		},
		{
			name:        "200 missing content-type json-shaped body",
			statusCode:  http.StatusOK,
			omitHeader:  true,
			body:        `{"ok":true}`,
			wantIsError: false,
		},
		{
			name:        "400 application/json error",
			statusCode:  http.StatusBadRequest,
			contentType: "application/json",
			body:        `{"error":"bad_request"}`,
			wantIsError: true,
		},
		{
			name:        "422 application/problem+json error",
			statusCode:  http.StatusUnprocessableEntity,
			contentType: "application/problem+json",
			body:        `{"title":"Unprocessable Entity"}`,
			wantIsError: true,
		},
		{
			name:        "500 application/json error",
			statusCode:  http.StatusInternalServerError,
			contentType: "application/json",
			body:        `{"error":"internal"}`,
			wantIsError: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				if tc.omitHeader {
					w.Header()["Content-Type"] = nil
				} else if tc.contentType != "" {
					w.Header().Set("Content-Type", tc.contentType)
				}
				w.WriteHeader(tc.statusCode)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer srv.Close()

			binding := &routing.MCPOpenAPIBinding{
				Operations: []routing.MCPOpenAPIOperation{{
					ToolName:    "fetch",
					Method:      http.MethodGet,
					Path:        "/fetch",
					InputSchema: json.RawMessage(`{"type":"object"}`),
				}},
			}
			peer, err := dialOpenAPI(testOpenAPIPolicy(), srv.URL, nil, TransportOptions{OpenAPI: binding, Timeout: 5 * time.Second})
			if err != nil {
				t.Fatalf("dialOpenAPI failed: %v", err)
			}
			defer peer.Close(context.Background())

			res, err := peer.CallTool(context.Background(), "fetch", json.RawMessage(`{}`))
			if err != nil {
				t.Fatalf("CallTool returned transport error: %v", err)
			}
			if res.IsError != tc.wantIsError {
				t.Errorf("IsError = %v, want %v", res.IsError, tc.wantIsError)
			}
			if len(res.Content) != 1 || res.Content[0].Text != tc.body {
				t.Errorf("Content = %+v, want single text item %q", res.Content, tc.body)
			}
			if tc.wantStructured == "" {
				if res.StructuredContent != nil {
					t.Errorf("StructuredContent = %s, want nil", res.StructuredContent)
				}
			} else if string(res.StructuredContent) != tc.wantStructured {
				t.Errorf("StructuredContent = %q, want %q", string(res.StructuredContent), tc.wantStructured)
			}
		})
	}
}
