package mcp

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/tyk-swe/olp/internal/domain/agent"
	"github.com/tyk-swe/olp/internal/domain/ids"
	"github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/identity/workload"
	"github.com/tyk-swe/olp/internal/mcp/accounting"
	"github.com/tyk-swe/olp/internal/mcp/messages"
	"github.com/tyk-swe/olp/internal/mcp/sessions"
	"github.com/tyk-swe/olp/internal/mcp/upstream"
	"github.com/tyk-swe/olp/internal/platform/secrets"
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
			writeSessionToolResult(rpcFresh, json.RawMessage(`7`), resolved, "", false, tc.result, "attempt", "dispatch")
			writeSessionExecution(rpcRepeated, json.RawMessage(`7`), resolved, "", false, outcome)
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

func TestSessionToolResultMergesUpstreamMetaAndPreservesBlockMetadata(t *testing.T) {
	resolved := resolvedToolset{id: "toolset", revisionID: "revision"}
	mediaData := base64.StdEncoding.EncodeToString([]byte("bytes"))
	result := upstream.ToolResult{
		Content: []upstream.ToolContent{
			{
				Type:        "text",
				Text:        "hello",
				Annotations: json.RawMessage(`{"audience":["user"],"priority":0.5}`),
				Meta:        json.RawMessage(`{"source":"upstream"}`),
			},
			{
				Type:     "image",
				Data:     mediaData,
				MimeType: "image/png",
				Meta:     json.RawMessage(`{"trace":"img-1"}`),
			},
			{
				Type:        "audio",
				Data:        mediaData,
				MimeType:    "audio/wav",
				Annotations: json.RawMessage(`{"audience":["assistant"]}`),
			},
		},
		Meta: json.RawMessage(`{
			"upstream.trace": "tr_123",
			"upstream.count": 42,
			"upstream.nested": {"ok": true},
			"olp.attempt_id": "spoofed_attempt",
			"olp.dispatch_id": "spoofed_dispatch",
			"olp.toolset_id": "spoofed_toolset",
			"olp.toolset_revision_id": "spoofed_revision"
		}`),
	}

	outcome := Execution{Outcome: Replayed{Receipt: Receipt{AttemptID: "attempt", DispatchID: "dispatch"}, Result: result}}
	rpcFresh, rpcRepeated := httptest.NewRecorder(), httptest.NewRecorder()
	writeSessionToolResult(rpcFresh, json.RawMessage(`9`), resolved, "", false, result, "attempt", "dispatch")
	writeSessionExecution(rpcRepeated, json.RawMessage(`9`), resolved, "", false, outcome)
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

	var meta map[string]any
	if err := json.Unmarshal(rpc.Result["_meta"], &meta); err != nil {
		t.Fatal(err)
	}
	wantMeta := map[string]any{
		"upstream.trace":          "tr_123",
		"upstream.count":          float64(42),
		"upstream.nested":         map[string]any{"ok": true},
		"olp.attempt_id":          "attempt",
		"olp.dispatch_id":         "dispatch",
		"olp.toolset_id":          "toolset",
		"olp.toolset_revision_id": "revision",
	}
	if !reflect.DeepEqual(meta, wantMeta) {
		t.Fatalf("merged _meta = %#v, want %#v", meta, wantMeta)
	}

	var content []map[string]json.RawMessage
	if err := json.Unmarshal(rpc.Result["content"], &content); err != nil {
		t.Fatal(err)
	}
	if len(content) != 3 {
		t.Fatalf("len(content) = %d, want 3", len(content))
	}
	if string(content[0]["annotations"]) != `{"audience":["user"],"priority":0.5}` || string(content[0]["_meta"]) != `{"source":"upstream"}` {
		t.Fatalf("text block lost metadata: %s", rpc.Result["content"])
	}
	if _, hasAnn := content[1]["annotations"]; hasAnn || string(content[1]["_meta"]) != `{"trace":"img-1"}` {
		t.Fatalf("image block metadata mismatch: %s", rpc.Result["content"])
	}
	if string(content[2]["annotations"]) != `{"audience":["assistant"]}` {
		t.Fatalf("audio block lost annotations: %s", rpc.Result["content"])
	}
	if _, hasMeta := content[2]["_meta"]; hasMeta {
		t.Fatalf("audio block unexpectedly included _meta: %s", rpc.Result["content"])
	}

	nullMetaRec := httptest.NewRecorder()
	writeSessionToolResult(nullMetaRec, json.RawMessage(`10`), resolved, "", false, upstream.ToolResult{Meta: json.RawMessage(`null`)}, "attempt", "dispatch")
	var nullRPC struct {
		Result struct {
			Meta map[string]string `json:"_meta"`
		} `json:"result"`
	}
	if err := json.Unmarshal(nullMetaRec.Body.Bytes(), &nullRPC); err != nil {
		t.Fatal(err)
	}
	wantOnlyOLP := map[string]string{
		"olp.attempt_id":          "attempt",
		"olp.dispatch_id":         "dispatch",
		"olp.toolset_id":          "toolset",
		"olp.toolset_revision_id": "revision",
	}
	if !reflect.DeepEqual(nullRPC.Result.Meta, wantOnlyOLP) {
		t.Fatalf("null upstream _meta produced %+v, want %+v", nullRPC.Result.Meta, wantOnlyOLP)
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
	writeSessionExecution(rpcRecorder, json.RawMessage(`9`), resolved, "", false, execution)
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
func (p workflowTestPeer) Capabilities() upstream.Capabilities {
	return upstream.Capabilities{Tools: true}
}
func (p workflowTestPeer) ListTools(context.Context, string) (upstream.ToolList, error) {
	return upstream.ToolList{Tools: []upstream.ListedTool{{Name: "lookup", Description: "Look up", InputSchema: json.RawMessage(`{"type":"object"}`)}}}, nil
}
func (p workflowTestPeer) CallTool(context.Context, string, json.RawMessage) (upstream.ToolResult, error) {
	if p.rpcErr != nil {
		return upstream.ToolResult{}, p.rpcErr
	}
	return p.result, nil
}
func (p workflowTestPeer) ListResources(context.Context, string) (upstream.ResourceList, error) {
	return upstream.ResourceList{}, upstream.ErrTransport
}
func (p workflowTestPeer) ListResourceTemplates(context.Context, string) (upstream.ResourceTemplateList, error) {
	return upstream.ResourceTemplateList{}, upstream.ErrTransport
}
func (p workflowTestPeer) ReadResource(context.Context, string) (upstream.ReadResourceResult, error) {
	return upstream.ReadResourceResult{}, upstream.ErrTransport
}
func (p workflowTestPeer) ListPrompts(context.Context, string) (upstream.PromptList, error) {
	return upstream.PromptList{}, upstream.ErrTransport
}
func (p workflowTestPeer) GetPrompt(context.Context, string, map[string]string) (upstream.GetPromptResult, error) {
	return upstream.GetPromptResult{}, upstream.ErrTransport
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

type stubMCPRuntime struct {
	rel             *release.Release
	authResourceErr error
	authMCPToolErr  error
}

func (r *stubMCPRuntime) AuthenticateTaskCapability(context.Context, string) (*authority.Authority, error) {
	return nil, errors.New("unused")
}

func (r *stubMCPRuntime) ReauthenticateDelegation(context.Context, string, string) (*authority.Authority, error) {
	return nil, errors.New("unused")
}

func (r *stubMCPRuntime) Authenticate(string) (*authority.Authority, error) {
	return nil, errors.New("unused")
}

func (r *stubMCPRuntime) Release() *release.Release {
	return r.rel
}

func (r *stubMCPRuntime) AuthorizeAgentResource(authority.Authority, string, string, string, string) error {
	return r.authResourceErr
}

func (r *stubMCPRuntime) AuthorizeMCPTool(authority.Authority, string, string, string, string, string) error {
	return r.authMCPToolErr
}

const (
	testMCPProjectID        = "0192cf87-d4ab-7f2e-a8b1-c2d3e4f50701"
	testMCPLiveServerID     = "0192cf87-d4ab-7f2e-a8b1-c2d3e4f50702"
	testMCPLiveServerRev    = "0192cf87-d4ab-7f2e-a8b1-c2d3e4f50703"
	testMCPDriftedServerID  = "0192cf87-d4ab-7f2e-a8b1-c2d3e4f50704"
	testMCPDriftedServerRev = "0192cf87-d4ab-7f2e-a8b1-c2d3e4f50705"
	testMCPMissingServerID  = "0192cf87-d4ab-7f2e-a8b1-c2d3e4f50706"
	testMCPMissingServerRev = "0192cf87-d4ab-7f2e-a8b1-c2d3e4f50707"
	testMCPToolsetID        = "0192cf87-d4ab-7f2e-a8b1-c2d3e4f50708"
	testMCPRevisionID       = "0192cf87-d4ab-7f2e-a8b1-c2d3e4f50709"
	testMCPReleaseID        = "0192cf87-d4ab-7f2e-a8b1-c2d3e4f50710"
)

var testMCPValidSchema = json.RawMessage(`{"type":"object","properties":{"query":{"type":"string"}},"required":["query"],"additionalProperties":false}`)

func newTestMCPRelease(t testing.TB, servers []routing.MCPServer, revisions []agent.Revision) *release.Release {
	t.Helper()
	snap := &routing.Snapshot{
		Generation:        routing.Generation{ID: testMCPReleaseID, Ordinal: 1},
		Providers:         map[string]routing.Provider{},
		Routes:            map[string]routing.Route{},
		MCPServers:        servers,
		AgentPublications: revisions,
	}
	rel, err := release.NewRelease(testMCPReleaseID, 1, snap, nil)
	if err != nil {
		t.Fatalf("new release: %v", err)
	}
	return rel
}

func testMCPAuthority() authority.Authority {
	project := testMCPProjectID
	return authority.Authority{
		ID:             "key-1",
		InstallationID: "inst-1",
		ProjectID:      &project,
	}
}

func newMixedToolsetRelease(t testing.TB, pins []agent.Tool) *release.Release {
	t.Helper()
	digest := strings.Repeat("a", 64)
	otherDigest := strings.Repeat("b", 64)
	servers := []routing.MCPServer{
		{
			ID: testMCPLiveServerID, ProjectID: testMCPProjectID, RevisionID: testMCPLiveServerRev,
			Endpoint: "https://live.example.test/mcp", Protocol: "2025-11-25", Digest: digest,
			Tools: []routing.MCPTool{
				{Name: "lookup", Description: "Look up", InputSchema: testMCPValidSchema},
				{Name: "mutate", Description: "Mutate", InputSchema: testMCPValidSchema},
				{Name: "bad_schema", Description: "Bad schema", InputSchema: json.RawMessage(`{"type":"string"}`)},
			},
		},
		{
			ID: testMCPDriftedServerID, ProjectID: testMCPProjectID, RevisionID: testMCPDriftedServerRev,
			Endpoint: "https://drifted.example.test/mcp", Protocol: "2025-11-25", Digest: otherDigest,
			Tools: []routing.MCPTool{{Name: "lookup", Description: "Drifted", InputSchema: testMCPValidSchema}},
		},
	}
	draft := agent.Draft{ProjectID: testMCPProjectID, Name: "mixed", Toolset: &agent.Toolset{Tools: pins}}
	revisions := []agent.Revision{{
		ID: testMCPRevisionID, PublicationID: testMCPToolsetID, ProjectID: testMCPProjectID,
		Kind: "toolset", Digest: agent.DraftDigest(draft), Definition: draft, Current: true,
	}}
	return newTestMCPRelease(t, servers, revisions)
}

func TestGrantEnrollmentBoundsRequestBody(t *testing.T) {
	individual := testMCPAuthority()
	issuer := "https://issuer.example.test"
	individual.WorkloadIssuerID, individual.EndUserDigest = &issuer, "end-user-digest"
	individual.Policy = authority.KeyPolicy{Scopes: []string{"tools"}}
	mux := http.NewServeMux()
	New(ServerOptions{Runtime: &stubStreamableRuntime{auth: &individual, rel: newTestMCPRelease(t, nil, nil)}}).Register(mux)
	body := `{"toolset_id":"` + testMCPToolsetID + `","pad":"` + strings.Repeat("a", maxCallBodyBytes) + `"}`
	request := httptest.NewRequest(http.MethodPost, "/v1/mcp/servers/"+testMCPLiveServerID+"/grant-enrollments", strings.NewReader(body))
	request.Header.Set("Authorization", "Bearer test-secret")
	response := httptest.NewRecorder()
	mux.ServeHTTP(response, request)
	if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), `"invalid_request"`) {
		t.Fatalf("oversized enrollment = %d %s, want 400 invalid_request", response.Code, response.Body.String())
	}
}

func TestPrepareCallLookupAndDriftParity(t *testing.T) {
	digest := strings.Repeat("a", 64)
	auth := testMCPAuthority()
	liveAlias := ids.ToolAlias(testMCPLiveServerID, "lookup")
	driftedAlias := ids.ToolAlias(testMCPDriftedServerID, "lookup")
	invalidAlias := ids.ToolAlias(testMCPLiveServerID, "bad_schema")
	missingAlias := ids.ToolAlias(testMCPMissingServerID, "gone")

	t.Run("authorized lookup states", func(t *testing.T) {
		rel := newMixedToolsetRelease(t, []agent.Tool{
			{ServerID: testMCPLiveServerID, RevisionID: testMCPLiveServerRev, CatalogDigest: digest, Name: "lookup", Alias: liveAlias, Classification: "read_only"},
			{ServerID: testMCPDriftedServerID, RevisionID: testMCPDriftedServerRev, CatalogDigest: digest, Name: "lookup", Alias: driftedAlias},
			{ServerID: testMCPLiveServerID, RevisionID: testMCPLiveServerRev, CatalogDigest: digest, Name: "bad_schema", Alias: invalidAlias},
			{ServerID: testMCPMissingServerID, RevisionID: testMCPMissingServerRev, CatalogDigest: digest, Name: "gone", Alias: missingAlias},
		})
		server := New(ServerOptions{Runtime: &stubMCPRuntime{rel: rel}})

		prepared, failure := server.prepareCall(auth, rel.Snapshot(), callRequest{ToolsetID: testMCPToolsetID, Name: liveAlias, Arguments: json.RawMessage(`{"query":"ok"}`)})
		if failure != nil || prepared.tool.Alias != liveAlias || prepared.resolved.id != testMCPToolsetID || prepared.resolved.revisionID != testMCPRevisionID {
			t.Fatalf("prepareCall(live) = (%+v, %+v)", prepared, failure)
		}
		if _, failure := server.prepareCall(auth, rel.Snapshot(), callRequest{ToolsetID: testMCPToolsetID, Name: liveAlias, Arguments: json.RawMessage(`{}`)}); failure == nil || failure.code != "invalid_tool_arguments" || failure.status != http.StatusUnprocessableEntity {
			t.Fatalf("prepareCall(invalid args) = %+v, want 422 invalid_tool_arguments", failure)
		}
		for _, tc := range []struct {
			alias string
			want  *apiError
		}{
			{driftedAlias, errToolDefinitionChanged},
			{invalidAlias, errToolSchemaInvalid},
			{missingAlias, errToolNotFound},
			{"unknown", errToolNotFound},
		} {
			if _, failure := server.prepareCall(auth, rel.Snapshot(), callRequest{ToolsetID: testMCPToolsetID, Name: tc.alias}); failure != tc.want {
				t.Errorf("prepareCall(%q) failure = %+v, want %+v", tc.alias, failure, tc.want)
			}
		}
	})

	t.Run("drift-scoped partial vs empty vs missing", func(t *testing.T) {
		partialRel := newMixedToolsetRelease(t, []agent.Tool{
			{ServerID: testMCPLiveServerID, RevisionID: testMCPLiveServerRev, CatalogDigest: digest, Name: "lookup", Alias: liveAlias},
			{ServerID: testMCPDriftedServerID, RevisionID: testMCPDriftedServerRev, CatalogDigest: digest, Name: "lookup", Alias: driftedAlias},
		})
		server := New(ServerOptions{Runtime: &stubMCPRuntime{rel: partialRel, authResourceErr: errors.New("denied")}})
		if prepared, failure := server.prepareCall(auth, partialRel.Snapshot(), callRequest{ToolsetID: testMCPToolsetID, Name: liveAlias, Arguments: json.RawMessage(`{"query":"ok"}`)}); failure != nil || prepared.tool.Alias != liveAlias {
			t.Fatalf("partial drift live call = (%+v, %+v)", prepared, failure)
		}
		if _, failure := server.prepareCall(auth, partialRel.Snapshot(), callRequest{ToolsetID: testMCPToolsetID, Name: driftedAlias}); failure != errToolDefinitionChanged {
			t.Fatalf("partial drift drifted call = %+v, want errToolDefinitionChanged", failure)
		}

		allDriftedRel := newMixedToolsetRelease(t, []agent.Tool{
			{ServerID: testMCPDriftedServerID, RevisionID: testMCPDriftedServerRev, CatalogDigest: digest, Name: "lookup", Alias: driftedAlias},
		})
		allDriftedServer := New(ServerOptions{Runtime: &stubMCPRuntime{rel: allDriftedRel, authResourceErr: errors.New("denied")}})
		if _, failure := allDriftedServer.prepareCall(auth, allDriftedRel.Snapshot(), callRequest{ToolsetID: testMCPToolsetID, Name: driftedAlias}); failure != errToolDefinitionChanged {
			t.Fatalf("all-drifted call = %+v, want errToolDefinitionChanged", failure)
		}

		missingRel := newMixedToolsetRelease(t, []agent.Tool{
			{ServerID: testMCPDriftedServerID, RevisionID: testMCPDriftedServerRev, CatalogDigest: digest, Name: "lookup", Alias: driftedAlias},
			{ServerID: testMCPMissingServerID, RevisionID: testMCPMissingServerRev, CatalogDigest: digest, Name: "gone", Alias: missingAlias},
		})
		missingServer := New(ServerOptions{Runtime: &stubMCPRuntime{rel: missingRel, authResourceErr: errors.New("denied")}})
		if _, failure := missingServer.prepareCall(auth, missingRel.Snapshot(), callRequest{ToolsetID: testMCPToolsetID, Name: driftedAlias}); failure != errToolsetNotFound {
			t.Fatalf("drifted+missing unauthorized call = %+v, want errToolsetNotFound", failure)
		}

		staleServer := New(ServerOptions{Runtime: &stubMCPRuntime{rel: partialRel, authResourceErr: release.ErrStaleAuthority}})
		if _, failure := staleServer.prepareCall(auth, partialRel.Snapshot(), callRequest{ToolsetID: testMCPToolsetID, Name: liveAlias}); failure == nil || failure.status != http.StatusServiceUnavailable {
			t.Fatalf("stale authority call = %+v, want 503", failure)
		}
	})
}

func TestSessionPingAndCallToolParity(t *testing.T) {
	digest := strings.Repeat("a", 64)
	auth := testMCPAuthority()
	liveAlias := ids.ToolAlias(testMCPLiveServerID, "lookup")
	driftedAlias := ids.ToolAlias(testMCPDriftedServerID, "lookup")
	invalidAlias := ids.ToolAlias(testMCPLiveServerID, "bad_schema")
	missingAlias := ids.ToolAlias(testMCPMissingServerID, "gone")
	binding := sessions.BindingOf(auth)
	current := sessions.Record{
		ID:                "sess-1",
		Binding:           binding,
		Protocol:          messages.SupportedProtocols()[0],
		ToolsetID:         testMCPToolsetID,
		ToolsetRevisionID: testMCPRevisionID,
		ReleaseID:         testMCPReleaseID,
		Initialized:       true,
	}

	decodeRPC := func(t *testing.T, rec *httptest.ResponseRecorder) (hasResult bool, code int, errCode string) {
		t.Helper()
		var body struct {
			Result json.RawMessage `json:"result"`
			Error  *struct {
				Code int `json:"code"`
				Data struct {
					Code string `json:"code"`
				} `json:"data"`
			} `json:"error"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatalf("unmarshal rpc response %q: %v", rec.Body.String(), err)
		}
		if body.Error != nil {
			return false, body.Error.Code, body.Error.Data.Code
		}
		return len(body.Result) > 0, 0, ""
	}

	t.Run("ping authorization and drift", func(t *testing.T) {
		rel := newMixedToolsetRelease(t, []agent.Tool{
			{ServerID: testMCPLiveServerID, RevisionID: testMCPLiveServerRev, CatalogDigest: digest, Name: "lookup", Alias: liveAlias},
			{ServerID: testMCPDriftedServerID, RevisionID: testMCPDriftedServerRev, CatalogDigest: digest, Name: "lookup", Alias: driftedAlias},
		})
		pingMsg := messages.Message{Kind: messages.RequestMessage, ID: json.RawMessage(`1`), Method: "ping"}
		req := httptest.NewRequest(http.MethodPost, "/mcp", nil)

		rec := httptest.NewRecorder()
		New(ServerOptions{Runtime: &stubMCPRuntime{rel: rel}}).serveSessionRequest(rec, req, auth, current, pingMsg)
		if ok, code, errCode := decodeRPC(t, rec); !ok {
			t.Fatalf("authorized ping failed: code=%d err=%s", code, errCode)
		}

		rec = httptest.NewRecorder()
		New(ServerOptions{Runtime: &stubMCPRuntime{rel: rel, authResourceErr: errors.New("denied")}}).serveSessionRequest(rec, req, auth, current, pingMsg)
		if ok, code, errCode := decodeRPC(t, rec); !ok {
			t.Fatalf("drift-scoped partial ping failed: code=%d err=%s", code, errCode)
		}

		allDriftedRel := newMixedToolsetRelease(t, []agent.Tool{
			{ServerID: testMCPDriftedServerID, RevisionID: testMCPDriftedServerRev, CatalogDigest: digest, Name: "lookup", Alias: driftedAlias},
		})
		rec = httptest.NewRecorder()
		New(ServerOptions{Runtime: &stubMCPRuntime{rel: allDriftedRel, authResourceErr: errors.New("denied")}}).serveSessionRequest(rec, req, auth, current, pingMsg)
		if ok, _, errCode := decodeRPC(t, rec); ok || errCode != "tool_definition_changed" {
			t.Fatalf("all-drifted ping = (ok=%v, err=%q), want tool_definition_changed", ok, errCode)
		}

		rec = httptest.NewRecorder()
		New(ServerOptions{Runtime: &stubMCPRuntime{rel: rel, authResourceErr: errors.New("denied"), authMCPToolErr: errors.New("denied")}}).serveSessionRequest(rec, req, auth, current, pingMsg)
		if ok, _, errCode := decodeRPC(t, rec); ok || errCode != "toolset_not_found" {
			t.Fatalf("unauthorized ping = (ok=%v, err=%q), want toolset_not_found", ok, errCode)
		}
	})

	t.Run("sessionCallTool lookup states", func(t *testing.T) {
		rel := newMixedToolsetRelease(t, []agent.Tool{
			{ServerID: testMCPLiveServerID, RevisionID: testMCPLiveServerRev, CatalogDigest: digest, Name: "lookup", Alias: liveAlias},
			{ServerID: testMCPDriftedServerID, RevisionID: testMCPDriftedServerRev, CatalogDigest: digest, Name: "lookup", Alias: driftedAlias},
			{ServerID: testMCPLiveServerID, RevisionID: testMCPLiveServerRev, CatalogDigest: digest, Name: "bad_schema", Alias: invalidAlias},
			{ServerID: testMCPMissingServerID, RevisionID: testMCPMissingServerRev, CatalogDigest: digest, Name: "gone", Alias: missingAlias},
		})
		server := New(ServerOptions{Runtime: &stubMCPRuntime{rel: rel}})
		req := httptest.NewRequest(http.MethodPost, "/mcp", nil)

		for _, tc := range []struct {
			name     string
			params   string
			wantCode int
			wantErr  string
		}{
			{"drifted", fmt.Sprintf(`{"name":%q,"_meta":{"olp.call_id":"call-1"}}`, driftedAlias), rpcServerError, "tool_definition_changed"},
			{"invalid", fmt.Sprintf(`{"name":%q,"_meta":{"olp.call_id":"call-1"}}`, invalidAlias), rpcServerError, "tool_schema_invalid"},
			{"missing", fmt.Sprintf(`{"name":%q,"_meta":{"olp.call_id":"call-1"}}`, missingAlias), rpcServerError, "toolset_not_found"},
			{"unknown", `{"name":"unknown","_meta":{"olp.call_id":"call-1"}}`, rpcInvalidParams, "tool_not_found"},
			{"invalid args", fmt.Sprintf(`{"name":%q,"arguments":{},"_meta":{"olp.call_id":"call-1"}}`, liveAlias), rpcInvalidParams, "invalid_tool_arguments"},
			{"valid reaches executor check", fmt.Sprintf(`{"name":%q,"arguments":{"query":"ok"},"_meta":{"olp.call_id":"call-1"}}`, liveAlias), rpcServerError, "debit_ledger_unavailable"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				rec := httptest.NewRecorder()
				msg := messages.Message{Kind: messages.RequestMessage, ID: json.RawMessage(`2`), Method: "tools/call", Params: json.RawMessage(tc.params)}
				server.sessionCallTool(rec, req, auth, current, msg)
				if ok, code, errCode := decodeRPC(t, rec); ok || code != tc.wantCode || errCode != tc.wantErr {
					t.Fatalf("sessionCallTool(%s) = (ok=%v, code=%d, err=%q), want (false, %d, %q)", tc.name, ok, code, errCode, tc.wantCode, tc.wantErr)
				}
			})
		}
	})
}

func TestWorkflowResolveAndCallParity(t *testing.T) {
	digest := strings.Repeat("a", 64)
	auth := testMCPAuthority()
	toolset2ID := "0192cf87-d4ab-7f2e-a8b1-c2d3e4f50720"
	revision2ID := "0192cf87-d4ab-7f2e-a8b1-c2d3e4f50721"
	lookupAlias := ids.ToolAlias(testMCPLiveServerID, "lookup")
	mutateAlias := ids.ToolAlias(testMCPLiveServerID, "mutate")

	servers := []routing.MCPServer{{
		ID: testMCPLiveServerID, ProjectID: testMCPProjectID, RevisionID: testMCPLiveServerRev,
		Endpoint: "https://live.example.test/mcp", Protocol: "2025-11-25", Digest: digest,
		Tools: []routing.MCPTool{
			{Name: "lookup", Description: "Look up", InputSchema: testMCPValidSchema},
			{Name: "mutate", Description: "Mutate", InputSchema: testMCPValidSchema},
		},
	}}

	makeRevision := func(revID, pubID string, pins []agent.Tool) agent.Revision {
		draft := agent.Draft{ProjectID: testMCPProjectID, Name: "wf-" + pubID, Toolset: &agent.Toolset{Tools: pins}}
		return agent.Revision{
			ID: revID, PublicationID: pubID, ProjectID: testMCPProjectID,
			Kind: "toolset", Digest: agent.DraftDigest(draft), Definition: draft, Current: true,
		}
	}

	t.Run("Resolve unique and duplicate aliases", func(t *testing.T) {
		rel := newTestMCPRelease(t, servers, []agent.Revision{
			makeRevision(testMCPRevisionID, testMCPToolsetID, []agent.Tool{
				{ServerID: testMCPLiveServerID, RevisionID: testMCPLiveServerRev, CatalogDigest: digest, Name: "lookup", Alias: lookupAlias, Classification: "read_only"},
			}),
			makeRevision(revision2ID, toolset2ID, []agent.Tool{
				{ServerID: testMCPLiveServerID, RevisionID: testMCPLiveServerRev, CatalogDigest: digest, Name: "mutate", Alias: mutateAlias, Classification: "approval_required"},
			}),
		})
		server := New(ServerOptions{Runtime: &stubMCPRuntime{rel: rel}})
		resolved, err := server.Resolve(t.Context(), auth, rel, []string{testMCPToolsetID, toolset2ID})
		if err != nil || len(resolved) != 2 || resolved[0].Definition.Alias != lookupAlias || resolved[1].Definition.Alias != mutateAlias {
			t.Fatalf("Resolve unique = (%+v, %v)", resolved, err)
		}

		dupRel := newTestMCPRelease(t, servers, []agent.Revision{
			makeRevision(testMCPRevisionID, testMCPToolsetID, []agent.Tool{
				{ServerID: testMCPLiveServerID, RevisionID: testMCPLiveServerRev, CatalogDigest: digest, Name: "lookup", Alias: lookupAlias},
			}),
			makeRevision(revision2ID, toolset2ID, []agent.Tool{
				{ServerID: testMCPLiveServerID, RevisionID: testMCPLiveServerRev, CatalogDigest: digest, Name: "lookup", Alias: lookupAlias},
			}),
		})
		dupServer := New(ServerOptions{Runtime: &stubMCPRuntime{rel: dupRel}})
		_, err = dupServer.Resolve(t.Context(), auth, dupRel, []string{testMCPToolsetID, toolset2ID})
		var wfErr *WorkflowError
		if !errors.As(err, &wfErr) || wfErr.Status != http.StatusBadRequest || wfErr.Code != "duplicate_tool_alias" {
			t.Fatalf("Resolve duplicate = %v, want 400 duplicate_tool_alias", err)
		}
	})

	t.Run("Call revision mismatch, missing alias, approval, and schema validation", func(t *testing.T) {
		rel := newTestMCPRelease(t, servers, []agent.Revision{
			makeRevision(testMCPRevisionID, testMCPToolsetID, []agent.Tool{
				{ServerID: testMCPLiveServerID, RevisionID: testMCPLiveServerRev, CatalogDigest: digest, Name: "lookup", Alias: lookupAlias, Classification: "read_only"},
				{ServerID: testMCPLiveServerID, RevisionID: testMCPLiveServerRev, CatalogDigest: digest, Name: "mutate", Alias: mutateAlias, Classification: "approval_required"},
			}),
		})
		type stubToolAuthority struct{ ToolAuthority }
		type stubLedger struct{ Ledger }
		server := New(ServerOptions{
			Runtime: &stubMCPRuntime{rel: rel},
			Executor: NewExecutor(ExecutorOptions{
				Authority: stubToolAuthority{},
				Ledger:    stubLedger{},
				Auth:      &secrets.AuthKey{},
				Connect: func(context.Context, string, []byte, upstream.TransportOptions) (upstream.Upstream, error) {
					return nil, errors.New("unused")
				},
			}),
		})

		assertWorkflowErr := func(t *testing.T, call WorkflowCall, wantStatus int, wantCode string) {
			t.Helper()
			_, err := server.Call(t.Context(), call)
			var wfErr *WorkflowError
			if !errors.As(err, &wfErr) || wfErr.Status != wantStatus || wfErr.Code != wantCode {
				t.Fatalf("Call() = %v, want %d %s", err, wantStatus, wantCode)
			}
		}

		assertWorkflowErr(t, WorkflowCall{
			Authority: auth, Release: rel,
			Tool: WorkflowTool{ToolsetID: testMCPToolsetID, RevisionID: revision2ID, Definition: routing.MCPToolsetTool{Alias: lookupAlias}},
		}, http.StatusConflict, "tool_definition_changed")

		assertWorkflowErr(t, WorkflowCall{
			Authority: auth, Release: rel,
			Tool: WorkflowTool{ToolsetID: testMCPToolsetID, RevisionID: testMCPRevisionID, Definition: routing.MCPToolsetTool{Alias: "missing"}},
		}, http.StatusConflict, "tool_definition_changed")

		assertWorkflowErr(t, WorkflowCall{
			Authority: auth, Release: rel,
			Tool:      WorkflowTool{ToolsetID: testMCPToolsetID, RevisionID: testMCPRevisionID, Definition: routing.MCPToolsetTool{Alias: mutateAlias}},
			Arguments: json.RawMessage(`{"query":"ok"}`),
		}, http.StatusForbidden, "tool_approval_required")

		assertWorkflowErr(t, WorkflowCall{
			Authority: auth, Release: rel,
			Tool:      WorkflowTool{ToolsetID: testMCPToolsetID, RevisionID: testMCPRevisionID, Definition: routing.MCPToolsetTool{Alias: lookupAlias}},
			Arguments: json.RawMessage(`{}`),
		}, http.StatusBadRequest, "invalid_tool_arguments")
	})
}

func BenchmarkWorkflowResolve(b *testing.B) {
	const (
		toolsetCount    = 4
		toolsPerToolset = 128
	)
	digest := strings.Repeat("a", 64)
	servers := make([]routing.MCPServer, toolsetCount)
	revisions := make([]agent.Revision, toolsetCount)
	toolsetIDs := make([]string, toolsetCount)

	for s := range toolsetCount {
		serverID := fmt.Sprintf("0192cf87-d4ab-7f2e-a8b1-c2d3e4f6%04x", s)
		serverRev := fmt.Sprintf("0192cf87-d4ab-7f2e-a8b1-c2d3e4f7%04x", s)
		pubID := fmt.Sprintf("0192cf87-d4ab-7f2e-a8b1-c2d3e4f8%04x", s)
		revID := fmt.Sprintf("0192cf87-d4ab-7f2e-a8b1-c2d3e4f9%04x", s)
		toolsetIDs[s] = pubID

		serverTools := make([]routing.MCPTool, toolsPerToolset)
		pins := make([]agent.Tool, toolsPerToolset)
		for i := range toolsPerToolset {
			name := fmt.Sprintf("tool_%02d_%03d", s, i)
			alias := ids.ToolAlias(serverID, name)
			serverTools[i] = routing.MCPTool{Name: name, Description: "Bench tool", InputSchema: testMCPValidSchema}
			pins[i] = agent.Tool{ServerID: serverID, RevisionID: serverRev, CatalogDigest: digest, Name: name, Alias: alias, Classification: "read_only"}
		}
		servers[s] = routing.MCPServer{
			ID: serverID, ProjectID: testMCPProjectID, RevisionID: serverRev,
			Endpoint: "https://bench.example.test/mcp", Protocol: "2025-11-25", Digest: digest,
			Tools: serverTools,
		}
		draft := agent.Draft{ProjectID: testMCPProjectID, Name: fmt.Sprintf("bench-%d", s), Toolset: &agent.Toolset{Tools: pins}}
		revisions[s] = agent.Revision{
			ID: revID, PublicationID: pubID, ProjectID: testMCPProjectID,
			Kind: "toolset", Digest: agent.DraftDigest(draft), Definition: draft, Current: true,
		}
	}

	rel := newTestMCPRelease(b, servers, revisions)
	server := New(ServerOptions{Runtime: &stubMCPRuntime{rel: rel}})
	auth := testMCPAuthority()

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		tools, err := server.Resolve(b.Context(), auth, rel, toolsetIDs)
		if err != nil || len(tools) != toolsetCount*toolsPerToolset {
			b.Fatalf("Resolve = (%d, %v)", len(tools), err)
		}
	}
}
