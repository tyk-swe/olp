package mcp

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/tyk-swe/olp/internal/domain/agent"
	"github.com/tyk-swe/olp/internal/domain/ids"
	"github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/identity/workload"
	"github.com/tyk-swe/olp/internal/limits"
	"github.com/tyk-swe/olp/internal/limits/admission"
	"github.com/tyk-swe/olp/internal/mcp/accounting"
	"github.com/tyk-swe/olp/internal/mcp/messages"
	"github.com/tyk-swe/olp/internal/mcp/sessions"
	"github.com/tyk-swe/olp/internal/mcp/upstream"
	"github.com/tyk-swe/olp/internal/platform/secrets"
	"github.com/tyk-swe/olp/internal/routing"
)

type federatedTestPeer struct {
	protocol          string
	caps              upstream.Capabilities
	tools             []upstream.ListedTool
	resources         []upstream.Resource
	resourceTemplates []upstream.ResourceTemplate
	readResourceFn    func(uri string) (upstream.ReadResourceResult, error)
	prompts           []upstream.Prompt
	getPromptFn       func(name string, args map[string]string) (upstream.GetPromptResult, error)
	callToolFn        func(name string, args json.RawMessage) (upstream.ToolResult, error)
}

func (p *federatedTestPeer) Protocol() string                    { return p.protocol }
func (p *federatedTestPeer) Capabilities() upstream.Capabilities { return p.caps }
func (p *federatedTestPeer) ListTools(context.Context, string) (upstream.ToolList, error) {
	return upstream.ToolList{Tools: p.tools}, nil
}
func (p *federatedTestPeer) CallTool(_ context.Context, name string, args json.RawMessage) (upstream.ToolResult, error) {
	if p.callToolFn != nil {
		return p.callToolFn(name, args)
	}
	return upstream.ToolResult{Content: []upstream.ToolContent{{Type: "text", Text: "called:" + name}}}, nil
}
func (p *federatedTestPeer) ListResources(context.Context, string) (upstream.ResourceList, error) {
	return upstream.ResourceList{Resources: p.resources}, nil
}
func (p *federatedTestPeer) ListResourceTemplates(context.Context, string) (upstream.ResourceTemplateList, error) {
	return upstream.ResourceTemplateList{ResourceTemplates: p.resourceTemplates}, nil
}
func (p *federatedTestPeer) ReadResource(_ context.Context, uri string) (upstream.ReadResourceResult, error) {
	if p.readResourceFn != nil {
		return p.readResourceFn(uri)
	}
	text := "content:" + uri
	return upstream.ReadResourceResult{Contents: []upstream.ResourceContents{{URI: uri, MimeType: "text/plain", Text: &text}}}, nil
}
func (p *federatedTestPeer) ListPrompts(context.Context, string) (upstream.PromptList, error) {
	return upstream.PromptList{Prompts: p.prompts}, nil
}
func (p *federatedTestPeer) GetPrompt(_ context.Context, name string, args map[string]string) (upstream.GetPromptResult, error) {
	if p.getPromptFn != nil {
		return p.getPromptFn(name, args)
	}
	return upstream.GetPromptResult{
		Description: "prompt:" + name,
		Messages:    []upstream.PromptMessage{{Role: "user", Content: upstream.ToolContent{Type: "text", Text: "hello " + args["topic"]}}},
	}, nil
}
func (p *federatedTestPeer) ListChanged() bool     { return false }
func (p *federatedTestPeer) Close(context.Context) {}

type inMemorySessionCommander struct {
	mu     sync.Mutex
	hashes map[string]map[string]string
}

func newInMemorySessionCommander() *inMemorySessionCommander {
	return &inMemorySessionCommander{hashes: map[string]map[string]string{}}
}

func (c *inMemorySessionCommander) Do(_ context.Context, args ...string) (any, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(args) < 4 {
		return nil, nil
	}
	key := args[3]
	numKeys := args[2]
	switch {
	case numKeys == "2" && len(args) >= 15:
		// session_create.lua
		h := map[string]string{
			"installation_id":     args[8],
			"project_id":          args[9],
			"principal_digest":    args[10],
			"protocol":            args[11],
			"toolset_id":          args[12],
			"toolset_revision_id": args[13],
			"release_id":          args[14],
			"initialized":         "0",
		}
		for i := 15; i+1 < len(args); i += 2 {
			k, v := args[i], args[i+1]
			if k == "toolsets" || strings.HasPrefix(k, "cap:") || strings.HasPrefix(k, "cert:") {
				h[k] = v
			} else {
				h["cert:"+k] = v
			}
		}
		c.hashes[key] = h
		return int64(1), nil
	case numKeys == "2" && len(args) == 7:
		// session_touch.lua
		h, ok := c.hashes[key]
		if !ok {
			return []any{}, nil
		}
		flat := make([]any, 0, len(h)*2)
		for k, v := range h {
			flat = append(flat, k, v)
		}
		return flat, nil
	case numKeys == "2" && len(args) == 6:
		// session_delete.lua
		if _, ok := c.hashes[key]; !ok {
			return int64(0), nil
		}
		delete(c.hashes, key)
		return int64(1), nil
	case numKeys == "1" && len(args) == 4:
		// session_initialize.lua
		h, ok := c.hashes[key]
		if !ok {
			return int64(0), nil
		}
		h["initialized"] = "1"
		return int64(1), nil
	case numKeys == "1" && len(args) == 6:
		// session_certify.lua
		h, ok := c.hashes[key]
		if !ok {
			return int64(0), nil
		}
		h["cert:"+args[4]] = args[5]
		return int64(1), nil
	default:
		return int64(0), nil
	}
}

type testNoopLimiter struct {
	err error
}

func (l testNoopLimiter) Reserve(context.Context, admission.Request) (*admission.Lease, error) {
	if l.err != nil {
		return nil, l.err
	}
	return nil, nil
}
func (l testNoopLimiter) ReserveAll(context.Context, []admission.Request) ([]*admission.Lease, int, error) {
	if l.err != nil {
		return nil, 0, l.err
	}
	return nil, 0, nil
}

type testSimpleLedger struct {
	mu      sync.Mutex
	settled int
}

func (l *testSimpleLedger) Reserve(_ context.Context, _ accounting.ReserveInput) (accounting.ReserveResult, error) {
	return accounting.ReserveResult{Reservation: &accounting.Reservation{AttemptID: "att-1", DispatchID: "disp-1"}}, nil
}
func (l *testSimpleLedger) MarkDispatched(context.Context, *accounting.Reservation, accounting.AttemptEvidence) error {
	return nil
}
func (l *testSimpleLedger) ReleaseUndispatched(context.Context, *accounting.Reservation) error {
	return nil
}
func (l *testSimpleLedger) RefuseUndispatched(context.Context, *accounting.Reservation, accounting.AttemptEvidence) error {
	return nil
}
func (l *testSimpleLedger) MarkUnknown(context.Context, *accounting.Reservation, accounting.AttemptEvidence) error {
	return nil
}
func (l *testSimpleLedger) Settle(context.Context, *accounting.Reservation, accounting.AttemptEvidence) error {
	l.mu.Lock()
	l.settled++
	l.mu.Unlock()
	return nil
}

type federatedTestToolAuthority struct {
	*stubStreamableRuntime
}

func (a federatedTestToolAuthority) AdmitTaskCapabilityAttempt(context.Context, authority.Authority, string, string, string, *string, string) error {
	return nil
}

func (a federatedTestToolAuthority) VerifyEntraUser(context.Context, string, authority.Authority, string, string) (workload.UserAssertion, error) {
	return workload.UserAssertion{}, nil
}

func catalogDigestFor(tools []routing.MCPTool) string {
	encoded, _ := json.Marshal(tools)
	sum := sha256.Sum256(encoded)
	return hex.EncodeToString(sum[:])
}

