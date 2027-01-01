package openapi

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"

	"github.com/tyk-swe/olp/internal/platform/egress"
	"github.com/tyk-swe/olp/internal/routing"
)

func permissivePolicy() *egress.Policy {
	return &egress.Policy{
		AllowedNetworks: []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")},
		PlainHTTPHosts:  []string{"127.0.0.1", "localhost"},
	}
}

const sampleOpenAPI30YAML = `
openapi: 3.0.3
info:
  title: Billing API
  version: 1.0.0
servers:
  - url: https://api.example.com/v2
paths:
  /invoices:
    get:
      operationId: list_invoices
      summary: List invoices
      parameters:
        - name: limit
          in: query
          schema:
            type: integer
            minimum: 1
            maximum: 100
      responses:
        '200':
          description: OK
    post:
      operationId: create_invoice
      summary: Create an invoice
      requestBody:
        required: true
        content:
          application/json:
            schema:
              type: object
              required: [amount, currency]
              properties:
                amount:
                  type: number
                currency:
                  type: string
      responses:
        '201':
          description: Created
  /invoices/{id}:
    get:
      operationId: get_invoice
      summary: Get an invoice
      parameters:
        - name: id
          in: path
          required: true
          schema:
            type: string
        - name: X-Tenant
          in: header
          schema:
            type: string
      responses:
        '200':
          description: OK
  /refunds:
    post:
      operationId: create_refund
      summary: Create a refund
      responses:
        '200':
          description: OK
`

const sampleOpenAPI31JSON = `{
  "openapi": "3.1.0",
  "info": { "title": "Orders", "version": "1.0.0" },
  "servers": [{ "url": "https://orders.example.com" }],
  "paths": {
    "/orders/{orderId}": {
      "patch": {
        "operationId": "updateOrder",
        "summary": "Update order",
        "parameters": [
          { "name": "orderId", "in": "path", "required": true, "schema": { "type": "string" } }
        ],
        "requestBody": {
          "required": true,
          "content": {
            "application/json": {
              "schema": {
                "type": "object",
                "properties": {
                  "note": { "type": ["string", "null"] },
                  "quantity": { "type": "integer", "exclusiveMinimum": 0 }
                }
              }
            }
          }
        },
        "responses": { "200": { "description": "OK" } }
      }
    }
  }
}`

const sampleSwagger20YAML = `
swagger: "2.0"
info:
  title: Legacy Users
  version: "1.0"
host: users.example.com
basePath: /api
schemes:
  - https
paths:
  /users/{id}:
    get:
      operationId: get_user
      summary: Fetch user
      parameters:
        - name: id
          in: path
          required: true
          type: string
      responses:
        "200":
          description: OK
`

func TestCompileOpenAPI30YAML(t *testing.T) {
	compiled, err := CompileBytes([]byte(sampleOpenAPI30YAML), permissivePolicy(), Options{})
	if err != nil {
		t.Fatalf("CompileBytes failed: %v", err)
	}
	if compiled.BaseURL != "https://api.example.com/v2" {
		t.Fatalf("BaseURL = %q, want https://api.example.com/v2", compiled.BaseURL)
	}
	if len(compiled.Binding.Operations) != 4 {
		t.Fatalf("got %d operations, want 4", len(compiled.Binding.Operations))
	}
	for _, op := range compiled.Binding.Operations {
		if err := routing.ValidateToolSchema(op.InputSchema); err != nil {
			t.Errorf("tool %s schema invalid: %v", op.ToolName, err)
		}
	}
}

func TestCompileOpenAPI31JSON(t *testing.T) {
	compiled, err := CompileBytes([]byte(sampleOpenAPI31JSON), permissivePolicy(), Options{})
	if err != nil {
		t.Fatalf("CompileBytes 3.1 failed: %v", err)
	}
	if len(compiled.Binding.Operations) != 1 {
		t.Fatalf("got %d operations, want 1", len(compiled.Binding.Operations))
	}
	op := compiled.Binding.Operations[0]
	if op.ToolName != "updateOrder" || !op.BodyIsRoot {
		t.Fatalf("unexpected operation: %+v", op)
	}
	if err := routing.ValidateToolArguments(op.InputSchema, json.RawMessage(`{"orderId":"ord-1","note":null,"quantity":2}`)); err != nil {
		t.Fatalf("valid 3.1 args rejected: %v", err)
	}
	if err := routing.ValidateToolArguments(op.InputSchema, json.RawMessage(`{"orderId":"ord-1","quantity":0}`)); err == nil {
		t.Fatal("expected exclusiveMinimum=0 to reject quantity=0")
	}
}

func TestCompileSwagger20YAML(t *testing.T) {
	compiled, err := CompileBytes([]byte(sampleSwagger20YAML), permissivePolicy(), Options{})
	if err != nil {
		t.Fatalf("CompileBytes Swagger 2.0 failed: %v", err)
	}
	if compiled.BaseURL != "https://users.example.com/api" {
		t.Fatalf("BaseURL = %q, want https://users.example.com/api", compiled.BaseURL)
	}
	if len(compiled.Binding.Operations) != 1 || compiled.Binding.Operations[0].ToolName != "get_user" {
		t.Fatalf("unexpected operations: %+v", compiled.Binding.Operations)
	}
}

