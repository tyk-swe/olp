package mcp

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"

	"github.com/tyk-swe/olp/internal/domain/agent"
	"github.com/tyk-swe/olp/internal/domain/ids"
	"github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/identity/workload"
	"github.com/tyk-swe/olp/internal/mcp/accounting"
	"github.com/tyk-swe/olp/internal/mcp/messages"
	"github.com/tyk-swe/olp/internal/mcp/sessions"
	"github.com/tyk-swe/olp/internal/mcp/upstream"
	"github.com/tyk-swe/olp/internal/release"
	"github.com/tyk-swe/olp/internal/routing"
)

func TestPricingStateFor(t *testing.T) {
	str := func(v string) *string { return &v }
	cases := []struct {
		price *string
		want  accounting.PricingState
	}{
		{nil, accounting.PricingUnpriced},
		{str("0"), accounting.PricingFree},
		{str("0.00"), accounting.PricingFree},
		{str("0.01"), accounting.PricingPriced},
		{str("10"), accounting.PricingPriced},
	}
	for _, tc := range cases {
		if got := accounting.PricingStateFor(tc.price); got != tc.want {
			t.Errorf("accounting.PricingStateFor(%v) = %q, want %q", tc.price, got, tc.want)
		}
	}
}

func TestReservationAmountDefaultsToZero(t *testing.T) {
	var nilReservation *accounting.Reservation
	if got := nilReservation.Amount(); got != "0" {
		t.Errorf("nil reservation amount = %q, want 0", got)
	}
	if got := (&accounting.Reservation{}).Amount(); got != "0" {
		t.Errorf("unpriced reservation amount = %q, want 0", got)
	}
	price := "2.50"
	if got := (&accounting.Reservation{UnitPrice: &price}).Amount(); got != price {
		t.Errorf("priced reservation amount = %q, want %q", got, price)
	}
}

func TestResolvedToolsetLookupPrecedence(t *testing.T) {
	resolved := toolsetFromResolution("toolset", "rev", routing.MCPToolsetResolution{
		Tools:   []routing.MCPToolsetTool{{Alias: "live", Name: "live_tool"}, {Alias: "both", Name: "both_tool"}},
		Drifted: []routing.MCPDriftedTool{{Alias: "both"}, {Alias: "drifted"}},
		Invalid: []routing.MCPDriftedTool{{Alias: "invalid"}},
		Missing: []routing.MCPDriftedTool{{Alias: "gone"}},
	})
	cases := []struct {
		alias string
		want  toolLookup
		name  string
	}{
		{"live", toolFound, "live_tool"},
		{"both", toolFound, "both_tool"},
		{"drifted", toolDrifted, ""},
		{"invalid", toolInvalidSchema, ""},
		{"gone", toolServerMissing, ""},
		{"unknown", toolMissing, ""},
	}
	for _, tc := range cases {
		tool, got := resolved.lookup(tc.alias)
		if got != tc.want || tool.Name != tc.name {
			t.Errorf("lookup(%q) = (%q, %v), want (%q, %v)", tc.alias, tool.Name, got, tc.name, tc.want)
		}
	}
}

func TestResolvedToolsetListingFailure(t *testing.T) {
	drifted := resolvedToolset{drifted: []routing.MCPDriftedTool{{Alias: "a"}}, invalid: []routing.MCPDriftedTool{{Alias: "b"}}}
	if got := drifted.listingFailure(); got != errToolDefinitionChanged {
		t.Errorf("drifted listingFailure = %v, want tool definition changed", got)
	}
	invalid := resolvedToolset{invalid: []routing.MCPDriftedTool{{Alias: "b"}}}
	if got := invalid.listingFailure(); got != errToolSchemaInvalid {
		t.Errorf("invalid listingFailure = %v, want tool schema invalid", got)
	}
	missingOnly := resolvedToolset{missing: []routing.MCPDriftedTool{{Alias: "c"}}}
	if got := missingOnly.listingFailure(); got != nil {
		t.Errorf("missing-only listingFailure = %v, want nil", got)
	}
}

