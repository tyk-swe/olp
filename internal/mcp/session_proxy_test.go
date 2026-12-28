package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/tyk-swe/olp/internal/domain/agent"
	"github.com/tyk-swe/olp/internal/domain/ids"
	"github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/mcp/messages"
	"github.com/tyk-swe/olp/internal/mcp/sessions"
	"github.com/tyk-swe/olp/internal/mcp/upstream"
	"github.com/tyk-swe/olp/internal/platform/secrets"
	"github.com/tyk-swe/olp/internal/routing"
)

func TestResolveFederatedTarget(t *testing.T) {
	t.Parallel()

	const (
		server1ID = "0192cf87-d4ab-7f2e-a8b1-c2d3e4f50901"
		server2ID = "0192cf87-d4ab-7f2e-a8b1-c2d3e4f50902"
	)

	targets := []pinnedServerTarget{
		{toolsetID: "ts-1", tool: routing.MCPToolsetTool{ServerID: server1ID}},
		{toolsetID: "ts-2", tool: routing.MCPToolsetTool{ServerID: server2ID}},
	}

	t.Run("empty targets returns not found", func(t *testing.T) {
		t.Parallel()
		for _, ns := range []bool{false, true} {
			if _, _, ok := resolveFederatedTarget(nil, ns, "file:///a", parseFederatedResourceURI); ok {
				t.Fatalf("namespace=%v: expected ok=false for empty targets", ns)
			}
		}
	})

	t.Run("non-namespaced returns first target verbatim without parsing", func(t *testing.T) {
		t.Parallel()
		parseCalled := false
		target, original, ok := resolveFederatedTarget(targets, false, "file:///readme.md", func(string) (string, string, bool) {
			parseCalled = true
			return "", "", false
		})
		if !ok {
			t.Fatal("expected ok=true")
		}
		if parseCalled {
			t.Fatal("parse should not be called when namespace=false")
		}
		if target.tool.ServerID != server1ID || original != "file:///readme.md" {
			t.Fatalf("got (%q, %q), want (%q, %q)", target.tool.ServerID, original, server1ID, "file:///readme.md")
		}
	})

	t.Run("namespaced resource URI resolves matching target", func(t *testing.T) {
		t.Parallel()
		uri := federatedResourceURI(server2ID, "file:///docs/guide.md")
		target, original, ok := resolveFederatedTarget(targets, true, uri, parseFederatedResourceURI)
		if !ok {
			t.Fatalf("expected ok=true for %q", uri)
		}
		if target.tool.ServerID != server2ID || original != "file:///docs/guide.md" {
			t.Fatalf("got (%q, %q), want (%q, %q)", target.tool.ServerID, original, server2ID, "file:///docs/guide.md")
		}
	})

	t.Run("namespaced prompt identifier resolves matching target with hyphen in name", func(t *testing.T) {
		t.Parallel()
		id := federatedIdentifier(server2ID, "code-review-prompt")
		target, original, ok := resolveFederatedTarget(targets, true, id, parseFederatedIdentifier)
		if !ok {
			t.Fatalf("expected ok=true for %q", id)
		}
		if target.tool.ServerID != server2ID || original != "code-review-prompt" {
			t.Fatalf("got (%q, %q), want (%q, %q)", target.tool.ServerID, original, server2ID, "code-review-prompt")
		}
	})

	t.Run("namespaced malformed or unknown prefix returns not found", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name      string
			requested string
			parse     func(string) (string, string, bool)
		}{
			{"resource missing scheme", "file:///readme.md", parseFederatedResourceURI},
			{"resource empty original", "olp://" + serverPrefix(server1ID) + "/", parseFederatedResourceURI},
			{"resource unknown server", federatedResourceURI("0192cf87-d4ab-7f2e-a8b1-c2d3e4f50999", "file:///a"), parseFederatedResourceURI},
			{"prompt missing separator", "review", parseFederatedIdentifier},
			{"prompt empty name", serverPrefix(server1ID) + "-", parseFederatedIdentifier},
			{"prompt unknown server", federatedIdentifier("0192cf87-d4ab-7f2e-a8b1-c2d3e4f50999", "review"), parseFederatedIdentifier},
		} {
			if _, _, ok := resolveFederatedTarget(targets, true, tc.requested, tc.parse); ok {
				t.Fatalf("%s: expected ok=false for %q", tc.name, tc.requested)
			}
		}
	})
}

