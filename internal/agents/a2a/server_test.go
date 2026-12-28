package a2a_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"iter"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	protocol "github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/google/uuid"
	"github.com/tyk-swe/olp/inference"
	"github.com/tyk-swe/olp/internal/agents"
	"github.com/tyk-swe/olp/internal/agents/a2a"
	"github.com/tyk-swe/olp/internal/agents/tasks"
	"github.com/tyk-swe/olp/internal/domain/agent"
	keyauthority "github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/platform/egress"
	"github.com/tyk-swe/olp/internal/release"
	"github.com/tyk-swe/olp/internal/routing"
)

func TestGeneratedA2ANumericIDsRoundTrip(t *testing.T) {
	for _, id := range []string{"16777217", "9007199254740993", "123.456789123456789"} {
		t.Run(id, func(t *testing.T) {
			data := []byte(`{"jsonrpc":"2.0","id":` + id + `}`)
			var request inference.A2ARequest
			if err := json.Unmarshal(data, &request); err != nil {
				t.Fatal(err)
			}
			requestID, err := request.Id.AsA2ARequestId1()
			if err != nil {
				t.Fatal(err)
			}
			var outgoing inference.A2ARequest_Id
			if err := outgoing.FromA2ARequestId1(requestID); err != nil {
				t.Fatal(err)
			}
			wireID, err := json.Marshal(outgoing)
			if err != nil || string(wireID) != id {
				t.Errorf("encoded request ID = %s, error = %v, want %s", wireID, err, id)
			}
			var response inference.A2AResponse
			if err := json.Unmarshal(data, &response); err != nil {
				t.Fatal(err)
			}
			responseID, err := response.Id.AsA2AResponseId1()
			if err != nil || fmt.Sprint(responseID) != id {
				t.Errorf("decoded response ID = %v, error = %v, want %s", responseID, err, id)
			}
		})
	}
}

type rpcRuntimeFixture struct {
	authority keyauthority.Authority
	rel       *release.Release
}

func (r rpcRuntimeFixture) Authenticate(secret string) (*keyauthority.Authority, error) {
	if secret != "olp_test_key" {
		return nil, release.ErrInvalidKey
	}
	auth := r.authority
	return &auth, nil
}

func (rpcRuntimeFixture) ReauthenticateDelegation(context.Context, string, string) (*keyauthority.Authority, error) {
	return nil, release.ErrInvalidKey
}

func (r rpcRuntimeFixture) Release() *release.Release { return r.rel }

func (rpcRuntimeFixture) AuthorizeAgentResource(keyauthority.Authority, string, string, string, string) error {
	return nil
}

type rpcDispatch struct{}

func (rpcDispatch) Capability() string                                    { return "task-capability" }
func (rpcDispatch) MarkDispatched(context.Context) error                  { return nil }
func (rpcDispatch) Settle(context.Context, tasks.Outcome) (string, error) { return "public-task", nil }
func (rpcDispatch) Abort(context.Context)                                 {}
func (rpcDispatch) Unknown(context.Context)                               {}
func (rpcDispatch) Finish(context.Context)                                {}

type rpcTaskStore struct {
	owned      tasks.Task
	dispatch   tasks.Dispatch
	prepareErr error
}

func (s rpcTaskStore) Find(_ context.Context, _ keyauthority.Authority, _, id string) (tasks.Task, error) {
	if s.owned.ID == "" || id != s.owned.ID {
		return tasks.Task{}, tasks.ErrNotFound
	}
	return s.owned, nil
}

func (s rpcTaskStore) Prepare(context.Context, tasks.SendIntent) (tasks.Dispatch, error) {
	return s.dispatch, s.prepareErr
}

func (rpcTaskStore) RecordState(context.Context, string, tasks.State) error { return nil }

type rpcPeer struct {
	streaming bool
	send      func(*protocol.SendMessageRequest) (protocol.SendMessageResult, error)
	stream    func(*protocol.SendMessageRequest) iter.Seq2[protocol.Event, error]
	cancel    func(*protocol.CancelTaskRequest) (*protocol.Task, error)
	get       func(*protocol.GetTaskRequest) (*protocol.Task, error)
	subscribe func(*protocol.SubscribeToTaskRequest) iter.Seq2[protocol.Event, error]
}

func (p rpcPeer) Send(_ context.Context, req *protocol.SendMessageRequest, _ string) (protocol.SendMessageResult, error) {
	if p.send == nil {
		return nil, errors.New("unexpected send")
	}
	return p.send(req)
}

func (p rpcPeer) Stream(_ context.Context, req *protocol.SendMessageRequest, _ string) iter.Seq2[protocol.Event, error] {
	if p.stream == nil {
		return func(func(protocol.Event, error) bool) {}
	}
	return p.stream(req)
}

func (p rpcPeer) Get(_ context.Context, req *protocol.GetTaskRequest) (*protocol.Task, error) {
	if p.get == nil {
		return nil, errors.New("unexpected get")
	}
	return p.get(req)
}

func (p rpcPeer) Cancel(_ context.Context, req *protocol.CancelTaskRequest) (*protocol.Task, error) {
	if p.cancel == nil {
		return nil, errors.New("unexpected cancel")
	}
	return p.cancel(req)
}

func (p rpcPeer) Subscribe(_ context.Context, req *protocol.SubscribeToTaskRequest) iter.Seq2[protocol.Event, error] {
	if p.subscribe == nil {
		return func(func(protocol.Event, error) bool) {}
	}
	return p.subscribe(req)
}

func (p rpcPeer) Streaming() bool { return p.streaming }
func (rpcPeer) Close()            {}

type rpcPeers struct {
	peer    agents.Peer
	openErr error
}

func (p rpcPeers) Open(context.Context, agent.Definition, []byte, bool) (agents.Peer, error) {
	if p.openErr != nil {
		return nil, p.openErr
	}
	return p.peer, nil
}

