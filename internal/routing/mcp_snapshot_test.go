package routing

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/tyk-swe/olp/internal/domain/agent"
	"github.com/tyk-swe/olp/internal/domain/ids"
)

const (
	mcpProject  = "0192cf87-d4ab-7f2e-a8b1-c2d3e4f50611"
	mcpServerID = "0192cf87-d4ab-7f2e-a8b1-c2d3e4f50612"
	mcpServerRv = "0192cf87-d4ab-7f2e-a8b1-c2d3e4f50613"
	mcpToolset  = "0192cf87-d4ab-7f2e-a8b1-c2d3e4f50614"
	mcpRevision = "0192cf87-d4ab-7f2e-a8b1-c2d3e4f50615"
	mcpCredID   = "0192cf87-d4ab-7f2e-a8b1-c2d3e4f50616"
)

var mcpSchema = json.RawMessage(`{"type":"object","properties":{"query":{"type":"string"}},"required":["query"],"additionalProperties":false}`)

func mcpSnapshot(t *testing.T, digest string) Snapshot {
	t.Helper()
	snapshot := fidelitySnapshot(t)
	cred := mcpCredID
	snapshot.MCPServers = []MCPServer{{
		ID: mcpServerID, ProjectID: mcpProject, RevisionID: mcpServerRv,
		Endpoint: "https://tools.example.test/mcp", Protocol: "2025-11-25",
		Digest: digest, CredentialID: &cred,
		Tools: []MCPTool{{Name: "lookup", Description: "Look up", InputSchema: mcpSchema}},
	}}
	tool := agent.Tool{ServerID: mcpServerID, RevisionID: mcpServerRv, CatalogDigest: digest, Name: "lookup", Alias: ids.ToolAlias(mcpServerID, "lookup")}
	draft := agent.Draft{ProjectID: mcpProject, Name: "tools", Toolset: &agent.Toolset{Tools: []agent.Tool{tool}}}
	snapshot.AgentPublications = []agent.Revision{{ID: mcpRevision, PublicationID: mcpToolset, ProjectID: mcpProject, Kind: "toolset", Digest: agent.DraftDigest(draft), Definition: draft, Current: true}}
	return snapshot
}

func TestSnapshotMCPCloneAndDigest(t *testing.T) {
	snapshot := mcpSnapshot(t, strings.Repeat("a", 64))
	snapshot.MCPServers[0].OAuth = &MCPOAuth{ClientID: "client", Audience: "audience", Scopes: []string{"tools.read"}}
	snapshot.MCPServers[0].Delegation = &MCPDelegation{Issuer: "https://issuer.example.test", Audience: "delegated-audience"}
	snapshot.MCPServers[0].Stdio = &MCPStdioBinding{Executable: "fixture", Digest: strings.Repeat("c", 64)}
	want, err := snapshot.Digest()
	if err != nil {
		t.Fatal(err)
	}
	clone := snapshot.Clone()
	clone.MCPServers[0].OAuth.ClientID = "other-client"
	clone.MCPServers[0].OAuth.Scopes[0] = "other.scope"
	clone.MCPServers[0].Delegation.Audience = "other-audience"
	clone.MCPServers[0].Stdio.Executable = "other-fixture"
	if snapshot.MCPServers[0].OAuth.ClientID != "client" || snapshot.MCPServers[0].OAuth.Scopes[0] != "tools.read" || snapshot.MCPServers[0].Delegation.Audience != "delegated-audience" || snapshot.MCPServers[0].Stdio.Executable != "fixture" {
		t.Fatal("snapshot clone shares mutable MCP authentication or transport configuration")
	}
	clone.MCPServers[0].Tools[0].InputSchema[0] = '['
	*clone.MCPServers[0].CredentialID = mcpRevision
	if snapshot.MCPServers[0].Tools[0].InputSchema[0] != '{' || *snapshot.MCPServers[0].CredentialID != mcpCredID {
		t.Fatal("snapshot clone shares mutable MCP servers")
	}
	clone.MCPServers[0].Tools[0].InputSchema[0] = '{'
	got, err := clone.Digest()
	if err != nil || got == want {
		t.Fatal("MCP server mutation did not change serving digest", err)
	}
}

func TestSnapshotEnforcesMCPServerLimit(t *testing.T) {
	digest := strings.Repeat("a", 64)
	servers := func(count int) []MCPServer {
		out := make([]MCPServer, count)
		for i := range out {
			out[i] = MCPServer{
				ID:         fmt.Sprintf("0192cf87-d4ab-7f2e-a8b1-c2d3e4f5%04x", i),
				ProjectID:  mcpProject,
				RevisionID: fmt.Sprintf("0192cf87-d4ab-7f2e-a8b1-c2d3e4f6%04x", i),
				Endpoint:   "https://tools.example.test/mcp", Protocol: "2025-11-25", Digest: digest,
			}
		}
		return out
	}
	snapshot := fidelitySnapshot(t)
	snapshot.MCPServers = servers(MaxMCPServers)
	if err := snapshot.Compile(); err != nil {
		t.Fatalf("%d MCP servers refused: %v", MaxMCPServers, err)
	}
	overflow := fidelitySnapshot(t)
	overflow.MCPServers = servers(MaxMCPServers + 1)
	if err := overflow.Compile(); err == nil {
		t.Fatalf("snapshot accepted more than %d MCP servers", MaxMCPServers)
	}
}

