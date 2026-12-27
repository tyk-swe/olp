package registration

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/mcp/upstream"
	"github.com/tyk-swe/olp/internal/platform/egress"
	"github.com/tyk-swe/olp/internal/routing"
)

type fakeToolPeer struct {
	protocol string
	result   upstream.ToolResult
	err      error
	called   bool
	gotName  string
	gotArgs  json.RawMessage
}

func (f *fakeToolPeer) Protocol() string { return f.protocol }
func (f *fakeToolPeer) Capabilities() upstream.Capabilities {
	return upstream.Capabilities{Tools: true}
}
func (f *fakeToolPeer) ListTools(context.Context, string) (upstream.ToolList, error) {
	return upstream.ToolList{}, nil
}
func (f *fakeToolPeer) CallTool(_ context.Context, name string, args json.RawMessage) (upstream.ToolResult, error) {
	f.called = true
	f.gotName = name
	f.gotArgs = append(json.RawMessage(nil), args...)
	return f.result, f.err
}
func (f *fakeToolPeer) ListResources(context.Context, string) (upstream.ResourceList, error) {
	return upstream.ResourceList{}, upstream.ErrTransport
}
func (f *fakeToolPeer) ListResourceTemplates(context.Context, string) (upstream.ResourceTemplateList, error) {
	return upstream.ResourceTemplateList{}, upstream.ErrTransport
}
func (f *fakeToolPeer) ReadResource(context.Context, string) (upstream.ReadResourceResult, error) {
	return upstream.ReadResourceResult{}, upstream.ErrTransport
}
func (f *fakeToolPeer) ListPrompts(context.Context, string) (upstream.PromptList, error) {
	return upstream.PromptList{}, upstream.ErrTransport
}
func (f *fakeToolPeer) GetPrompt(context.Context, string, map[string]string) (upstream.GetPromptResult, error) {
	return upstream.GetPromptResult{}, upstream.ErrTransport
}
func (f *fakeToolPeer) ListChanged() bool     { return false }
func (f *fakeToolPeer) Close(context.Context) {}

func sampleTestDefinition() *Definition {
	return &Definition{
		ID:         "0192cf87-d4ab-7f2e-a8b1-c2d3e4f50607",
		ProjectID:  "0192cf87-d4ab-7f2e-a8b1-c2d3e4f50608",
		Name:       "Docs MCP",
		Transport:  string(routing.MCPStreamableHTTP),
		Endpoint:   "https://tools.example.test/mcp",
		Enabled:    true,
		ETag:       "etag-1",
		RevisionID: "0192cf87-d4ab-7f2e-a8b1-c2d3e4f50609",
		Revision:   2,
		Catalog: &upstream.Catalog{
			Protocol: "2025-11-25",
			Digest:   strings.Repeat("a", 64),
			Tools: []routing.MCPTool{
				{
					Name:        "search",
					Description: "Search documentation",
					InputSchema: json.RawMessage(`{"type":"object","required":["query"],"properties":{"query":{"type":"string","minLength":1},"limit":{"type":"integer","minimum":1}}}`),
				},
			},
		},
	}
}

func TestToolTestRequestValidation(t *testing.T) {
	t.Parallel()
	req := toolTestRequest{ToolName: "  search  "}
	if err := req.normalizeAndValidate(); err != nil {
		t.Fatalf("expected valid default mode request, got %v", err)
	}
	if req.ToolName != "search" || req.Mode != toolTestModeValidate {
		t.Fatalf("normalized = %+v", req)
	}
	for _, invalid := range []toolTestRequest{
		{ToolName: ""},
		{ToolName: strings.Repeat("a", 129)},
		{ToolName: "search", Mode: "invalid"},
	} {
		if err := invalid.normalizeAndValidate(); err == nil {
			t.Fatalf("accepted invalid request %+v", invalid)
		}
	}
}