func TestRPCErrorCodes(t *testing.T) {
	projectID := uuid.NewString()
	publicationID := uuid.NewString()
	revisionID := uuid.NewString()
	ownedTask := tasks.Task{
		ID:         "public-task",
		UpstreamID: "remote-task",
		ContextID:  "remote-context",
		RevisionID: revisionID,
	}
	sendParams := `{"message":{"messageId":"msg-1","role":"ROLE_USER","parts":[{"text":"hello"}]}}`

	for _, tc := range []struct {
		name     string
		method   string
		params   string
		budgeted bool
		store    rpcTaskStore
		peer     rpcPeer
		wantCode int
	}{
		{
			name:   "task not cancelable maps to -32002",
			method: "CancelTask",
			params: `{"id":"public-task"}`,
			store:  rpcTaskStore{owned: ownedTask},
			peer: rpcPeer{
				cancel: func(*protocol.CancelTaskRequest) (*protocol.Task, error) {
					return nil, protocol.ErrTaskNotCancelable
				},
				get: func(*protocol.GetTaskRequest) (*protocol.Task, error) {
					return &protocol.Task{ID: "remote-task", Status: protocol.TaskStatus{State: protocol.TaskStateCompleted}}, nil
				},
			},
			wantCode: -32002,
		},
		{
			name:     "unsupported SendStreamingMessage maps to -32004",
			method:   "SendStreamingMessage",
			params:   sendParams,
			store:    rpcTaskStore{},
			peer:     rpcPeer{streaming: false},
			wantCode: -32004,
		},
		{
			name:     "unsupported SubscribeToTask maps to -32004",
			method:   "SubscribeToTask",
			params:   `{"id":"public-task"}`,
			store:    rpcTaskStore{owned: ownedTask},
			peer:     rpcPeer{streaming: false},
			wantCode: -32004,
		},
		{
			name:     "unbounded work maps to -32000",
			method:   "SendMessage",
			params:   sendParams,
			budgeted: true,
			store:    rpcTaskStore{},
			peer:     rpcPeer{streaming: true},
			wantCode: -32000,
		},
		{
			name:     "task limit maps to -32000",
			method:   "SendMessage",
			params:   sendParams,
			store:    rpcTaskStore{prepareErr: tasks.ErrTaskLimit},
			peer:     rpcPeer{streaming: true},
			wantCode: -32000,
		},
		{
			name:     "rate limit maps to -32000",
			method:   "SendMessage",
			params:   sendParams,
			store:    rpcTaskStore{prepareErr: tasks.ErrRateLimit},
			peer:     rpcPeer{streaming: true},
			wantCode: -32000,
		},
		{
			name:     "invalid parameters keeps -32602",
			method:   "CancelTask",
			params:   `{"id":""}`,
			store:    rpcTaskStore{},
			peer:     rpcPeer{},
			wantCode: -32602,
		},
		{
			name:     "task not found keeps -32001",
			method:   "CancelTask",
			params:   `{"id":"missing-task"}`,
			store:    rpcTaskStore{owned: ownedTask},
			peer:     rpcPeer{},
			wantCode: -32001,
		},
		{
			name:   "transport error on cancel maps to -32603",
			method: "CancelTask",
			params: `{"id":"public-task"}`,
			store:  rpcTaskStore{owned: ownedTask},
			peer: rpcPeer{
				cancel: func(*protocol.CancelTaskRequest) (*protocol.Task, error) {
					return nil, errors.New("connection reset")
				},
			},
			wantCode: -32603,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			draft := agent.Draft{
				ProjectID: projectID,
				Name:      "test-agent",
				Agent: &agent.Definition{
					Protocol:          "a2a-1.0.0",
					Endpoint:          "https://agent.example",
					CardDigest:        strings.Repeat("0", 64),
					PricingRevisionID: uuid.NewString(),
					MaxCost:           "1.00",
				},
			}
			revision := agent.Revision{
				ID:            revisionID,
				PublicationID: publicationID,
				ProjectID:     projectID,
				Kind:          "agent",
				Current:       true,
				Digest:        agent.DraftDigest(draft),
				Definition:    draft,
			}
			snapshot := &routing.Snapshot{
				Generation:        routing.Generation{ID: uuid.NewString(), Ordinal: 1, ActivatedAt: time.Now()},
				AgentPublications: []agent.Revision{revision},
			}
			rel, err := release.NewRelease(uuid.NewString(), 1, snapshot, nil)
			if err != nil {
				t.Fatal(err)
			}
			auth := keyauthority.Authority{
				ID:        uuid.NewString(),
				ProjectID: &projectID,
				Policy:    keyauthority.KeyPolicy{Scopes: []string{"agents"}},
			}
			if tc.budgeted {
				limit := "10"
				auth.Policy.DailyCostLimit = &limit
			}
			executor := agents.New(agents.Options{
				Tasks: tc.store,
				Peers: rpcPeers{peer: tc.peer},
			})
			server := a2a.New(a2a.Options{
				Runtime:  rpcRuntimeFixture{authority: auth, rel: rel},
				Executor: executor,
			})
			mux := http.NewServeMux()
			server.Register(mux)

			body := fmt.Sprintf(`{"jsonrpc":"2.0","id":1,"method":%q,"params":%s}`, tc.method, tc.params)
			req := httptest.NewRequest(http.MethodPost, "/a2a/"+publicationID, bytes.NewBufferString(body))
			req.Header.Set("Authorization", "Bearer olp_test_key")
			req.Header.Set("Content-Type", "application/json")
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, req)

			if rec.Code != http.StatusOK {
				t.Fatalf("HTTP status = %d, body = %s, want 200", rec.Code, rec.Body.String())
			}
			var resp struct {
				Error *struct {
					Code    int    `json:"code"`
					Message string `json:"message"`
				} `json:"error"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
				t.Fatalf("unmarshal response %s: %v", rec.Body.String(), err)
			}
			if resp.Error == nil {
				t.Fatalf("expected JSON-RPC error, got response %s", rec.Body.String())
			}
			if resp.Error.Code != tc.wantCode {
				t.Fatalf("JSON-RPC error code = %d (%q), want %d", resp.Error.Code, resp.Error.Message, tc.wantCode)
			}
		})
	}
}

func TestRPCErrorCodesDocumented(t *testing.T) {
	t.Parallel()

	_, thisFile, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("resolve test file path via runtime.Caller")
	}
	pkgDir := filepath.Dir(thisFile)
	repoRoot := filepath.Join(pkgDir, "..", "..", "..")

	codes := parseRPCFailureCodes(t, filepath.Join(pkgDir, "rpc.go"))
	if len(codes) == 0 {
		t.Fatal("no JSON-RPC error codes found in rpcFailure")
	}

	docsPath := filepath.Join(repoRoot, "docs", "use", "agents.md")
	raw, err := os.ReadFile(docsPath)
	if err != nil {
		t.Fatalf("read %s: %v", docsPath, err)
	}
	section, found := extractA2ADocSection(string(raw), "## Agent-to-agent (A2A) proxying and tasks")
	if !found {
		t.Fatalf("section %q not found in %s", "## Agent-to-agent (A2A) proxying and tasks", docsPath)
	}

	for _, code := range codes {
		rowPrefix := fmt.Sprintf("| `%d` |", code)
		if !strings.Contains(section, rowPrefix) {
			t.Errorf("docs/use/agents.md A2A section is missing error code %d (expected table row starting with %q)", code, rowPrefix)
		}
	}
}

func parseRPCFailureCodes(t *testing.T, rpcPath string) []int {
	t.Helper()

	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, rpcPath, nil, 0)
	if err != nil {
		t.Fatalf("parse %s: %v", rpcPath, err)
	}

	var fn *ast.FuncDecl
	for _, decl := range file.Decls {
		if f, ok := decl.(*ast.FuncDecl); ok && f.Name.Name == "rpcFailure" {
			fn = f
			break
		}
	}
	if fn == nil || fn.Body == nil {
		t.Fatalf("func rpcFailure not found in %s", rpcPath)
	}

	seen := make(map[int]struct{})
	ast.Inspect(fn.Body, func(n ast.Node) bool {
		lit, ok := n.(*ast.CompositeLit)
		if !ok {
			return true
		}
		ident, ok := lit.Type.(*ast.Ident)
		if !ok || ident.Name != "rpcError" || len(lit.Elts) == 0 {
			return true
		}
		codeExpr := lit.Elts[0]
		for _, elt := range lit.Elts {
			if kv, ok := elt.(*ast.KeyValueExpr); ok {
				if key, ok := kv.Key.(*ast.Ident); ok && key.Name == "Code" {
					codeExpr = kv.Value
					break
				}
			}
		}
		if code, ok := parseIntExpr(codeExpr); ok {
			seen[code] = struct{}{}
		}
		return true
	})

	return slices.Sorted(maps.Keys(seen))
}

func parseIntExpr(expr ast.Expr) (int, bool) {
	switch e := expr.(type) {
	case *ast.UnaryExpr:
		if e.Op != token.SUB {
			return 0, false
		}
		v, ok := parseIntExpr(e.X)
		return -v, ok
	case *ast.BasicLit:
		if e.Kind != token.INT {
			return 0, false
		}
		v, err := strconv.Atoi(e.Value)
		return v, err == nil
	default:
		return 0, false
	}
}

func extractA2ADocSection(markdown, heading string) (string, bool) {
	var b strings.Builder
	inSection := false
	for line := range strings.SplitSeq(markdown, "\n") {
		trimmed := strings.TrimSpace(line)
		if !inSection {
			if trimmed == heading {
				inSection = true
			}
			continue
		}
		if strings.HasPrefix(trimmed, "## ") {
			break
		}
		b.WriteString(line)
		b.WriteByte('\n')
	}
	if !inSection {
		return "", false
	}
	return b.String(), true
}

func newTestRPCServer(t *testing.T, store rpcTaskStore, peers rpcPeers) (http.Handler, string) {
	t.Helper()
	projectID := uuid.NewString()
	publicationID := uuid.NewString()
	revisionID := uuid.NewString()
	if store.owned.ID != "" && store.owned.RevisionID == "" {
		store.owned.RevisionID = revisionID
	}
	draft := agent.Draft{
		ProjectID: projectID,
		Name:      "test-agent",
		Agent: &agent.Definition{
			Protocol:          "a2a-1.0.0",
			Endpoint:          "https://agent.example",
			CardDigest:        strings.Repeat("0", 64),
			PricingRevisionID: uuid.NewString(),
			MaxCost:           "1.00",
		},
	}
	revision := agent.Revision{
		ID:            revisionID,
		PublicationID: publicationID,
		ProjectID:     projectID,
		Kind:          "agent",
		Current:       true,
		Digest:        agent.DraftDigest(draft),
		Definition:    draft,
	}
	snapshot := &routing.Snapshot{
		Generation:        routing.Generation{ID: uuid.NewString(), Ordinal: 1, ActivatedAt: time.Now()},
		AgentPublications: []agent.Revision{revision},
	}
	rel, err := release.NewRelease(uuid.NewString(), 1, snapshot, nil)
	if err != nil {
		t.Fatal(err)
	}
	auth := keyauthority.Authority{
		ID:        uuid.NewString(),
		ProjectID: &projectID,
		Policy:    keyauthority.KeyPolicy{Scopes: []string{"agents"}},
	}
	executor := agents.New(agents.Options{
		Tasks: store,
		Peers: peers,
	})
	server := a2a.New(a2a.Options{
		Runtime:  rpcRuntimeFixture{authority: auth, rel: rel},
		Executor: executor,
	})
	mux := http.NewServeMux()
	server.Register(mux)
	return mux, publicationID
}

func TestSendStreamingPeerOpenFailureReturnsInternalError(t *testing.T) {
	sendParams := `{"message":{"messageId":"msg-1","role":"ROLE_USER","parts":[{"text":"hello"}]}}`
	for _, tc := range []struct {
		name        string
		peers       rpcPeers
		wantCode    int
		wantMessage string
	}{
		{
			name:        "peer open transport error maps to -32603",
			peers:       rpcPeers{openErr: errors.New("tls handshake failed: secret-host")},
			wantCode:    -32603,
			wantMessage: "Internal error",
		},
		{
			name:        "peer open credential error maps to -32603 with credential message",
			peers:       rpcPeers{openErr: agents.ErrCredential},
			wantCode:    -32603,
			wantMessage: "Agent credential unavailable",
		},
		{
			name:        "peer without streaming capability maps to -32004",
			peers:       rpcPeers{peer: rpcPeer{streaming: false}},
			wantCode:    -32004,
			wantMessage: "Streaming unavailable",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mux, publicationID := newTestRPCServer(t, rpcTaskStore{dispatch: rpcDispatch{}}, tc.peers)
			body := fmt.Sprintf(`{"jsonrpc":"2.0","id":1,"method":"SendStreamingMessage","params":%s}`, sendParams)
			req := httptest.NewRequest(http.MethodPost, "/a2a/"+publicationID, bytes.NewBufferString(body))
			req.Header.Set("Authorization", "Bearer olp_test_key")
			req.Header.Set("Content-Type", "application/json")
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, req)

			if rec.Code != http.StatusOK {
				t.Fatalf("HTTP status = %d, body = %s, want 200", rec.Code, rec.Body.String())
			}
			var resp struct {
				Error *struct {
					Code    int    `json:"code"`
					Message string `json:"message"`
				} `json:"error"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
				t.Fatalf("unmarshal response %s: %v", rec.Body.String(), err)
			}
			if resp.Error == nil {
				t.Fatalf("expected JSON-RPC error, got response %s", rec.Body.String())
			}
			if resp.Error.Code != tc.wantCode || resp.Error.Message != tc.wantMessage {
				t.Fatalf("JSON-RPC error = (%d, %q), want (%d, %q)", resp.Error.Code, resp.Error.Message, tc.wantCode, tc.wantMessage)
			}
		})
	}
}

