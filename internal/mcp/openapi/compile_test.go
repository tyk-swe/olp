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