func TestSnapshotMCPToolsetLookupAndSummary(t *testing.T) {
	var nilSnapshot *Snapshot
	if _, ok := nilSnapshot.MCPToolsetSummary(mcpRevision); ok {
		t.Fatal("nil snapshot returned summary")
	}
	if _, status, ok := nilSnapshot.MCPToolsetLookup(mcpRevision, "live"); ok || status != MCPToolsetLookupNotFound {
		t.Fatalf("nil snapshot lookup = (%v, %v), want (NotFound, false)", status, ok)
	}
	var nilView *View
	if _, ok := nilView.MCPToolsetSummary(mcpRevision); ok {
		t.Fatal("nil view returned summary")
	}
	if _, status, ok := nilView.MCPToolsetLookup(mcpRevision, "live"); ok || status != MCPToolsetLookupNotFound {
		t.Fatalf("nil view lookup = (%v, %v), want (NotFound, false)", status, ok)
	}

	digest := strings.Repeat("a", 64)
	otherDigest := strings.Repeat("b", 64)
	stdioServerID := "0192cf87-d4ab-7f2e-a8b1-c2d3e4f50620"
	stdioServerRv := "0192cf87-d4ab-7f2e-a8b1-c2d3e4f50621"
	driftedServerID := "0192cf87-d4ab-7f2e-a8b1-c2d3e4f50622"
	driftedServerRv := "0192cf87-d4ab-7f2e-a8b1-c2d3e4f50623"
	missingServerID := "0192cf87-d4ab-7f2e-a8b1-c2d3e4f50624"
	missingServerRv := "0192cf87-d4ab-7f2e-a8b1-c2d3e4f50625"

	cred := mcpCredID
	price := "1.25"
	snapshot := fidelitySnapshot(t)
	snapshot.MCPServers = []MCPServer{
		{
			ID: mcpServerID, ProjectID: mcpProject, RevisionID: mcpServerRv,
			Endpoint: "https://tools.example.test/mcp", Protocol: "2025-11-25",
			Digest: digest, CredentialID: &cred, UnitPrice: &price,
			OAuth: &MCPOAuth{
				ClientID:              "client",
				Audience:              "audience",
				AuthorizationEndpoint: "https://auth.example.test/authorize",
				TokenEndpoint:         "https://auth.example.test/token",
				Scopes:                []string{"tools.read"},
			},
			Delegation: &MCPDelegation{Issuer: "https://issuer.example.test", Audience: "delegated-audience"},
			Tools: []MCPTool{
				{Name: "lookup", Description: "Look up", InputSchema: mcpSchema},
				{Name: "second", Description: "Second", InputSchema: mcpSchema},
				{Name: "bad_schema", Description: "Bad schema", InputSchema: json.RawMessage(`{"type":"string"}`)},
			},
		},
		{
			ID: stdioServerID, ProjectID: mcpProject, RevisionID: stdioServerRv,
			Transport: MCPStdio, Protocol: "2025-11-25", Digest: digest,
			Stdio: &MCPStdioBinding{Executable: "fixture", Digest: strings.Repeat("c", 64)},
			Tools: []MCPTool{{Name: "local", Description: "Local", InputSchema: mcpSchema}},
		},
		{
			ID: driftedServerID, ProjectID: mcpProject, RevisionID: driftedServerRv,
			Endpoint: "https://drifted.example.test/mcp", Protocol: "2025-11-25", Digest: otherDigest,
			Tools: []MCPTool{{Name: "lookup", Description: "Drifted", InputSchema: mcpSchema}},
		},
	}

	liveAlias := ids.ToolAlias(mcpServerID, "lookup")
	stdioAlias := ids.ToolAlias(stdioServerID, "local")
	driftedAlias := ids.ToolAlias(driftedServerID, "lookup")
	invalidAlias := ids.ToolAlias(mcpServerID, "bad_schema")
	missingAlias := ids.ToolAlias(missingServerID, "gone")

	draft := agent.Draft{
		ProjectID: mcpProject,
		Name:      "tools",
		Toolset: &agent.Toolset{
			Tools: []agent.Tool{
				{ServerID: mcpServerID, RevisionID: mcpServerRv, CatalogDigest: digest, Name: "lookup", Alias: liveAlias},
				{ServerID: stdioServerID, RevisionID: stdioServerRv, CatalogDigest: digest, Name: "local", Alias: stdioAlias},
				{ServerID: driftedServerID, RevisionID: driftedServerRv, CatalogDigest: digest, Name: "lookup", Alias: driftedAlias},
				{ServerID: mcpServerID, RevisionID: mcpServerRv, CatalogDigest: digest, Name: "bad_schema", Alias: invalidAlias},
				{ServerID: missingServerID, RevisionID: missingServerRv, CatalogDigest: digest, Name: "gone", Alias: missingAlias},
			},
		},
	}
	snapshot.AgentPublications = []agent.Revision{{
		ID: mcpRevision, PublicationID: mcpToolset, ProjectID: mcpProject,
		Kind: "toolset", Digest: agent.DraftDigest(draft), Definition: draft, Current: true,
	}}
	if err := snapshot.Compile(); err != nil {
		t.Fatalf("compile snapshot: %v", err)
	}
	view := snapshot.ReadOnly()

	if _, ok := view.MCPToolsetSummary("0192cf87-d4ab-7f2e-a8b1-c2d3e4f59999"); ok {
		t.Fatal("missing revision returned summary")
	}
	if _, status, ok := view.MCPToolsetLookup("0192cf87-d4ab-7f2e-a8b1-c2d3e4f59999", liveAlias); ok || status != MCPToolsetLookupNotFound {
		t.Fatalf("missing revision lookup = (%v, %v), want (NotFound, false)", status, ok)
	}

	full, ok := view.MCPToolset(mcpRevision)
	if !ok {
		t.Fatal("expected compiled toolset")
	}
	summary, ok := view.MCPToolsetSummary(mcpRevision)
	if !ok {
		t.Fatal("expected compiled toolset summary")
	}
	if summary.ToolCount != len(full.Tools) || summary.DriftedCount != len(full.Drifted) || summary.InvalidCount != len(full.Invalid) || summary.MissingCount != len(full.Missing) {
		t.Fatalf("summary = %+v, want counts (%d, %d, %d, %d)", summary, len(full.Tools), len(full.Drifted), len(full.Invalid), len(full.Missing))
	}

	cases := []struct {
		alias  string
		status MCPToolsetLookupStatus
		name   string
	}{
		{liveAlias, MCPToolsetLookupFound, "lookup"},
		{stdioAlias, MCPToolsetLookupFound, "local"},
		{driftedAlias, MCPToolsetLookupDrifted, ""},
		{invalidAlias, MCPToolsetLookupInvalid, ""},
		{missingAlias, MCPToolsetLookupMissing, ""},
		{"unknown", MCPToolsetLookupNotFound, ""},
	}
	for _, tc := range cases {
		tool, status, ok := view.MCPToolsetLookup(mcpRevision, tc.alias)
		if !ok || status != tc.status || tool.Name != tc.name {
			t.Errorf("MCPToolsetLookup(%q) = (%q, %v, %v), want (%q, %v, true)", tc.alias, tool.Name, status, ok, tc.name, tc.status)
		}
	}

	// Verify precedence when the same alias appears across multiple buckets or twice in Tools.
	precedenceSnap := snapshot.Clone()
	precedenceSnap.AgentPublications[0].Definition.Toolset.Tools = []agent.Tool{
		{ServerID: mcpServerID, RevisionID: mcpServerRv, CatalogDigest: digest, Name: "lookup", Alias: "dup"},
		{ServerID: mcpServerID, RevisionID: mcpServerRv, CatalogDigest: digest, Name: "second", Alias: "dup"},
		{ServerID: mcpServerID, RevisionID: mcpServerRv, CatalogDigest: digest, Name: "lookup", Alias: "both"},
		{ServerID: driftedServerID, RevisionID: driftedServerRv, CatalogDigest: digest, Name: "lookup", Alias: "both"},
		{ServerID: driftedServerID, RevisionID: driftedServerRv, CatalogDigest: digest, Name: "lookup", Alias: "drifted_invalid"},
		{ServerID: mcpServerID, RevisionID: mcpServerRv, CatalogDigest: digest, Name: "bad_schema", Alias: "drifted_invalid"},
		{ServerID: mcpServerID, RevisionID: mcpServerRv, CatalogDigest: digest, Name: "bad_schema", Alias: "invalid_missing"},
		{ServerID: missingServerID, RevisionID: missingServerRv, CatalogDigest: digest, Name: "gone", Alias: "invalid_missing"},
	}
	precedenceSnap.compileMCP()
	for _, tc := range []struct {
		alias  string
		status MCPToolsetLookupStatus
		name   string
	}{
		{"dup", MCPToolsetLookupFound, "lookup"},
		{"both", MCPToolsetLookupFound, "lookup"},
		{"drifted_invalid", MCPToolsetLookupDrifted, ""},
		{"invalid_missing", MCPToolsetLookupInvalid, ""},
	} {
		tool, status, ok := precedenceSnap.MCPToolsetLookup(mcpRevision, tc.alias)
		if !ok || status != tc.status || tool.Name != tc.name {
			t.Errorf("precedence MCPToolsetLookup(%q) = (%q, %v, %v), want (%q, %v, true)", tc.alias, tool.Name, status, ok, tc.name, tc.status)
		}
	}

	// Verify clone isolation on single-tool lookup.
	tool, status, ok := view.MCPToolsetLookup(mcpRevision, liveAlias)
	if !ok || status != MCPToolsetLookupFound {
		t.Fatalf("lookup live = (%v, %v)", status, ok)
	}
	tool.InputSchema[0] = '['
	*tool.UnitPrice = "99.99"
	*tool.CredentialID = mcpRevision
	tool.OAuth.ClientID = "mutated"
	tool.OAuth.Scopes[0] = "mutated.scope"
	tool.Delegation.Audience = "mutated-audience"

	fresh, status, ok := view.MCPToolsetLookup(mcpRevision, liveAlias)
	if !ok || status != MCPToolsetLookupFound {
		t.Fatalf("re-lookup live = (%v, %v)", status, ok)
	}
	if fresh.InputSchema[0] != '{' || *fresh.UnitPrice != "1.25" || *fresh.CredentialID != mcpCredID || fresh.OAuth.ClientID != "client" || fresh.OAuth.Scopes[0] != "tools.read" || fresh.Delegation.Audience != "delegated-audience" {
		t.Fatal("MCPToolsetLookup shares mutable HTTP tool fields with compiled snapshot")
	}

	stdioTool, status, ok := view.MCPToolsetLookup(mcpRevision, stdioAlias)
	if !ok || status != MCPToolsetLookupFound {
		t.Fatalf("lookup stdio_live = (%v, %v)", status, ok)
	}
	stdioTool.Stdio.Executable = "mutated"
	freshStdio, status, ok := view.MCPToolsetLookup(mcpRevision, stdioAlias)
	if !ok || status != MCPToolsetLookupFound || freshStdio.Stdio.Executable != "fixture" {
		t.Fatal("MCPToolsetLookup shares mutable Stdio binding with compiled snapshot")
	}
}