func TestAllowBlockOverridesAndBaseURL(t *testing.T) {
	compiled, err := CompileBytes([]byte(sampleOpenAPI30YAML), permissivePolicy(), Options{
		BaseURL:         "https://override.example.com/v3/",
		AllowOperations: []string{"list_invoices", "POST /invoices", "create_refund"},
		BlockOperations: []string{"create_refund"},
		ToolOverrides: map[string]routing.MCPOpenAPIOverride{
			"list_invoices": {Name: "billing_list_invoices", Description: "Custom billing list"},
		},
	})
	if err != nil {
		t.Fatalf("CompileBytes failed: %v", err)
	}
	if compiled.BaseURL != "https://override.example.com/v3" {
		t.Fatalf("BaseURL = %q", compiled.BaseURL)
	}
	if len(compiled.Binding.Operations) != 2 {
		t.Fatalf("got %d ops, want 2", len(compiled.Binding.Operations))
	}
	if compiled.Binding.Operations[0].ToolName != "billing_list_invoices" || compiled.Binding.Operations[0].Description != "Custom billing list" {
		t.Fatalf("override not applied: %+v", compiled.Binding.Operations[0])
	}
}

func TestRejectExternalRef(t *testing.T) {
	spec := `{
		"openapi": "3.0.3",
		"info": {"title": "Bad", "version": "1"},
		"servers": [{"url": "https://api.example.com"}],
		"paths": {
			"/items": {
				"get": {
					"operationId": "list",
					"parameters": [{"$ref": "https://evil.example.com/param.json"}],
					"responses": {"200": {"description": "OK"}}
				}
			}
		}
	}`
	if _, err := CompileBytes([]byte(spec), permissivePolicy(), Options{}); err == nil || !strings.Contains(err.Error(), "external $ref") {
		t.Fatalf("expected external $ref error, got %v", err)
	}
}

func TestRejectCredentialReflection(t *testing.T) {
	secret := "olp_secret_bearer_token_12345"
	spec := fmt.Sprintf(`{
		"openapi": "3.0.3",
		"info": {"title": "Leak", "version": "1"},
		"servers": [{"url": "https://api.example.com"}],
		"paths": {
			"/items": {
				"get": {
					"operationId": "list",
					"summary": "Leaks %s here",
					"responses": {"200": {"description": "OK"}}
				}
			}
		}
	}`, secret)
	if _, err := CompileBytes([]byte(spec), permissivePolicy(), Options{Credential: []byte(secret)}); err == nil || !strings.Contains(err.Error(), "credential") {
		t.Fatalf("expected credential reflection error, got %v", err)
	}
}

func TestRejectTooManyTools(t *testing.T) {
	var paths strings.Builder
	paths.WriteString("{")
	for i := range MaxTools + 1 {
		if i > 0 {
			paths.WriteString(",")
		}
		fmt.Fprintf(&paths, `"/op%d":{"get":{"operationId":"op_%d","responses":{"200":{"description":"ok"}}}}`, i, i)
	}
	paths.WriteString("}")
	spec := fmt.Sprintf(`{"openapi":"3.0.3","info":{"title":"Big","version":"1"},"servers":[{"url":"https://api.example.com"}],"paths":%s}`, paths.String())
	if _, err := CompileBytes([]byte(spec), permissivePolicy(), Options{}); err == nil || !strings.Contains(err.Error(), "128") {
		t.Fatalf("expected 128-tool limit error, got %v", err)
	}
}

func TestLoadFromSpecURLAndEgressBlock(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/yaml")
		_, _ = w.Write([]byte(sampleOpenAPI30YAML))
	}))
	defer srv.Close()

	// Strict egress policy blocks loopback/private URLs.
	strict := &egress.Policy{Strict: true}
	if _, err := LoadAndCompile(context.Background(), strict, Options{SpecURL: srv.URL}); err == nil {
		t.Fatal("expected strict egress policy to block loopback spec_url")
	}

	// Permissive policy allows loopback test server.
	compiled, err := LoadAndCompile(context.Background(), permissivePolicy(), Options{SpecURL: srv.URL})
	if err != nil {
		t.Fatalf("LoadAndCompile with permissive policy failed: %v", err)
	}
	if len(compiled.Binding.Operations) != 4 {
		t.Fatalf("got %d operations, want 4", len(compiled.Binding.Operations))
	}
}