func TestToolResultResponses(t *testing.T) {
	resolved := resolvedToolset{id: "toolset", revisionID: "revision"}
	tool := routing.MCPToolsetTool{Alias: "lookup"}
	resText := "# Guide"
	resBlob := base64.StdEncoding.EncodeToString([]byte("raw"))
	resSize := int64(128)
	for _, tc := range []struct {
		name   string
		result upstream.ToolResult
	}{
		{name: "nil content"},
		{name: "empty content", result: upstream.ToolResult{Content: []upstream.ToolContent{}}},
		{name: "structured error", result: upstream.ToolResult{Content: []upstream.ToolContent{{Type: "text", Text: "result"}}, StructuredContent: json.RawMessage(`{"value":42}`), IsError: true}},
		{name: "resource and resource_link", result: upstream.ToolResult{
			Content: []upstream.ToolContent{
				{
					Type:        "resource",
					Resource:    &upstream.ResourceContents{URI: "file:///guide.md", MimeType: "text/markdown", Text: &resText, Meta: json.RawMessage(`{"source":"docs"}`)},
					Annotations: json.RawMessage(`{"audience":["assistant"]}`),
					Meta:        json.RawMessage(`{"trace":"t1"}`),
				},
				{
					Type:     "resource",
					Resource: &upstream.ResourceContents{URI: "file:///blob.bin", MimeType: "application/octet-stream", Blob: &resBlob},
				},
				{
					Type:        "resource_link",
					URI:         "https://example.com/spec.pdf",
					Name:        "spec.pdf",
					Title:       "Spec",
					Description: "Protocol spec",
					MimeType:    "application/pdf",
					Size:        &resSize,
					Icons:       []upstream.ResourceIcon{{Src: "https://example.com/icon.png", Sizes: []string{"48x48"}, Theme: "dark"}},
					Annotations: json.RawMessage(`{"priority":1}`),
					Meta:        json.RawMessage(`{"origin":"upstream"}`),
				},
			},
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			outcome := Execution{Outcome: Replayed{Receipt: Receipt{AttemptID: "attempt", DispatchID: "dispatch"}, Result: tc.result}}
			fresh, repeated := httptest.NewRecorder(), httptest.NewRecorder()
			writeToolResult(fresh, resolved, tool, tc.result, "attempt", "dispatch")
			writeExecution(repeated, resolved, tool, outcome)
			if fresh.Code != http.StatusOK || repeated.Code != fresh.Code || repeated.Body.String() != fresh.Body.String() {
				t.Fatalf("REST replay differs from fresh result: %s / %s", fresh.Body, repeated.Body)
			}
			var rest map[string]json.RawMessage
			if err := json.Unmarshal(fresh.Body.Bytes(), &rest); err != nil {
				t.Fatal(err)
			}
			content, err := json.Marshal(tc.result.Content)
			if err != nil {
				t.Fatal(err)
			}
			structured, err := json.Marshal(tc.result.StructuredContent)
			if err != nil {
				t.Fatal(err)
			}
			isError, err := json.Marshal(tc.result.IsError)
			if err != nil {
				t.Fatal(err)
			}
			want := map[string]json.RawMessage{
				"toolset_id": json.RawMessage(`"toolset"`), "toolset_revision_id": json.RawMessage(`"revision"`), "name": json.RawMessage(`"lookup"`),
				"attempt_id": json.RawMessage(`"attempt"`), "dispatch_id": json.RawMessage(`"dispatch"`),
				"content": content, "structured_content": structured, "is_error": isError,
			}
			if !reflect.DeepEqual(rest, want) {
				t.Fatalf("unexpected REST response: %s", fresh.Body)
			}
			rpcFresh, rpcRepeated := httptest.NewRecorder(), httptest.NewRecorder()
			writeSessionToolResult(rpcFresh, json.RawMessage(`7`), resolved, tc.result, "attempt", "dispatch")
			writeSessionExecution(rpcRepeated, json.RawMessage(`7`), resolved, outcome)
			if rpcFresh.Code != http.StatusOK || rpcRepeated.Code != rpcFresh.Code || rpcRepeated.Body.String() != rpcFresh.Body.String() {
				t.Fatalf("RPC replay differs from fresh result: %s / %s", rpcFresh.Body, rpcRepeated.Body)
			}
			var rpc struct {
				JSONRPC string                     `json:"jsonrpc"`
				ID      int                        `json:"id"`
				Result  map[string]json.RawMessage `json:"result"`
			}
			if err := json.Unmarshal(rpcFresh.Body.Bytes(), &rpc); err != nil {
				t.Fatal(err)
			}
			wantContent := func() json.RawMessage {
				if tc.result.Content == nil {
					return json.RawMessage(`[]`)
				}
				return content
			}()
			if rpc.JSONRPC != "2.0" || rpc.ID != 7 || string(rpc.Result["content"]) != string(wantContent) || string(rpc.Result["isError"]) != string(isError) {
				t.Fatalf("unexpected RPC response: %s", rpcFresh.Body)
			}
			if string(rpc.Result["structuredContent"]) != string(tc.result.StructuredContent) {
				t.Fatalf("unexpected RPC structured content: %s", rpcFresh.Body)
			}
			var meta map[string]string
			if err := json.Unmarshal(rpc.Result["_meta"], &meta); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(meta, map[string]string{"olp.attempt_id": "attempt", "olp.dispatch_id": "dispatch", "olp.toolset_id": "toolset", "olp.toolset_revision_id": "revision"}) {
				t.Fatalf("unexpected RPC metadata: %+v", meta)
			}
		})
	}
}

