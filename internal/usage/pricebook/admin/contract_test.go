package admin

import (
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/tyk-swe/olp/internal/usage"
	"github.com/tyk-swe/olp/management"
)

func TestPricingQuoteOpenAPIContract(t *testing.T) {
	var doc struct {
		Paths map[string]struct {
			Post struct {
				Responses map[string]json.RawMessage `json:"responses"`
			} `json:"post"`
		} `json:"paths"`
		Components struct {
			Schemas map[string]struct {
				Properties map[string]struct {
					Properties map[string]json.RawMessage `json:"properties"`
				} `json:"properties"`
			} `json:"schemas"`
		} `json:"components"`
	}
	if err := json.Unmarshal(management.Document, &doc); err != nil {
		t.Fatalf("unmarshal management.Document: %v", err)
	}

	op, ok := doc.Paths["/api/v1/pricing/quote"]
	if !ok {
		t.Fatal("missing path /api/v1/pricing/quote in management.json")
	}
	for _, status := range []string{"200", "400", "422"} {
		if _, exists := op.Post.Responses[status]; !exists {
			t.Errorf("POST /api/v1/pricing/quote missing HTTP %s response", status)
		}
	}
	if _, exists := op.Post.Responses["404"]; exists {
		t.Error("POST /api/v1/pricing/quote must not declare unused HTTP 404 response")
	}

	quoteSchema, ok := doc.Components.Schemas["PricingQuoteRequest"]
	if !ok {
		t.Fatal("missing schema PricingQuoteRequest in management.json")
	}
	for _, field := range serializedJSONFields(reflect.TypeFor[quoteInput]()) {
		if _, exists := quoteSchema.Properties[field]; !exists {
			t.Errorf("PricingQuoteRequest missing property %q from quoteInput", field)
		}
	}

	usageSchema, ok := quoteSchema.Properties["usage"]
	if !ok {
		t.Fatal("PricingQuoteRequest missing property usage")
	}
	for _, field := range serializedJSONFields(reflect.TypeFor[usage.UsageQuantities]()) {
		if _, exists := usageSchema.Properties[field]; !exists {
			t.Errorf("PricingQuoteRequest.usage missing property %q from usage.UsageQuantities", field)
		}
	}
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