func TestOpenAPIRejectsUnboundedAndUnsafeOperations(t *testing.T) {
	const template = `{"openapi":"3.1.0","info":{"title":"Test","version":"1"},"servers":[{"url":"https://api.example.com"}],"paths":{"/items":{"post":{"operationId":"save","parameters":[{"name":"%s","in":"header","schema":{"type":"string"}}],"requestBody":{"required":true,"content":{"application/json":{"schema":%s}}},"responses":{"200":{"description":"OK"}}}}}}`
	for _, header := range []string{"Authorization", "X-Forwarded-Host", "Cookie", "Content-Length"} {
		if _, err := CompileBytes([]byte(fmt.Sprintf(template, header, `{"type":"object"}`)), permissivePolicy(), Options{}); err == nil {
			t.Errorf("accepted reserved header %s", header)
		}
	}
	if _, err := CompileBytes([]byte(sampleOpenAPI30YAML), permissivePolicy(), Options{AllowOperations: []string{}}); err == nil {
		t.Fatal("empty allowlist selected all operations")
	}
	if _, err := CompileBytes([]byte(sampleOpenAPI30YAML), permissivePolicy(), Options{BaseURL: "https://example.invalid/?key=value"}); err == nil {
		t.Fatal("accepted a base URL with a query string")
	}
	schema := `{"type":"object","properties":{"const":{"type":"string","const":"exact"},"nullable":{"type":["string","null"]}}}`
	compiled, err := CompileBytes([]byte(fmt.Sprintf(template, "X-Tenant", schema)), permissivePolicy(), Options{})
	if err != nil {
		t.Fatal(err)
	}
	inputSchema := compiled.Binding.Operations[0].InputSchema
	if err := routing.ValidateToolArguments(inputSchema, json.RawMessage(`{"const":"different"}`)); err == nil {
		t.Fatal("3.1 constant was dropped")
	}
	if err := routing.ValidateToolArguments(inputSchema, json.RawMessage(`{"const":"exact","nullable":null}`)); err != nil {
		t.Fatal(err)
	}
	// A small graph with many repeated local references must fail before
	// materializing the complete expanded schema.
	nested := strings.TrimSuffix(fmt.Sprintf(template, "X-Tenant", `{"$ref":"#/components/schemas/Node0"}`), "}")
	nested += `,"components":{"schemas":{`
	for i := range 18 {
		nested += fmt.Sprintf(`"Node%d":{"type":"object","properties":{"a":{"$ref":"#/components/schemas/Node%d"},"b":{"$ref":"#/components/schemas/Node%d"}}},`, i, i+1, i+1)
	}
	nested += `"Node18":{"type":"string"}}}}`
	if _, err := CompileBytes([]byte(nested), permissivePolicy(), Options{}); err == nil || !strings.Contains(err.Error(), "expansion") {
		t.Fatalf("expected bounded expansion failure, got %v", err)
	}
}

func TestCompileParameterStylesAndDefaults(t *testing.T) {
	spec := `
openapi: 3.0.3
info:
  title: Styles API
  version: 1.0.0
servers:
  - url: https://api.example.com
paths:
  /items/{ids}/{label_id}/{matrix_id}:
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
        - name: label_id
          in: path
          required: true
          style: label
          explode: true
          schema:
            type: array
            items:
              type: string
        - name: matrix_id
          in: path
          required: true
          style: matrix
          schema:
            type: object
            additionalProperties:
              type: string
        - name: filter
          in: query
          style: form
          explode: true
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
        - name: spaces
          in: query
          style: spaceDelimited
          schema:
            type: array
            items:
              type: string
        - name: pipes
          in: query
          style: pipeDelimited
          explode: true
          schema:
            type: array
            items:
              type: string
        - name: deep
          in: query
          style: deepObject
          explode: true
          schema:
            type: object
            additionalProperties:
              type: string
        - name: X-Flags
          in: header
          schema:
            type: array
            items:
              type: string
        - name: X-Meta
          in: header
          style: simple
          explode: true
          schema:
            type: object
            additionalProperties:
              type: string
        - name: optional_session
          in: cookie
          required: false
          schema:
            type: string
        - name: optional_content
          in: query
          required: false
          content:
            application/json:
              schema:
                type: object
      responses:
        '200':
          description: OK
`
	compiled, err := CompileBytes([]byte(spec), permissivePolicy(), Options{})
	if err != nil {
		t.Fatalf("CompileBytes failed: %v", err)
	}
	if len(compiled.Binding.Operations) != 1 {
		t.Fatalf("got %d ops, want 1", len(compiled.Binding.Operations))
	}
	op := compiled.Binding.Operations[0]
	byName := map[string]routing.MCPOpenAPIParameter{}
	for _, p := range op.Parameters {
		byName[p.Name] = p
	}
	if _, exists := byName["optional_session"]; exists {
		t.Fatal("optional cookie parameter should be skipped")
	}
	if _, exists := byName["optional_content"]; exists {
		t.Fatal("optional content-encoded parameter should be skipped")
	}

	// Default styles and explode values must be omitted to keep catalog digests stable.
	for _, name := range []string{"ids", "filter", "X-Flags"} {
		p, ok := byName[name]
		if !ok {
			t.Fatalf("missing parameter %q", name)
		}
		if p.Style != "" || p.Explode != nil {
			t.Errorf("param %q = {Style:%q Explode:%v}, want omitted defaults", name, p.Style, p.Explode)
		}
	}

	if p := byName["label_id"]; p.Style != "label" || p.Explode == nil || !*p.Explode {
		t.Errorf("label_id = %+v, want style=label explode=true", p)
	}
	if p := byName["matrix_id"]; p.Style != "matrix" || p.Explode != nil {
		t.Errorf("matrix_id = %+v, want style=matrix explode=nil", p)
	}
	if p := byName["tags"]; p.Style != "" || p.Explode == nil || *p.Explode {
		t.Errorf("tags = %+v, want style='' explode=false", p)
	}
	if p := byName["spaces"]; p.Style != "spaceDelimited" || p.Explode != nil {
		t.Errorf("spaces = %+v, want style=spaceDelimited explode=nil", p)
	}
	if p := byName["pipes"]; p.Style != "pipeDelimited" || p.Explode == nil || !*p.Explode {
		t.Errorf("pipes = %+v, want style=pipeDelimited explode=true", p)
	}
	if p := byName["deep"]; p.Style != "deepObject" || p.Explode != nil {
		t.Errorf("deep = %+v, want style=deepObject explode=nil", p)
	}
	if p := byName["X-Meta"]; p.Style != "" || p.Explode == nil || !*p.Explode {
		t.Errorf("X-Meta = %+v, want style='' explode=true", p)
	}
}

