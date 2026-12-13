package management

import (
	"encoding/json"
	"reflect"
	"sync"
	"sync/atomic"
	"testing"
)

func TestOperationsAndLookupDeriveFromDocument(t *testing.T) {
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