func TestMidStreamSSEErrorCodes(t *testing.T) {
	wrapUpstream := func(sentinel error) error {
		err := protocol.NewError(sentinel, "secret-upstream-detail remote-task-42").
			WithDetails(map[string]any{"upstream_task": "remote-task-42"})
		err.ServiceParams = map[string][]string{"x-upstream-secret": {"do-not-leak"}}
		return err
	}

	errorCases := []struct {
		name        string
		upstreamErr error
		wantCode    int
		wantMessage string
	}{
		{name: "task not found", upstreamErr: wrapUpstream(protocol.ErrTaskNotFound), wantCode: -32001, wantMessage: "Task not found"},
		{name: "task not cancelable", upstreamErr: wrapUpstream(protocol.ErrTaskNotCancelable), wantCode: -32002, wantMessage: "Task not cancelable"},
		{name: "push notification not supported", upstreamErr: wrapUpstream(protocol.ErrPushNotificationNotSupported), wantCode: -32003, wantMessage: "Push notification not supported"},
		{name: "unsupported operation", upstreamErr: wrapUpstream(protocol.ErrUnsupportedOperation), wantCode: -32004, wantMessage: "Unsupported operation"},
		{name: "unsupported content type", upstreamErr: wrapUpstream(protocol.ErrUnsupportedContentType), wantCode: -32005, wantMessage: "Unsupported content type"},
		{name: "invalid agent response", upstreamErr: wrapUpstream(protocol.ErrInvalidAgentResponse), wantCode: -32006, wantMessage: "Invalid agent response"},
		{name: "invalid stream", upstreamErr: agents.ErrInvalidStream, wantCode: -32006, wantMessage: "Invalid upstream stream"},
		{name: "extended card not configured", upstreamErr: wrapUpstream(protocol.ErrExtendedCardNotConfigured), wantCode: -32007, wantMessage: "Extended card not configured"},
		{name: "extension support required", upstreamErr: wrapUpstream(protocol.ErrExtensionSupportRequired), wantCode: -32008, wantMessage: "Extension support required"},
		{name: "version not supported", upstreamErr: wrapUpstream(protocol.ErrVersionNotSupported), wantCode: -32009, wantMessage: "Version not supported"},
		{name: "invalid params", upstreamErr: wrapUpstream(protocol.ErrInvalidParams), wantCode: -32602, wantMessage: "Invalid parameters"},
		{name: "unauthenticated collapses to internal", upstreamErr: wrapUpstream(protocol.ErrUnauthenticated), wantCode: -32603, wantMessage: "Internal error"},
		{name: "unauthorized collapses to internal", upstreamErr: wrapUpstream(protocol.ErrUnauthorized), wantCode: -32603, wantMessage: "Internal error"},
		{name: "transport error collapses to internal", upstreamErr: errors.New("connection reset secret-upstream-detail"), wantCode: -32603, wantMessage: "Internal error"},
	}

	sendParams := `{"message":{"messageId":"msg-1","role":"ROLE_USER","parts":[{"text":"hello"}]}}`
	initialTask := func() *protocol.Task {
		return &protocol.Task{ID: "remote-task", ContextID: "remote-context", Status: protocol.TaskStatus{State: protocol.TaskStateWorking}}
	}

	for _, method := range []string{"SendStreamingMessage", "SubscribeToTask"} {
		for _, tc := range errorCases {
			t.Run(method+"/"+tc.name, func(t *testing.T) {
				streamSeq := func(yield func(protocol.Event, error) bool) {
					if !yield(initialTask(), nil) {
						return
					}
					yield(nil, tc.upstreamErr)
				}
				peer := rpcPeer{
					streaming: true,
					stream: func(*protocol.SendMessageRequest) iter.Seq2[protocol.Event, error] {
						return streamSeq
					},
					subscribe: func(*protocol.SubscribeToTaskRequest) iter.Seq2[protocol.Event, error] {
						return streamSeq
					},
				}
				store := rpcTaskStore{dispatch: rpcDispatch{}}
				params := sendParams
				if method == "SubscribeToTask" {
					store.owned = tasks.Task{
						ID:         "public-task",
						UpstreamID: "remote-task",
						ContextID:  "remote-context",
					}
					params = `{"id":"public-task"}`
				}
				mux, publicationID := newTestRPCServer(t, store, rpcPeers{peer: peer})

				body := fmt.Sprintf(`{"jsonrpc":"2.0","id":1,"method":%q,"params":%s}`, method, params)
				req := httptest.NewRequest(http.MethodPost, "/a2a/"+publicationID, bytes.NewBufferString(body))
				req.Header.Set("Authorization", "Bearer olp_test_key")
				req.Header.Set("Content-Type", "application/json")
				rec := httptest.NewRecorder()
				mux.ServeHTTP(rec, req)

				if rec.Code != http.StatusOK {
					t.Fatalf("HTTP status = %d, body = %s, want 200", rec.Code, rec.Body.String())
				}
				if ct := rec.Header().Get("Content-Type"); ct != "text/event-stream" {
					t.Fatalf("Content-Type = %q, want text/event-stream", ct)
				}
				rawBody := rec.Body.String()
				if strings.Contains(rawBody, "secret-upstream-detail") || strings.Contains(rawBody, "remote-task-42") || strings.Contains(rawBody, "do-not-leak") {
					t.Fatalf("SSE response leaked upstream details: %s", rawBody)
				}
				var frames []string
				for line := range strings.SplitSeq(rawBody, "\n") {
					if payload, ok := strings.CutPrefix(line, "data: "); ok {
						frames = append(frames, payload)
					}
				}
				if len(frames) != 2 {
					t.Fatalf("expected 2 SSE frames (initial event + error), got %d: %s", len(frames), rawBody)
				}
				var errFrame struct {
					Error *struct {
						Code    int    `json:"code"`
						Message string `json:"message"`
					} `json:"error"`
				}
				if err := json.Unmarshal([]byte(frames[1]), &errFrame); err != nil {
					t.Fatalf("unmarshal error frame %s: %v", frames[1], err)
				}
				if errFrame.Error == nil {
					t.Fatalf("expected JSON-RPC error in second SSE frame, got %s", frames[1])
				}
				if errFrame.Error.Code != tc.wantCode || errFrame.Error.Message != tc.wantMessage {
					t.Fatalf("SSE error = (%d, %q), want (%d, %q)", errFrame.Error.Code, errFrame.Error.Message, tc.wantCode, tc.wantMessage)
				}
			})
		}
	}
}