func TestUpstreamFailedResponses(t *testing.T) {
	resolved := resolvedToolset{id: "toolset", revisionID: "revision"}
	tool := routing.MCPToolsetTool{Alias: "lookup"}
	execution := Execution{
		Outcome: UpstreamFailed{
			Receipt: Receipt{AttemptID: "attempt", DispatchID: "dispatch"},
			Error:   &upstream.RPCError{Code: -32602, Message: "invalid query", Data: json.RawMessage(`{"field":"query"}`)},
		},
	}

	restRecorder := httptest.NewRecorder()
	writeExecution(restRecorder, resolved, tool, execution)
	if restRecorder.Code != http.StatusBadGateway {
		t.Fatalf("REST status = %d, want 502", restRecorder.Code)
	}
	var rest toolCallRefusal
	if err := json.Unmarshal(restRecorder.Body.Bytes(), &rest); err != nil {
		t.Fatal(err)
	}
	if rest.AttemptID != "attempt" || rest.DispatchID != "dispatch" || rest.Status != accounting.StatusUpstreamError ||
		rest.Error.Code != "upstream_error" || rest.Error.Type != "api_error" || rest.Error.Message != "invalid query" ||
		rest.Error.UpstreamCode == nil || *rest.Error.UpstreamCode != -32602 || string(rest.Error.UpstreamData) != `{"field":"query"}` {
		t.Fatalf("unexpected REST UpstreamFailed payload: %+v (raw=%s)", rest, restRecorder.Body.String())
	}

	rpcRecorder := httptest.NewRecorder()
	writeSessionExecution(rpcRecorder, json.RawMessage(`9`), resolved, execution)
	if rpcRecorder.Code != http.StatusOK {
		t.Fatalf("MCP session status = %d, want 200", rpcRecorder.Code)
	}
	var envelope struct {
		JSONRPC string `json:"jsonrpc"`
		ID      int    `json:"id"`
		Error   struct {
			Code    int          `json:"code"`
			Message string       `json:"message"`
			Data    rpcErrorData `json:"data"`
		} `json:"error"`
	}
	if err := json.Unmarshal(rpcRecorder.Body.Bytes(), &envelope); err != nil {
		t.Fatal(err)
	}
	if envelope.JSONRPC != "2.0" || envelope.ID != 9 || envelope.Error.Code != -32602 || envelope.Error.Message != "invalid query" ||
		envelope.Error.Data.Code != "upstream_error" || envelope.Error.Data.Status != string(accounting.StatusUpstreamError) ||
		envelope.Error.Data.AttemptID != "attempt" || envelope.Error.Data.DispatchID != "dispatch" ||
		string(envelope.Error.Data.UpstreamData) != `{"field":"query"}` {
		t.Fatalf("unexpected MCP session UpstreamFailed payload: %+v (raw=%s)", envelope, rpcRecorder.Body.String())
	}
}

