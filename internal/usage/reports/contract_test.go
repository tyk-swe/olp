package reports

import (
	"encoding/json"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/tyk-swe/olp/internal/usage"
	"github.com/tyk-swe/olp/management"
)

type openAPISchema struct {
	Ref        string                   `json:"$ref"`
	AllOf      []openAPISchema          `json:"allOf"`
	OneOf      []openAPISchema          `json:"oneOf"`
	Items      *openAPISchema           `json:"items"`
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

func TestRequestOpenAPIContract(t *testing.T) {
	var doc struct {
		Components struct {
			Schemas map[string]openAPISchema `json:"schemas"`
		} `json:"components"`
	}
	if err := json.Unmarshal(management.Document, &doc); err != nil {
		t.Fatalf("unmarshal management.Document: %v", err)
	}

	assertStructMatchesSchema(t, doc.Components.Schemas, "RequestListItem", reflect.TypeFor[RequestListItem]())
	assertStructMatchesSchema(t, doc.Components.Schemas, "RequestDetailResponse", reflect.TypeFor[RequestDetail]())
	assertStructMatchesSchema(t, doc.Components.Schemas, "RequestPayloadResponse", reflect.TypeFor[RequestPayload]())

	listItemProps := schemaProperties(t, doc.Components.Schemas, doc.Components.Schemas["RequestListItem"])
	for _, omitted := range []string{"attribution", "guardrail_decisions", "container_sessions"} {
		if _, exists := listItemProps[omitted]; exists {
			t.Errorf("RequestListItem schema must not include %q", omitted)
		}
	}

	listResp, ok := doc.Components.Schemas["RequestListResponse"]
	if !ok {
		t.Fatal("missing schema RequestListResponse in management.json")
	}
	itemsProp, ok := listResp.Properties["items"]
	if !ok || itemsProp.Items == nil || itemsProp.Items.Ref != "#/components/schemas/RequestListItem" {
		t.Fatalf("RequestListResponse.items ref = %+v, want #/components/schemas/RequestListItem", itemsProp.Items)
	}

	detailProps := schemaProperties(t, doc.Components.Schemas, doc.Components.Schemas["RequestDetailResponse"])
	for _, required := range []string{"attribution", "guardrail_decisions", "container_sessions", "local_payload_available", "local_payload_expires_at"} {
		if _, exists := detailProps[required]; !exists {
			t.Errorf("RequestDetailResponse schema missing %q", required)
		}
	}
}

func TestTelemetryOpenAPIContract(t *testing.T) {
	var doc struct {
		Components struct {
			Schemas map[string]openAPISchema `json:"schemas"`
		} `json:"components"`
	}
	if err := json.Unmarshal(management.Document, &doc); err != nil {
		t.Fatalf("unmarshal management.Document: %v", err)
	}

	assertStructMatchesSchema(t, doc.Components.Schemas, "TelemetryCoverageResponse", reflect.TypeFor[TelemetryCoverage]())
	assertStructMatchesSchema(t, doc.Components.Schemas, "TelemetryMetrics", reflect.TypeFor[TelemetryMetrics]())
	assertStructMatchesSchema(t, doc.Components.Schemas, "TelemetryPointResponse", reflect.TypeFor[TelemetryPoint]())
	assertStructMatchesSchema(t, doc.Components.Schemas, "UsageTelemetryResponse", reflect.TypeFor[TelemetryReport]())
	assertStructMatchesSchema(t, doc.Components.Schemas, "TelemetryBreakdownItemResponse", reflect.TypeFor[TelemetryBreakdownItem]())
	assertStructMatchesSchema(t, doc.Components.Schemas, "UsageTelemetryBreakdownResponse", reflect.TypeFor[TelemetryBreakdownReport]())
}

func TestFeedbackOpenAPIContract(t *testing.T) {
	var doc struct {
		Components struct {
			Schemas map[string]openAPISchema `json:"schemas"`
		} `json:"components"`
	}
	if err := json.Unmarshal(management.Document, &doc); err != nil {
		t.Fatalf("unmarshal management.Document: %v", err)
	}

	assertStructMatchesSchema(t, doc.Components.Schemas, "FeedbackMetrics", reflect.TypeFor[FeedbackMetrics]())
	assertStructMatchesSchema(t, doc.Components.Schemas, "FeedbackDistributionBucket", reflect.TypeFor[FeedbackDistributionBucket]())
	assertStructMatchesSchema(t, doc.Components.Schemas, "FeedbackDistribution", reflect.TypeFor[FeedbackDistribution]())
	assertStructMatchesSchema(t, doc.Components.Schemas, "FeedbackPointResponse", reflect.TypeFor[FeedbackPoint]())
	assertStructMatchesSchema(t, doc.Components.Schemas, "UsageFeedbackResponse", reflect.TypeFor[FeedbackReport]())
	assertStructMatchesSchema(t, doc.Components.Schemas, "FeedbackBreakdownItemResponse", reflect.TypeFor[FeedbackBreakdownItem]())
	assertStructMatchesSchema(t, doc.Components.Schemas, "UsageFeedbackBreakdownResponse", reflect.TypeFor[FeedbackBreakdownReport]())
}

func TestGuardrailAnalyticsOpenAPIContract(t *testing.T) {
	var doc struct {
		Components struct {
			Schemas map[string]openAPISchema `json:"schemas"`
		} `json:"components"`
	}
	if err := json.Unmarshal(management.Document, &doc); err != nil {
		t.Fatalf("unmarshal management.Document: %v", err)
	}

	assertStructMatchesSchema(t, doc.Components.Schemas, "GuardrailOutcomeCounts", reflect.TypeFor[GuardrailOutcomeCounts]())
	assertStructMatchesSchema(t, doc.Components.Schemas, "GuardrailAnalyticsMetrics", reflect.TypeFor[GuardrailAnalyticsMetrics]())
	assertStructMatchesSchema(t, doc.Components.Schemas, "GuardrailAnalyticsPointResponse", reflect.TypeFor[GuardrailAnalyticsPoint]())
	assertStructMatchesSchema(t, doc.Components.Schemas, "GuardrailAnalyticsResponse", reflect.TypeFor[GuardrailAnalyticsReport]())
	assertStructMatchesSchema(t, doc.Components.Schemas, "GuardrailAnalyticsBreakdownItemResponse", reflect.TypeFor[GuardrailAnalyticsBreakdownItem]())
	assertStructMatchesSchema(t, doc.Components.Schemas, "GuardrailAnalyticsBreakdownResponse", reflect.TypeFor[GuardrailAnalyticsBreakdownReport]())
}

func assertStructMatchesSchema(t *testing.T, schemas map[string]openAPISchema, schemaName string, typ reflect.Type) {
	t.Helper()
	schema, ok := schemas[schemaName]
	if !ok {
		t.Fatalf("missing schema %s in management.json", schemaName)
	}
	props := schemaProperties(t, schemas, schema)
	for _, field := range serializedJSONFields(typ) {
		if _, exists := props[field]; !exists {
			t.Errorf("%s missing property %q from %s", schemaName, field, typ.Name())
		}
	}
}

func schemaProperties(t *testing.T, schemas map[string]openAPISchema, schema openAPISchema) map[string]openAPISchema {
	t.Helper()
	resolved := resolveSchema(t, schemas, schema)
	merged := make(map[string]openAPISchema, len(resolved.Properties))
	for _, branch := range resolved.AllOf {
		maps.Copy(merged, schemaProperties(t, schemas, branch))
	}
	maps.Copy(merged, resolved.Properties)
	return merged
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
