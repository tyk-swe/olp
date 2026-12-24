package events

import (
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/tyk-swe/olp/internal/routing"
	"github.com/tyk-swe/olp/management"
)

type openAPISchema struct {
	Ref        string                   `json:"$ref"`
	OneOf      []openAPISchema          `json:"oneOf"`
	Properties map[string]openAPISchema `json:"properties"`
}

func TestAttemptPolicyOpenAPIContract(t *testing.T) {
	var doc struct {
		Components struct {
			Schemas map[string]openAPISchema `json:"schemas"`
		} `json:"components"`
	}
	if err := json.Unmarshal(management.Document, &doc); err != nil {
		t.Fatalf("unmarshal management.Document: %v", err)
	}

	policySchema, ok := doc.Components.Schemas["AppliedRoutingPolicy"]
	if !ok {
		t.Fatal("missing schema AppliedRoutingPolicy in management.json")
	}
	for _, field := range serializedJSONFields(reflect.TypeFor[AttemptPolicy]()) {
		if _, exists := policySchema.Properties[field]; !exists {
			t.Errorf("AppliedRoutingPolicy missing property %q from AttemptPolicy", field)
		}
	}

	commitmentProp, ok := policySchema.Properties["commitment"]
	if !ok {
		t.Fatal("AppliedRoutingPolicy missing property commitment")
	}
	commitmentSchema := resolveSchema(t, doc.Components.Schemas, commitmentProp)
	for _, field := range serializedJSONFields(reflect.TypeFor[routing.Commitment]()) {
		if _, exists := commitmentSchema.Properties[field]; !exists {
			t.Errorf("AppliedRoutingPolicy.commitment missing property %q from routing.Commitment", field)
		}
	}
}

func resolveSchema(t *testing.T, schemas map[string]openAPISchema, schema openAPISchema) openAPISchema {
	t.Helper()
	if schema.Ref != "" {
		name, ok := strings.CutPrefix(schema.Ref, "#/components/schemas/")
		if !ok {
			t.Fatalf("unsupported $ref %q", schema.Ref)
		}
		target, exists := schemas[name]
		if !exists {
			t.Fatalf("unresolved $ref %q", schema.Ref)
		}
		return target
	}
	for _, branch := range schema.OneOf {
		if branch.Ref != "" || len(branch.Properties) > 0 {
			return resolveSchema(t, schemas, branch)
		}
	}
	return schema
}

func serializedJSONFields(typ reflect.Type) []string {
	var fields []string
	var walk func(reflect.Type)
	walk = func(current reflect.Type) {
		for current.Kind() == reflect.Pointer {
			current = current.Elem()
		}
		for i := range current.NumField() {
			field := current.Field(i)
			tag := field.Tag.Get("json")
			if tag == "-" {
				continue
			}
			name, _, _ := strings.Cut(tag, ",")
			if field.Anonymous && name == "" {
				ft := field.Type
				for ft.Kind() == reflect.Pointer {
					ft = ft.Elem()
				}
				if ft.Kind() == reflect.Struct {
					walk(ft)
					continue
				}
			}
			if !field.IsExported() {
				continue
			}
			if name == "" {
				name = field.Name
			}
			fields = append(fields, name)
		}
	}
	walk(typ)
	slices.Sort(fields)
	return slices.Compact(fields)
}