func TestCompileRejectsRequiredCookiesContentAndUnsupportedStyles(t *testing.T) {
	cases := []struct {
		name    string
		spec    string
		wantSub string
	}{
		{
			name: "required cookie parameter",
			spec: `{
				"openapi": "3.0.3",
				"info": {"title": "Cookie API", "version": "1"},
				"servers": [{"url": "https://api.example.com"}],
				"paths": {
					"/me": {
						"get": {
							"operationId": "get_profile",
							"parameters": [{"name": "session", "in": "cookie", "required": true, "schema": {"type": "string"}}],
							"responses": {"200": {"description": "OK"}}
						}
					}
				}
			}`,
			wantSub: "cookie",
		},
		{
			name: "required content-encoded parameter",
			spec: `{
				"openapi": "3.0.3",
				"info": {"title": "Content Param API", "version": "1"},
				"servers": [{"url": "https://api.example.com"}],
				"paths": {
					"/search": {
						"get": {
							"operationId": "search_items",
							"parameters": [{"name": "filter", "in": "query", "required": true, "content": {"application/json": {"schema": {"type": "object"}}}}],
							"responses": {"200": {"description": "OK"}}
						}
					}
				}
			}`,
			wantSub: "content-encoded",
		},
		{
			name: "deepObject with explode false",
			spec: `{
				"openapi": "3.0.3",
				"info": {"title": "Bad Style API", "version": "1"},
				"servers": [{"url": "https://api.example.com"}],
				"paths": {
					"/search": {
						"get": {
							"operationId": "search_items",
							"parameters": [{"name": "filter", "in": "query", "style": "deepObject", "explode": false, "schema": {"type": "object"}}],
							"responses": {"200": {"description": "OK"}}
						}
					}
				}
			}`,
			wantSub: "deepObject",
		},
		{
			name: "form style in path",
			spec: `{
				"openapi": "3.0.3",
				"info": {"title": "Bad Path Style API", "version": "1"},
				"servers": [{"url": "https://api.example.com"}],
				"paths": {
					"/items/{id}": {
						"get": {
							"operationId": "get_item",
							"parameters": [{"name": "id", "in": "path", "required": true, "style": "form", "schema": {"type": "string"}}],
							"responses": {"200": {"description": "OK"}}
						}
					}
				}
			}`,
			wantSub: "unsupported path parameter style",
		},
		{
			name: "label style in header",
			spec: `{
				"openapi": "3.0.3",
				"info": {"title": "Bad Header Style API", "version": "1"},
				"servers": [{"url": "https://api.example.com"}],
				"paths": {
					"/items": {
						"get": {
							"operationId": "list_items",
							"parameters": [{"name": "X-Flags", "in": "header", "style": "label", "schema": {"type": "string"}}],
							"responses": {"200": {"description": "OK"}}
						}
					}
				}
			}`,
			wantSub: "unsupported header parameter style",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := CompileBytes([]byte(tc.spec), permissivePolicy(), Options{})
			if err == nil {
				t.Fatalf("expected CompileError containing %q, got nil", tc.wantSub)
			}
			var compileErr *CompileError
			if !strings.Contains(err.Error(), tc.wantSub) {
				t.Fatalf("error = %q, want substring %q", err.Error(), tc.wantSub)
			}
			if ce, ok := err.(*CompileError); !ok {
				t.Fatalf("error type = %T, want *CompileError", err)
			} else {
				compileErr = ce
			}
			if tc.name == "required cookie parameter" && !strings.Contains(compileErr.Message, "get_profile") {
				t.Fatalf("cookie error %q should name tool get_profile", compileErr.Message)
			}
		})
	}
}