func TestExecuteToolTestRejectsRetiredDisabledAndMissingTool(t *testing.T) {
	t.Parallel()
	s := &Server{egress: &egress.Policy{}}

	retiredDef := sampleTestDefinition()
	now := time.Now().UTC()
	retiredDef.RetiredAt = &now
	_, err := s.executeToolTest(t.Context(), retiredDef, toolTestRequest{ToolName: "search", Mode: toolTestModeValidate})
	if p, ok := errors.AsType[*problem.Problem](err); !ok || p.Status != 409 || p.Code != "mcp_server_retired" || !strings.Contains(p.Detail, "Create a new registration") {
		t.Fatalf("retired problem = %+v (err=%v)", p, err)
	}

	disabledDef := sampleTestDefinition()
	disabledDef.Enabled = false
	_, err = s.executeToolTest(t.Context(), disabledDef, toolTestRequest{ToolName: "search", Mode: toolTestModeValidate})
	if p, ok := errors.AsType[*problem.Problem](err); !ok || p.Status != 409 || p.Code != "mcp_server_disabled" {
		t.Fatalf("disabled problem = %+v", p)
	}

	_, err = s.executeToolTest(t.Context(), sampleTestDefinition(), toolTestRequest{ToolName: "unknown", Mode: toolTestModeValidate})
	if p, ok := errors.AsType[*problem.Problem](err); !ok || p.Status != 404 || p.Code != "mcp_tool_not_found" {
		t.Fatalf("missing tool problem = %+v", p)
	}
}

func TestExecuteToolTestValidateDryRunDoesNotDialUpstream(t *testing.T) {
	t.Parallel()
	dialed := false
	s := &Server{
		egress: &egress.Policy{},
		dialer: func(context.Context, string, []byte, upstream.TransportOptions) (upstream.Upstream, error) {
			dialed = true
			return nil, errors.New("should not dial")
		},
	}

	validResp, err := s.executeToolTest(t.Context(), sampleTestDefinition(), toolTestRequest{
		ToolName:  "search",
		Arguments: json.RawMessage(`{"query":"oauth","limit":5}`),
		Mode:      toolTestModeValidate,
	})
	if err != nil {
		t.Fatalf("validate failed: %v", err)
	}
	if dialed || !validResp.Valid || validResp.Executed || validResp.Status != "valid" || len(validResp.ValidationErrors) != 0 {
		t.Fatalf("unexpected valid response: %+v (dialed=%v)", validResp, dialed)
	}

	invalidResp, err := s.executeToolTest(t.Context(), sampleTestDefinition(), toolTestRequest{
		ToolName:  "search",
		Arguments: json.RawMessage(`{"limit":"not-an-int"}`),
		Mode:      toolTestModeValidate,
	})
	if err != nil {
		t.Fatalf("validate invalid args returned error: %v", err)
	}
	if dialed || invalidResp.Valid || invalidResp.Executed || invalidResp.Status != "invalid_arguments" || len(invalidResp.ValidationErrors) == 0 {
		t.Fatalf("unexpected invalid response: %+v (dialed=%v)", invalidResp, dialed)
	}
}

func TestExecuteToolTestRejectsLiveForOAuthAndDelegation(t *testing.T) {
	t.Parallel()
	s := &Server{egress: &egress.Policy{}}

	oauthDef := sampleTestDefinition()
	oauthDef.OAuth = &routing.MCPOAuth{ClientID: "client", Audience: "tools", Scopes: []string{"read"}, TokenEndpoint: "https://auth.example.test/token"}
	_, err := s.executeToolTest(t.Context(), oauthDef, toolTestRequest{
		ToolName:  "search",
		Arguments: json.RawMessage(`{"query":"hello"}`),
		Mode:      toolTestModeLive,
	})
	if p, ok := errors.AsType[*problem.Problem](err); !ok || p.Status != 409 || p.Code != "mcp_user_grant_required" {
		t.Fatalf("oauth live problem = %+v", p)
	}

	// Dry-run validation still works on OAuth servers.
	dryResp, err := s.executeToolTest(t.Context(), oauthDef, toolTestRequest{
		ToolName:  "search",
		Arguments: json.RawMessage(`{"query":"hello"}`),
		Mode:      toolTestModeValidate,
	})
	if err != nil || !dryResp.Valid || dryResp.Executed {
		t.Fatalf("oauth validate = (%+v, %v)", dryResp, err)
	}

	delegationDef := sampleTestDefinition()
	delegationDef.Delegation = &routing.MCPDelegation{Issuer: "https://issuer.example.test", Audience: "tools"}
	_, err = s.executeToolTest(t.Context(), delegationDef, toolTestRequest{
		ToolName:  "search",
		Arguments: json.RawMessage(`{"query":"hello"}`),
		Mode:      toolTestModeLive,
	})
	if p, ok := errors.AsType[*problem.Problem](err); !ok || p.Status != 409 || p.Code != "mcp_user_grant_required" {
		t.Fatalf("delegation live problem = %+v", p)
	}
}