func TestUnaryUpstreamErrorCodes(t *testing.T) {
	wrapUpstream := func(sentinel error) error {
		err := protocol.NewError(sentinel, "secret-upstream-detail remote-task-42").
			WithDetails(map[string]any{"upstream_task": "remote-task-42"})
		err.ServiceParams = map[string][]string{"x-upstream-secret": {"do-not-leak"}}
		return err
	}

	errorCases := []struct {
		name        string
		upstreamErr error
		wantCode    int
		wantMessage string
	}{
		{name: "task not found", upstreamErr: wrapUpstream(protocol.ErrTaskNotFound), wantCode: -32001, wantMessage: "Task not found"},
		{name: "invalid params", upstreamErr: wrapUpstream(protocol.ErrInvalidParams), wantCode: -32602, wantMessage: "Invalid parameters"},
		{name: "push notification not supported", upstreamErr: wrapUpstream(protocol.ErrPushNotificationNotSupported), wantCode: -32003, wantMessage: "Push notification not supported"},
		{name: "unsupported operation", upstreamErr: wrapUpstream(protocol.ErrUnsupportedOperation), wantCode: -32004, wantMessage: "Unsupported operation"},
		{name: "unsupported content type", upstreamErr: wrapUpstream(protocol.ErrUnsupportedContentType), wantCode: -32005, wantMessage: "Unsupported content type"},
		{name: "invalid agent response", upstreamErr: wrapUpstream(protocol.ErrInvalidAgentResponse), wantCode: -32006, wantMessage: "Invalid agent response"},
		{name: "extended card not configured", upstreamErr: wrapUpstream(protocol.ErrExtendedCardNotConfigured), wantCode: -32007, wantMessage: "Extended card not configured"},
		{name: "extension support required", upstreamErr: wrapUpstream(protocol.ErrExtensionSupportRequired), wantCode: -32008, wantMessage: "Extension support required"},
		{name: "version not supported", upstreamErr: wrapUpstream(protocol.ErrVersionNotSupported), wantCode: -32009, wantMessage: "Version not supported"},
		{name: "unauthenticated collapses to internal", upstreamErr: wrapUpstream(protocol.ErrUnauthenticated), wantCode: -32603, wantMessage: "Internal error"},
		{name: "unauthorized collapses to internal", upstreamErr: wrapUpstream(protocol.ErrUnauthorized), wantCode: -32603, wantMessage: "Internal error"},
	}

	methods := []struct {
		name   string
		params string
	}{
		{name: "SendMessage", params: `{"message":{"messageId":"msg-1","role":"ROLE_USER","parts":[{"text":"hello"}]}}`},
		{name: "GetTask", params: `{"id":"public-task"}`},
		{name: "CancelTask", params: `{"id":"public-task"}`},
	}

	for _, method := range methods {
		for _, tc := range errorCases {
			t.Run(method.name+"/"+tc.name, func(t *testing.T) {
				peer := rpcPeer{
					streaming: true,
					send: func(*protocol.SendMessageRequest) (protocol.SendMessageResult, error) {
						return nil, tc.upstreamErr
					},
					get: func(*protocol.GetTaskRequest) (*protocol.Task, error) {
						return nil, tc.upstreamErr
					},
					cancel: func(*protocol.CancelTaskRequest) (*protocol.Task, error) {
						return nil, tc.upstreamErr
					},
				}
				store := rpcTaskStore{
					dispatch: rpcDispatch{},
					owned: tasks.Task{
						ID:         "public-task",
						UpstreamID: "remote-task",
						ContextID:  "remote-context",
					},
				}
				mux, publicationID := newTestRPCServer(t, store, rpcPeers{peer: peer})
				body := fmt.Sprintf(`{"jsonrpc":"2.0","id":1,"method":%q,"params":%s}`, method.name, method.params)
				req := httptest.NewRequest(http.MethodPost, "/a2a/"+publicationID, bytes.NewBufferString(body))
				req.Header.Set("Authorization", "Bearer olp_test_key")
				req.Header.Set("Content-Type", "application/json")
				rec := httptest.NewRecorder()
				mux.ServeHTTP(rec, req)

				if rec.Code != http.StatusOK {
					t.Fatalf("HTTP status = %d, body = %s, want 200", rec.Code, rec.Body.String())
				}
				rawBody := rec.Body.String()
				if strings.Contains(rawBody, "secret-upstream-detail") || strings.Contains(rawBody, "remote-task-42") || strings.Contains(rawBody, "do-not-leak") {
					t.Fatalf("JSON-RPC response leaked upstream details: %s", rawBody)
				}
				var resp struct {
					Error *struct {
						Code    int    `json:"code"`
						Message string `json:"message"`
					} `json:"error"`
				}
				if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
					t.Fatalf("unmarshal response %s: %v", rawBody, err)
				}
				if resp.Error == nil {
					t.Fatalf("expected JSON-RPC error, got response %s", rawBody)
				}
				if resp.Error.Code != tc.wantCode || resp.Error.Message != tc.wantMessage {
					t.Fatalf("JSON-RPC error = (%d, %q), want (%d, %q)", resp.Error.Code, resp.Error.Message, tc.wantCode, tc.wantMessage)
				}
			})
		}
	}
}