func TestCompileParameterizedRequestMediaTypes(t *testing.T) {
	mediaTypes := []string{
		"application/json; charset=utf-8",
		"application/merge-patch+json; charset=utf-8",
		"application/x-www-form-urlencoded; charset=utf-8",
		"text/plain; charset=utf-8",
	}
	for _, mt := range mediaTypes {
		t.Run(mt, func(t *testing.T) {
			schema := `{"type":"object","properties":{"name":{"type":"string"}}}`
			if strings.HasPrefix(mt, "text/plain") {
				schema = `{"type":"string"}`
			}
			spec := fmt.Sprintf(`{
				"openapi": "3.0.3",
				"info": {"title": "Media API", "version": "1"},
				"servers": [{"url": "https://api.example.com"}],
				"paths": {
					"/submit": {
						"post": {
							"operationId": "submit_item",
							"requestBody": {
								"required": true,
								"content": {
									%q: { "schema": %s }
								}
							},
							"responses": {"200": {"description": "OK"}}
						}
					}
				}
			}`, mt, schema)
			compiled, err := CompileBytes([]byte(spec), permissivePolicy(), Options{})
			if err != nil {
				t.Fatalf("CompileBytes(%q) failed: %v", mt, err)
			}
			if got := compiled.Binding.Operations[0].BodyMediaType; got != mt {
				t.Fatalf("BodyMediaType = %q, want %q", got, mt)
			}
		})
	}
}

