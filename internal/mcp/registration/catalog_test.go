package registration

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/tyk-swe/olp/internal/mcp/upstream"
	"github.com/tyk-swe/olp/internal/routing"
)

func catalogTool(name, description, schema string) routing.MCPTool {
	return routing.MCPTool{Name: name, Description: description, InputSchema: json.RawMessage(schema)}
}

func TestDiffCatalogsNamesChangedFields(t *testing.T) {
	saved := []routing.MCPTool{catalogTool("lookup", "Before", `{"type":"object"}`)}
	for _, tc := range []struct {
		name        string
		description string
		schema      string
		want        []string
	}{
		{"description only", "After", `{"type":"object"}`, []string{"description"}},
		{"both", "After", `{"type":"object","properties":{}}`, []string{"description", "input_schema"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, _, modified := diffCatalogs(saved, []routing.MCPTool{catalogTool("lookup", tc.description, tc.schema)}, nil)
			if len(modified) != 1 || !reflect.DeepEqual(modified[0].ChangedFields, tc.want) {
				t.Fatalf("modified = %+v, want fields %v", modified, tc.want)
			}
		})
	}
}

func TestCatalogApprovalValidation(t *testing.T) {
	if err := (catalogApproval{ProtocolVersion: "2025-11-25", Digest: strings.Repeat("a", 64)}).validate(); err != nil {
		t.Fatalf("valid approval rejected: %v", err)
	}
	for _, approval := range []catalogApproval{
		{Digest: strings.Repeat("a", 64)},
		{ProtocolVersion: "2025-11-25"},
		{ProtocolVersion: "2025-11-25", Digest: "short"},
		{ProtocolVersion: "2025-11-25", Digest: strings.Repeat("A", 64)},
	} {
		if err := approval.validate(); err == nil {
			t.Fatalf("approval accepted: %+v", approval)
		}
	}
}

func TestRetainedToolPricesDropRemovedTools(t *testing.T) {
	prices := map[string]string{"lookup": "1.5", "legacy": "2"}
	catalog := &upstream.Catalog{Tools: []routing.MCPTool{{Name: "lookup"}, {Name: "search"}}}
	retained := retainedToolPrices(prices, catalog)
	if !reflect.DeepEqual(retained, map[string]string{"lookup": "1.5"}) {
		t.Fatalf("retained = %v", retained)
	}
	if !reflect.DeepEqual(prices, map[string]string{"lookup": "1.5", "legacy": "2"}) {
		t.Fatalf("input prices changed: %v", prices)
	}
}

func TestDiffMappingsTracksHTTPBindings(t *testing.T) {
	t.Parallel()
	param := routing.MCPOpenAPIParameter{PropertyName: "id", Name: "id", In: "query"}
	saved := &routing.MCPOpenAPIBinding{Operations: []routing.MCPOpenAPIOperation{
		{ToolName: "lookup", Method: "POST", Path: "/records", Parameters: []routing.MCPOpenAPIParameter{param}, BodyMediaType: "application/json", BodyProperty: "data"},
	}}
	for _, tc := range []struct {
		name string
		edit func(*routing.MCPOpenAPIOperation)
	}{
		{"operation ID", func(op *routing.MCPOpenAPIOperation) { op.OperationID = "updated" }},
		{"parameter location", func(op *routing.MCPOpenAPIOperation) { op.Parameters[0].In = "header" }},
		{"parameter name", func(op *routing.MCPOpenAPIOperation) { op.Parameters[0].Name = "resource_id" }},
		{"required parameter", func(op *routing.MCPOpenAPIOperation) { op.Parameters[0].Required = true }},
		{"parameter style", func(op *routing.MCPOpenAPIOperation) { op.Parameters[0].Style = "pipeDelimited" }},
		{"parameter explode", func(op *routing.MCPOpenAPIOperation) { v := false; op.Parameters[0].Explode = &v }},
		{"media type", func(op *routing.MCPOpenAPIOperation) { op.BodyMediaType = "text/plain" }},
		{"body binding", func(op *routing.MCPOpenAPIOperation) { op.BodyProperty = ""; op.BodyIsRoot = true }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			live := saved.Clone()
			tc.edit(&live.Operations[0])
			changes := diffMappings(saved, live)
			if len(changes) != 1 || changes[0].ToolName != "lookup" || changes[0].Saved == nil || changes[0].Discovered == nil {
				t.Fatalf("mapping change = %+v", changes)
			}
			changes[0].Saved.Parameters[0].Name = "edited"
			if saved.Operations[0].Parameters[0] != param {
				t.Fatal("preview changed certified mapping")
			}
		})
	}
	live := saved.Clone()
	live.Operations[0].Description = "other description"
	live.Operations[0].InputSchema = json.RawMessage(`{"type":"object"}`)
	if got := diffMappings(saved, live); len(got) != 0 {
		t.Fatalf("metadata alone changed dispatch: %+v", got)
	}
	live.Operations[0].ToolName = "added"
	got := diffMappings(saved, live)
	if len(got) != 2 || got[0].ToolName != "added" || got[0].Saved != nil || got[0].Discovered == nil || got[1].ToolName != "lookup" || got[1].Saved == nil || got[1].Discovered != nil {
		t.Fatalf("add/remove changes = %+v", got)
	}

	explodeFalse := false
	savedWithExplode := &routing.MCPOpenAPIBinding{Operations: []routing.MCPOpenAPIOperation{
		{ToolName: "lookup", Method: "GET", Path: "/records", Parameters: []routing.MCPOpenAPIParameter{{PropertyName: "tags", Name: "tags", In: "query", Explode: &explodeFalse}}},
	}}
	discoveredWithExplode := savedWithExplode.Clone()
	*discoveredWithExplode.Operations[0].Parameters[0].Explode = true
	if *savedWithExplode.Operations[0].Parameters[0].Explode {
		t.Fatal("binding Clone shared Explode pointer")
	}
	changes := diffMappings(savedWithExplode, discoveredWithExplode)
	if len(changes) != 1 || changes[0].Saved == nil || changes[0].Saved.Parameters[0].Explode == nil {
		t.Fatalf("explode mapping change = %+v", changes)
	}
	*changes[0].Saved.Parameters[0].Explode = true
	if *savedWithExplode.Operations[0].Parameters[0].Explode {
		t.Fatal("diffMappings shared Explode pointer with saved binding")
	}
}
