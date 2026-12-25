package a2a_test

import (
	"bytes"
	"context"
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

type rpcTaskStore struct {
	owned      tasks.Task
	prepareErr error
}

func (s rpcTaskStore) Find(_ context.Context, _ keyauthority.Authority, _, id string) (tasks.Task, error) {
	if s.owned.ID == "" || id != s.owned.ID {
		return tasks.Task{}, tasks.ErrNotFound
	}
	return s.owned, nil
}

func (s rpcTaskStore) Prepare(context.Context, tasks.SendIntent) (tasks.Dispatch, error) {
	return nil, s.prepareErr
}

func (rpcTaskStore) RecordState(context.Context, string, tasks.State) error { return nil }

type rpcPeer struct {
	streaming bool
	cancel    func(*protocol.CancelTaskRequest) (*protocol.Task, error)
	get       func(*protocol.GetTaskRequest) (*protocol.Task, error)
}

func (rpcPeer) Send(context.Context, *protocol.SendMessageRequest, string) (protocol.SendMessageResult, error) {
	return nil, errors.New("unexpected send")
}

func (rpcPeer) Stream(context.Context, *protocol.SendMessageRequest, string) iter.Seq2[protocol.Event, error] {
	return func(func(protocol.Event, error) bool) {}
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

func (rpcPeer) Subscribe(context.Context, *protocol.SubscribeToTaskRequest) iter.Seq2[protocol.Event, error] {
	return func(func(protocol.Event, error) bool) {}
}

func (p rpcPeer) Streaming() bool { return p.streaming }
func (rpcPeer) Close()            {}

type rpcPeers struct{ peer agents.Peer }

func (p rpcPeers) Open(context.Context, agent.Definition, []byte, bool) (agents.Peer, error) {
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