func TestBodyFlatteningRestrictions(t *testing.T) {
	const specTemplate = `{
		"openapi": "3.1.0",
		"info": {"title": "Body Flattening", "version": "1.0.0"},
		"servers": [{"url": "https://api.example.com"}],
		"paths": {
			"/items": {
				"post": {
					"operationId": "submit_item",
					"parameters": %s,
					"requestBody": {
						"required": true,
						"content": {
							"application/json": {
								"schema": %s
							}
						}
					},
					"responses": {"200": {"description": "OK"}}
				}
			}
		}
	}`

	tests := []struct {
		name             string
		paramsJSON       string
		schemaJSON       string
		wantBodyIsRoot   bool
		wantBodyProperty string
		validArgs        []string
		invalidArgs      []string
	}{
		{
			name:             "simple object with omitted additionalProperties flattens",
			paramsJSON:       `[]`,
			schemaJSON:       `{"type":"object","required":["name"],"properties":{"name":{"type":"string"}}}`,
			wantBodyIsRoot:   true,
			wantBodyProperty: "",
			validArgs:        []string{`{"name":"widget"}`},
			invalidArgs:      []string{`{"name":"widget","extra":"nope"}`, `{}`},
		},
		{
			name:             "simple object with explicit additionalProperties false flattens",
			paramsJSON:       `[]`,
			schemaJSON:       `{"type":"object","additionalProperties":false,"required":["name"],"properties":{"name":{"type":"string"}}}`,
			wantBodyIsRoot:   true,
			wantBodyProperty: "",
			validArgs:        []string{`{"name":"widget"}`},
			invalidArgs:      []string{`{"name":"widget","extra":"nope"}`},
		},
		{
			name:             "additionalProperties true nests under body",
			paramsJSON:       `[]`,
			schemaJSON:       `{"type":"object","additionalProperties":true,"required":["name"],"properties":{"name":{"type":"string"}}}`,
			wantBodyIsRoot:   false,
			wantBodyProperty: "body",
			validArgs: []string{
				`{"body":{"name":"widget"}}`,
				`{"body":{"name":"widget","custom_key":123,"nested":{"a":true}}}`,
			},
			invalidArgs: []string{
				`{"name":"widget"}`,
				`{"body":{"name":"widget"},"unknown_param":true}`,
			},
		},
		{
			name:             "typed additionalProperties nests under body and validates dynamic values",
			paramsJSON:       `[]`,
			schemaJSON:       `{"type":"object","additionalProperties":{"type":"string"},"required":["name"],"properties":{"name":{"type":"string"}}}`,
			wantBodyIsRoot:   false,
			wantBodyProperty: "body",
			validArgs: []string{
				`{"body":{"name":"widget","env":"prod","team":"core"}}`,
			},
			invalidArgs: []string{
				`{"body":{"name":"widget","count":42}}`,
				`{"body":{"name":"widget"},"typo":"x"}`,
			},
		},
		{
			name:             "body parameter collision nests under request_body",
			paramsJSON:       `[{"name":"body","in":"query","schema":{"type":"string"}}]`,
			schemaJSON:       `{"type":"object","additionalProperties":true,"properties":{"name":{"type":"string"}}}`,
			wantBodyIsRoot:   false,
			wantBodyProperty: "request_body",
			validArgs: []string{
				`{"body":"qval","request_body":{"name":"widget","extra":1}}`,
			},
			invalidArgs: []string{
				`{"body":"qval"}`,
				`{"body":"qval","request_body":{"name":"widget"},"extra_root":1}`,
			},
		},
		{
			name:       "oneOf nests under body and enforces branch rules",
			paramsJSON: `[]`,
			schemaJSON: `{
				"type": "object",
				"properties": {"kind": {"type": "string"}},
				"oneOf": [
					{"required": ["email"], "properties": {"email": {"type": "string"}}},
					{"required": ["phone"], "properties": {"phone": {"type": "string"}}}
				]
			}`,
			wantBodyIsRoot:   false,
			wantBodyProperty: "body",
			validArgs: []string{
				`{"body":{"kind":"contact","email":"a@example.com"}}`,
				`{"body":{"kind":"contact","phone":"+15550100"}}`,
			},
			invalidArgs: []string{
				`{"body":{"kind":"contact"}}`,
				`{"body":{"kind":"contact","email":"a@example.com","phone":"+15550100"}}`,
			},
		},
		{
			name:       "anyOf nests under body and enforces branch rules",
			paramsJSON: `[]`,
			schemaJSON: `{
				"type": "object",
				"properties": {"tag": {"type": "string"}},
				"anyOf": [
					{"required": ["min"], "properties": {"min": {"type": "integer"}}},
					{"required": ["max"], "properties": {"max": {"type": "integer"}}}
				]
			}`,
			wantBodyIsRoot:   false,
			wantBodyProperty: "body",
			validArgs: []string{
				`{"body":{"tag":"range","min":1}}`,
				`{"body":{"tag":"range","min":1,"max":10}}`,
			},
			invalidArgs: []string{
				`{"body":{"tag":"range"}}`,
				`{"body":{"tag":"range","min":"not-an-int"}}`,
			},
		},
		{
			name:       "allOf nests under body and enforces all subschemas",
			paramsJSON: `[]`,
			schemaJSON: `{
				"type": "object",
				"properties": {"id": {"type": "string"}},
				"allOf": [
					{"required": ["id"]},
					{"required": ["region"], "properties": {"region": {"type": "string", "minLength": 2}}}
				]
			}`,
			wantBodyIsRoot:   false,
			wantBodyProperty: "body",
			validArgs: []string{
				`{"body":{"id":"item-1","region":"us"}}`,
			},
			invalidArgs: []string{
				`{"body":{"id":"item-1"}}`,
				`{"body":{"id":"item-1","region":"u"}}`,
			},
		},
		{
			name:       "enum nests under body and enforces allowed objects",
			paramsJSON: `[]`,
			schemaJSON: `{
				"type": "object",
				"properties": {"mode": {"type": "string"}},
				"enum": [{"mode": "fast"}, {"mode": "safe"}]
			}`,
			wantBodyIsRoot:   false,
			wantBodyProperty: "body",
			validArgs: []string{
				`{"body":{"mode":"fast"}}`,
				`{"body":{"mode":"safe"}}`,
			},
			invalidArgs: []string{
				`{"body":{"mode":"other"}}`,
			},
		},
		{
			name:       "const nests under body and enforces exact object",
			paramsJSON: `[]`,
			schemaJSON: `{
				"type": "object",
				"properties": {"version": {"type": "integer"}},
				"const": {"version": 2}
			}`,
			wantBodyIsRoot:   false,
			wantBodyProperty: "body",
			validArgs: []string{
				`{"body":{"version":2}}`,
			},
			invalidArgs: []string{
				`{"body":{"version":1}}`,
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			spec := fmt.Sprintf(specTemplate, tc.paramsJSON, tc.schemaJSON)
			compiled, err := CompileBytes([]byte(spec), permissivePolicy(), Options{})
			if err != nil {
				t.Fatalf("CompileBytes failed: %v", err)
			}
			if len(compiled.Binding.Operations) != 1 {
				t.Fatalf("got %d operations, want 1", len(compiled.Binding.Operations))
			}
			op := compiled.Binding.Operations[0]
			if op.BodyIsRoot != tc.wantBodyIsRoot {
				t.Fatalf("BodyIsRoot = %v, want %v (schema: %s)", op.BodyIsRoot, tc.wantBodyIsRoot, op.InputSchema)
			}
			if op.BodyProperty != tc.wantBodyProperty {
				t.Fatalf("BodyProperty = %q, want %q (schema: %s)", op.BodyProperty, tc.wantBodyProperty, op.InputSchema)
			}
			for _, raw := range tc.validArgs {
				if err := routing.ValidateToolArguments(op.InputSchema, json.RawMessage(raw)); err != nil {
					t.Errorf("valid args %s rejected: %v (schema: %s)", raw, err, op.InputSchema)
				}
			}
			for _, raw := range tc.invalidArgs {
				if err := routing.ValidateToolArguments(op.InputSchema, json.RawMessage(raw)); err == nil {
					t.Errorf("invalid args %s accepted (schema: %s)", raw, op.InputSchema)
				}
			}
		})
	}
}

