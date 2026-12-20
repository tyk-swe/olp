package routing

import (
	"encoding/json"
	"fmt"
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