func BenchmarkMCPToolsetLookup(b *testing.B) {
	const toolCount = 128
	digest := strings.Repeat("a", 64)
	padding := strings.Repeat("x", 16<<10)
	schema := json.RawMessage(fmt.Sprintf(`{"type":"object","description":%q,"properties":{"query":{"type":"string"}},"required":["query"],"additionalProperties":false}`, padding))

	serverTools := make([]MCPTool, toolCount)
	pins := make([]agent.Tool, toolCount)
	for i := range toolCount {
		name := fmt.Sprintf("tool_%03d", i)
		alias := ids.ToolAlias(mcpServerID, name)
		serverTools[i] = MCPTool{Name: name, Description: "Benchmark tool", InputSchema: schema}
		pins[i] = agent.Tool{ServerID: mcpServerID, RevisionID: mcpServerRv, CatalogDigest: digest, Name: name, Alias: alias}
	}
	cred := mcpCredID
	price := "0.01"
	draft := agent.Draft{ProjectID: mcpProject, Name: "bench-tools", Toolset: &agent.Toolset{Tools: pins}}
	snapshot := Snapshot{
		Generation: Generation{ID: "0192cf87-d4ab-7f2e-a8b1-c2d3e4f50600", Ordinal: 1},
		Providers:  map[string]Provider{},
		Routes:     map[string]Route{},
		MCPServers: []MCPServer{{
			ID: mcpServerID, ProjectID: mcpProject, RevisionID: mcpServerRv,
			Endpoint: "https://tools.example.test/mcp", Protocol: "2025-11-25",
			Digest: digest, CredentialID: &cred, UnitPrice: &price,
			Tools: serverTools,
		}},
		AgentPublications: []agent.Revision{{
			ID: mcpRevision, PublicationID: mcpToolset, ProjectID: mcpProject,
			Kind: "toolset", Digest: agent.DraftDigest(draft), Definition: draft, Current: true,
		}},
	}
	view, err := snapshot.CompiledView()
	if err != nil {
		b.Fatal(err)
	}
	targetAlias := ids.ToolAlias(mcpServerID, fmt.Sprintf("tool_%03d", toolCount-1))

	b.Run("IndexedLookup", func(b *testing.B) {
		b.ReportAllocs()
		b.ResetTimer()
		for b.Loop() {
			summary, ok := view.MCPToolsetSummary(mcpRevision)
			if !ok || summary.ToolCount != toolCount {
				b.Fatalf("unexpected summary: %+v, %v", summary, ok)
			}
			tool, status, ok := view.MCPToolsetLookup(mcpRevision, targetAlias)
			if !ok || status != MCPToolsetLookupFound || tool.Alias != targetAlias {
				b.Fatalf("unexpected lookup: %q, %v, %v", tool.Alias, status, ok)
			}
		}
	})

	b.Run("FullCloneLinearScan", func(b *testing.B) {
		b.ReportAllocs()
		b.ResetTimer()
		for b.Loop() {
			resolution, ok := view.MCPToolset(mcpRevision)
			if !ok || len(resolution.Tools) != toolCount {
				b.Fatalf("unexpected resolution: %d, %v", len(resolution.Tools), ok)
			}
			found := false
			for _, tool := range resolution.Tools {
				if tool.Alias == targetAlias {
					found = true
					break
				}
			}
			if !found {
				b.Fatalf("alias %q not found", targetAlias)
			}
		}
	})
}