func TestWorkflowCallUpstreamErrorAndResourceResult(t *testing.T) {
	const (
		projectID  = "0192cf87-d4ab-7f2e-a8b1-c2d3e4f50611"
		serverID   = "0192cf87-d4ab-7f2e-a8b1-c2d3e4f50612"
		serverRev  = "0192cf87-d4ab-7f2e-a8b1-c2d3e4f50613"
		toolsetID  = "0192cf87-d4ab-7f2e-a8b1-c2d3e4f50614"
		toolsetRev = "0192cf87-d4ab-7f2e-a8b1-c2d3e4f50615"
	)
	newWorkflowServer := func(t *testing.T, peer upstream.Upstream) (*Server, *release.Release, WorkflowTool) {
		t.Helper()
		catalog, err := upstream.CertifyCatalog(t.Context(), peer, nil)
		if err != nil {
			t.Fatal(err)
		}
		alias := ids.ToolAlias(serverID, "lookup")
		schema := json.RawMessage(`{"type":"object"}`)
		snapshot := routing.Snapshot{
			Generation: routing.Generation{ID: "0192cf87-d4ab-7f2e-a8b1-c2d3e4f50619", Ordinal: 1},
			MCPServers: []routing.MCPServer{{
				ID: serverID, ProjectID: projectID, RevisionID: serverRev,
				Endpoint: "https://tools.example.test/mcp", Protocol: messages.SupportedProtocols()[0],
				Digest: catalog.Digest,
				Tools:  []routing.MCPTool{{Name: "lookup", Description: "Look up", InputSchema: schema}},
			}},
		}
		draft := agent.Draft{
			ProjectID: projectID, Name: "tools",
			Toolset: &agent.Toolset{Tools: []agent.Tool{{
				ServerID: serverID, RevisionID: serverRev, CatalogDigest: catalog.Digest,
				Name: "lookup", Alias: alias, Classification: "read_only",
			}}},
		}
		snapshot.AgentPublications = []agent.Revision{{
			ID: toolsetRev, PublicationID: toolsetID, ProjectID: projectID,
			Kind: "toolset", Digest: agent.DraftDigest(draft), Definition: draft, Current: true,
		}}
		rel, err := release.NewRelease("0192cf87-d4ab-7f2e-a8b1-c2d3e4f50620", 1, &snapshot, nil)
		if err != nil {
			t.Fatal(err)
		}
		fixture := newExecutionFixture(t, executionScenario{})
		fixture.executor.connect = func(context.Context, string, []byte, upstream.TransportOptions) (upstream.Upstream, error) {
			return peer, nil
		}
		srv := New(ServerOptions{Runtime: workflowTestRuntime{rel: rel}, Executor: fixture.executor})
		return srv, rel, WorkflowTool{ToolsetID: toolsetID, RevisionID: toolsetRev, Definition: routing.MCPToolsetTool{Alias: alias}}
	}

	project := projectID
	auth := authority.Authority{ID: "principal", ProjectID: &project}

	t.Run("upstream rpc error returns workflow upstream_error", func(t *testing.T) {
		peer := workflowTestPeer{rpcErr: &upstream.RPCError{Code: -32602, Message: "bad argument"}}
		srv, rel, tool := newWorkflowServer(t, peer)
		_, err := srv.Call(t.Context(), WorkflowCall{
			Authority: auth, Release: rel, Tool: tool, RunID: "run-1", Ordinal: 1, CallID: "call-1", Arguments: json.RawMessage(`{}`),
		})
		wfErr, ok := errors.AsType[*WorkflowError](err)
		if !ok || wfErr.Status != http.StatusBadGateway || wfErr.Code != "upstream_error" || wfErr.Message != "bad argument" {
			t.Fatalf("Server.Call err = %v, want WorkflowError(502, upstream_error, bad argument)", err)
		}
	})

	t.Run("resource-bearing ToolResult marshals cleanly", func(t *testing.T) {
		resText := "embedded"
		size := int64(12)
		peer := workflowTestPeer{
			result: upstream.ToolResult{
				Content: []upstream.ToolContent{
					{Type: "resource", Resource: &upstream.ResourceContents{URI: "file:///a.txt", MimeType: "text/plain", Text: &resText}},
					{Type: "resource_link", URI: "https://example.com/a.txt", Name: "a.txt", Size: &size},
				},
			},
		}
		srv, rel, tool := newWorkflowServer(t, peer)
		raw, err := srv.Call(t.Context(), WorkflowCall{
			Authority: auth, Release: rel, Tool: tool, RunID: "run-1", Ordinal: 1, CallID: "call-2", Arguments: json.RawMessage(`{}`),
		})
		if err != nil {
			t.Fatalf("Server.Call: %v", err)
		}
		var decoded struct {
			Content []map[string]any `json:"content"`
		}
		if err := json.Unmarshal(raw, &decoded); err != nil {
			t.Fatalf("unmarshal workflow result: %v", err)
		}
		if len(decoded.Content) != 2 || decoded.Content[0]["type"] != "resource" || decoded.Content[1]["type"] != "resource_link" || decoded.Content[1]["uri"] != "https://example.com/a.txt" {
			t.Fatalf("unexpected workflow result: %s", raw)
		}
	})
}

