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
			_, _, modified := diffCatalogs(saved, []routing.MCPTool{catalogTool("lookup", tc.description, tc.schema)})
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