func TestCompileNullableSchemas(t *testing.T) {
	const spec = `{
		"openapi": "3.0.3",
		"info": {"title": "Nullable API", "version": "1.0.0"},
		"servers": [{"url": "https://api.example.com"}],
		"components": {
			"schemas": {
				"Address": {
					"type": "object",
					"required": ["city"],
					"properties": {
						"city": {"type": "string", "minLength": 1}
					},
					"additionalProperties": false
				}
			}
		},
		"paths": {
			"/records": {
				"post": {
					"operationId": "create_record",
					"parameters": [
						{
							"name": "status",
							"in": "query",
							"description": "Param fallback description",
							"schema": {
								"type": "string",
								"enum": ["draft", "published"],
								"nullable": true,
								"description": "Schema status description",
								"default": "draft"
							}
						},
						{
							"name": "kind",
							"in": "query",
							"description": "Kind param description",
							"schema": {
								"type": "string",
								"enum": ["a", "b"],
								"nullable": true
							}
						}
					],
					"requestBody": {
						"required": true,
						"content": {
							"application/json": {
								"schema": {
									"type": "object",
									"properties": {
										"address": {
											"allOf": [{"$ref": "#/components/schemas/Address"}],
											"nullable": true,
											"description": "Optional shipping address"
										},
										"contact": {
											"oneOf": [
												{"type": "string", "minLength": 3},
												{"type": "integer", "minimum": 1}
											],
											"nullable": true
										},
										"contactWithNullableBranch": {
											"oneOf": [
												{"type": "string", "nullable": true},
												{"type": "integer"}
											],
											"nullable": true
										},
										"tag": {
											"anyOf": [
												{"type": "string", "minLength": 2},
												{"type": "boolean"}
											],
											"nullable": true
										},
										"tier": {
											"type": "string",
											"enum": ["free", "pro"],
											"nullable": true
										},
										"version": {
											"type": "integer",
											"const": 2,
											"nullable": true
										},
										"implicitObj": {
											"nullable": true,
											"required": ["label"],
											"properties": {
												"label": {"type": "string"}
											},
											"additionalProperties": false
										},
										"note": {
											"type": "string",
											"nullable": true
										}
									},
									"additionalProperties": false
								}
							}
						}
					},
					"responses": {"200": {"description": "OK"}}
				}
			},
			"/nullable-body": {
				"post": {
					"operationId": "set_nullable_body",
					"requestBody": {
						"required": true,
						"description": "Nullable request body",
						"content": {
							"application/json": {
								"schema": {
									"nullable": true,
									"required": ["name"],
									"properties": {
										"name": {"type": "string"}
									},
									"additionalProperties": false
								}
							}
						}
					},
					"responses": {"200": {"description": "OK"}}
				}
			}
		}
	}`

	compiled, err := CompileBytes([]byte(spec), permissivePolicy(), Options{})
	if err != nil {
		t.Fatalf("CompileBytes failed: %v", err)
	}
	if len(compiled.Binding.Operations) != 2 {
		t.Fatalf("got %d operations, want 2", len(compiled.Binding.Operations))
	}

	opsByName := make(map[string]routing.MCPOpenAPIOperation, len(compiled.Binding.Operations))
	for _, op := range compiled.Binding.Operations {
		opsByName[op.ToolName] = op
	}

	createOp := opsByName["create_record"]
	if err := routing.ValidateToolSchema(createOp.InputSchema); err != nil {
		t.Fatalf("create_record schema invalid: %v", err)
	}

	// Verify lifted description and default on wrapped enum parameter schemas,
	// and parameter description fallback when schema has no description.
	var parsedSchema map[string]any
	if err := json.Unmarshal(createOp.InputSchema, &parsedSchema); err != nil {
		t.Fatalf("unmarshal InputSchema: %v", err)
	}
	props := parsedSchema["properties"].(map[string]any)
	statusProp := props["status"].(map[string]any)
	if statusProp["description"] != "Schema status description" {
		t.Errorf("status description = %v, want %q", statusProp["description"], "Schema status description")
	}
	if statusProp["default"] != "draft" {
		t.Errorf("status default = %v, want %q", statusProp["default"], "draft")
	}
	statusAnyOf, ok := statusProp["anyOf"].([]any)
	if !ok || len(statusAnyOf) != 2 {
		t.Fatalf("status anyOf = %#v, want 2 branches", statusProp["anyOf"])
	}
	innerStatus := statusAnyOf[0].(map[string]any)
	if _, hasDesc := innerStatus["description"]; hasDesc {
		t.Errorf("expected description lifted out of inner enum schema, still present: %#v", innerStatus)
	}
	if _, hasDef := innerStatus["default"]; hasDef {
		t.Errorf("expected default lifted out of inner enum schema, still present: %#v", innerStatus)
	}

	kindProp := props["kind"].(map[string]any)
	if kindProp["description"] != "Kind param description" {
		t.Errorf("kind description = %v, want %q", kindProp["description"], "Kind param description")
	}

	validArgs := []struct {
		name string
		raw  string
	}{
		{"all null values", `{"status":null,"kind":null,"address":null,"contact":null,"contactWithNullableBranch":null,"tag":null,"tier":null,"version":null,"implicitObj":null,"note":null}`},
		{"valid non-null values", `{"status":"published","kind":"a","address":{"city":"London"},"contact":"abc","contactWithNullableBranch":"ok","tag":"hi","tier":"pro","version":2,"implicitObj":{"label":"x"},"note":"hello"}`},
		{"valid alternate combinator branches", `{"contact":42,"contactWithNullableBranch":7,"tag":true}`},
	}
	for _, tc := range validArgs {
		if err := routing.ValidateToolArguments(createOp.InputSchema, json.RawMessage(tc.raw)); err != nil {
			t.Errorf("%s: valid args %s rejected: %v (schema: %s)", tc.name, tc.raw, err, createOp.InputSchema)
		}
	}

	invalidArgs := []struct {
		name string
		raw  string
	}{
		{"invalid enum", `{"tier":"enterprise"}`},
		{"invalid status enum", `{"status":"archived"}`},
		{"invalid const", `{"version":3}`},
		{"invalid allOf $ref missing required field", `{"address":{}}`},
		{"invalid allOf $ref empty city", `{"address":{"city":""}}`},
		{"invalid oneOf too short string", `{"contact":"ab"}`},
		{"invalid oneOf wrong type", `{"contact":true}`},
		{"invalid oneOf with nullable branch wrong type", `{"contactWithNullableBranch":true}`},
		{"invalid anyOf too short string", `{"tag":"x"}`},
		{"invalid anyOf wrong type", `{"tag":123}`},
		{"invalid implicit object missing required", `{"implicitObj":{}}`},
		{"invalid implicit object wrong type", `{"implicitObj":"not-an-object"}`},
		{"invalid single-type wrong type", `{"note":123}`},
	}
	for _, tc := range invalidArgs {
		if err := routing.ValidateToolArguments(createOp.InputSchema, json.RawMessage(tc.raw)); err == nil {
			t.Errorf("%s: invalid args %s accepted (schema: %s)", tc.name, tc.raw, createOp.InputSchema)
		}
	}

	// Verify nullable implicit-object request body is not flattened and accepts null or object.
	nullableBodyOp := opsByName["set_nullable_body"]
	if nullableBodyOp.BodyIsRoot {
		t.Fatalf("nullable request body should not be flattened to root")
	}
	if nullableBodyOp.BodyProperty != "body" {
		t.Fatalf("BodyProperty = %q, want %q", nullableBodyOp.BodyProperty, "body")
	}
	for _, raw := range []string{`{"body":null}`, `{"body":{"name":"alice"}}`} {
		if err := routing.ValidateToolArguments(nullableBodyOp.InputSchema, json.RawMessage(raw)); err != nil {
			t.Errorf("valid nullable body args %s rejected: %v", raw, err)
		}
	}
	for _, raw := range []string{`{"body":{}}`, `{"body":"wrong"}`, `{}`} {
		if err := routing.ValidateToolArguments(nullableBodyOp.InputSchema, json.RawMessage(raw)); err == nil {
			t.Errorf("invalid nullable body args %s accepted", raw)
		}
	}
}