type paginatedTestPeer struct {
	federatedTestPeer
	listResourcesFn         func(cursor string) (upstream.ResourceList, error)
	listResourceTemplatesFn func(cursor string) (upstream.ResourceTemplateList, error)
	listPromptsFn           func(cursor string) (upstream.PromptList, error)
}

func (p *paginatedTestPeer) ListResources(_ context.Context, cursor string) (upstream.ResourceList, error) {
	if p.listResourcesFn != nil {
		return p.listResourcesFn(cursor)
	}
	return p.federatedTestPeer.ListResources(context.Background(), cursor)
}

func (p *paginatedTestPeer) ListResourceTemplates(_ context.Context, cursor string) (upstream.ResourceTemplateList, error) {
	if p.listResourceTemplatesFn != nil {
		return p.listResourceTemplatesFn(cursor)
	}
	return p.federatedTestPeer.ListResourceTemplates(context.Background(), cursor)
}

func (p *paginatedTestPeer) ListPrompts(_ context.Context, cursor string) (upstream.PromptList, error) {
	if p.listPromptsFn != nil {
		return p.listPromptsFn(cursor)
	}
	return p.federatedTestPeer.ListPrompts(context.Background(), cursor)
}

func TestProxySessionListPaginationAndBounds(t *testing.T) {
	t.Parallel()

	const (
		serverID   = "0192cf87-d4ab-7f2e-a8b1-c2d3e4f50911"
		serverRev  = "0192cf87-d4ab-7f2e-a8b1-c2d3e4f50912"
		toolsetID  = "0192cf87-d4ab-7f2e-a8b1-c2d3e4f50913"
		toolsetRev = "0192cf87-d4ab-7f2e-a8b1-c2d3e4f50914"
		credSecret = "proxy-list-secret-token-9876"
	)

	schema := json.RawMessage(`{"type":"object"}`)
	serverTools := []routing.MCPTool{{Name: "ping", Description: "Ping", InputSchema: schema}}
	digest := catalogDigestFor(serverTools)
	credID := "0192cf87-d4ab-7f2e-a8b1-c2d3e4f50915"
	alias := ids.ToolAlias(serverID, "ping")

	draft := agent.Draft{
		ProjectID: testMCPProjectID,
		Name:      "proxy-list-toolset",
		Toolset:   &agent.Toolset{Tools: []agent.Tool{{ServerID: serverID, RevisionID: serverRev, CatalogDigest: digest, Name: "ping", Alias: alias}}},
	}

	rel := newTestMCPRelease(t, []routing.MCPServer{
		{
			ID: serverID, ProjectID: testMCPProjectID, RevisionID: serverRev,
			Endpoint: "https://proxy-list.example.test/mcp", Protocol: messages.SupportedProtocols()[0],
			Digest: digest, CredentialID: &credID, Tools: serverTools,
		},
	}, []agent.Revision{
		{
			ID: toolsetRev, PublicationID: toolsetID, ProjectID: testMCPProjectID, Kind: "toolset",
			Digest: agent.DraftDigest(draft), Definition: draft, Current: true,
		},
	})

	peer := &paginatedTestPeer{
		federatedTestPeer: federatedTestPeer{
			protocol: messages.SupportedProtocols()[0],
			caps:     upstream.Capabilities{Tools: true, Resources: true, Prompts: true},
			tools:    []upstream.ListedTool{{Name: "ping", Description: "Ping", InputSchema: schema}},
		},
	}

	auth := testMCPAuthority()
	auth.Policy = authority.KeyPolicy{
		Scopes:          []string{"tools"},
		AllowedToolsets: []string{toolsetID},
	}

	rt := &stubStreamableRuntime{auth: &auth, rel: rel}
	exec := NewExecutor(ExecutorOptions{
		Authority: federatedTestToolAuthority{rt},
		Ledger:    &testSimpleLedger{},
		Limiter:   &testNoopLimiter{},
		Auth:      secrets.NewAuthKey(make([]byte, 32), "inst-1"),
		Credentials: func(context.Context, string) ([]byte, error) {
			return []byte(credSecret), nil
		},
		Connect: func(context.Context, string, []byte, upstream.TransportOptions) (upstream.Upstream, error) {
			return peer, nil
		},
	})

	store, err := sessions.New(newInMemorySessionCommander(), "test:proxy-list")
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

	// Initialize single-toolset session so pagination returns unprefixed URIs and names.
	initRec := postMCP("/mcp", `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-11-25"}}`, "")
	if initRec.Code != http.StatusOK {
		t.Fatalf("initialize status = %d, body = %s", initRec.Code, initRec.Body.String())
	}
	sessionID := initRec.Header().Get("Mcp-Session-Id")
	_ = postMCP("/mcp", `{"jsonrpc":"2.0","method":"notifications/initialized"}`, sessionID)

	// 1. Multi-page pagination succeeds across all three list methods.
	peer.listResourcesFn = func(cursor string) (upstream.ResourceList, error) {
		switch cursor {
		case "":
			return upstream.ResourceList{
				Resources:  []upstream.Resource{{URI: "file:///p1", Name: "p1"}},
				NextCursor: "c1",
			}, nil
		case "c1":
			return upstream.ResourceList{
				Resources: []upstream.Resource{{URI: "file:///p2", Name: "p2"}},
			}, nil
		default:
			t.Errorf("unexpected resources cursor %q", cursor)
			return upstream.ResourceList{}, nil
		}
	}
	resRec := postMCP("/mcp", `{"jsonrpc":"2.0","id":2,"method":"resources/list"}`, sessionID)
	var resEnv struct {
		Result upstream.ResourceList `json:"result"`
	}
	if err := json.Unmarshal(resRec.Body.Bytes(), &resEnv); err != nil {
		t.Fatalf("decode resources/list: %v", err)
	}
	if len(resEnv.Result.Resources) != 2 ||
		resEnv.Result.Resources[0].URI != "file:///p1" ||
		resEnv.Result.Resources[1].URI != "file:///p2" {
		t.Fatalf("resources/list = %+v", resEnv.Result.Resources)
	}

	peer.listResourceTemplatesFn = func(cursor string) (upstream.ResourceTemplateList, error) {
		switch cursor {
		case "":
			return upstream.ResourceTemplateList{
				ResourceTemplates: []upstream.ResourceTemplate{{URITemplate: "file:///t1/{id}", Name: "t1"}},
				NextCursor:        "tc1",
			}, nil
		case "tc1":
			return upstream.ResourceTemplateList{
				ResourceTemplates: []upstream.ResourceTemplate{{URITemplate: "file:///t2/{id}", Name: "t2"}},
			}, nil
		default:
			t.Errorf("unexpected template cursor %q", cursor)
			return upstream.ResourceTemplateList{}, nil
		}
	}
	tmplRec := postMCP("/mcp", `{"jsonrpc":"2.0","id":3,"method":"resources/templates/list"}`, sessionID)
	var tmplEnv struct {
		Result upstream.ResourceTemplateList `json:"result"`
	}
	if err := json.Unmarshal(tmplRec.Body.Bytes(), &tmplEnv); err != nil {
		t.Fatalf("decode resources/templates/list: %v", err)
	}
	if len(tmplEnv.Result.ResourceTemplates) != 2 ||
		tmplEnv.Result.ResourceTemplates[0].URITemplate != "file:///t1/{id}" ||
		tmplEnv.Result.ResourceTemplates[1].URITemplate != "file:///t2/{id}" {
		t.Fatalf("resources/templates/list = %+v", tmplEnv.Result.ResourceTemplates)
	}

	peer.listPromptsFn = func(cursor string) (upstream.PromptList, error) {
		switch cursor {
		case "":
			return upstream.PromptList{
				Prompts:    []upstream.Prompt{{Name: "first"}},
				NextCursor: "pc1",
			}, nil
		case "pc1":
			return upstream.PromptList{
				Prompts: []upstream.Prompt{{Name: "second"}},
			}, nil
		default:
			t.Errorf("unexpected prompt cursor %q", cursor)
			return upstream.PromptList{}, nil
		}
	}
	promptRec := postMCP("/mcp", `{"jsonrpc":"2.0","id":4,"method":"prompts/list"}`, sessionID)
	var promptEnv struct {
		Result upstream.PromptList `json:"result"`
	}
	if err := json.Unmarshal(promptRec.Body.Bytes(), &promptEnv); err != nil {
		t.Fatalf("decode prompts/list: %v", err)
	}
	if len(promptEnv.Result.Prompts) != 2 ||
		promptEnv.Result.Prompts[0].Name != "first" ||
		promptEnv.Result.Prompts[1].Name != "second" {
		t.Fatalf("prompts/list = %+v", promptEnv.Result.Prompts)
	}

	// 2. Credential reflection in page fields (including NextCursor) is rejected and never leaked.
	peer.listResourcesFn = func(string) (upstream.ResourceList, error) {
		return upstream.ResourceList{
			Resources:  []upstream.Resource{{URI: "file:///ok", Name: "ok"}},
			NextCursor: "cursor-" + credSecret,
		}, nil
	}
	leakRec := postMCP("/mcp", `{"jsonrpc":"2.0","id":5,"method":"resources/list"}`, sessionID)
	if strings.Contains(leakRec.Body.String(), credSecret) {
		t.Fatalf("credential leaked in resources/list response: %s", leakRec.Body.String())
	}
	_, leakErr := decodeRPCError(t, leakRec)
	if leakErr.Code != "upstream_unavailable" {
		t.Fatalf("credential reflection error code = %q, want upstream_unavailable", leakErr.Code)
	}

	// 3. Item cap boundary: maxProxyItemsPerServer succeeds, maxProxyItemsPerServer+1 fails.
	makeResources := func(n int) []upstream.Resource {
		items := make([]upstream.Resource, n)
		for i := range items {
			items[i] = upstream.Resource{URI: fmt.Sprintf("file:///r%d", i), Name: fmt.Sprintf("r%d", i)}
		}
		return items
	}
	peer.listResourcesFn = func(string) (upstream.ResourceList, error) {
		return upstream.ResourceList{Resources: makeResources(maxProxyItemsPerServer)}, nil
	}
	exactCapRec := postMCP("/mcp", `{"jsonrpc":"2.0","id":6,"method":"resources/list"}`, sessionID)
	var exactCapEnv struct {
		Result upstream.ResourceList `json:"result"`
	}
	if err := json.Unmarshal(exactCapRec.Body.Bytes(), &exactCapEnv); err != nil || len(exactCapEnv.Result.Resources) != maxProxyItemsPerServer {
		t.Fatalf("exact item cap failed: err=%v len=%d body=%s", err, len(exactCapEnv.Result.Resources), exactCapRec.Body.String())
	}

	peer.listResourcesFn = func(string) (upstream.ResourceList, error) {
		return upstream.ResourceList{Resources: makeResources(maxProxyItemsPerServer + 1)}, nil
	}
	overCapRec := postMCP("/mcp", `{"jsonrpc":"2.0","id":7,"method":"resources/list"}`, sessionID)
	_, overCapErr := decodeRPCError(t, overCapRec)
	if overCapErr.Code != "upstream_unavailable" {
		t.Fatalf("over item cap error code = %q, want upstream_unavailable", overCapErr.Code)
	}

	// 4. Page cap boundary: maxProxyListPages with empty final cursor succeeds; non-empty final cursor fails.
	pagesSeen := 0
	peer.listPromptsFn = func(string) (upstream.PromptList, error) {
		pagesSeen++
		next := ""
		if pagesSeen < maxProxyListPages {
			next = fmt.Sprintf("page-%d", pagesSeen)
		}
		return upstream.PromptList{
			Prompts:    []upstream.Prompt{{Name: fmt.Sprintf("p%d", pagesSeen)}},
			NextCursor: next,
		}, nil
	}
	exactPagesRec := postMCP("/mcp", `{"jsonrpc":"2.0","id":8,"method":"prompts/list"}`, sessionID)
	var exactPagesEnv struct {
		Result upstream.PromptList `json:"result"`
	}
	if err := json.Unmarshal(exactPagesRec.Body.Bytes(), &exactPagesEnv); err != nil || len(exactPagesEnv.Result.Prompts) != maxProxyListPages {
		t.Fatalf("exact page cap failed: err=%v len=%d body=%s", err, len(exactPagesEnv.Result.Prompts), exactPagesRec.Body.String())
	}

	pagesSeen = 0
	peer.listPromptsFn = func(string) (upstream.PromptList, error) {
		pagesSeen++
		return upstream.PromptList{
			Prompts:    []upstream.Prompt{{Name: fmt.Sprintf("p%d", pagesSeen)}},
			NextCursor: fmt.Sprintf("page-%d", pagesSeen),
		}, nil
	}
	overPagesRec := postMCP("/mcp", `{"jsonrpc":"2.0","id":9,"method":"prompts/list"}`, sessionID)
	_, overPagesErr := decodeRPCError(t, overPagesRec)
	if overPagesErr.Code != "upstream_unavailable" {
		t.Fatalf("over page cap error code = %q, want upstream_unavailable", overPagesErr.Code)
	}

	// 5. Cursor cycle detection rejects repeated cursor.
	peer.listResourceTemplatesFn = func(cursor string) (upstream.ResourceTemplateList, error) {
		switch cursor {
		case "":
			return upstream.ResourceTemplateList{NextCursor: "loop-a"}, nil
		case "loop-a":
			return upstream.ResourceTemplateList{NextCursor: "loop-b"}, nil
		default:
			return upstream.ResourceTemplateList{NextCursor: "loop-a"}, nil
		}
	}
	cycleRec := postMCP("/mcp", `{"jsonrpc":"2.0","id":10,"method":"resources/templates/list"}`, sessionID)
	_, cycleErr := decodeRPCError(t, cycleRec)
	if cycleErr.Code != "upstream_unavailable" {
		t.Fatalf("cursor cycle error code = %q, want upstream_unavailable", cycleErr.Code)
	}

	// 6. Cursor length boundary: 1024 bytes succeeds; 1025 bytes fails.
	exactCursor := strings.Repeat("a", maxProxyCursorBytes)
	peer.listResourcesFn = func(cursor string) (upstream.ResourceList, error) {
		if cursor == "" {
			return upstream.ResourceList{
				Resources:  []upstream.Resource{{URI: "file:///a", Name: "a"}},
				NextCursor: exactCursor,
			}, nil
		}
		return upstream.ResourceList{Resources: []upstream.Resource{{URI: "file:///b", Name: "b"}}}, nil
	}
	exactCursorRec := postMCP("/mcp", `{"jsonrpc":"2.0","id":11,"method":"resources/list"}`, sessionID)
	var exactCursorEnv struct {
		Result upstream.ResourceList `json:"result"`
	}
	if err := json.Unmarshal(exactCursorRec.Body.Bytes(), &exactCursorEnv); err != nil || len(exactCursorEnv.Result.Resources) != 2 {
		t.Fatalf("exact cursor length failed: err=%v len=%d body=%s", err, len(exactCursorEnv.Result.Resources), exactCursorRec.Body.String())
	}

	peer.listResourcesFn = func(string) (upstream.ResourceList, error) {
		return upstream.ResourceList{NextCursor: strings.Repeat("a", maxProxyCursorBytes+1)}, nil
	}
	longCursorRec := postMCP("/mcp", `{"jsonrpc":"2.0","id":12,"method":"resources/list"}`, sessionID)
	_, longCursorErr := decodeRPCError(t, longCursorRec)
	if longCursorErr.Code != "upstream_unavailable" {
		t.Fatalf("overlong cursor error code = %q, want upstream_unavailable", longCursorErr.Code)
	}

	// 7. Client-supplied cursor is rejected with invalid_cursor.
	badCursorRec := postMCP("/mcp", `{"jsonrpc":"2.0","id":13,"method":"prompts/list","params":{"cursor":"bogus"}}`, sessionID)
	badCursorEnv, badCursorErr := decodeRPCError(t, badCursorRec)
	if badCursorEnv.Error.Code != rpcInvalidParams || badCursorErr.Code != "invalid_cursor" {
		t.Fatalf("client cursor error = (%d, %+v), want (%d, invalid_cursor)", badCursorEnv.Error.Code, badCursorErr, rpcInvalidParams)
	}
}