func TestMCPOpenAPIBindingStyleValidationAndClone(t *testing.T) {
	boolPtr := func(v bool) *bool { return &v }
	makeBinding := func(path string, param MCPOpenAPIParameter) *MCPOpenAPIBinding {
		return &MCPOpenAPIBinding{
			Operations: []MCPOpenAPIOperation{{
				ToolName:    "op",
				Method:      "GET",
				Path:        path,
				InputSchema: json.RawMessage(`{"type":"object"}`),
				Parameters:  []MCPOpenAPIParameter{param},
			}},
		}
	}

	validCases := []struct {
		name  string
		path  string
		param MCPOpenAPIParameter
	}{
		{"path default", "/items/{id}", MCPOpenAPIParameter{PropertyName: "id", Name: "id", In: "path", Required: true}},
		{"path simple explode", "/items/{id}", MCPOpenAPIParameter{PropertyName: "id", Name: "id", In: "path", Required: true, Style: "simple", Explode: boolPtr(true)}},
		{"path label", "/items/{id}", MCPOpenAPIParameter{PropertyName: "id", Name: "id", In: "path", Required: true, Style: "label", Explode: boolPtr(true)}},
		{"path matrix", "/items/{id}", MCPOpenAPIParameter{PropertyName: "id", Name: "id", In: "path", Required: true, Style: "matrix", Explode: boolPtr(false)}},
		{"header default", "/items", MCPOpenAPIParameter{PropertyName: "X-Flags", Name: "X-Flags", In: "header"}},
		{"header simple explode", "/items", MCPOpenAPIParameter{PropertyName: "X-Flags", Name: "X-Flags", In: "header", Style: "simple", Explode: boolPtr(true)}},
		{"query default", "/items", MCPOpenAPIParameter{PropertyName: "q", Name: "q", In: "query"}},
		{"query form no explode", "/items", MCPOpenAPIParameter{PropertyName: "q", Name: "q", In: "query", Style: "form", Explode: boolPtr(false)}},
		{"query spaceDelimited", "/items", MCPOpenAPIParameter{PropertyName: "q", Name: "q", In: "query", Style: "spaceDelimited"}},
		{"query pipeDelimited", "/items", MCPOpenAPIParameter{PropertyName: "q", Name: "q", In: "query", Style: "pipeDelimited", Explode: boolPtr(true)}},
		{"query deepObject default", "/items", MCPOpenAPIParameter{PropertyName: "q", Name: "q", In: "query", Style: "deepObject"}},
		{"query deepObject explode true", "/items", MCPOpenAPIParameter{PropertyName: "q", Name: "q", In: "query", Style: "deepObject", Explode: boolPtr(true)}},
	}
	for _, tc := range validCases {
		t.Run("valid/"+tc.name, func(t *testing.T) {
			if !makeBinding(tc.path, tc.param).Valid() {
				t.Fatalf("expected valid binding for %+v", tc.param)
			}
		})
	}

	invalidCases := []struct {
		name  string
		path  string
		param MCPOpenAPIParameter
	}{
		{"path form", "/items/{id}", MCPOpenAPIParameter{PropertyName: "id", Name: "id", In: "path", Required: true, Style: "form"}},
		{"path deepObject", "/items/{id}", MCPOpenAPIParameter{PropertyName: "id", Name: "id", In: "path", Required: true, Style: "deepObject"}},
		{"header form", "/items", MCPOpenAPIParameter{PropertyName: "X-Flags", Name: "X-Flags", In: "header", Style: "form"}},
		{"header label", "/items", MCPOpenAPIParameter{PropertyName: "X-Flags", Name: "X-Flags", In: "header", Style: "label"}},
		{"header cookie blocked", "/items", MCPOpenAPIParameter{PropertyName: "Cookie", Name: "Cookie", In: "header"}},
		{"header authorization blocked", "/items", MCPOpenAPIParameter{PropertyName: "Authorization", Name: "Authorization", In: "header"}},
		{"query simple", "/items", MCPOpenAPIParameter{PropertyName: "q", Name: "q", In: "query", Style: "simple"}},
		{"query matrix", "/items", MCPOpenAPIParameter{PropertyName: "q", Name: "q", In: "query", Style: "matrix"}},
		{"query deepObject explode false", "/items", MCPOpenAPIParameter{PropertyName: "q", Name: "q", In: "query", Style: "deepObject", Explode: boolPtr(false)}},
		{"cookie location", "/items", MCPOpenAPIParameter{PropertyName: "sid", Name: "sid", In: "cookie", Required: true}},
	}
	for _, tc := range invalidCases {
		t.Run("invalid/"+tc.name, func(t *testing.T) {
			if makeBinding(tc.path, tc.param).Valid() {
				t.Fatalf("expected invalid binding for %+v", tc.param)
			}
		})
	}

	orig := makeBinding("/items", MCPOpenAPIParameter{PropertyName: "tags", Name: "tags", In: "query", Style: "pipeDelimited", Explode: boolPtr(false)})
	orig.Operations[0].OperationID = "listItems"
	orig.Operations[0].Description = "List items"
	orig.Operations[0].BodyMediaType = "application/json"
	orig.Operations[0].BodyProperty = "payload"
	orig.Operations[0].BodyIsRoot = true

	cloned := orig.Clone()
	if !reflect.DeepEqual(cloned.Operations[0], orig.Operations[0]) {
		t.Fatalf("MCPOpenAPIBinding.Clone operation mismatch:\ngot:  %+v\nwant: %+v", cloned.Operations[0], orig.Operations[0])
	}
	cloned.Operations[0].InputSchema[0] = '['
	cloned.Operations[0].Parameters[0].Name = "mutated"
	*cloned.Operations[0].Parameters[0].Explode = true
	if orig.Operations[0].InputSchema[0] != '{' {
		t.Fatal("MCPOpenAPIBinding.Clone shared InputSchema backing bytes")
	}
	if orig.Operations[0].Parameters[0].Name != "tags" {
		t.Fatal("MCPOpenAPIBinding.Clone shared Parameters slice")
	}
	if *orig.Operations[0].Parameters[0].Explode {
		t.Fatal("MCPOpenAPIBinding.Clone shared Explode pointer")
	}
}