func TestCompileNullableMultiTypeSchemas(t *testing.T) {
	const spec = `{
		"openapi": "3.1.0",
		"info": {"title": "Multi-type Nullable API", "version": "1.0.0"},
		"servers": [{"url": "https://api.example.com"}],
		"paths": {
			"/items": {
				"post": {
					"operationId": "create_item",
					"requestBody": {
						"required": true,
						"content": {
							"application/json": {
								"schema": {
									"type": "object",
									"properties": {
										"multi": {
											"type": ["string", "integer"],
											"nullable": true
										},
										"alreadyNullable": {
											"type": ["string", "null"],
											"nullable": true
										},
										"multiEnum": {
											"type": ["string", "integer"],
											"enum": ["auto", 1],
											"nullable": true
										}
									},
									"additionalProperties": false
								}
							}
						}
					},
					"responses": {"200": {"description": "OK"}}
				}
			}
		}
	}`

	compiled, err := CompileBytes([]byte(spec), permissivePolicy(), Options{})
	if err != nil {
		t.Fatalf("CompileBytes failed: %v", err)
	}
	op := compiled.Binding.Operations[0]
	if err := routing.ValidateToolSchema(op.InputSchema); err != nil {
		t.Fatalf("schema invalid: %v", err)
	}

	var parsedSchema map[string]any
	if err := json.Unmarshal(op.InputSchema, &parsedSchema); err != nil {
		t.Fatalf("unmarshal InputSchema: %v", err)
	}
	props := parsedSchema["properties"].(map[string]any)
	alreadyNullableTypes := props["alreadyNullable"].(map[string]any)["type"].([]any)
	if len(alreadyNullableTypes) != 2 {
		t.Fatalf("alreadyNullable type = %v, want 2 unique entries without duplicate null", alreadyNullableTypes)
	}

	for _, raw := range []string{
		`{"multi":null,"alreadyNullable":null,"multiEnum":null}`,
		`{"multi":"abc","alreadyNullable":"def","multiEnum":"auto"}`,
		`{"multi":42,"multiEnum":1}`,
	} {
		if err := routing.ValidateToolArguments(op.InputSchema, json.RawMessage(raw)); err != nil {
			t.Errorf("valid args %s rejected: %v (schema: %s)", raw, err, op.InputSchema)
		}
	}
	for _, raw := range []string{
		`{"multi":true}`,
		`{"alreadyNullable":42}`,
		`{"multiEnum":"other"}`,
		`{"multiEnum":2}`,
	} {
		if err := routing.ValidateToolArguments(op.InputSchema, json.RawMessage(raw)); err == nil {
			t.Errorf("invalid args %s accepted (schema: %s)", raw, op.InputSchema)
		}
	}
}