func TestRPCDecodeDispatchAndPushErrors(t *testing.T) {
	validSendWithPush := `{"jsonrpc":"2.0","id":7,"method":"SendMessage","params":{"message":{"messageId":"msg-1","role":"ROLE_USER","parts":[{"text":"hello"}]},"configuration":{"taskPushNotificationConfig":{"url":"https://callback.example/push"}}}}`
	validStreamWithPush := `{"jsonrpc":"2.0","id":"stream-1","method":"SendStreamingMessage","params":{"message":{"messageId":"msg-1","role":"ROLE_USER","parts":[{"text":"hello"}]},"configuration":{"taskPushNotificationConfig":{"url":"https://callback.example/push"}}}}`
	malformedSendWithPush := `{"jsonrpc":"2.0","id":8,"method":"SendMessage","params":{"configuration":{"taskPushNotificationConfig":{"url":"https://callback.example/push"}}}}`

	for _, tc := range []struct {
		name     string
		body     string
		wantCode int
		wantID   string
	}{
		{
			name:     "invalid JSON syntax returns -32700",
			body:     `{"jsonrpc":"2.0"`,
			wantCode: -32700,
			wantID:   "null",
		},
		{
			name:     "empty body returns -32700",
			body:     ``,
			wantCode: -32700,
			wantID:   "null",
		},
		{
			name:     "JSON array returns -32600 with null id",
			body:     `[]`,
			wantCode: -32600,
			wantID:   "null",
		},
		{
			name:     "JSON string primitive returns -32600 with null id",
			body:     `"hello"`,
			wantCode: -32600,
			wantID:   "null",
		},
		{
			name:     "JSON number primitive returns -32600 with null id",
			body:     `42`,
			wantCode: -32600,
			wantID:   "null",
		},
		{
			name:     "JSON boolean primitive returns -32600 with null id",
			body:     `true`,
			wantCode: -32600,
			wantID:   "null",
		},
		{
			name:     "JSON null returns -32600 with null id",
			body:     `null`,
			wantCode: -32600,
			wantID:   "null",
		},
		{
			name:     "numeric jsonrpc field returns -32600 with null id",
			body:     `{"jsonrpc":2.0,"id":1,"method":"SendMessage"}`,
			wantCode: -32600,
			wantID:   "null",
		},
		{
			name:     "numeric method field returns -32600 with null id",
			body:     `{"jsonrpc":"2.0","id":1,"method":123}`,
			wantCode: -32600,
			wantID:   "null",
		},
		{
			name:     "unknown method without params returns -32601",
			body:     `{"jsonrpc":"2.0","id":1,"method":"UnknownMethod"}`,
			wantCode: -32601,
			wantID:   "1",
		},
		{
			name:     "unknown method with string id and no params returns -32601",
			body:     `{"jsonrpc":"2.0","id":"req-1","method":"UnknownMethod"}`,
			wantCode: -32601,
			wantID:   `"req-1"`,
		},
		{
			name:     "SendMessage without params returns -32602",
			body:     `{"jsonrpc":"2.0","id":2,"method":"SendMessage"}`,
			wantCode: -32602,
			wantID:   "2",
		},
		{
			name:     "SendStreamingMessage without params returns -32602",
			body:     `{"jsonrpc":"2.0","id":3,"method":"SendStreamingMessage"}`,
			wantCode: -32602,
			wantID:   "3",
		},
		{
			name:     "GetTask without params returns -32602",
			body:     `{"jsonrpc":"2.0","id":4,"method":"GetTask"}`,
			wantCode: -32602,
			wantID:   "4",
		},
		{
			name:     "CancelTask without params returns -32602",
			body:     `{"jsonrpc":"2.0","id":5,"method":"CancelTask"}`,
			wantCode: -32602,
			wantID:   "5",
		},
		{
			name:     "SubscribeToTask without params returns -32602",
			body:     `{"jsonrpc":"2.0","id":6,"method":"SubscribeToTask"}`,
			wantCode: -32602,
			wantID:   "6",
		},
		{
			name:     "GetTask with null params returns -32602",
			body:     `{"jsonrpc":"2.0","id":9,"method":"GetTask","params":null}`,
			wantCode: -32602,
			wantID:   "9",
		},
		{
			name:     "SendMessage with pushNotificationConfig returns -32003",
			body:     validSendWithPush,
			wantCode: -32003,
			wantID:   "7",
		},
		{
			name:     "SendStreamingMessage with pushNotificationConfig returns -32003",
			body:     validStreamWithPush,
			wantCode: -32003,
			wantID:   `"stream-1"`,
		},
		{
			name:     "malformed SendMessage with pushNotificationConfig keeps -32602",
			body:     malformedSendWithPush,
			wantCode: -32602,
			wantID:   "8",
		},
		{
			name:     "GetExtendedAgentCard returns -32007",
			body:     `{"jsonrpc":"2.0","id":10,"method":"GetExtendedAgentCard"}`,
			wantCode: -32007,
			wantID:   "10",
		},
		{
			name:     "ListTasks returns -32004",
			body:     `{"jsonrpc":"2.0","id":11,"method":"ListTasks","params":{}}`,
			wantCode: -32004,
			wantID:   "11",
		},
		{
			name:     "CreateTaskPushNotificationConfig returns -32003",
			body:     `{"jsonrpc":"2.0","id":12,"method":"CreateTaskPushNotificationConfig","params":{}}`,
			wantCode: -32003,
			wantID:   "12",
		},
		{
			name:     "GetTaskPushNotificationConfig returns -32003",
			body:     `{"jsonrpc":"2.0","id":13,"method":"GetTaskPushNotificationConfig","params":{}}`,
			wantCode: -32003,
			wantID:   "13",
		},
		{
			name:     "ListTaskPushNotificationConfigs returns -32003",
			body:     `{"jsonrpc":"2.0","id":14,"method":"ListTaskPushNotificationConfigs","params":{}}`,
			wantCode: -32003,
			wantID:   "14",
		},
		{
			name:     "DeleteTaskPushNotificationConfig returns -32003",
			body:     `{"jsonrpc":"2.0","id":15,"method":"DeleteTaskPushNotificationConfig","params":{}}`,
			wantCode: -32003,
			wantID:   "15",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mux, publicationID := newTestRPCServer(t, rpcTaskStore{}, rpcPeers{peer: rpcPeer{streaming: true}})
			req := httptest.NewRequest(http.MethodPost, "/a2a/"+publicationID, bytes.NewBufferString(tc.body))
			req.Header.Set("Authorization", "Bearer olp_test_key")
			req.Header.Set("Content-Type", "application/json")
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, req)

			if rec.Code != http.StatusOK {
				t.Fatalf("HTTP status = %d, body = %s, want 200", rec.Code, rec.Body.String())
			}
			var resp struct {
				ID    json.RawMessage `json:"id"`
				Error *struct {
					Code    int    `json:"code"`
					Message string `json:"message"`
				} `json:"error"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
				t.Fatalf("unmarshal response %s: %v", rec.Body.String(), err)
			}
			if resp.Error == nil {
				t.Fatalf("expected JSON-RPC error, got response %s", rec.Body.String())
			}
			if resp.Error.Code != tc.wantCode {
				t.Fatalf("JSON-RPC error code = %d (%q), want %d", resp.Error.Code, resp.Error.Message, tc.wantCode)
			}
			if string(resp.ID) != tc.wantID {
				t.Fatalf("JSON-RPC id = %s, want %s", string(resp.ID), tc.wantID)
			}
		})
	}
}

func TestRPCVersionNegotiation(t *testing.T) {
	ownedTask := tasks.Task{
		ID:         "public-task",
		UpstreamID: "remote-task",
		ContextID:  "remote-context",
	}
	newServer := func(t *testing.T) (http.Handler, string) {
		t.Helper()
		peer := rpcPeer{
			get: func(*protocol.GetTaskRequest) (*protocol.Task, error) {
				return &protocol.Task{
					ID:     "remote-task",
					Status: protocol.TaskStatus{State: protocol.TaskStateCompleted},
				}, nil
			},
		}
		return newTestRPCServer(t, rpcTaskStore{owned: ownedTask}, rpcPeers{peer: peer})
	}

	t.Run("supported versions", func(t *testing.T) {
		for _, tc := range []struct {
			name   string
			header string
			query  string
			id     string
		}{
			{name: "omitted defaults to current", id: "1"},
			{name: "header 1.0", header: "1.0", id: "2"},
			{name: "header 1.0.0", header: "1.0.0", id: "3"},
			{name: "header 1.0.1", header: "1.0.1", id: `"req-101"`},
			{name: "header 1.0.12", header: "1.0.12", id: "12"},
			{name: "query 1.0.1", query: "1.0.1", id: "13"},
			{name: "compatible header and query", header: "1.0.0", query: "1.0.1", id: `"compat"`},
		} {
			t.Run(tc.name, func(t *testing.T) {
				mux, publicationID := newServer(t)
				target := "/a2a/" + publicationID
				if tc.query != "" {
					target += "?A2A-Version=" + tc.query
				}
				body := fmt.Sprintf(`{"jsonrpc":"2.0","id":%s,"method":"GetTask","params":{"id":"public-task"}}`, tc.id)
				req := httptest.NewRequest(http.MethodPost, target, bytes.NewBufferString(body))
				req.Header.Set("Authorization", "Bearer olp_test_key")
				req.Header.Set("Content-Type", "application/json")
				if tc.header != "" {
					req.Header.Set("A2A-Version", tc.header)
				}
				rec := httptest.NewRecorder()
				mux.ServeHTTP(rec, req)

				if rec.Code != http.StatusOK {
					t.Fatalf("HTTP status = %d, body = %s, want 200", rec.Code, rec.Body.String())
				}
				var resp struct {
					JSONRPC string          `json:"jsonrpc"`
					ID      json.RawMessage `json:"id"`
					Result  json.RawMessage `json:"result"`
					Error   *struct {
						Code    int    `json:"code"`
						Message string `json:"message"`
					} `json:"error"`
				}
				if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
					t.Fatalf("unmarshal response %s: %v", rec.Body.String(), err)
				}
				if resp.Error != nil {
					t.Fatalf("unexpected JSON-RPC error: (%d, %q)", resp.Error.Code, resp.Error.Message)
				}
				if resp.JSONRPC != "2.0" {
					t.Fatalf("jsonrpc = %q, want 2.0", resp.JSONRPC)
				}
				if string(resp.ID) != tc.id {
					t.Fatalf("JSON-RPC id = %s, want %s", string(resp.ID), tc.id)
				}
				if len(resp.Result) == 0 {
					t.Fatalf("expected non-empty result, got %s", rec.Body.String())
				}
			})
		}
	})

	t.Run("unsupported and malformed versions return -32009", func(t *testing.T) {
		for _, tc := range []struct {
			name   string
			header string
			query  string
			id     string
		}{
			{name: "older minor 0.3 with numeric id", header: "0.3", id: "42"},
			{name: "newer minor 1.1 with string id", header: "1.1", id: `"req-11"`},
			{name: "newer major 2.0", header: "2.0", id: "20"},
			{name: "query unsupported 2.0", query: "2.0", id: `"q-20"`},
			{name: "prerelease suffix 1.0.1-rc1", header: "1.0.1-rc1", id: "101"},
			{name: "negative patch 1.0.-1", header: "1.0.-1", id: "102"},
			{name: "signed positive patch 1.0.+1", header: "1.0.+1", id: "103"},
			{name: "non-numeric patch 1.0.abc", header: "1.0.abc", id: "104"},
			{name: "empty patch 1.0.", header: "1.0.", id: "105"},
			{name: "leading zero patch 1.0.01", header: "1.0.01", id: "106"},
			{name: "extra dot segment 1.0.1.0", header: "1.0.1.0", id: "107"},
			{name: "v-prefixed v1.0", header: "v1.0", id: "108"},
			{name: "conflicting header valid and query invalid", header: "1.0", query: "2.0", id: `"conflict-1"`},
			{name: "conflicting header invalid and query valid", header: "2.0", query: "1.0.1", id: "109"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				mux, publicationID := newServer(t)
				target := "/a2a/" + publicationID
				if tc.query != "" {
					target += "?A2A-Version=" + tc.query
				}
				body := fmt.Sprintf(`{"jsonrpc":"2.0","id":%s,"method":"GetTask","params":{"id":"public-task"}}`, tc.id)
				req := httptest.NewRequest(http.MethodPost, target, bytes.NewBufferString(body))
				req.Header.Set("Authorization", "Bearer olp_test_key")
				req.Header.Set("Content-Type", "application/json")
				if tc.header != "" {
					req.Header.Set("A2A-Version", tc.header)
				}
				rec := httptest.NewRecorder()
				mux.ServeHTTP(rec, req)

				if rec.Code != http.StatusOK {
					t.Fatalf("HTTP status = %d, body = %s, want 200", rec.Code, rec.Body.String())
				}
				var resp struct {
					JSONRPC string          `json:"jsonrpc"`
					ID      json.RawMessage `json:"id"`
					Error   *struct {
						Code    int    `json:"code"`
						Message string `json:"message"`
					} `json:"error"`
				}
				if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
					t.Fatalf("unmarshal response %s: %v", rec.Body.String(), err)
				}
				if resp.JSONRPC != "2.0" {
					t.Fatalf("jsonrpc = %q, want 2.0", resp.JSONRPC)
				}
				if resp.Error == nil {
					t.Fatalf("expected JSON-RPC error, got response %s", rec.Body.String())
				}
				if resp.Error.Code != -32009 || resp.Error.Message != "Version not supported" {
					t.Fatalf("JSON-RPC error = (%d, %q), want (-32009, %q)", resp.Error.Code, resp.Error.Message, "Version not supported")
				}
				if string(resp.ID) != tc.id {
					t.Fatalf("JSON-RPC id = %s, want %s", string(resp.ID), tc.id)
				}
			})
		}
	})

	t.Run("envelope validation precedes version check", func(t *testing.T) {
		for _, tc := range []struct {
			name     string
			body     string
			wantCode int
			wantID   string
		}{
			{
				name:     "invalid JSON returns -32700 despite unsupported version",
				body:     `{"jsonrpc":"2.0"`,
				wantCode: -32700,
				wantID:   "null",
			},
			{
				name:     "missing request id returns -32600 despite unsupported version",
				body:     `{"jsonrpc":"2.0","method":"GetTask"}`,
				wantCode: -32600,
				wantID:   "null",
			},
			{
				name:     "invalid jsonrpc version returns -32600 despite unsupported version",
				body:     `{"jsonrpc":"1.0","id":7,"method":"GetTask"}`,
				wantCode: -32600,
				wantID:   "7",
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				mux, publicationID := newServer(t)
				req := httptest.NewRequest(http.MethodPost, "/a2a/"+publicationID, bytes.NewBufferString(tc.body))
				req.Header.Set("Authorization", "Bearer olp_test_key")
				req.Header.Set("Content-Type", "application/json")
				req.Header.Set("A2A-Version", "2.0")
				rec := httptest.NewRecorder()
				mux.ServeHTTP(rec, req)

				if rec.Code != http.StatusOK {
					t.Fatalf("HTTP status = %d, body = %s, want 200", rec.Code, rec.Body.String())
				}
				var resp struct {
					ID    json.RawMessage `json:"id"`
					Error *struct {
						Code    int    `json:"code"`
						Message string `json:"message"`
					} `json:"error"`
				}
				if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
					t.Fatalf("unmarshal response %s: %v", rec.Body.String(), err)
				}
				if resp.Error == nil {
					t.Fatalf("expected JSON-RPC error, got response %s", rec.Body.String())
				}
				if resp.Error.Code != tc.wantCode {
					t.Fatalf("JSON-RPC error code = %d (%q), want %d", resp.Error.Code, resp.Error.Message, tc.wantCode)
				}
				if string(resp.ID) != tc.wantID {
					t.Fatalf("JSON-RPC id = %s, want %s", string(resp.ID), tc.wantID)
				}
			})
		}
	})
}

func TestInitialStreamInvalidStreamReturns32006(t *testing.T) {
	sendParams := `{"message":{"messageId":"msg-1","role":"ROLE_USER","parts":[{"text":"hello"}]}}`
	for _, tc := range []struct {
		name      string
		method    string
		params    string
		streamSeq iter.Seq2[protocol.Event, error]
	}{
		{
			name:   "SendStreamingMessage initial ErrInvalidStream",
			method: "SendStreamingMessage",
			params: sendParams,
			streamSeq: func(yield func(protocol.Event, error) bool) {
				yield(nil, agents.ErrInvalidStream)
			},
		},
		{
			name:   "SendStreamingMessage malformed initial event",
			method: "SendStreamingMessage",
			params: sendParams,
			streamSeq: func(yield func(protocol.Event, error) bool) {
				yield(&protocol.Task{Status: protocol.TaskStatus{State: protocol.TaskStateWorking}}, nil)
			},
		},
		{
			name:   "SubscribeToTask initial ErrInvalidStream",
			method: "SubscribeToTask",
			params: `{"id":"public-task"}`,
			streamSeq: func(yield func(protocol.Event, error) bool) {
				yield(nil, agents.ErrInvalidStream)
			},
		},
		{
			name:   "SubscribeToTask mismatched initial task ID",
			method: "SubscribeToTask",
			params: `{"id":"public-task"}`,
			streamSeq: func(yield func(protocol.Event, error) bool) {
				yield(&protocol.Task{ID: "wrong-task", ContextID: "remote-context", Status: protocol.TaskStatus{State: protocol.TaskStateWorking}}, nil)
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			peer := rpcPeer{
				streaming: true,
				stream: func(*protocol.SendMessageRequest) iter.Seq2[protocol.Event, error] {
					return tc.streamSeq
				},
				subscribe: func(*protocol.SubscribeToTaskRequest) iter.Seq2[protocol.Event, error] {
					return tc.streamSeq
				},
			}
			store := rpcTaskStore{
				dispatch: rpcDispatch{},
				owned: tasks.Task{
					ID:         "public-task",
					UpstreamID: "remote-task",
					ContextID:  "remote-context",
				},
			}
			mux, publicationID := newTestRPCServer(t, store, rpcPeers{peer: peer})
			body := fmt.Sprintf(`{"jsonrpc":"2.0","id":1,"method":%q,"params":%s}`, tc.method, tc.params)
			req := httptest.NewRequest(http.MethodPost, "/a2a/"+publicationID, bytes.NewBufferString(body))
			req.Header.Set("Authorization", "Bearer olp_test_key")
			req.Header.Set("Content-Type", "application/json")
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, req)

			if rec.Code != http.StatusOK {
				t.Fatalf("HTTP status = %d, body = %s, want 200", rec.Code, rec.Body.String())
			}
			var resp struct {
				Error *struct {
					Code    int    `json:"code"`
					Message string `json:"message"`
				} `json:"error"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
				t.Fatalf("unmarshal response %s: %v", rec.Body.String(), err)
			}
			if resp.Error == nil {
				t.Fatalf("expected JSON-RPC error, got response %s", rec.Body.String())
			}
			if resp.Error.Code != -32006 || resp.Error.Message != agents.ErrInvalidStream.Error() {
				t.Fatalf("JSON-RPC error = (%d, %q), want (-32006, %q)", resp.Error.Code, resp.Error.Message, agents.ErrInvalidStream.Error())
			}
		})
	}
}