func openAPIBenchmarkSnapshot(toolCount int) (Snapshot, string) {
	digest := strings.Repeat("a", 64)
	padding := strings.Repeat("x", 4<<10)
	schema := json.RawMessage(fmt.Sprintf(`{"type":"object","description":%q,"properties":{"id":{"type":"string"},"tag":{"type":"string"}},"required":["id"],"additionalProperties":false}`, padding))
	explodeFalse := false

	serverTools := make([]MCPTool, toolCount)
	ops := make([]MCPOpenAPIOperation, toolCount)
	pins := make([]agent.Tool, toolCount)
	for i := range toolCount {
		name := fmt.Sprintf("op_%03d", i)
		alias := ids.ToolAlias(mcpServerID, name)
		serverTools[i] = MCPTool{Name: name, Description: "OpenAPI benchmark tool", InputSchema: schema}
		ops[i] = MCPOpenAPIOperation{
			ToolName:    name,
			OperationID: name,
			Method:      "GET",
			Path:        fmt.Sprintf("/v1/items/{id}/%03d", i),
			Description: "OpenAPI benchmark tool",
			InputSchema: schema,
			Parameters: []MCPOpenAPIParameter{
				{PropertyName: "id", Name: "id", In: "path", Required: true},
				{PropertyName: "tag", Name: "tag", In: "query", Style: "form", Explode: &explodeFalse},
			},
		}
		pins[i] = agent.Tool{ServerID: mcpServerID, RevisionID: mcpServerRv, CatalogDigest: digest, Name: name, Alias: alias}
	}
	cred := mcpCredID
	price := "0.01"
	draft := agent.Draft{ProjectID: mcpProject, Name: "openapi-bench-tools", Toolset: &agent.Toolset{Tools: pins}}
	snapshot := Snapshot{
		Generation: Generation{ID: "0192cf87-d4ab-7f2e-a8b1-c2d3e4f50600", Ordinal: 1},
		Providers:  map[string]Provider{},
		Routes:     map[string]Route{},
		MCPServers: []MCPServer{{
			ID: mcpServerID, ProjectID: mcpProject, RevisionID: mcpServerRv,
			Endpoint: "https://api.example.test", Transport: MCPOpenAPI, Protocol: "2025-11-25",
			Digest: digest, CredentialID: &cred, UnitPrice: &price,
			OpenAPI: &MCPOpenAPIBinding{
				SpecURL:    "https://api.example.test/openapi.json",
				BaseURL:    "https://api.example.test",
				Operations: ops,
			},
			Tools: serverTools,
		}},
		AgentPublications: []agent.Revision{{
			ID: mcpRevision, PublicationID: mcpToolset, ProjectID: mcpProject,
			Kind: "toolset", Digest: agent.DraftDigest(draft), Definition: draft, Current: true,
		}},
	}
	targetAlias := ids.ToolAlias(mcpServerID, fmt.Sprintf("op_%03d", toolCount-1))
	return snapshot, targetAlias
}