func TestExecuteToolTestLiveSuccessAndErrors(t *testing.T) {
	t.Parallel()
	peer := &fakeToolPeer{
		protocol: "2025-11-25",
		result: upstream.ToolResult{
			Content:           []upstream.ToolContent{{Type: "text", Text: "Found 2 docs"}},
			StructuredContent: json.RawMessage(`{"count":2}`),
			IsError:           false,
		},
	}
	s := &Server{
		egress: &egress.Policy{},
		dialer: func(context.Context, string, []byte, upstream.TransportOptions) (upstream.Upstream, error) {
			return peer, nil
		},
	}
	resp, err := s.executeToolTest(t.Context(), sampleTestDefinition(), toolTestRequest{
		ToolName:  "search",
		Arguments: json.RawMessage(`{"query":"mcp"}`),
		Mode:      toolTestModeLive,
	})
	if err != nil {
		t.Fatalf("live test failed: %v", err)
	}
	if !peer.called || peer.gotName != "search" || string(peer.gotArgs) != `{"query":"mcp"}` {
		t.Fatalf("peer call mismatch: called=%v name=%q args=%s", peer.called, peer.gotName, peer.gotArgs)
	}
	if !resp.Valid || !resp.Executed || resp.Status != "succeeded" || resp.IsError || len(resp.Content) != 1 || resp.Content[0].Text != "Found 2 docs" {
		t.Fatalf("unexpected live response: %+v", resp)
	}

	// Tool-level isError response
	peer.result = upstream.ToolResult{
		Content: []upstream.ToolContent{{Type: "text", Text: "Query syntax error"}},
		IsError: true,
	}
	errResp, err := s.executeToolTest(t.Context(), sampleTestDefinition(), toolTestRequest{
		ToolName:  "search",
		Arguments: json.RawMessage(`{"query":"["}`),
		Mode:      toolTestModeLive,
	})
	if err != nil {
		t.Fatalf("tool error response failed: %v", err)
	}
	if errResp.Status != "tool_error" || !errResp.IsError {
		t.Fatalf("expected tool_error, got %+v", errResp)
	}

	// Upstream RPC error
	peer.err = &upstream.RPCError{Code: -32602, Message: "Invalid params"}
	rpcResp, err := s.executeToolTest(t.Context(), sampleTestDefinition(), toolTestRequest{
		ToolName:  "search",
		Arguments: json.RawMessage(`{"query":"x"}`),
		Mode:      toolTestModeLive,
	})
	if err != nil {
		t.Fatalf("rpc error response failed: %v", err)
	}
	if rpcResp.Status != "upstream_error" || rpcResp.ErrorCode != "upstream_rpc_error" || !strings.Contains(rpcResp.ErrorMessage, "Invalid params") {
		t.Fatalf("unexpected rpc error response: %+v", rpcResp)
	}
}

func TestExecuteToolTestBlocksEgressViolations(t *testing.T) {
	t.Parallel()
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer ts.Close()

	def := sampleTestDefinition()
	def.Endpoint = ts.URL // Plain HTTP loopback is blocked by strict egress policy

	s := &Server{egress: &egress.Policy{Strict: true}}
	resp, err := s.executeToolTest(t.Context(), def, toolTestRequest{
		ToolName:  "search",
		Arguments: json.RawMessage(`{"query":"mcp"}`),
		Mode:      toolTestModeLive,
	})
	if err != nil {
		t.Fatalf("egress check returned unexpected err: %v", err)
	}
	if resp.Status != "upstream_error" || resp.ErrorCode != "egress_blocked" {
		t.Fatalf("expected egress_blocked, got %+v", resp)
	}
}

func TestToolResultReflectsCredential(t *testing.T) {
	t.Parallel()
	secret := []byte("super-secret-token")
	clean := upstream.ToolResult{Content: []upstream.ToolContent{{Type: "text", Text: "ok"}}}
	if clean.ReflectsCredential(secret) {
		t.Fatal("clean result flagged as reflecting credential")
	}
	leakedText := upstream.ToolResult{Content: []upstream.ToolContent{{Type: "text", Text: "Bearer super-secret-token"}}}
	if !leakedText.ReflectsCredential(secret) {
		t.Fatal("leaked text not detected")
	}
	leakedStructured := upstream.ToolResult{
		Content:           []upstream.ToolContent{},
		StructuredContent: json.RawMessage(`{"nested":{"token":"super-secret-token"}}`),
	}
	if !leakedStructured.ReflectsCredential(secret) {
		t.Fatal("leaked structured content not detected")
	}
}
