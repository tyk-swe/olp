package mcp

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"

	"github.com/google/uuid"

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
	for _, tc := range []struct {
		name   string
		result upstream.ToolResult
	}{
		{name: "nil content"},
		{name: "empty content", result: upstream.ToolResult{Content: []upstream.ToolContent{}}},
		{name: "structured error", result: upstream.ToolResult{Content: []upstream.ToolContent{{Type: "text", Text: "result"}}, StructuredContent: json.RawMessage(`{"value":42}`), IsError: true}},
		{name: "resource and resource_link", result: func() upstream.ToolResult {
			body := "hello resource"
			blob := base64.StdEncoding.EncodeToString([]byte("raw"))
			size := int64(1024)
			return upstream.ToolResult{Content: []upstream.ToolContent{
				{
					Type:        "resource",
					Resource:    &upstream.ResourceContents{URI: "file:///notes.md", MimeType: "text/markdown", Text: &body, Meta: json.RawMessage(`{"v":1}`)},
					Annotations: json.RawMessage(`{"audience":["user"]}`),
					Meta:        json.RawMessage(`{"src":"upstream"}`),
				},
				{
					Type:     "resource",
					Resource: &upstream.ResourceContents{URI: "file:///bin.dat", MimeType: "application/octet-stream", Blob: &blob},
				},
				{
					Type:        "resource_link",
					URI:         "https://example.com/report.pdf",
					Name:        "report.pdf",
					Title:       "Report",
					Description: "Quarterly report",
					MimeType:    "application/pdf",
					Size:        &size,
					Icons:       []upstream.ResourceIcon{{Src: "https://example.com/icon.png", Sizes: []string{"32x32"}, Theme: "dark"}},
					Annotations: json.RawMessage(`{"priority":0.5}`),
					Meta:        json.RawMessage(`{"etag":"abc"}`),
				},
			}}
		}()},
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

func TestUpstreamFailedResponses(t *testing.T) {
	resolved := resolvedToolset{id: "toolset", revisionID: "revision"}
	tool := routing.MCPToolsetTool{Alias: "lookup"}
	rpcErr := &upstream.RPCError{Code: -32602, Message: "invalid query parameter", Data: json.RawMessage(`{"field":"query"}`)}
	execution := Execution{Outcome: UpstreamFailed{Receipt: Receipt{AttemptID: "attempt", DispatchID: "dispatch"}, Error: rpcErr}}

	restRec := httptest.NewRecorder()
	writeExecution(restRec, resolved, tool, execution)
	if restRec.Code != http.StatusBadGateway {
		t.Fatalf("REST status = %d, want %d", restRec.Code, http.StatusBadGateway)
	}
	var restBody toolCallRefusal
	if err := json.Unmarshal(restRec.Body.Bytes(), &restBody); err != nil {
		t.Fatal(err)
	}
	if restBody.AttemptID != "attempt" || restBody.DispatchID != "dispatch" || restBody.Status != accounting.StatusUpstreamError || restBody.Error.Code != "upstream_error" || restBody.Error.Type != "api_error" || restBody.Error.Message != "invalid query parameter" {
		t.Fatalf("unexpected REST upstream_error body: %+v", restBody)
	}

	rpcRec := httptest.NewRecorder()
	writeSessionExecution(rpcRec, json.RawMessage(`9`), resolved, execution)
	if rpcRec.Code != http.StatusOK {
		t.Fatalf("MCP session status = %d, want %d", rpcRec.Code, http.StatusOK)
	}
	var rpcBody struct {
		JSONRPC string `json:"jsonrpc"`
		ID      int    `json:"id"`
		Error   struct {
			Code    int          `json:"code"`
			Message string       `json:"message"`
			Data    rpcErrorData `json:"data"`
		} `json:"error"`
	}
	if err := json.Unmarshal(rpcRec.Body.Bytes(), &rpcBody); err != nil {
		t.Fatal(err)
	}
	if rpcBody.JSONRPC != "2.0" || rpcBody.ID != 9 || rpcBody.Error.Code != -32602 || rpcBody.Error.Message != "invalid query parameter" {
		t.Fatalf("unexpected MCP session RPC error: %+v", rpcBody)
	}
	if rpcBody.Error.Data.Code != "upstream_error" || rpcBody.Error.Data.Status != string(accounting.StatusUpstreamError) || rpcBody.Error.Data.AttemptID != "attempt" || rpcBody.Error.Data.DispatchID != "dispatch" || string(rpcBody.Error.Data.UpstreamData) != `{"field":"query"}` {
		t.Fatalf("unexpected MCP session RPC error data: %+v", rpcBody.Error.Data)
	}
}

func TestWorkflowCallUpstreamErrorAndResourceResult(t *testing.T) {
	project := uuid.NewString()
	body := "hello from resource"
	resourceResult := upstream.ToolResult{Content: []upstream.ToolContent{
		{Type: "resource", Resource: &upstream.ResourceContents{URI: "file:///doc.txt", MimeType: "text/plain", Text: &body}},
		{Type: "resource_link", URI: "https://example.com/doc", Name: "doc"},
	}}
	rpcErr := &upstream.RPCError{Code: -32602, Message: "bad argument"}

	for _, tc := range []struct {
		name    string
		peerErr error
	}{
		{name: "resource result"},
		{name: "upstream rpc error", peerErr: rpcErr},
	} {
		t.Run(tc.name, func(t *testing.T) {
			peer := &workflowPeer{result: resourceResult, err: tc.peerErr}
			catalog, err := upstream.CertifyCatalog(t.Context(), peer, nil)
			if err != nil {
				t.Fatal(err)
			}
			serverID := uuid.NewString()
			serverRevID := uuid.NewString()
			toolsetID := uuid.NewString()
			toolsetRevID := uuid.NewString()
			draft := agent.NormalizeDraft(agent.Draft{
				ProjectID: project,
				Name:      "test-toolset",
				Toolset: &agent.Toolset{
					Tools: []agent.Tool{{
						Alias:          ids.ToolAlias(serverID, "lookup"),
						ServerID:       serverID,
						RevisionID:     serverRevID,
						CatalogDigest:  catalog.Digest,
						Name:           "lookup",
						Classification: "read_only",
					}},
				},
			})
			snapshot := &routing.Snapshot{
				Generation: routing.Generation{ID: uuid.NewString(), Ordinal: 1},
				MCPServers: []routing.MCPServer{{
					ID:         serverID,
					ProjectID:  project,
					RevisionID: serverRevID,
					Endpoint:   "https://mcp.example.com",
					Protocol:   catalog.Protocol,
					Digest:     catalog.Digest,
					Tools:      catalog.Tools,
				}},
				AgentPublications: []agent.Revision{{
					ID:            toolsetRevID,
					PublicationID: toolsetID,
					ProjectID:     project,
					Kind:          "toolset",
					Digest:        agent.DraftDigest(draft),
					Current:       true,
					Definition:    draft,
				}},
			}
			rel, err := release.NewRelease(uuid.NewString(), 1, snapshot, nil)
			if err != nil {
				t.Fatal(err)
			}
			ledger := &executionLedger{
				t:           t,
				reservation: &accounting.Reservation{AttemptID: "attempt", DispatchID: "dispatch"},
				settled:     make(chan accounting.AttemptEvidence, 2),
				unknown:     make(chan accounting.AttemptEvidence, 2),
				dispatched:  make(chan accounting.AttemptEvidence, 2),
				released:    make(chan struct{}, 2),
			}
			executor := NewExecutor(ExecutorOptions{
				Log:       slog.New(slog.DiscardHandler),
				Authority: executionAuthority{checks: make(chan struct{}, 4)},
				Connect: func(context.Context, string, []byte, upstream.TransportOptions) (upstream.Upstream, error) {
					return peer, nil
				},
				Ledger:  ledger,
				Limiter: executionLimiter{},
				Auth:    secrets.NewAuthKey(make([]byte, 32), "installation"),
			})
			srv := New(ServerOptions{Runtime: workflowRuntime{rel: rel}, Executor: executor})
			auth := authority.Authority{
				ID:        "key-1",
				ProjectID: &project,
				Policy:    authority.KeyPolicy{AllowedToolsets: []string{toolsetID}},
			}
			tools, err := srv.Resolve(t.Context(), auth, rel, []string{toolsetID})
			if err != nil || len(tools) != 1 {
				t.Fatalf("Resolve = (%+v, %v)", tools, err)
			}
			raw, callErr := srv.Call(t.Context(), WorkflowCall{
				Authority: auth,
				Release:   rel,
				Tool:      tools[0],
				RunID:     "run-1",
				Ordinal:   1,
				CallID:    "call-1",
				Arguments: json.RawMessage(`{}`),
			})
			if tc.peerErr != nil {
				wfErr, ok := errors.AsType[*WorkflowError](callErr)
				if !ok || wfErr.Status != http.StatusBadGateway || wfErr.Code != "upstream_error" || wfErr.Message != "bad argument" {
					t.Fatalf("Workflow Call err = %v, want upstream_error WorkflowError", callErr)
				}
				return
			}
			if callErr != nil {
				t.Fatalf("Workflow Call err = %v", callErr)
			}
			want, err := json.Marshal(resourceResult)
			if err != nil {
				t.Fatal(err)
			}
			if string(raw) != string(want) {
				t.Fatalf("Workflow Call result = %s, want %s", raw, want)
			}
		})
	}
}

type workflowPeer struct {
	result upstream.ToolResult
	err    error
}

func (p *workflowPeer) Protocol() string { return messages.SupportedProtocols()[0] }
func (p *workflowPeer) ListTools(context.Context, string) (upstream.ToolList, error) {
	return upstream.ToolList{Tools: []upstream.ListedTool{{Name: "lookup", InputSchema: json.RawMessage(`{"type":"object"}`)}}}, nil
}
func (p *workflowPeer) CallTool(context.Context, string, json.RawMessage) (upstream.ToolResult, error) {
	if p.err != nil {
		return upstream.ToolResult{}, p.err
	}
	return p.result, nil
}
func (p *workflowPeer) ListChanged() bool     { return false }
func (p *workflowPeer) Close(context.Context) {}

type workflowRuntime struct{ rel *release.Release }

func (r workflowRuntime) Authenticate(string) (*authority.Authority, error) {
	return nil, errors.New("unused")
}
func (r workflowRuntime) ReauthenticateDelegation(context.Context, string, string) (*authority.Authority, error) {
	return nil, errors.New("unused")
}
func (r workflowRuntime) AuthenticateTaskCapability(context.Context, string) (*authority.Authority, error) {
	return nil, errors.New("unused")
}
func (r workflowRuntime) AdmitTaskCapabilityAttempt(context.Context, authority.Authority, string, string, string, *string, string) error {
	return nil
}
func (r workflowRuntime) VerifyEntraUser(context.Context, string, authority.Authority, string, string) (workload.UserAssertion, error) {
	return workload.UserAssertion{}, errors.New("unused")
}
func (r workflowRuntime) Release() *release.Release { return r.rel }
func (r workflowRuntime) AuthorizeAgentResource(authority.Authority, string, string, string, string) error {
	return nil
}
func (r workflowRuntime) AuthorizeMCPTool(authority.Authority, string, string, string, string, string) error {
	return nil
}