func BenchmarkOpenAPIToolset(b *testing.B) {
	const toolCount = 128
	baseSnap, targetAlias := openAPIBenchmarkSnapshot(toolCount)
	view, err := baseSnap.CompiledView()
	if err != nil {
		b.Fatal(err)
	}

	b.Run("SnapshotCompile", func(b *testing.B) {
		b.ReportAllocs()
		b.ResetTimer()
		for b.Loop() {
			snap := baseSnap
			if err := snap.Compile(); err != nil {
				b.Fatal(err)
			}
		}
	})

	b.Run("MCPToolset", func(b *testing.B) {
		b.ReportAllocs()
		b.ResetTimer()
		for b.Loop() {
			res, ok := view.MCPToolset(mcpRevision)
			if !ok || len(res.Tools) != toolCount {
				b.Fatalf("unexpected resolution: %d, %v", len(res.Tools), ok)
			}
		}
	})

	b.Run("MCPToolsetLookup", func(b *testing.B) {
		b.ReportAllocs()
		b.ResetTimer()
		for b.Loop() {
			tool, status, ok := view.MCPToolsetLookup(mcpRevision, targetAlias)
			if !ok || status != MCPToolsetLookupFound || tool.Alias != targetAlias {
				b.Fatalf("unexpected lookup: %q, %v, %v", tool.Alias, status, ok)
			}
		}
	})
}