func makeSignedCard(t *testing.T, name, endpoint string, streaming bool) ([]byte, string) {
	t.Helper()
	card := protocol.AgentCard{
		Name:         name,
		Capabilities: protocol.AgentCapabilities{Streaming: streaming},
		SupportedInterfaces: []*protocol.AgentInterface{{
			URL:             endpoint,
			ProtocolBinding: protocol.TransportProtocolJSONRPC,
			ProtocolVersion: protocol.Version,
		}},
	}
	raw, err := json.Marshal(card)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(raw)
	return raw, hex.EncodeToString(sum[:])
}

func TestPeersCardDiscovery(t *testing.T) {
	t.Run("path-mounted endpoint discovers card without hitting origin root", func(t *testing.T) {
		var mu sync.Mutex
		var paths []string
		var cardBytes []byte

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			paths = append(paths, r.URL.Path)
			mu.Unlock()
			if r.URL.Path == "/a2a/agent-1/.well-known/agent-card.json" {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write(cardBytes)
				return
			}
			http.NotFound(w, r)
		}))
		defer srv.Close()

		endpoint := srv.URL + "/a2a/agent-1"
		var digest string
		cardBytes, digest = makeSignedCard(t, "path-mounted-agent", endpoint, true)

		peers := a2a.NewPeers(&egress.Policy{}, nil)
		def := agent.Definition{
			Protocol:   "a2a-1.0.0",
			Endpoint:   endpoint,
			CardDigest: digest,
		}

		card, err := peers.Card(t.Context(), def)
		if err != nil {
			t.Fatalf("Peers.Card failed: %v", err)
		}
		if card.Name != "path-mounted-agent" || !card.Capabilities.Streaming {
			t.Fatalf("unexpected card: %+v", card)
		}

		peer, err := peers.Open(t.Context(), def, nil, true)
		if err != nil {
			t.Fatalf("Peers.Open failed: %v", err)
		}
		defer peer.Close()
		if !peer.Streaming() {
			t.Fatal("expected peer.Streaming() to be true")
		}

		mu.Lock()
		gotPaths := slices.Clone(paths)
		mu.Unlock()
		wantPaths := []string{
			"/a2a/agent-1/.well-known/agent-card.json",
			"/a2a/agent-1/.well-known/agent-card.json",
		}
		if !slices.Equal(gotPaths, wantPaths) {
			t.Fatalf("requested paths = %v, want %v", gotPaths, wantPaths)
		}
	})

	for _, fallbackStatus := range []int{http.StatusNotFound, http.StatusMethodNotAllowed} {
		t.Run(fmt.Sprintf("falls back to origin root on %d and enforces digest and interfaces", fallbackStatus), func(t *testing.T) {
			var mu sync.Mutex
			var paths []string
			var rootBody []byte

			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				paths = append(paths, r.URL.Path)
				mu.Unlock()
				switch r.URL.Path {
				case "/prefix/.well-known/agent-card.json":
					w.WriteHeader(fallbackStatus)
				case "/.well-known/agent-card.json":
					w.Header().Set("Content-Type", "application/json")
					_, _ = w.Write(rootBody)
				default:
					http.NotFound(w, r)
				}
			}))
			defer srv.Close()

			endpoint := srv.URL + "/prefix"
			var digest string
			rootBody, digest = makeSignedCard(t, "root-card-agent", endpoint, false)

			peers := a2a.NewPeers(&egress.Policy{}, nil)
			def := agent.Definition{
				Protocol:   "a2a-1.0.0",
				Endpoint:   endpoint,
				CardDigest: digest,
			}

			card, err := peers.Card(t.Context(), def)
			if err != nil {
				t.Fatalf("Peers.Card failed on %d fallback: %v", fallbackStatus, err)
			}
			if card.Name != "root-card-agent" {
				t.Fatalf("card.Name = %q, want root-card-agent", card.Name)
			}

			mu.Lock()
			gotPaths := slices.Clone(paths)
			mu.Unlock()
			wantPaths := []string{
				"/prefix/.well-known/agent-card.json",
				"/.well-known/agent-card.json",
			}
			if !slices.Equal(gotPaths, wantPaths) {
				t.Fatalf("requested paths = %v, want %v", gotPaths, wantPaths)
			}

			// Fallback enforces CardDigest.
			badDigestDef := def
			badDigestDef.CardDigest = strings.Repeat("f", 64)
			if _, err := peers.Card(t.Context(), badDigestDef); err == nil {
				t.Fatal("expected CardDigest mismatch error on fallback card")
			}

			// Fallback enforces SupportedInterfaces matching definition.Endpoint.
			wrongInterfaceBody, wrongInterfaceDigest := makeSignedCard(t, "wrong-iface", srv.URL+"/other", false)
			rootBody = wrongInterfaceBody
			wrongInterfaceDef := def
			wrongInterfaceDef.CardDigest = wrongInterfaceDigest
			if _, err := peers.Card(t.Context(), wrongInterfaceDef); err == nil {
				t.Fatal("expected SupportedInterfaces mismatch error on fallback card")
			}
		})
	}

	t.Run("does not fall back on 403, 500, or CardDigest mismatch", func(t *testing.T) {
		for _, tc := range []struct {
			name           string
			pathStatus     int
			digestMismatch bool
		}{
			{name: "403 forbidden", pathStatus: http.StatusForbidden},
			{name: "500 internal server error", pathStatus: http.StatusInternalServerError},
			{name: "200 with digest mismatch", pathStatus: http.StatusOK, digestMismatch: true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				var mu sync.Mutex
				var paths []string
				var validBody []byte
				var badBody []byte

				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					mu.Lock()
					paths = append(paths, r.URL.Path)
					mu.Unlock()
					switch r.URL.Path {
					case "/prefix/.well-known/agent-card.json":
						w.WriteHeader(tc.pathStatus)
						if tc.pathStatus == http.StatusOK {
							_, _ = w.Write(badBody)
						}
					case "/.well-known/agent-card.json":
						w.Header().Set("Content-Type", "application/json")
						_, _ = w.Write(validBody)
					default:
						http.NotFound(w, r)
					}
				}))
				defer srv.Close()

				endpoint := srv.URL + "/prefix"
				var validDigest string
				validBody, validDigest = makeSignedCard(t, "valid-root-card", endpoint, false)
				badBody, _ = makeSignedCard(t, "different-path-card", endpoint, false)

				peers := a2a.NewPeers(&egress.Policy{}, nil)
				def := agent.Definition{
					Protocol:   "a2a-1.0.0",
					Endpoint:   endpoint,
					CardDigest: validDigest,
				}

				if _, err := peers.Card(t.Context(), def); err == nil {
					t.Fatalf("expected Peers.Card to fail for %s", tc.name)
				}

				mu.Lock()
				gotPaths := slices.Clone(paths)
				mu.Unlock()
				wantPaths := []string{"/prefix/.well-known/agent-card.json"}
				if !slices.Equal(gotPaths, wantPaths) {
					t.Fatalf("requested paths = %v, want %v (must not fall back)", gotPaths, wantPaths)
				}
			})
		}
	})

	t.Run("root-mounted endpoint issues only one GET request on 404", func(t *testing.T) {
		var mu sync.Mutex
		var paths []string

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			paths = append(paths, r.URL.Path)
			mu.Unlock()
			http.NotFound(w, r)
		}))
		defer srv.Close()

		peers := a2a.NewPeers(&egress.Policy{}, nil)
		def := agent.Definition{
			Protocol:   "a2a-1.0.0",
			Endpoint:   srv.URL,
			CardDigest: strings.Repeat("0", 64),
		}

		if _, err := peers.Card(t.Context(), def); err == nil {
			t.Fatal("expected Peers.Card to fail on 404")
		}

		mu.Lock()
		gotPaths := slices.Clone(paths)
		mu.Unlock()
		wantPaths := []string{"/.well-known/agent-card.json"}
		if !slices.Equal(gotPaths, wantPaths) {
			t.Fatalf("requested paths = %v, want %v", gotPaths, wantPaths)
		}
	})
}