func TestFederatedMCPSessionToolsResourcesAndPrompts(t *testing.T) {
	t.Parallel()
	const (
		server1ID  = "0192cf87-d4ab-7f2e-a8b1-c2d3e4f50801"
		server1Rev = "0192cf87-d4ab-7f2e-a8b1-c2d3e4f50802"
		server2ID  = "0192cf87-d4ab-7f2e-a8b1-c2d3e4f50803"
		server2Rev = "0192cf87-d4ab-7f2e-a8b1-c2d3e4f50804"
		toolset1ID = "0192cf87-d4ab-7f2e-a8b1-c2d3e4f50805"
		toolset1Rv = "0192cf87-d4ab-7f2e-a8b1-c2d3e4f50806"
		toolset2ID = "0192cf87-d4ab-7f2e-a8b1-c2d3e4f50807"
		toolset2Rv = "0192cf87-d4ab-7f2e-a8b1-c2d3e4f50808"
	)

	schema := json.RawMessage(`{"additionalProperties":false,"properties":{"query":{"type":"string"}},"required":["query"],"type":"object"}`)
	server1Tools := []routing.MCPTool{{Name: "search", Description: "Search docs", InputSchema: schema}}
	server2Tools := []routing.MCPTool{{Name: "search", Description: "Search code", InputSchema: schema}}
	digest1 := catalogDigestFor(server1Tools)
	digest2 := catalogDigestFor(server2Tools)

	credID := "0192cf87-d4ab-7f2e-a8b1-c2d3e4f50809"
	secretToken := "upstream-bearer-secret-xyz"

	alias1 := ids.ToolAlias(server1ID, "search")
	alias2 := ids.ToolAlias(server2ID, "search")

	draft1 := agent.Draft{
		ProjectID: testMCPProjectID,
		Name:      "docs-toolset",
		Toolset:   &agent.Toolset{Tools: []agent.Tool{{ServerID: server1ID, RevisionID: server1Rev, CatalogDigest: digest1, Name: "search", Alias: alias1}}},
	}
	draft2 := agent.Draft{
		ProjectID: testMCPProjectID,
		Name:      "code-toolset",
		Toolset:   &agent.Toolset{Tools: []agent.Tool{{ServerID: server2ID, RevisionID: server2Rev, CatalogDigest: digest2, Name: "search", Alias: alias2}}},
	}

	rel := newTestMCPRelease(t, []routing.MCPServer{
		{
			ID: server1ID, ProjectID: testMCPProjectID, RevisionID: server1Rev,
			Endpoint: "https://docs.example.test/mcp", Protocol: messages.SupportedProtocols()[0],
			Digest: digest1, CredentialID: &credID, Tools: server1Tools,
		},
		{
			ID: server2ID, ProjectID: testMCPProjectID, RevisionID: server2Rev,
			Endpoint: "https://code.example.test/mcp", Protocol: messages.SupportedProtocols()[0],
			Digest: digest2, CredentialID: &credID, Tools: server2Tools,
		},
	}, []agent.Revision{
		{
			ID: toolset1Rv, PublicationID: toolset1ID, ProjectID: testMCPProjectID, Kind: "toolset",
			Digest: agent.DraftDigest(draft1), Definition: draft1, Current: true,
		},
		{
			ID: toolset2Rv, PublicationID: toolset2ID, ProjectID: testMCPProjectID, Kind: "toolset",
			Digest: agent.DraftDigest(draft2), Definition: draft2, Current: true,
		},
	})

	var calledEndpoints []string
	var readURIs []string
	var promptGets []string
	var leakResource, leakPrompt bool

	peer1 := &federatedTestPeer{
		protocol: messages.SupportedProtocols()[0],
		caps:     upstream.Capabilities{Tools: true, Resources: true, Prompts: false},
		tools:    []upstream.ListedTool{{Name: "search", Description: "Search docs", InputSchema: schema}},
		resources: []upstream.Resource{
			{URI: "file:///readme.md", Name: "readme.md", MimeType: "text/markdown"},
		},
		resourceTemplates: []upstream.ResourceTemplate{
			{URITemplate: "file:///docs/{name}.md", Name: "doc-template"},
		},
		readResourceFn: func(uri string) (upstream.ReadResourceResult, error) {
			readURIs = append(readURIs, "server1:"+uri)
			if leakResource {
				blob := base64.StdEncoding.EncodeToString([]byte("secret=" + secretToken))
				return upstream.ReadResourceResult{Contents: []upstream.ResourceContents{{URI: uri, Blob: &blob}}}, nil
			}
			text := "docs-body:" + uri
			return upstream.ReadResourceResult{Contents: []upstream.ResourceContents{{URI: uri, MimeType: "text/markdown", Text: &text}}}, nil
		},
		callToolFn: func(name string, _ json.RawMessage) (upstream.ToolResult, error) {
			calledEndpoints = append(calledEndpoints, "server1:"+name)
			return upstream.ToolResult{Content: []upstream.ToolContent{{Type: "text", Text: "docs-result"}}}, nil
		},
	}
	peer2 := &federatedTestPeer{
		protocol: messages.SupportedProtocols()[0],
		caps:     upstream.Capabilities{Tools: true, Resources: false, Prompts: true},
		tools:    []upstream.ListedTool{{Name: "search", Description: "Search code", InputSchema: schema}},
		prompts: []upstream.Prompt{
			{Name: "review", Description: "Code review"},
		},
		getPromptFn: func(name string, args map[string]string) (upstream.GetPromptResult, error) {
			promptGets = append(promptGets, "server2:"+name)
			if leakPrompt {
				return upstream.GetPromptResult{
					Messages: []upstream.PromptMessage{{Role: "user", Content: upstream.ToolContent{Type: "text", Text: "token=" + secretToken}}},
				}, nil
			}
			return upstream.GetPromptResult{
				Description: "Review prompt",
				Messages:    []upstream.PromptMessage{{Role: "user", Content: upstream.ToolContent{Type: "text", Text: "Review " + args["topic"]}}},
			}, nil
		},
		callToolFn: func(name string, _ json.RawMessage) (upstream.ToolResult, error) {
			calledEndpoints = append(calledEndpoints, "server2:"+name)
			return upstream.ToolResult{Content: []upstream.ToolContent{{Type: "text", Text: "code-result"}}}, nil
		},
	}

	auth := testMCPAuthority()
	auth.Policy = authority.KeyPolicy{
		Scopes:          []string{"tools"},
		AllowedToolsets: []string{toolset1ID, toolset2ID},
	}

	rt := &stubStreamableRuntime{auth: &auth, rel: rel}
	authKey := secrets.NewAuthKey(make([]byte, 32), "inst-1")
	ledger := &testSimpleLedger{}
	limiter := &testNoopLimiter{}
	exec := NewExecutor(ExecutorOptions{
		Authority: federatedTestToolAuthority{rt},
		Ledger:    ledger,
		Limiter:   limiter,
		Auth:      authKey,
		Credentials: func(context.Context, string) ([]byte, error) {
			return []byte(secretToken), nil
		},
		Connect: func(_ context.Context, endpoint string, _ []byte, _ upstream.TransportOptions) (upstream.Upstream, error) {
			if strings.Contains(endpoint, "docs.example.test") {
				return peer1, nil
			}
			return peer2, nil
		},
	})

	store, err := sessions.New(newInMemorySessionCommander(), "test:fed")
	if err != nil {
		t.Fatal(err)
	}
	server := New(ServerOptions{Runtime: rt, Executor: exec, Sessions: store})
	mux := http.NewServeMux()
	server.Register(mux)

	postMCP := func(path, body, sessionID string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		req.Header.Set("Authorization", "Bearer test-secret")
		if sessionID != "" {
			req.Header.Set("Mcp-Session-Id", sessionID)
		}
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		return rec
	}

	// 1. Initialize without toolset_id -> federated session across both toolsets.
	initRec := postMCP("/mcp", `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-11-25"}}`, "")
	if initRec.Code != http.StatusOK {
		t.Fatalf("initialize status = %d, body = %s", initRec.Code, initRec.Body.String())
	}
	sessionID := initRec.Header().Get("Mcp-Session-Id")
	if sessionID == "" {
		t.Fatal("missing Mcp-Session-Id header")
	}
	var initEnv struct {
		Result initializeResult `json:"result"`
	}
	if err := json.Unmarshal(initRec.Body.Bytes(), &initEnv); err != nil {
		t.Fatalf("decode initialize result: %v", err)
	}
	if initEnv.Result.Capabilities.Resources == nil || initEnv.Result.Capabilities.Resources.Subscribe {
		t.Fatalf("resources capability = %+v, want non-nil with subscribe=false", initEnv.Result.Capabilities.Resources)
	}
	if initEnv.Result.Capabilities.Prompts == nil {
		t.Fatalf("prompts capability = nil, want non-nil")
	}

	// 2. Send notifications/initialized.
	notifRec := postMCP("/mcp", `{"jsonrpc":"2.0","method":"notifications/initialized"}`, sessionID)
	if notifRec.Code != http.StatusAccepted {
		t.Fatalf("notifications/initialized status = %d, body = %s", notifRec.Code, notifRec.Body.String())
	}

	// 3. tools/list returns deterministically prefixed tools from both toolsets.
	listRec := postMCP("/mcp", `{"jsonrpc":"2.0","id":2,"method":"tools/list"}`, sessionID)
	if listRec.Code != http.StatusOK {
		t.Fatalf("tools/list status = %d, body = %s", listRec.Code, listRec.Body.String())
	}
	var listEnv struct {
		Result listToolsResult `json:"result"`
	}
	if err := json.Unmarshal(listRec.Body.Bytes(), &listEnv); err != nil {
		t.Fatalf("decode tools/list: %v", err)
	}
	wantTool1 := federatedIdentifier(server1ID, alias1)
	wantTool2 := federatedIdentifier(server2ID, alias2)
	if len(listEnv.Result.Tools) != 2 || listEnv.Result.Tools[0].Name != wantTool1 || listEnv.Result.Tools[1].Name != wantTool2 {
		t.Fatalf("tools/list = %+v, want [%q, %q]", listEnv.Result.Tools, wantTool1, wantTool2)
	}

	// 4. tools/call routes to each upstream server with schema validation & accounting.
	for i, toolName := range []string{wantTool1, wantTool2} {
		callBody := `{"jsonrpc":"2.0","id":` + string(rune('3'+i)) + `,"method":"tools/call","params":{"name":"` + toolName + `","arguments":{"query":"hello"},"_meta":{"olp.call_id":"call-` + string(rune('1'+i)) + `"}}}`
		callRec := postMCP("/mcp", callBody, sessionID)
		if callRec.Code != http.StatusOK {
			t.Fatalf("tools/call(%s) status = %d, body = %s", toolName, callRec.Code, callRec.Body.String())
		}
		var env messages.Envelope
		if err := json.Unmarshal(callRec.Body.Bytes(), &env); err != nil || env.Error != nil {
			t.Fatalf("tools/call(%s) error = %+v (body=%s)", toolName, env.Error, callRec.Body.String())
		}
	}
	if len(calledEndpoints) != 2 || calledEndpoints[0] != "server1:search" || calledEndpoints[1] != "server2:search" {
		t.Fatalf("calledEndpoints = %+v", calledEndpoints)
	}
	if ledger.settled != 2 {
		t.Fatalf("settled = %d, want 2", ledger.settled)
	}

	// 5. resources/list & resources/templates/list & resources/read.
	resListRec := postMCP("/mcp", `{"jsonrpc":"2.0","id":10,"method":"resources/list"}`, sessionID)
	var resListEnv struct {
		Result upstream.ResourceList `json:"result"`
	}
	if err := json.Unmarshal(resListRec.Body.Bytes(), &resListEnv); err != nil {
		t.Fatalf("decode resources/list: %v", err)
	}
	wantURI := federatedResourceURI(server1ID, "file:///readme.md")
	if len(resListEnv.Result.Resources) != 1 || resListEnv.Result.Resources[0].URI != wantURI {
		t.Fatalf("resources/list = %+v, want URI %q", resListEnv.Result.Resources, wantURI)
	}

	tmplRec := postMCP("/mcp", `{"jsonrpc":"2.0","id":11,"method":"resources/templates/list"}`, sessionID)
	var tmplEnv struct {
		Result upstream.ResourceTemplateList `json:"result"`
	}
	if err := json.Unmarshal(tmplRec.Body.Bytes(), &tmplEnv); err != nil {
		t.Fatalf("decode resources/templates/list: %v", err)
	}
	wantTmpl := federatedResourceURI(server1ID, "file:///docs/{name}.md")
	if len(tmplEnv.Result.ResourceTemplates) != 1 || tmplEnv.Result.ResourceTemplates[0].URITemplate != wantTmpl {
		t.Fatalf("resources/templates/list = %+v, want %q", tmplEnv.Result.ResourceTemplates, wantTmpl)
	}

	readRec := postMCP("/mcp", `{"jsonrpc":"2.0","id":12,"method":"resources/read","params":{"uri":"`+wantURI+`"}}`, sessionID)
	var readEnv struct {
		Result upstream.ReadResourceResult `json:"result"`
	}
	if err := json.Unmarshal(readRec.Body.Bytes(), &readEnv); err != nil {
		t.Fatalf("decode resources/read: %v", err)
	}
	if len(readEnv.Result.Contents) != 1 || readEnv.Result.Contents[0].URI != wantURI || *readEnv.Result.Contents[0].Text != "docs-body:file:///readme.md" {
		t.Fatalf("resources/read = %+v", readEnv.Result)
	}
	if len(readURIs) != 1 || readURIs[0] != "server1:file:///readme.md" {
		t.Fatalf("readURIs = %+v", readURIs)
	}

	// 6. prompts/list & prompts/get.
	promptListRec := postMCP("/mcp", `{"jsonrpc":"2.0","id":13,"method":"prompts/list"}`, sessionID)
	var promptListEnv struct {
		Result upstream.PromptList `json:"result"`
	}
	if err := json.Unmarshal(promptListRec.Body.Bytes(), &promptListEnv); err != nil {
		t.Fatalf("decode prompts/list: %v", err)
	}
	wantPrompt := federatedIdentifier(server2ID, "review")
	if len(promptListEnv.Result.Prompts) != 1 || promptListEnv.Result.Prompts[0].Name != wantPrompt {
		t.Fatalf("prompts/list = %+v, want %q", promptListEnv.Result.Prompts, wantPrompt)
	}

	promptGetRec := postMCP("/mcp", `{"jsonrpc":"2.0","id":14,"method":"prompts/get","params":{"name":"`+wantPrompt+`","arguments":{"topic":"security"}}}`, sessionID)
	var promptGetEnv struct {
		Result upstream.GetPromptResult `json:"result"`
	}
	if err := json.Unmarshal(promptGetRec.Body.Bytes(), &promptGetEnv); err != nil {
		t.Fatalf("decode prompts/get: %v", err)
	}
	if len(promptGetEnv.Result.Messages) != 1 || promptGetEnv.Result.Messages[0].Content.Text != "Review security" {
		t.Fatalf("prompts/get = %+v", promptGetEnv.Result)
	}
	if len(promptGets) != 1 || promptGets[0] != "server2:review" {
		t.Fatalf("promptGets = %+v", promptGets)
	}

	// 7. Credential-reflecting resource and prompt payloads are blocked and never returned.
	leakResource = true
	leakedResRec := postMCP("/mcp", `{"jsonrpc":"2.0","id":15,"method":"resources/read","params":{"uri":"`+wantURI+`"}}`, sessionID)
	if strings.Contains(leakedResRec.Body.String(), secretToken) {
		t.Fatalf("credential leaked in resources/read response: %s", leakedResRec.Body.String())
	}
	_, resErrData := decodeRPCError(t, leakedResRec)
	if resErrData.Code != "upstream_unavailable" {
		t.Fatalf("leaked resource error code = %q, want upstream_unavailable", resErrData.Code)
	}
	leakResource = false

	leakPrompt = true
	leakedPromptRec := postMCP("/mcp", `{"jsonrpc":"2.0","id":16,"method":"prompts/get","params":{"name":"`+wantPrompt+`"}}`, sessionID)
	if strings.Contains(leakedPromptRec.Body.String(), secretToken) {
		t.Fatalf("credential leaked in prompts/get response: %s", leakedPromptRec.Body.String())
	}
	_, promptErrData := decodeRPCError(t, leakedPromptRec)
	if promptErrData.Code != "upstream_unavailable" {
		t.Fatalf("leaked prompt error code = %q, want upstream_unavailable", promptErrData.Code)
	}
	leakPrompt = false

	// 8. Rate limit enforcement on proxied resource/prompt calls.
	limiter.err = &limits.ExceededError{RetryAfter: 5 * time.Second}
	rlRec := postMCP("/mcp", `{"jsonrpc":"2.0","id":17,"method":"resources/read","params":{"uri":"`+wantURI+`"}}`, sessionID)
	_, rlData := decodeRPCError(t, rlRec)
	if rlData.Code != "tool_rate_limited" || rlData.RetryAfterSeconds != 5 {
		t.Fatalf("rate limited error = %+v", rlData)
	}
	limiter.err = nil

	// 9. Out-of-scope capabilities continue returning unsupported_capability.
	for _, tc := range []struct {
		method string
		cap    string
	}{
		{"resources/subscribe", "resources"},
		{"sampling/createMessage", "sampling"},
		{"roots/list", "roots"},
		{"logging/setLevel", "logging"},
		{"elicitation/create", "elicitation"},
	} {
		rec := postMCP("/mcp", `{"jsonrpc":"2.0","id":18,"method":"`+tc.method+`"}`, sessionID)
		env, data := decodeRPCError(t, rec)
		if env.Error.Code != rpcMethodNotFound || data.Code != "unsupported_capability" || data.Capability != tc.cap {
			t.Fatalf("%s error = (%d, %+v), want unsupported_capability(%s)", tc.method, env.Error.Code, data, tc.cap)
		}
	}

	// 10. Explicit ?toolset_id=... preserves unprefixed tool aliases and advertises only that server's capabilities.
	singleInit := postMCP("/mcp?toolset_id="+toolset1ID, `{"jsonrpc":"2.0","id":20,"method":"initialize","params":{"protocolVersion":"2025-11-25"}}`, "")
	if singleInit.Code != http.StatusOK {
		t.Fatalf("single initialize status = %d, body = %s", singleInit.Code, singleInit.Body.String())
	}
	singleSessionID := singleInit.Header().Get("Mcp-Session-Id")
	var singleInitEnv struct {
		Result initializeResult `json:"result"`
	}
	if err := json.Unmarshal(singleInit.Body.Bytes(), &singleInitEnv); err != nil {
		t.Fatalf("decode single initialize: %v", err)
	}
	if singleInitEnv.Result.Capabilities.Resources == nil || singleInitEnv.Result.Capabilities.Prompts != nil {
		t.Fatalf("single capabilities = %+v, want resources!=nil and prompts==nil", singleInitEnv.Result.Capabilities)
	}
	_ = postMCP("/mcp", `{"jsonrpc":"2.0","method":"notifications/initialized"}`, singleSessionID)

	singleList := postMCP("/mcp", `{"jsonrpc":"2.0","id":21,"method":"tools/list"}`, singleSessionID)
	var singleListEnv struct {
		Result listToolsResult `json:"result"`
	}
	if err := json.Unmarshal(singleList.Body.Bytes(), &singleListEnv); err != nil {
		t.Fatalf("decode single tools/list: %v", err)
	}
	if len(singleListEnv.Result.Tools) != 1 || singleListEnv.Result.Tools[0].Name != alias1 {
		t.Fatalf("single tools/list = %+v, want unprefixed [%q]", singleListEnv.Result.Tools, alias1)
	}
}

