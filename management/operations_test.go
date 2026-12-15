package management

import (
	"encoding/json"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

func TestOperationsAndLookupDeriveFromDocument(t *testing.T) {
	t.Parallel()
	expected := deriveRegistry(Document).operations
	got := Operations()
	if !reflect.DeepEqual(got, expected) {
		t.Fatalf("Operations() differed from freshly derived registry")
	}
	if len(got) == 0 {
		t.Fatal("expected at least one operation in registry")
	}

	first := got[0]
	lookedUp, ok := Lookup(first.Name)
	if !ok {
		t.Fatalf("Lookup(%q) returned ok=false", first.Name)
	}
	if !reflect.DeepEqual(lookedUp, first) {
		t.Fatalf("Lookup(%q) = %+v, want %+v", first.Name, lookedUp, first)
	}
	got[0].Name = "mutated"
	lookedUp.Name = "mutated"
	if after, ok := Lookup(first.Name); !ok || after.Name != first.Name {
		t.Fatalf("exported Lookup(%q) affected by caller mutation: %+v", first.Name, after)
	}
	if _, ok := Lookup("nonexistent_operation_id"); ok {
		t.Fatal("Lookup of unknown operation returned ok=true")
	}
}

func TestCachedRegistryClonesMutableFields(t *testing.T) {
	t.Parallel()
	sample := []byte(`{
		"paths": {
			"/api/v1/sample/{id}": {
				"post": {
					"operationId": "sample_op",
					"tags": ["sample"],
					"summary": "sample",
					"security": [{"managementToken": ["scope:a", "scope:b"]}],
					"parameters": [{"name": "id", "in": "path", "required": true, "schema": {"type": "string"}}],
					"requestBody": {"required": true, "content": {"application/json": {"schema": {"type": "object"}}}},
					"responses": {"200": {"description": "ok", "headers": {"ETag": {"schema": {"type": "string"}}}}}
				}
			}
		}
	}`)
	reg := operationRegistry{
		parse: func() parsedRegistry {
			return deriveRegistry(sample)
		},
	}

	all := reg.operations()
	origSchema := string(all[0].InputSchema)
	all[0].Name = "mutated"
	all[0].Scopes[0][0] = "mutated"
	all[0].Parameters[0].Name = "mutated"
	all[0].InputSchema[0] = '['
	all[0].ResponseHeaders["ETag"] = "mutated"
	all[0].ResponseHeaders["Injected"] = "bad"

	lookedUp, ok := reg.lookup("sample_op")
	if !ok {
		t.Fatal("lookup after Operations mutation returned ok=false")
	}
	if lookedUp.Name != "sample_op" || lookedUp.Scopes[0][0] != "scope:a" ||
		lookedUp.Parameters[0].Name != "id" || string(lookedUp.InputSchema) != origSchema ||
		lookedUp.ResponseHeaders["ETag"] != "etag" || lookedUp.ResponseHeaders["Injected"] != "" {
		t.Fatalf("Operations mutation leaked into cached registry: %+v", lookedUp)
	}

	lookedUp.Scopes[0][0] = "mutated-again"
	lookedUp.Parameters[0].Name = "mutated-again"
	lookedUp.InputSchema[0] = '['
	lookedUp.ResponseHeaders["ETag"] = "mutated-again"

	again, ok := reg.lookup("sample_op")
	if !ok {
		t.Fatal("second lookup returned ok=false")
	}
	if again.Scopes[0][0] != "scope:a" || again.Parameters[0].Name != "id" ||
		string(again.InputSchema) != origSchema || again.ResponseHeaders["ETag"] != "etag" {
		t.Fatalf("Lookup mutation leaked into cached registry: %+v", again)
	}
}

func TestCachedRegistryParsesOnceConcurrently(t *testing.T) {
	t.Parallel()
	var parses atomic.Int64
	reg := operationRegistry{
		parse: func() parsedRegistry {
			parses.Add(1)
			return deriveRegistry(Document)
		},
	}

	const workers = 16
	var wg sync.WaitGroup
	wg.Add(workers)
	for i := range workers {
		go func(i int) {
			defer wg.Done()
			ops := reg.operations()
			if len(ops) == 0 {
				t.Errorf("worker %d saw empty registry", i)
				return
			}
			if _, ok := reg.lookup(ops[i%len(ops)].Name); !ok {
				t.Errorf("worker %d failed lookup", i)
			}
		}(i)
	}
	wg.Wait()

	if got := parses.Load(); got != 1 {
		t.Fatalf("parse count = %d, want 1", got)
	}
}

func TestOperationsDerivesValidInputSchemas(t *testing.T) {
	t.Parallel()
	for _, op := range Operations() {
		var schema map[string]any
		if err := json.Unmarshal(op.InputSchema, &schema); err != nil {
			t.Fatalf("%s: invalid input_schema: %v", op.Name, err)
		}
		if schema["type"] != "object" {
			t.Fatalf("%s: input_schema type = %v, want object", op.Name, schema["type"])
		}
	}
}

func TestOperationSchemaBundle(t *testing.T) {
	t.Parallel()
	const document = `{
 "security":[{"managementToken":["write"]},{"session":[]}],
 "components":{
 "parameters":{"ID":{"name":"id","in":"path","required":true,"schema":{"type":"string"}}},
 "schemas":{
 "Node":{"type":"object","properties":{"next":{"anyOf":[{"$ref":"#/components/schemas/Node"},{"$ref":"#/components/schemas/Leaf"}]}}},
 "Leaf":{"type":"string"}
 }},
 "paths":{
 "/api/v1/mcp":{"post":{"operationId":"recursive"}},
 "/api/v1/private":{"get":{"operationId":"private","security":[{"session":[]}] }},
 "/api/v1/binary":{"get":{"operationId":"binary","responses":{"200":{"content":{"application/octet-stream":{}}}}}},
 "/api/v1/tree/{id}":{
 "parameters":[{"$ref":"#/components/parameters/ID"}],
 "post":{"operationId":"preview","x-olp-read-only":true,
 "parameters":[{"name":"If-Match","in":"header","required":true,"schema":{"type":["string","null"]}}],
 "requestBody":{"required":true,"content":{"application/json":{"schema":{"$ref":"#/components/schemas/Node","description":"root"}}}},
 "responses":{"201":{"headers":{"OLP-Parent-ETag":{},"Set-Cookie":{}},"content":{"application/demo+json":{}}},"400":{"headers":{"OLP-Previous-Parent-ETag":{}}}}
 }}
 }}`
	ops, err := operationsFromDocument([]byte(document))
	if err != nil || len(ops) != 1 {
		t.Fatal(ops, err)
	}
	op := ops[0]
	if op.Name != "preview" || !op.ReadOnly || !op.BodyRequired || !reflect.DeepEqual(op.Scopes, [][]string{{"write"}}) {
		t.Fatal(op)
	}
	type schema struct {
		Ref                  string `json:"$ref"`
		Description, Type    string
		Required             []string
		Properties           map[string]schema
		Defs                 map[string]schema `json:"$defs"`
		AnyOf                []schema
		AdditionalProperties *bool
	}
	var root schema
	if err := json.Unmarshal(op.InputSchema, &root); err != nil {
		t.Fatal(err)
	}
	body := root.Properties["body"]
	choices := root.Defs["Node"].Properties["next"].AnyOf
	if body.Ref != "#/$defs/Node" || body.Description != "root" || len(choices) != 2 ||
		choices[0].Ref != body.Ref || choices[1].Ref != "#/$defs/Leaf" || root.Defs["Leaf"].Type != "string" {
		t.Fatal(string(op.InputSchema))
	}
	slices.Sort(root.Required)
	if !slices.Equal(root.Required, []string{"body", "if_match", "path"}) || root.AdditionalProperties == nil ||
		*root.AdditionalProperties || !slices.Equal(root.Properties["path"].Required, []string{"id"}) {
		t.Fatal(string(op.InputSchema))
	}
	headers := http.Header{"Set-Cookie": {"secret"}, "Olp-Parent-Etag": {"current"}, "Olp-Previous-Parent-Etag": {"previous"}}
	if got := op.ResponseMetadata(headers); !reflect.DeepEqual(got, map[string]string{"parent_etag": "current"}) {
		t.Fatal(got)
	}
	for _, change := range [][2]string{
		{"#/components/schemas/Leaf", "#/components/schemas/Missing"},
		{"#/components/schemas/Leaf", "https://other.test/schema"},
		{"#/components/parameters/ID", "external.json"},
		{"If-Match", "Authorization"},
		{`"in":"path"`, `"in":"cookie"`},
		{`"x-olp-read-only":true`, `"x-olp-read-only":"true"`},
	} {
		if _, err := operationsFromDocument([]byte(strings.Replace(document, change[0], change[1], 1))); err == nil {
			t.Error(change)
		}
	}
}