func TestSnapshotOpenAPICompiledHandleSharingAndIsolation(t *testing.T) {
	// Verify nil-safety on compiled handle and zero-value operation.
	var nilCompiled *CompiledMCPOpenAPIBinding
	if nilCompiled.SpecURL() != "" || nilCompiled.BaseURL() != "" || nilCompiled.OperationCount() != 0 {
		t.Fatal("nil CompiledMCPOpenAPIBinding returned non-empty metadata")
	}
	if _, ok := nilCompiled.LookupOperation("op"); ok {
		t.Fatal("nil CompiledMCPOpenAPIBinding resolved an operation")
	}
	for range nilCompiled.Operations() {
		t.Fatal("nil CompiledMCPOpenAPIBinding yielded an operation")
	}
	var zeroOp CompiledMCPOpenAPIOperation
	if zeroOp.ToolName() != "" || zeroOp.Method() != "" || zeroOp.Path() != "" || zeroOp.InputSchema() != nil || zeroOp.Parameters() != nil || zeroOp.ParameterCount() != 0 {
		t.Fatal("zero CompiledMCPOpenAPIOperation returned non-zero values")
	}
	if got := zeroOp.MappingOperation(); !reflect.DeepEqual(got, MCPOpenAPIOperation{}) {
		t.Fatalf("zero CompiledMCPOpenAPIOperation.MappingOperation() = %+v, want zero value", got)
	}

	snap, targetAlias := openAPIBenchmarkSnapshot(4)
	snap.MCPServers[0].OpenAPI.Operations[0].BodyMediaType = "application/json"
	snap.MCPServers[0].OpenAPI.Operations[0].BodyProperty = "payload"
	snap.MCPServers[0].OpenAPI.Operations[0].BodyIsRoot = true
	wantOp0 := snap.MCPServers[0].OpenAPI.Clone().Operations[0]

	view, err := snap.CompiledView()
	if err != nil {
		t.Fatalf("CompiledView: %v", err)
	}

	// Mutating the source snapshot after CompiledView must not affect the compiled view.
	snap.MCPServers[0].OpenAPI.Operations[0].InputSchema[0] = '['
	*snap.MCPServers[0].OpenAPI.Operations[0].Parameters[1].Explode = true

	res, ok := view.MCPToolset(mcpRevision)
	if !ok || len(res.Tools) != 4 {
		t.Fatalf("MCPToolset = (%d, %v), want (4, true)", len(res.Tools), ok)
	}
	handle := res.Tools[0].OpenAPI
	if handle == nil {
		t.Fatal("expected non-nil compiled OpenAPI handle")
	}
	for i := 1; i < len(res.Tools); i++ {
		if res.Tools[i].OpenAPI != handle {
			t.Fatalf("tool %d did not share compiled OpenAPI handle pointer with tool 0", i)
		}
	}
	if handle.SpecURL() != "https://api.example.test/openapi.json" || handle.BaseURL() != "https://api.example.test" || handle.OperationCount() != 4 {
		t.Fatalf("unexpected compiled handle metadata: spec=%q base=%q count=%d", handle.SpecURL(), handle.BaseURL(), handle.OperationCount())
	}

	// Mutating returned MCPToolsetTool fields and accessor copies must not corrupt the snapshot.
	tool, status, ok := view.MCPToolsetLookup(mcpRevision, targetAlias)
	if !ok || status != MCPToolsetLookupFound {
		t.Fatalf("MCPToolsetLookup = (%v, %v), want (Found, true)", status, ok)
	}
	if tool.OpenAPI != handle {
		t.Fatal("MCPToolsetLookup did not return the shared compiled OpenAPI handle")
	}
	tool.InputSchema[0] = '['
	*tool.UnitPrice = "99.99"
	*tool.CredentialID = mcpRevision

	op, found := tool.OpenAPI.LookupOperation("op_000")
	if !found {
		t.Fatal("LookupOperation(op_000) not found")
	}
	schemaCopy := op.InputSchema()
	schemaCopy[0] = '['
	paramsCopy := op.Parameters()
	paramsCopy[0].Name = "mutated"
	*paramsCopy[1].Explode = true
	mappingCopy := op.MappingOperation()
	if mappingCopy.InputSchema != nil {
		t.Fatalf("CompiledMCPOpenAPIOperation.MappingOperation() InputSchema = %q, want nil", mappingCopy.InputSchema)
	}
	wantMappingOp0 := wantOp0
	wantMappingOp0.InputSchema = nil
	if !reflect.DeepEqual(mappingCopy, wantMappingOp0) {
		t.Fatalf("CompiledMCPOpenAPIOperation.MappingOperation() mismatch:\ngot:  %+v\nwant: %+v", mappingCopy, wantMappingOp0)
	}
	mappingCopy.Parameters[0].Name = "mutated-mapping"
	*mappingCopy.Parameters[1].Explode = true

	fresh, status, ok := view.MCPToolsetLookup(mcpRevision, targetAlias)
	if !ok || status != MCPToolsetLookupFound {
		t.Fatalf("re-lookup = (%v, %v), want (Found, true)", status, ok)
	}
	if fresh.InputSchema[0] != '{' || *fresh.UnitPrice != "0.01" || *fresh.CredentialID != mcpCredID {
		t.Fatal("MCPToolsetLookup shares mutable tool fields with compiled snapshot")
	}
	freshOp, found := fresh.OpenAPI.LookupOperation("op_000")
	if !found {
		t.Fatal("re-lookup op_000 not found")
	}
	if freshOp.ToolName() != wantOp0.ToolName ||
		freshOp.OperationID() != wantOp0.OperationID ||
		freshOp.Method() != wantOp0.Method ||
		freshOp.Path() != wantOp0.Path ||
		freshOp.Description() != wantOp0.Description ||
		string(freshOp.InputSchema()) != string(wantOp0.InputSchema) ||
		!reflect.DeepEqual(freshOp.Parameters(), wantOp0.Parameters) ||
		freshOp.BodyMediaType() != wantOp0.BodyMediaType ||
		freshOp.BodyProperty() != wantOp0.BodyProperty ||
		freshOp.BodyIsRoot() != wantOp0.BodyIsRoot {
		t.Fatalf("CompiledMCPOpenAPIOperation did not preserve all 10 fields")
	}
	if freshOp.InputSchema()[0] != '{' {
		t.Fatal("CompiledMCPOpenAPIOperation.InputSchema exposed mutable backing bytes")
	}
	freshParams := freshOp.Parameters()
	if freshParams[0].Name != "id" || freshParams[1].Explode == nil || *freshParams[1].Explode {
		t.Fatalf("CompiledMCPOpenAPIOperation.Parameters exposed mutable state: %+v", freshParams)
	}
	var seqCount int
	for p := range freshOp.ParametersSeq() {
		seqCount++
		if p.Name() == "tag" {
			explodeVal, explodeSet := p.Explode()
			if !explodeSet || explodeVal {
				t.Fatalf("ParametersSeq Explode = (%v, %v), want (false, true)", explodeVal, explodeSet)
			}
		}
	}
	if seqCount != 2 {
		t.Fatalf("ParametersSeq yielded %d params, want 2", seqCount)
	}
}

func TestOpenAPIMCPToolsetLookupBoundedAllocs(t *testing.T) {
	const toolCount = 128
	snap, targetAlias := openAPIBenchmarkSnapshot(toolCount)
	view, err := snap.CompiledView()
	if err != nil {
		t.Fatalf("CompiledView: %v", err)
	}
	allocs := testing.AllocsPerRun(100, func() {
		tool, status, ok := view.MCPToolsetLookup(mcpRevision, targetAlias)
		if !ok || status != MCPToolsetLookupFound || tool.OpenAPI == nil {
			t.Fatalf("unexpected lookup: status=%v ok=%v openapi=%v", status, ok, tool.OpenAPI != nil)
		}
	})
	if allocs > 10 {
		t.Fatalf("MCPToolsetLookup allocated %.1f times per call on a %d-operation OpenAPI toolset, want <= 10 (possible MCPOpenAPIBinding.Clone regression)", allocs, toolCount)
	}
}