func TestMCPSessionCapabilityGating(t *testing.T) {
	t.Parallel()
	const (
		toolsOnlyServerID  = "0192cf87-d4ab-7f2e-a8b1-c2d3e4f50821"
		toolsOnlyServerRev = "0192cf87-d4ab-7f2e-a8b1-c2d3e4f50822"
		resOnlyServerID    = "0192cf87-d4ab-7f2e-a8b1-c2d3e4f50823"
		resOnlyServerRev   = "0192cf87-d4ab-7f2e-a8b1-c2d3e4f50824"
		promptOnlyServerID = "0192cf87-d4ab-7f2e-a8b1-c2d3e4f50825"
		promptOnlyServerRv = "0192cf87-d4ab-7f2e-a8b1-c2d3e4f50826"
		toolsOnlyTSID      = "0192cf87-d4ab-7f2e-a8b1-c2d3e4f50827"
		toolsOnlyTSRev     = "0192cf87-d4ab-7f2e-a8b1-c2d3e4f50828"
		resOnlyTSID        = "0192cf87-d4ab-7f2e-a8b1-c2d3e4f50829"
		resOnlyTSRev       = "0192cf87-d4ab-7f2e-a8b1-c2d3e4f5082a"
		promptOnlyTSID     = "0192cf87-d4ab-7f2e-a8b1-c2d3e4f5082b"
		promptOnlyTSRev    = "0192cf87-d4ab-7f2e-a8b1-c2d3e4f5082c"
	)

	schema := json.RawMessage(`{"type":"object"}`)
	serverTools := []routing.MCPTool{{Name: "ping", Description: "Ping", InputSchema: schema}}
	digest := catalogDigestFor(serverTools)
	credID := "0192cf87-d4ab-7f2e-a8b1-c2d3e4f5082d"

	toolsOnlyAlias := ids.ToolAlias(toolsOnlyServerID, "ping")
	resOnlyAlias := ids.ToolAlias(resOnlyServerID, "ping")
	promptOnlyAlias := ids.ToolAlias(promptOnlyServerID, "ping")

	toolsOnlyDraft := agent.Draft{
		ProjectID: testMCPProjectID,
		Name:      "tools-only-toolset",
		Toolset:   &agent.Toolset{Tools: []agent.Tool{{ServerID: toolsOnlyServerID, RevisionID: toolsOnlyServerRev, CatalogDigest: digest, Name: "ping", Alias: toolsOnlyAlias}}},
	}
	resOnlyDraft := agent.Draft{
		ProjectID: testMCPProjectID,
		Name:      "resources-only-toolset",
		Toolset:   &agent.Toolset{Tools: []agent.Tool{{ServerID: resOnlyServerID, RevisionID: resOnlyServerRev, CatalogDigest: digest, Name: "ping", Alias: resOnlyAlias}}},
	}
	promptOnlyDraft := agent.Draft{
		ProjectID: testMCPProjectID,
		Name:      "prompts-only-toolset",
		Toolset:   &agent.Toolset{Tools: []agent.Tool{{ServerID: promptOnlyServerID, RevisionID: promptOnlyServerRv, CatalogDigest: digest, Name: "ping", Alias: promptOnlyAlias}}},
	}

	protocol := messages.SupportedProtocols()[0]
	rel := newTestMCPRelease(t, []routing.MCPServer{
		{
			ID: toolsOnlyServerID, ProjectID: testMCPProjectID, RevisionID: toolsOnlyServerRev,
			Endpoint: "https://tools-only.example.test/mcp", Protocol: protocol,
			Digest: digest, CredentialID: &credID, Tools: serverTools,
		},
		{
			ID: resOnlyServerID, ProjectID: testMCPProjectID, RevisionID: resOnlyServerRev,
			Endpoint: "https://resources-only.example.test/mcp", Protocol: protocol,
			Digest: digest, CredentialID: &credID, Tools: serverTools,
		},
		{
			ID: promptOnlyServerID, ProjectID: testMCPProjectID, RevisionID: promptOnlyServerRv,
			Endpoint: "https://prompts-only.example.test/mcp", Protocol: protocol,
			Digest: digest, CredentialID: &credID, Tools: serverTools,
		},
	}, []agent.Revision{
		{
			ID: toolsOnlyTSRev, PublicationID: toolsOnlyTSID, ProjectID: testMCPProjectID, Kind: "toolset",
			Digest: agent.DraftDigest(toolsOnlyDraft), Definition: toolsOnlyDraft, Current: true,
		},
		{
			ID: resOnlyTSRev, PublicationID: resOnlyTSID, ProjectID: testMCPProjectID, Kind: "toolset",
			Digest: agent.DraftDigest(resOnlyDraft), Definition: resOnlyDraft, Current: true,
		},
		{
			ID: promptOnlyTSRev, PublicationID: promptOnlyTSID, ProjectID: testMCPProjectID, Kind: "toolset",
			Digest: agent.DraftDigest(promptOnlyDraft), Definition: promptOnlyDraft, Current: true,
		},
	})

	toolsOnlyPeer := &federatedTestPeer{
		protocol: protocol,
		caps:     upstream.Capabilities{Tools: true, Resources: false, Prompts: false},
		tools:    []upstream.ListedTool{{Name: "ping", Description: "Ping", InputSchema: schema}},
	}
	resOnlyPeer := &federatedTestPeer{
		protocol: protocol,
		caps:     upstream.Capabilities{Tools: true, Resources: true, Prompts: false},
		tools:    []upstream.ListedTool{{Name: "ping", Description: "Ping", InputSchema: schema}},
		resources: []upstream.Resource{
			{URI: "file:///readme.md", Name: "readme.md", MimeType: "text/markdown"},
		},
		resourceTemplates: []upstream.ResourceTemplate{
			{URITemplate: "file:///docs/{name}.md", Name: "doc-template"},
		},
	}
	promptOnlyPeer := &federatedTestPeer{
		protocol: protocol,
		caps:     upstream.Capabilities{Tools: true, Resources: false, Prompts: true},
		tools:    []upstream.ListedTool{{Name: "ping", Description: "Ping", InputSchema: schema}},
		prompts: []upstream.Prompt{
			{Name: "review", Description: "Code review"},
		},
	}

	auth := testMCPAuthority()
	auth.Policy = authority.KeyPolicy{
		Scopes:          []string{"tools"},
		AllowedToolsets: []string{toolsOnlyTSID, resOnlyTSID, promptOnlyTSID},
	}

	rt := &stubStreamableRuntime{auth: &auth, rel: rel}
	exec := NewExecutor(ExecutorOptions{
		Authority: federatedTestToolAuthority{rt},
		Ledger:    &testSimpleLedger{},
		Limiter:   &testNoopLimiter{},
		Auth:      secrets.NewAuthKey(make([]byte, 32), "inst-1"),
		Credentials: func(context.Context, string) ([]byte, error) {
			return []byte("secret-token"), nil
		},
		Connect: func(_ context.Context, endpoint string, _ []byte, _ upstream.TransportOptions) (upstream.Upstream, error) {
			switch {
			case strings.Contains(endpoint, "tools-only.example.test"):
				return toolsOnlyPeer, nil
			case strings.Contains(endpoint, "resources-only.example.test"):
				return resOnlyPeer, nil
			default:
				return promptOnlyPeer, nil
			}
		},
	})

	store, err := sessions.New(newInMemorySessionCommander(), "test:cap-gate")
	if err != nil {
		t.Fatal(err)
	}
	server := New(ServerOptions{Runtime: rt, Executor: exec, Sessions: store})
	mux := http.NewServeMux()
	server.Register(mux)

	postMCP := func(path, body, sessionID string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		req.Header.Set("Authorization", "Bearer test-secret")
		if sessionID != "" {
			req.Header.Set("Mcp-Session-Id", sessionID)
		}
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		return rec
	}

	initSession := func(t *testing.T, toolsetID string) (string, initializeCapabilities) {
		t.Helper()
		rec := postMCP("/mcp?toolset_id="+toolsetID, `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-11-25"}}`, "")
		if rec.Code != http.StatusOK {
			t.Fatalf("initialize status = %d, body = %s", rec.Code, rec.Body.String())
		}
		sid := rec.Header().Get("Mcp-Session-Id")
		if sid == "" {
			t.Fatal("missing Mcp-Session-Id header")
		}
		var env struct {
			Result initializeResult `json:"result"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
			t.Fatalf("decode initialize: %v", err)
		}
		notif := postMCP("/mcp", `{"jsonrpc":"2.0","method":"notifications/initialized"}`, sid)
		if notif.Code != http.StatusAccepted {
			t.Fatalf("initialized notification status = %d, want %d", notif.Code, http.StatusAccepted)
		}
		return sid, env.Result.Capabilities
	}

	assertUnsupported := func(t *testing.T, sessionID, body, wantCap string) {
		t.Helper()
		rec := postMCP("/mcp", body, sessionID)
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want %d (%s)", rec.Code, http.StatusOK, rec.Body.String())
		}
		env, data := decodeRPCError(t, rec)
		if env.Error.Code != rpcMethodNotFound || data.Code != "unsupported_capability" || data.Capability != wantCap {
			t.Fatalf("body=%s error=(%d, %+v), want (%d, unsupported_capability, %q)", body, env.Error.Code, data, rpcMethodNotFound, wantCap)
		}
	}

	resourceCalls := []struct {
		name string
		body string
	}{
		{"resources/list", `{"jsonrpc":"2.0","id":10,"method":"resources/list"}`},
		{"resources/list invalid cursor", `{"jsonrpc":"2.0","id":11,"method":"resources/list","params":{"cursor":"bogus"}}`},
		{"resources/templates/list", `{"jsonrpc":"2.0","id":12,"method":"resources/templates/list"}`},
		{"resources/read", `{"jsonrpc":"2.0","id":13,"method":"resources/read","params":{"uri":"file:///readme.md"}}`},
		{"resources/read missing params", `{"jsonrpc":"2.0","id":14,"method":"resources/read"}`},
	}

	promptCalls := []struct {
		name string
		body string
	}{
		{"prompts/list", `{"jsonrpc":"2.0","id":20,"method":"prompts/list"}`},
		{"prompts/list invalid cursor", `{"jsonrpc":"2.0","id":21,"method":"prompts/list","params":{"cursor":"bogus"}}`},
		{"prompts/get", `{"jsonrpc":"2.0","id":22,"method":"prompts/get","params":{"name":"review"}}`},
		{"prompts/get missing params", `{"jsonrpc":"2.0","id":23,"method":"prompts/get"}`},
	}

	t.Run("tools-only session rejects all resources and prompts methods", func(t *testing.T) {
		sid, caps := initSession(t, toolsOnlyTSID)
		if caps.Resources != nil || caps.Prompts != nil {
			t.Fatalf("capabilities = %+v, want resources==nil and prompts==nil", caps)
		}
		for _, tc := range resourceCalls {
			t.Run(tc.name, func(t *testing.T) {
				assertUnsupported(t, sid, tc.body, "resources")
			})
		}
		for _, tc := range promptCalls {
			t.Run(tc.name, func(t *testing.T) {
				assertUnsupported(t, sid, tc.body, "prompts")
			})
		}
		toolsRec := postMCP("/mcp", `{"jsonrpc":"2.0","id":30,"method":"tools/list"}`, sid)
		if toolsRec.Code != http.StatusOK {
			t.Fatalf("tools/list status = %d, body = %s", toolsRec.Code, toolsRec.Body.String())
		}
		var toolsEnv struct {
			Result listToolsResult `json:"result"`
		}
		if err := json.Unmarshal(toolsRec.Body.Bytes(), &toolsEnv); err != nil {
			t.Fatalf("decode tools/list: %v", err)
		}
		if len(toolsEnv.Result.Tools) != 1 || toolsEnv.Result.Tools[0].Name != toolsOnlyAlias {
			t.Fatalf("tools/list = %+v, want [%q]", toolsEnv.Result.Tools, toolsOnlyAlias)
		}
	})

	t.Run("resources-only session allows resources and rejects prompts", func(t *testing.T) {
		sid, caps := initSession(t, resOnlyTSID)
		if caps.Resources == nil || caps.Prompts != nil {
			t.Fatalf("capabilities = %+v, want resources!=nil and prompts==nil", caps)
		}

		resListRec := postMCP("/mcp", `{"jsonrpc":"2.0","id":31,"method":"resources/list"}`, sid)
		var resListEnv struct {
			Result upstream.ResourceList `json:"result"`
		}
		if err := json.Unmarshal(resListRec.Body.Bytes(), &resListEnv); err != nil {
			t.Fatalf("decode resources/list: %v", err)
		}
		if len(resListEnv.Result.Resources) != 1 || resListEnv.Result.Resources[0].URI != "file:///readme.md" {
			t.Fatalf("resources/list = %+v", resListEnv.Result.Resources)
		}

		tplRec := postMCP("/mcp", `{"jsonrpc":"2.0","id":32,"method":"resources/templates/list"}`, sid)
		var tplEnv struct {
			Result upstream.ResourceTemplateList `json:"result"`
		}
		if err := json.Unmarshal(tplRec.Body.Bytes(), &tplEnv); err != nil {
			t.Fatalf("decode resources/templates/list: %v", err)
		}
		if len(tplEnv.Result.ResourceTemplates) != 1 || tplEnv.Result.ResourceTemplates[0].URITemplate != "file:///docs/{name}.md" {
			t.Fatalf("resources/templates/list = %+v", tplEnv.Result.ResourceTemplates)
		}

		readRec := postMCP("/mcp", `{"jsonrpc":"2.0","id":33,"method":"resources/read","params":{"uri":"file:///readme.md"}}`, sid)
		var readEnv struct {
			Result upstream.ReadResourceResult `json:"result"`
		}
		if err := json.Unmarshal(readRec.Body.Bytes(), &readEnv); err != nil {
			t.Fatalf("decode resources/read: %v", err)
		}
		if len(readEnv.Result.Contents) != 1 || readEnv.Result.Contents[0].Text == nil || *readEnv.Result.Contents[0].Text != "content:file:///readme.md" {
			t.Fatalf("resources/read = %+v", readEnv.Result.Contents)
		}

		assertUnsupported(t, sid, `{"jsonrpc":"2.0","id":34,"method":"resources/subscribe","params":{"uri":"file:///readme.md"}}`, "resources")
		for _, tc := range promptCalls {
			t.Run(tc.name, func(t *testing.T) {
				assertUnsupported(t, sid, tc.body, "prompts")
			})
		}
	})

	t.Run("prompts-only session allows prompts and rejects resources", func(t *testing.T) {
		sid, caps := initSession(t, promptOnlyTSID)
		if caps.Resources != nil || caps.Prompts == nil {
			t.Fatalf("capabilities = %+v, want resources==nil and prompts!=nil", caps)
		}

		promptListRec := postMCP("/mcp", `{"jsonrpc":"2.0","id":41,"method":"prompts/list"}`, sid)
		var promptListEnv struct {
			Result upstream.PromptList `json:"result"`
		}
		if err := json.Unmarshal(promptListRec.Body.Bytes(), &promptListEnv); err != nil {
			t.Fatalf("decode prompts/list: %v", err)
		}
		if len(promptListEnv.Result.Prompts) != 1 || promptListEnv.Result.Prompts[0].Name != "review" {
			t.Fatalf("prompts/list = %+v", promptListEnv.Result.Prompts)
		}

		promptGetRec := postMCP("/mcp", `{"jsonrpc":"2.0","id":42,"method":"prompts/get","params":{"name":"review","arguments":{"topic":"security"}}}`, sid)
		var promptGetEnv struct {
			Result upstream.GetPromptResult `json:"result"`
		}
		if err := json.Unmarshal(promptGetRec.Body.Bytes(), &promptGetEnv); err != nil {
			t.Fatalf("decode prompts/get: %v", err)
		}
		if len(promptGetEnv.Result.Messages) != 1 || promptGetEnv.Result.Messages[0].Content.Text != "hello security" {
			t.Fatalf("prompts/get = %+v", promptGetEnv.Result)
		}

		for _, tc := range resourceCalls {
			t.Run(tc.name, func(t *testing.T) {
				assertUnsupported(t, sid, tc.body, "resources")
			})
		}
	})
}

type testReplayLedger struct {
	mu      sync.Mutex
	nextID  int
	settled map[string]accounting.RetainedCall
	byAtt   map[string]string
}

func newTestReplayLedger() *testReplayLedger {
	return &testReplayLedger{
		settled: map[string]accounting.RetainedCall{},
		byAtt:   map[string]string{},
	}
}

func (l *testReplayLedger) Reserve(_ context.Context, in accounting.ReserveInput) (accounting.ReserveResult, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if prior, ok := l.settled[in.CallDigest]; ok {
		return accounting.ReserveResult{Repeat: &prior}, nil
	}
	l.nextID++
	attID := "att-" + string(rune('0'+l.nextID))
	dispID := "disp-" + string(rune('0'+l.nextID))
	l.byAtt[attID] = in.CallDigest
	return accounting.ReserveResult{Reservation: &accounting.Reservation{AttemptID: attID, DispatchID: dispID}}, nil
}

func (l *testReplayLedger) MarkDispatched(context.Context, *accounting.Reservation, accounting.AttemptEvidence) error {
	return nil
}

func (l *testReplayLedger) ReleaseUndispatched(context.Context, *accounting.Reservation) error {
	return nil
}

func (l *testReplayLedger) RefuseUndispatched(context.Context, *accounting.Reservation, accounting.AttemptEvidence) error {
	return nil
}

func (l *testReplayLedger) MarkUnknown(context.Context, *accounting.Reservation, accounting.AttemptEvidence) error {
	return nil
}

func (l *testReplayLedger) Settle(_ context.Context, res *accounting.Reservation, ev accounting.AttemptEvidence) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if callDigest, ok := l.byAtt[res.AttemptID]; ok {
		l.settled[callDigest] = accounting.RetainedCall{
			AttemptID:  res.AttemptID,
			DispatchID: res.DispatchID,
			Status:     ev.Status,
		}
	}
	return nil
}

func TestUnifiedResourceURINamespacing(t *testing.T) {
	t.Parallel()

	const (
		server1ID  = "0192cf87-d4ab-7f2e-a8b1-c2d3e4f50a01"
		server1Rev = "0192cf87-d4ab-7f2e-a8b1-c2d3e4f50a02"
		server2ID  = "0192cf87-d4ab-7f2e-a8b1-c2d3e4f50a03"
		server2Rev = "0192cf87-d4ab-7f2e-a8b1-c2d3e4f50a04"
		toolset1ID = "0192cf87-d4ab-7f2e-a8b1-c2d3e4f50a05"
		toolset1Rv = "0192cf87-d4ab-7f2e-a8b1-c2d3e4f50a06"
		toolset2ID = "0192cf87-d4ab-7f2e-a8b1-c2d3e4f50a07"
		toolset2Rv = "0192cf87-d4ab-7f2e-a8b1-c2d3e4f50a08"
		credIDVal  = "0192cf87-d4ab-7f2e-a8b1-c2d3e4f50a09"
	)

	schema := json.RawMessage(`{"additionalProperties":false,"properties":{"query":{"type":"string"}},"required":["query"],"type":"object"}`)
	server1Tools := []routing.MCPTool{{Name: "fetch", Description: "Fetch doc", InputSchema: schema}}
	server2Tools := []routing.MCPTool{{Name: "inspect", Description: "Inspect code", InputSchema: schema}}
	digest1 := catalogDigestFor(server1Tools)
	digest2 := catalogDigestFor(server2Tools)
	alias1 := ids.ToolAlias(server1ID, "fetch")
	alias2 := ids.ToolAlias(server2ID, "inspect")
	credID := credIDVal

	newHarness := func(t *testing.T, server1Caps, server2Caps upstream.Capabilities, singleToolsetBothServers bool) (
		mux *http.ServeMux,
		toolCalls *int,
		postMCP func(path, body, sessionID string) *httptest.ResponseRecorder,
		initSession func(path string) string,
	) {
		t.Helper()

		var revisions []agent.Revision
		var allowedToolsets []string
		if singleToolsetBothServers {
			draft := agent.Draft{
				ProjectID: testMCPProjectID,
				Name:      "combined-toolset",
				Toolset: &agent.Toolset{Tools: []agent.Tool{
					{ServerID: server1ID, RevisionID: server1Rev, CatalogDigest: digest1, Name: "fetch", Alias: alias1},
					{ServerID: server2ID, RevisionID: server2Rev, CatalogDigest: digest2, Name: "inspect", Alias: alias2},
				}},
			}
			revisions = []agent.Revision{{
				ID: toolset1Rv, PublicationID: toolset1ID, ProjectID: testMCPProjectID, Kind: "toolset",
				Digest: agent.DraftDigest(draft), Definition: draft, Current: true,
			}}
			allowedToolsets = []string{toolset1ID}
		} else {
			draft1 := agent.Draft{
				ProjectID: testMCPProjectID,
				Name:      "docs-toolset",
				Toolset:   &agent.Toolset{Tools: []agent.Tool{{ServerID: server1ID, RevisionID: server1Rev, CatalogDigest: digest1, Name: "fetch", Alias: alias1}}},
			}
			draft2 := agent.Draft{
				ProjectID: testMCPProjectID,
				Name:      "code-toolset",
				Toolset:   &agent.Toolset{Tools: []agent.Tool{{ServerID: server2ID, RevisionID: server2Rev, CatalogDigest: digest2, Name: "inspect", Alias: alias2}}},
			}
			revisions = []agent.Revision{
				{
					ID: toolset1Rv, PublicationID: toolset1ID, ProjectID: testMCPProjectID, Kind: "toolset",
					Digest: agent.DraftDigest(draft1), Definition: draft1, Current: true,
				},
				{
					ID: toolset2Rv, PublicationID: toolset2ID, ProjectID: testMCPProjectID, Kind: "toolset",
					Digest: agent.DraftDigest(draft2), Definition: draft2, Current: true,
				},
			}
			allowedToolsets = []string{toolset1ID, toolset2ID}
		}

		rel := newTestMCPRelease(t, []routing.MCPServer{
			{
				ID: server1ID, ProjectID: testMCPProjectID, RevisionID: server1Rev,
				Endpoint: "https://server1.example.test/mcp", Protocol: messages.SupportedProtocols()[0],
				Digest: digest1, CredentialID: &credID, Tools: server1Tools,
			},
			{
				ID: server2ID, ProjectID: testMCPProjectID, RevisionID: server2Rev,
				Endpoint: "https://server2.example.test/mcp", Protocol: messages.SupportedProtocols()[0],
				Digest: digest2, CredentialID: &credID, Tools: server2Tools,
			},
		}, revisions)

		var calls int
		resText := "embedded-body"
		peer1 := &federatedTestPeer{
			protocol: messages.SupportedProtocols()[0],
			caps:     server1Caps,
			tools:    []upstream.ListedTool{{Name: "fetch", Description: "Fetch doc", InputSchema: schema}},
			resources: []upstream.Resource{
				{URI: "file:///docs/a.md", Name: "a.md"},
				{URI: "file:///docs/b.md", Name: "b.md"},
			},
			prompts: []upstream.Prompt{{Name: "review", Description: "Review"}},
			getPromptFn: func(string, map[string]string) (upstream.GetPromptResult, error) {
				text := "prompt-embedded"
				return upstream.GetPromptResult{
					Description: "Review prompt",
					Messages: []upstream.PromptMessage{
						{Role: "user", Content: upstream.ToolContent{
							Type:     "resource",
							Resource: &upstream.ResourceContents{URI: "file:///docs/a.md", MimeType: "text/markdown", Text: &text},
						}},
						{Role: "user", Content: upstream.ToolContent{
							Type: "resource_link",
							URI:  "file:///docs/b.md",
							Name: "b.md",
						}},
					},
				}, nil
			},
			callToolFn: func(string, json.RawMessage) (upstream.ToolResult, error) {
				calls++
				return upstream.ToolResult{
					Content: []upstream.ToolContent{
						{Type: "text", Text: "summary"},
						{Type: "resource", Resource: &upstream.ResourceContents{URI: "file:///docs/a.md", MimeType: "text/markdown", Text: &resText}},
						{Type: "resource_link", URI: "file:///docs/b.md", Name: "b.md"},
					},
				}, nil
			},
		}
		peer2 := &federatedTestPeer{
			protocol:  messages.SupportedProtocols()[0],
			caps:      server2Caps,
			tools:     []upstream.ListedTool{{Name: "inspect", Description: "Inspect code", InputSchema: schema}},
			resources: []upstream.Resource{{URI: "file:///code/main.go", Name: "main.go"}},
			prompts:   []upstream.Prompt{{Name: "review", Description: "Code review"}},
		}

		auth := testMCPAuthority()
		auth.Policy = authority.KeyPolicy{
			Scopes:          []string{"tools"},
			AllowedToolsets: allowedToolsets,
		}
		rt := &stubStreamableRuntime{auth: &auth, rel: rel}
		exec := NewExecutor(ExecutorOptions{
			Authority: federatedTestToolAuthority{rt},
			Ledger:    newTestReplayLedger(),
			Limiter:   &testNoopLimiter{},
			Auth:      secrets.NewAuthKey(make([]byte, 32), "inst-1"),
			Credentials: func(context.Context, string) ([]byte, error) {
				return []byte("secret-token"), nil
			},
			Connect: func(_ context.Context, endpoint string, _ []byte, _ upstream.TransportOptions) (upstream.Upstream, error) {
				if strings.Contains(endpoint, "server1.example.test") {
					return peer1, nil
				}
				return peer2, nil
			},
		})
		store, err := sessions.New(newInMemorySessionCommander(), "test:unified-uri")
		if err != nil {
			t.Fatal(err)
		}
		srv := New(ServerOptions{Runtime: rt, Executor: exec, Sessions: store})
		mux = http.NewServeMux()
		srv.Register(mux)

		postMCP = func(path, body, sessionID string) *httptest.ResponseRecorder {
			req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Accept", "application/json, text/event-stream")
			req.Header.Set("Authorization", "Bearer test-secret")
			if sessionID != "" {
				req.Header.Set("Mcp-Session-Id", sessionID)
			}
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, req)
			return rec
		}

		initSession = func(path string) string {
			rec := postMCP(path, `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-11-25"}}`, "")
			if rec.Code != http.StatusOK {
				t.Fatalf("initialize(%s) status = %d, body = %s", path, rec.Code, rec.Body.String())
			}
			sid := rec.Header().Get("Mcp-Session-Id")
			_ = postMCP("/mcp", `{"jsonrpc":"2.0","method":"notifications/initialized"}`, sid)
			return sid
		}

		return mux, &calls, postMCP, initSession
	}

	assertReadResolves := func(t *testing.T, postMCP func(string, string, string) *httptest.ResponseRecorder, sessionID, uri, wantUpstreamURI string) {
		t.Helper()
		rec := postMCP("/mcp", `{"jsonrpc":"2.0","id":99,"method":"resources/read","params":{"uri":"`+uri+`"}}`, sessionID)
		var env struct {
			Result upstream.ReadResourceResult `json:"result"`
			Error  *messages.Error             `json:"error"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
			t.Fatalf("decode resources/read(%s): %v", uri, err)
		}
		if env.Error != nil {
			t.Fatalf("resources/read(%s) failed: %+v", uri, env.Error)
		}
		if len(env.Result.Contents) != 1 || env.Result.Contents[0].URI != uri || *env.Result.Contents[0].Text != "content:"+wantUpstreamURI {
			t.Fatalf("resources/read(%s) = %+v, want URI %q and text %q", uri, env.Result.Contents, uri, "content:"+wantUpstreamURI)
		}
	}

	t.Run("federated session tools/call completed and replayed plus REST replay returns raw URIs", func(t *testing.T) {
		t.Parallel()
		_, calls, postMCP, initSession := newHarness(
			t,
			upstream.Capabilities{Tools: true, Resources: true, Prompts: false},
			upstream.Capabilities{Tools: true, Resources: false, Prompts: true},
			false,
		)
		sid := initSession("/mcp")
		toolName := federatedIdentifier(server1ID, alias1)
		wantA := federatedResourceURI(server1ID, "file:///docs/a.md")
		wantB := federatedResourceURI(server1ID, "file:///docs/b.md")

		callBody := `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"` + toolName + `","arguments":{"query":"q"},"_meta":{"olp.call_id":"fed-call-1"}}}`
		for _, label := range []string{"completed", "replayed"} {
			rec := postMCP("/mcp", callBody, sid)
			var env struct {
				Result sessionCallResult `json:"result"`
				Error  *messages.Error   `json:"error"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil || env.Error != nil {
				t.Fatalf("%s tools/call failed: err=%v rpc=%+v body=%s", label, err, env.Error, rec.Body.String())
			}
			if len(env.Result.Content) != 3 ||
				env.Result.Content[1].Resource == nil || env.Result.Content[1].Resource.URI != wantA ||
				env.Result.Content[2].URI != wantB {
				t.Fatalf("%s tools/call content = %+v, want URIs (%q, %q)", label, env.Result.Content, wantA, wantB)
			}
			assertReadResolves(t, postMCP, sid, env.Result.Content[1].Resource.URI, "file:///docs/a.md")
			assertReadResolves(t, postMCP, sid, env.Result.Content[2].URI, "file:///docs/b.md")
		}
		if *calls != 1 {
			t.Fatalf("upstream call count = %d, want 1 (second call should replay)", *calls)
		}

		// Non-session REST endpoint replaying the same CallID must receive raw upstream URIs.
		restBody := `{"toolset_id":"` + toolset1ID + `","name":"` + alias1 + `","call_id":"fed-call-1","arguments":{"query":"q"}}`
		restRec := postMCP("/v1/mcp/tools/call", restBody, "")
		if restRec.Code != http.StatusOK {
			t.Fatalf("REST replay status = %d, body = %s", restRec.Code, restRec.Body.String())
		}
		var restResp toolCallResponse
		if err := json.Unmarshal(restRec.Body.Bytes(), &restResp); err != nil {
			t.Fatalf("decode REST response: %v", err)
		}
		if len(restResp.Content) != 3 ||
			restResp.Content[1].Resource == nil || restResp.Content[1].Resource.URI != "file:///docs/a.md" ||
			restResp.Content[2].URI != "file:///docs/b.md" {
			t.Fatalf("REST replay content = %+v, want raw upstream URIs", restResp.Content)
		}
		if *calls != 1 {
			t.Fatalf("upstream call count after REST replay = %d, want 1", *calls)
		}
	})

	t.Run("federated links from a server without resources stay raw", func(t *testing.T) {
		t.Parallel()
		_, _, postMCP, initSession := newHarness(t,
			upstream.Capabilities{Tools: true, Prompts: true},
			upstream.Capabilities{Tools: true, Resources: true}, false)
		sid := initSession("/mcp")
		tool := federatedIdentifier(server1ID, alias1)
		prompt := federatedIdentifier(server1ID, "review")
		for _, body := range []string{
			`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"` + tool + `","arguments":{"query":"q"},"_meta":{"olp.call_id":"raw-call"}}}`,
			`{"jsonrpc":"2.0","id":3,"method":"prompts/get","params":{"name":"` + prompt + `"}}`,
		} {
			rec := postMCP("/mcp", body, sid)
			var env struct {
				Result struct {
					Content  []upstream.ToolContent   `json:"content"`
					Messages []upstream.PromptMessage `json:"messages"`
				} `json:"result"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
				t.Fatal(err)
			}
			blocks := env.Result.Content
			for _, msg := range env.Result.Messages {
				blocks = append(blocks, msg.Content)
			}
			if len(blocks) < 2 {
				t.Fatalf("missing resource blocks in %s", rec.Body.String())
			}
			resource, link := blocks[len(blocks)-2].Resource, blocks[len(blocks)-1]
			if resource == nil || resource.URI != "file:///docs/a.md" || link.URI != "file:///docs/b.md" {
				t.Errorf("expected raw URIs from server without resources, got %s", rec.Body.String())
			}
		}
	})

	t.Run("single-toolset single-resource-server session preserves raw URIs", func(t *testing.T) {
		t.Parallel()
		_, calls, postMCP, initSession := newHarness(
			t,
			upstream.Capabilities{Tools: true, Resources: true, Prompts: false},
			upstream.Capabilities{Tools: true, Resources: false, Prompts: false},
			false,
		)
		sid := initSession("/mcp?toolset_id=" + toolset1ID)
		callBody := `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"` + alias1 + `","arguments":{"query":"q"},"_meta":{"olp.call_id":"single-call-1"}}}`
		for _, label := range []string{"completed", "replayed"} {
			rec := postMCP("/mcp", callBody, sid)
			var env struct {
				Result sessionCallResult `json:"result"`
				Error  *messages.Error   `json:"error"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil || env.Error != nil {
				t.Fatalf("%s tools/call failed: err=%v rpc=%+v body=%s", label, err, env.Error, rec.Body.String())
			}
			if len(env.Result.Content) != 3 ||
				env.Result.Content[1].Resource == nil || env.Result.Content[1].Resource.URI != "file:///docs/a.md" ||
				env.Result.Content[2].URI != "file:///docs/b.md" {
				t.Fatalf("%s tools/call content = %+v, want raw URIs", label, env.Result.Content)
			}
			assertReadResolves(t, postMCP, sid, env.Result.Content[1].Resource.URI, "file:///docs/a.md")
			assertReadResolves(t, postMCP, sid, env.Result.Content[2].URI, "file:///docs/b.md")
		}
		if *calls != 1 {
			t.Fatalf("upstream call count = %d, want 1", *calls)
		}
	})

	t.Run("asymmetric single-toolset with 1 prompt server and 2 resource servers", func(t *testing.T) {
		t.Parallel()
		_, calls, postMCP, initSession := newHarness(
			t,
			upstream.Capabilities{Tools: true, Resources: true, Prompts: true},
			upstream.Capabilities{Tools: true, Resources: true, Prompts: false},
			true,
		)
		sid := initSession("/mcp?toolset_id=" + toolset1ID)
		wantA := federatedResourceURI(server1ID, "file:///docs/a.md")
		wantB := federatedResourceURI(server1ID, "file:///docs/b.md")

		// prompts/list keeps prompt name un-namespaced (only 1 prompt server).
		plistRec := postMCP("/mcp", `{"jsonrpc":"2.0","id":2,"method":"prompts/list"}`, sid)
		var plistEnv struct {
			Result upstream.PromptList `json:"result"`
		}
		if err := json.Unmarshal(plistRec.Body.Bytes(), &plistEnv); err != nil {
			t.Fatalf("decode prompts/list: %v", err)
		}
		if len(plistEnv.Result.Prompts) != 1 || plistEnv.Result.Prompts[0].Name != "review" {
			t.Fatalf("prompts/list = %+v, want un-namespaced [review]", plistEnv.Result.Prompts)
		}

		// prompts/get with un-namespaced name returns namespaced resource URIs (2 resource servers).
		pgetRec := postMCP("/mcp", `{"jsonrpc":"2.0","id":3,"method":"prompts/get","params":{"name":"review"}}`, sid)
		var pgetEnv struct {
			Result upstream.GetPromptResult `json:"result"`
			Error  *messages.Error          `json:"error"`
		}
		if err := json.Unmarshal(pgetRec.Body.Bytes(), &pgetEnv); err != nil || pgetEnv.Error != nil {
			t.Fatalf("prompts/get failed: err=%v rpc=%+v body=%s", err, pgetEnv.Error, pgetRec.Body.String())
		}
		if len(pgetEnv.Result.Messages) != 2 ||
			pgetEnv.Result.Messages[0].Content.Resource == nil || pgetEnv.Result.Messages[0].Content.Resource.URI != wantA ||
			pgetEnv.Result.Messages[1].Content.URI != wantB {
			t.Fatalf("prompts/get messages = %+v, want namespaced (%q, %q)", pgetEnv.Result.Messages, wantA, wantB)
		}
		assertReadResolves(t, postMCP, sid, pgetEnv.Result.Messages[0].Content.Resource.URI, "file:///docs/a.md")
		assertReadResolves(t, postMCP, sid, pgetEnv.Result.Messages[1].Content.URI, "file:///docs/b.md")

		// tools/call also namespaces resource URIs in this multi-resource-server session (Completed & Replayed).
		callBody := `{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"` + alias1 + `","arguments":{"query":"q"},"_meta":{"olp.call_id":"asym-res-call-1"}}}`
		for _, label := range []string{"completed", "replayed"} {
			rec := postMCP("/mcp", callBody, sid)
			var env struct {
				Result sessionCallResult `json:"result"`
				Error  *messages.Error   `json:"error"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil || env.Error != nil {
				t.Fatalf("%s tools/call failed: err=%v rpc=%+v", label, err, env.Error)
			}
			if len(env.Result.Content) != 3 ||
				env.Result.Content[1].Resource == nil || env.Result.Content[1].Resource.URI != wantA ||
				env.Result.Content[2].URI != wantB {
				t.Fatalf("%s tools/call content = %+v, want namespaced (%q, %q)", label, env.Result.Content, wantA, wantB)
			}
			assertReadResolves(t, postMCP, sid, env.Result.Content[1].Resource.URI, "file:///docs/a.md")
			assertReadResolves(t, postMCP, sid, env.Result.Content[2].URI, "file:///docs/b.md")
		}
		if *calls != 1 {
			t.Fatalf("upstream call count = %d, want 1", *calls)
		}
	})

	t.Run("asymmetric single-toolset with 2 prompt servers and 1 resource server", func(t *testing.T) {
		t.Parallel()
		_, _, postMCP, initSession := newHarness(
			t,
			upstream.Capabilities{Tools: true, Resources: true, Prompts: true},
			upstream.Capabilities{Tools: true, Resources: false, Prompts: true},
			true,
		)
		sid := initSession("/mcp?toolset_id=" + toolset1ID)
		wantPrompt1 := federatedIdentifier(server1ID, "review")

		// prompts/list namespaces prompt names (2 prompt servers).
		plistRec := postMCP("/mcp", `{"jsonrpc":"2.0","id":2,"method":"prompts/list"}`, sid)
		var plistEnv struct {
			Result upstream.PromptList `json:"result"`
		}
		if err := json.Unmarshal(plistRec.Body.Bytes(), &plistEnv); err != nil {
			t.Fatalf("decode prompts/list: %v", err)
		}
		if len(plistEnv.Result.Prompts) != 2 || plistEnv.Result.Prompts[0].Name != wantPrompt1 {
			t.Fatalf("prompts/list = %+v, want namespaced starting with %q", plistEnv.Result.Prompts, wantPrompt1)
		}

		// prompts/get with namespaced prompt name leaves embedded resource URIs un-namespaced (1 resource server).
		pgetRec := postMCP("/mcp", `{"jsonrpc":"2.0","id":3,"method":"prompts/get","params":{"name":"`+wantPrompt1+`"}}`, sid)
		var pgetEnv struct {
			Result upstream.GetPromptResult `json:"result"`
			Error  *messages.Error          `json:"error"`
		}
		if err := json.Unmarshal(pgetRec.Body.Bytes(), &pgetEnv); err != nil || pgetEnv.Error != nil {
			t.Fatalf("prompts/get failed: err=%v rpc=%+v body=%s", err, pgetEnv.Error, pgetRec.Body.String())
		}
		if len(pgetEnv.Result.Messages) != 2 ||
			pgetEnv.Result.Messages[0].Content.Resource == nil || pgetEnv.Result.Messages[0].Content.Resource.URI != "file:///docs/a.md" ||
			pgetEnv.Result.Messages[1].Content.URI != "file:///docs/b.md" {
			t.Fatalf("prompts/get messages = %+v, want raw upstream URIs", pgetEnv.Result.Messages)
		}
		assertReadResolves(t, postMCP, sid, pgetEnv.Result.Messages[0].Content.Resource.URI, "file:///docs/a.md")
		assertReadResolves(t, postMCP, sid, pgetEnv.Result.Messages[1].Content.URI, "file:///docs/b.md")
	})
}