type workflowTestPeer struct {
	result upstream.ToolResult
	rpcErr *upstream.RPCError
}

func (p workflowTestPeer) Protocol() string { return messages.SupportedProtocols()[0] }
func (p workflowTestPeer) ListTools(context.Context, string) (upstream.ToolList, error) {
	return upstream.ToolList{Tools: []upstream.ListedTool{{Name: "lookup", Description: "Look up", InputSchema: json.RawMessage(`{"type":"object"}`)}}}, nil
}
func (p workflowTestPeer) CallTool(context.Context, string, json.RawMessage) (upstream.ToolResult, error) {
	if p.rpcErr != nil {
		return upstream.ToolResult{}, p.rpcErr
	}
	return p.result, nil
}
func (p workflowTestPeer) ListChanged() bool     { return false }
func (p workflowTestPeer) Close(context.Context) {}

type workflowTestRuntime struct{ rel *release.Release }

func (r workflowTestRuntime) Authenticate(string) (*authority.Authority, error) {
	return nil, errors.New("unused")
}
func (r workflowTestRuntime) AuthenticateDelegation(context.Context, string, string) (*authority.Authority, error) {
	return nil, errors.New("unused")
}
func (r workflowTestRuntime) ReauthenticateDelegation(context.Context, string, string) (*authority.Authority, error) {
	return nil, errors.New("unused")
}
func (r workflowTestRuntime) AuthenticateTaskCapability(context.Context, string) (*authority.Authority, error) {
	return nil, errors.New("unused")
}
func (r workflowTestRuntime) VerifyEntraUser(context.Context, string, authority.Authority, string, string) (workload.UserAssertion, error) {
	return workload.UserAssertion{}, errors.New("unused")
}
func (r workflowTestRuntime) Release() *release.Release { return r.rel }
func (r workflowTestRuntime) AuthorizeAgentResource(authority.Authority, string, string, string, string) error {
	return nil
}
func (r workflowTestRuntime) AuthorizeMCPTool(authority.Authority, string, string, string, string, string) error {
	return nil
}

func TestSharedSessionRejectsOtherIdentities(t *testing.T) {
	issuer := "issuer"
	binding := func(installation, project, individual, delegation string) sessions.Binding {
		return sessions.BindingOf(authority.Authority{ID: "key", InstallationID: installation, ProjectID: &project, WorkloadIssuerID: &issuer, WorkloadDigest: "workload", EndUserDigest: individual, DelegationTokenDigest: delegation})
	}
	owner := binding("installation", "project", "person", "delegation")
	store, err := sessions.New(&sessionReplySource{}, "test")
	if err != nil {
		t.Fatal(err)
	}
	created, err := store.Create(t.Context(), sessions.Record{ID: "session", Binding: owner, Protocol: messages.SupportedProtocols()[0], ToolsetID: "toolset", ToolsetRevisionID: "revision", ReleaseID: "release"})
	if err != nil || !created {
		t.Fatalf("create session: %v, %v", created, err)
	}
	record, found, err := store.Access(t.Context(), "session", owner)
	if err != nil || !found || record.ToolsetID != "toolset" || record.ToolsetRevisionID != "revision" {
		t.Fatalf("owner could not recover its pinned session: %+v, %v", record, err)
	}
	for _, stranger := range []sessions.Binding{
		binding("other", "project", "person", "delegation"),
		binding("installation", "other", "person", "delegation"),
		binding("installation", "project", "other", "delegation"),
		binding("installation", "project", "person", "other"),
	} {
		if _, found, err := store.Access(t.Context(), "session", stranger); err != nil || found {
			t.Fatalf("session accepted another identity: found %v, error %v", found, err)
		}
	}
}

type sessionReplySource struct{ fields []any }

func (s *sessionReplySource) Do(_ context.Context, args ...string) (any, error) {
	if len(args) < 15 {
		return s.fields, nil
	}
	s.fields = []any{
		"installation_id", args[8], "project_id", args[9], "principal_digest", args[10],
		"protocol", args[11], "toolset_id", args[12], "toolset_revision_id", args[13], "release_id", args[14],
		"initialized", "0",
	}
	return int64(1), nil
}