func TestNeedsResourceNamespacing(t *testing.T) {
	t.Parallel()

	singleToolset := []sessions.PinnedToolset{{ID: "ts-1", RevisionID: "rev-1"}}
	federatedToolsets := []sessions.PinnedToolset{
		{ID: "ts-1", RevisionID: "rev-1"},
		{ID: "ts-2", RevisionID: "rev-2"},
	}

	cases := []struct {
		name   string
		record sessions.Record
		want   bool
	}{
		{
			name:   "single toolset with no capabilities",
			record: sessions.Record{Toolsets: singleToolset},
			want:   false,
		},
		{
			name: "single toolset with one resource server",
			record: sessions.Record{
				Toolsets: singleToolset,
				Capabilities: map[string]sessions.ServerCapabilities{
					"srv-1": {Resources: true},
				},
			},
			want: false,
		},
		{
			name: "single toolset with two resource servers",
			record: sessions.Record{
				Toolsets: singleToolset,
				Capabilities: map[string]sessions.ServerCapabilities{
					"srv-1": {Resources: true},
					"srv-2": {Resources: true},
				},
			},
			want: true,
		},
		{
			name: "single toolset asymmetric two prompt servers and one resource server",
			record: sessions.Record{
				Toolsets: singleToolset,
				Capabilities: map[string]sessions.ServerCapabilities{
					"srv-1": {Resources: true, Prompts: true},
					"srv-2": {Resources: false, Prompts: true},
				},
			},
			want: false,
		},
		{
			name: "single toolset asymmetric one prompt server and two resource servers",
			record: sessions.Record{
				Toolsets: singleToolset,
				Capabilities: map[string]sessions.ServerCapabilities{
					"srv-1": {Resources: true, Prompts: true},
					"srv-2": {Resources: true, Prompts: false},
				},
			},
			want: true,
		},
		{
			name:   "federated session with zero resource servers",
			record: sessions.Record{Toolsets: federatedToolsets},
			want:   true,
		},
		{
			name: "federated session with one resource server",
			record: sessions.Record{
				Toolsets: federatedToolsets,
				Capabilities: map[string]sessions.ServerCapabilities{
					"srv-1": {Resources: true},
					"srv-2": {Prompts: true},
				},
			},
			want: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := needsResourceNamespacing(tc.record); got != tc.want {
				t.Fatalf("needsResourceNamespacing() = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestNamespaceToolContentResources(t *testing.T) {
	t.Parallel()

	const serverID = "0192cf87-d4ab-7f2e-a8b1-c2d3e4f50921"

	if got := namespaceToolContentResources(nil, serverID, false); got == nil || len(got) != 0 {
		t.Fatalf("nil content with namespace=false got %#v, want empty non-nil slice", got)
	}
	if got := namespaceToolContentResources(nil, serverID, true); got == nil || len(got) != 0 {
		t.Fatalf("nil content with namespace=true got %#v, want empty non-nil slice", got)
	}

	text := "hello"
	original := []upstream.ToolContent{
		{Type: "text", Text: "plain", URI: "file:///ignored.txt"},
		{Type: "resource", Resource: &upstream.ResourceContents{URI: "file:///docs/a.md", Text: &text}},
		{Type: "resource", Resource: &upstream.ResourceContents{URI: "", Text: &text}},
		{Type: "resource", Resource: nil},
		{Type: "resource_link", URI: "file:///docs/b.md", Name: "b.md"},
		{Type: "resource_link", URI: "", Name: "empty"},
	}

	unchanged := namespaceToolContentResources(original, serverID, false)
	if unchanged[1].Resource.URI != "file:///docs/a.md" || unchanged[4].URI != "file:///docs/b.md" {
		t.Fatalf("namespace=false unexpectedly rewrote URIs: %+v", unchanged)
	}

	rewritten := namespaceToolContentResources(original, serverID, true)
	if rewritten[0].URI != "file:///ignored.txt" {
		t.Fatalf("non-resource_link URI should not be rewritten: got %q", rewritten[0].URI)
	}
	if want := federatedResourceURI(serverID, "file:///docs/a.md"); rewritten[1].Resource.URI != want {
		t.Fatalf("embedded resource URI = %q, want %q", rewritten[1].Resource.URI, want)
	}
	if rewritten[2].Resource.URI != "" {
		t.Fatalf("empty embedded resource URI should stay empty: got %q", rewritten[2].Resource.URI)
	}
	if rewritten[3].Resource != nil {
		t.Fatalf("nil embedded resource should stay nil: got %+v", rewritten[3].Resource)
	}
	if want := federatedResourceURI(serverID, "file:///docs/b.md"); rewritten[4].URI != want {
		t.Fatalf("resource_link URI = %q, want %q", rewritten[4].URI, want)
	}
	if rewritten[5].URI != "" {
		t.Fatalf("empty resource_link URI should stay empty: got %q", rewritten[5].URI)
	}

	// Verify original slice and embedded ResourceContents were not mutated.
	if original[1].Resource.URI != "file:///docs/a.md" {
		t.Fatalf("original embedded resource URI was mutated to %q", original[1].Resource.URI)
	}
	if original[4].URI != "file:///docs/b.md" {
		t.Fatalf("original resource_link URI was mutated to %q", original[4].URI)
	}
}
