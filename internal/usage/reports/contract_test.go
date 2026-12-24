package reports

import (
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/tyk-swe/olp/internal/usage"
	"github.com/tyk-swe/olp/management"
)

type openAPISchema struct {
	Ref        string                   `json:"$ref"`
	OneOf      []openAPISchema          `json:"oneOf"`
	Properties map[string]openAPISchema `json:"properties"`
}

func TestAttemptOpenAPIContract(t *testing.T) {
	var doc struct {
		Components struct {
			Schemas map[string]openAPISchema `json:"schemas"`
		} `json:"components"`
	}
	if err := json.Unmarshal(management.Document, &doc); err != nil {
		t.Fatalf("unmarshal management.Document: %v", err)
	}

	assertStructMatchesSchema(t, doc.Components.Schemas, "AttemptResponse", reflect.TypeFor[AttemptDetail]())
	assertStructMatchesSchema(t, doc.Components.Schemas, "AttemptRoutingMetadata", reflect.TypeFor[usage.Routing]())

	routingSchema, ok := doc.Components.Schemas["AttemptRoutingMetadata"]
	if !ok {
		t.Fatal("missing schema AttemptRoutingMetadata in management.json")
	}
	baselineProp, ok := routingSchema.Properties["baseline"]
	if !ok {
		t.Fatal("AttemptRoutingMetadata missing property baseline")
	}
	baselineSchema := resolveSchema(t, doc.Components.Schemas, baselineProp)
	for _, field := range serializedJSONFields(reflect.TypeFor[usage.Baseline]()) {
		if _, exists := baselineSchema.Properties[field]; !exists {
			t.Errorf("AttemptRoutingMetadata.baseline missing property %q from usage.Baseline", field)
		}
	}
}

func assertStructMatchesSchema(t *testing.T, schemas map[string]openAPISchema, schemaName string, typ reflect.Type) {
	t.Helper()
	schema, ok := schemas[schemaName]
	if !ok {
		t.Fatalf("missing schema %s in management.json", schemaName)
	}
	for _, field := range serializedJSONFields(typ) {
		if _, exists := schema.Properties[field]; !exists {
			t.Errorf("%s missing property %q from %s", schemaName, field, typ.Name())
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
