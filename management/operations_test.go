package management

import (
	"encoding/json"
	"reflect"
	"sync"
	"sync/atomic"
	"testing"
)

func TestOperationsAndLookupMatchEmbeddedRegistry(t *testing.T) {
	var expected []Operation
	if err := json.Unmarshal(registry, &expected); err != nil {
		t.Fatalf("unmarshal embedded registry: %v", err)
	}
	got := Operations()
	if !reflect.DeepEqual(got, expected) {
		t.Fatalf("Operations() differed from freshly unmarshaled registry")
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
	sample := []byte(`[
		{
			"name": "sample_op",
			"group": "sample",
			"method": "POST",
			"read_only": false,
			"path": "/api/v1/sample/{id}",
			"description": "sample",
			"scopes": [["scope:a", "scope:b"]],
			"parameters": [{"name": "id", "in": "path", "required": true, "type": "string"}],
			"body_required": true,
			"input_schema": {"type":"object"},
			"response_headers": {"ETag": "etag"}
		}
	]`)
	reg := operationRegistry{
		parse: func() parsedRegistry {
			return parseRegistry(sample)
		},
	}

	all := reg.operations()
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
		lookedUp.Parameters[0].Name != "id" || string(lookedUp.InputSchema) != `{"type":"object"}` ||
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
		string(again.InputSchema) != `{"type":"object"}` || again.ResponseHeaders["ETag"] != "etag" {
		t.Fatalf("Lookup mutation leaked into cached registry: %+v", again)
	}
}

func TestCachedRegistryParsesOnceConcurrently(t *testing.T) {
	var parses atomic.Int64
	reg := operationRegistry{
		parse: func() parsedRegistry {
			parses.Add(1)
			return parseRegistry(registry)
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
