package admin

import (
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/tyk-swe/olp/internal/usage"
	"github.com/tyk-swe/olp/internal/usage/pricebook"
	"github.com/tyk-swe/olp/management"
)

func TestPricingRevisionsOpenAPIContract(t *testing.T) {
	var doc struct {
		Paths map[string]struct {
			Get struct {
				Parameters []struct {
					Name   string `json:"name"`
					In     string `json:"in"`
					Schema struct {
						Type    string          `json:"type"`
						Default json.RawMessage `json:"default"`
					} `json:"schema"`
				} `json:"parameters"`
				Responses map[string]json.RawMessage `json:"responses"`
			} `json:"get"`
		} `json:"paths"`
		Components struct {
			Schemas map[string]struct {
				Properties map[string]json.RawMessage `json:"properties"`
				Required   []string                   `json:"required"`
			} `json:"schemas"`
		} `json:"components"`
	}
	if err := json.Unmarshal(management.Document, &doc); err != nil {
		t.Fatalf("unmarshal management.Document: %v", err)
	}

	for _, listPath := range []string{
		"/api/v1/pricing/revisions",
		"/api/v1/rate-cards/{rate_card_id}/revisions",
	} {
		op, ok := doc.Paths[listPath]
		if !ok {
			t.Fatalf("missing path %s in management.json", listPath)
		}
		foundParam := false
		for _, p := range op.Get.Parameters {
			if p.Name == "include_prices" && p.In == "query" {
				foundParam = true
				if p.Schema.Type != "boolean" || string(p.Schema.Default) != "false" {
					t.Errorf("%s include_prices schema = (%s, %s), want (boolean, false)", listPath, p.Schema.Type, p.Schema.Default)
				}
			}
		}
		if !foundParam {
			t.Errorf("GET %s missing include_prices query parameter", listPath)
		}
		for _, status := range []string{"200", "400"} {
			if _, exists := op.Get.Responses[status]; !exists {
				t.Errorf("GET %s missing HTTP %s response", listPath, status)
			}
		}
	}

	for _, detailPath := range []string{
		"/api/v1/pricing/revisions/{pricing_revision_id}",
		"/api/v1/rate-cards/{rate_card_id}/revisions/{rate_card_revision_id}",
	} {
		op, ok := doc.Paths[detailPath]
		if !ok {
			t.Fatalf("missing path %s in management.json", detailPath)
		}
		for _, status := range []string{"200", "400", "404"} {
			if _, exists := op.Get.Responses[status]; !exists {
				t.Errorf("GET %s missing HTTP %s response", detailPath, status)
			}
		}
	}

	for _, tc := range []struct {
		schemaName string
		typ        reflect.Type
		requireAll bool
	}{
		{"PricingRevisionSummary", reflect.TypeFor[pricebook.RevisionSummary](), true},
		{"PricingRevisionResponse", reflect.TypeFor[pricebook.Revision](), true},
		{"RateCardRevisionSummary", reflect.TypeFor[pricebook.CardRevisionSummary](), true},
		{"RateCardRevision", reflect.TypeFor[pricebook.CardRevision](), true},
	} {
		schema, ok := doc.Components.Schemas[tc.schemaName]
		if !ok {
			t.Fatalf("missing schema %s in management.json", tc.schemaName)
		}
		for _, field := range serializedJSONFields(tc.typ) {
			if _, exists := schema.Properties[field]; !exists {
				t.Errorf("%s missing property %q", tc.schemaName, field)
			}
			if tc.requireAll && !slices.Contains(schema.Required, field) {
				t.Errorf("%s missing required field %q", tc.schemaName, field)
			}
		}
	}
	for _, summarySchema := range []string{"PricingRevisionSummary", "RateCardRevisionSummary"} {
		schema := doc.Components.Schemas[summarySchema]
		if _, exists := schema.Properties["prices"]; !exists {
			t.Errorf("%s should declare optional prices property for include_prices=true", summarySchema)
		}
		if slices.Contains(schema.Required, "prices") {
			t.Errorf("%s must not require prices", summarySchema)
		}
	}
}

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
		for field := range current.Fields() {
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
