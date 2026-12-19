//go:build e2e

package e2e_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/google/uuid"
	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/code"
	"github.com/tyk-swe/olp/internal/code/runner/bundle"
	"github.com/tyk-swe/olp/internal/code/runner/bundles"
	"github.com/tyk-swe/olp/internal/code/runner/dockerproxy"
	"github.com/tyk-swe/olp/internal/code/runner/link"
	"github.com/tyk-swe/olp/internal/code/runner/protocol"
	"github.com/tyk-swe/olp/internal/code/runner/runtime"
	"github.com/tyk-swe/olp/tests/harness"
	"github.com/tyk-swe/olp/tests/harness/vendor"
)

func TestCodePluginPairedShare(t *testing.T) {
	t.Parallel()
	s := startService(t)
	manager := s.Owner()
	project := s.Want(manager, "POST", "/api/v1/projects", map[string]string{"name": "paired"}, harness.Idempotent(), http.StatusCreated)["id"].(string)
	developer, userID := s.assignProjectMember(manager, "paired@example.com", authz.RoleDeveloper, project, "manager")
	deviceKey := s.Want(developer, "POST", "/api/v1/api-keys", map[string]any{"allow_all_routes": true, "project_id": project, "name": "device", "scopes": []string{"inference"}}, harness.Idempotent(), http.StatusCreated)
	original := s.Want(manager, "GET", "/api/v1/projects/"+project, nil, nil, http.StatusOK)
	s.Want(manager, "PUT", "/api/v1/projects/"+project+"/members/"+userID, map[string]string{"role": "viewer"}, harness.ETag(original), http.StatusOK)
	var fetches atomic.Int32
	share := requestPairedShare(t, s, manager, developer, project, "included", "shared-chat", &fetches)
	path := share.path
	if items := s.Want(manager, "GET", "/api/v1/code/plugin-runners", nil, nil, http.StatusOK)["items"].([]any); len(items) != 0 {
		t.Fatal("manager could see the developer's private runner discovery")
	}
	teamAccounts := func() []map[string]any {
		t.Helper()
		return items(s.Want(manager, "GET", "/api/v1/code/accounts", nil, nil, http.StatusOK)["items"])
	}
	if len(teamAccounts()) != 0 {
		t.Fatal("private account visible before project approval")
	}
	pools := items(s.Want(manager, "GET", "/api/v1/code/pools", nil, nil, http.StatusOK)["items"])
	s.expectStatus(manager, "PUT", "/api/v1/code/pools/"+share.poolID, map[string]any{
		"name": "shared", "project_id": project, "kind": "shared", "account_ids": []string{share.runner}, "api_key_ids": []string{share.keyID},
	}, harness.ETag(pools[0]), http.StatusUnprocessableEntity)
	personal := s.Want(manager, "POST", "/api/v1/code/pools", map[string]any{
		"name": "mine", "project_id": project, "kind": "personal", "owner_user_id": userID, "account_ids": []string{}, "api_key_ids": []string{text(deviceKey, "id")},
	}, harness.Idempotent(), http.StatusCreated)
	attach := "/api/v1/code/plugin-runners/" + share.runner + "/personal-pools"
	s.expectStatus(developer, "POST", attach, map[string]any{"pool_id": share.poolID, "attached": true}, harness.Idempotent(), http.StatusNotFound)
	s.Want(developer, "POST", attach, map[string]any{"pool_id": personal["id"], "attached": true}, harness.Idempotent(), http.StatusOK)
	scope := "/api/v1/code/accounts?project_id=" + project + "&pool_id=" + text(personal, "id")
	s.expectStatus(developer, "GET", scope, nil, nil, http.StatusNotFound)
	selected := items(s.Want(manager, "GET", scope, nil, nil, http.StatusOK)["items"])
	if len(selected) != 1 || selected[0]["id"] != share.runner || len(teamAccounts()) != 0 {
		t.Fatal("personal publication did not stay scoped to the pool")
	}
	draft := func(model string) map[string]any {
		t.Helper()
		return s.Want(manager, "POST", "/api/v1/code/routes", map[string]any{
			"project_id": project, "slug": model, "pool_id": share.poolID, "models": []string{model}, "enabled": true,
		}, harness.Idempotent(), http.StatusCreated)
	}
	publish := func(route map[string]any, want int) {
		t.Helper()
		s.expectStatus(manager, "POST", "/api/v1/code/routes/"+route["id"].(string)+"/publish", nil, harness.Idempotent(harness.ETag(route)), want)
	}
	mine := s.Want(manager, "POST", "/api/v1/code/routes", map[string]any{
		"project_id": project, "slug": "personal", "pool_id": personal["id"], "models": []string{"shared-chat"}, "enabled": true,
	}, harness.Idempotent(), http.StatusCreated)
	publish(mine, http.StatusOK)
	route := draft("shared-chat")
	s.expectStatus(developer, "POST", path+"/approve", nil, harness.Idempotent(), http.StatusNotFound)
	publish(route, http.StatusUnprocessableEntity)
	s.Want(manager, "POST", path+"/approve", nil, harness.Idempotent(), http.StatusOK)
	accounts := teamAccounts()
	if len(accounts) != 1 || !slices.Equal(accounts[0]["models"].([]any), []any{"shared-chat"}) {
		t.Fatal("shared account does not reflect the approved model scope")
	}
	s.expectStatus(manager, "PUT", "/api/v1/code/accounts/"+share.runner+"/drain", map[string]bool{"draining": true}, harness.ETag(accounts[0]), http.StatusNotFound)
	s.expectStatus(manager, "POST", "/api/v1/code/plugin-runners/"+share.runner+"/revoke", nil, harness.Idempotent(), http.StatusNotFound)
	publish(draft("private-chat"), http.StatusUnprocessableEntity)
	publish(route, http.StatusOK)

	consumer := share.consumer
	const base = "/code/shared-chat/v1/"
	s.Eventually("published paired models", 10*time.Second, func() (bool, string) {
		status, raw := s.Do(consumer, "GET", base+"models", nil, nil)
		if status != http.StatusOK {
			return false, describe(status, raw)
		}
		var catalog struct {
			Data []code.Model `json:"data"`
		}
		if json.Unmarshal(raw, &catalog) != nil || len(catalog.Data) != 1 || catalog.Data[0].ID != "shared-chat" || bytes.Contains(raw, []byte("private-chat")) {
			t.Fatalf("unexpected shared catalog %s", raw)
		}
		return true, ""
	})
	thread := map[string]string{"X-OLP-Code-Affinity": uuid.NewString()}
	turn := func(prompt string) (int, []byte) {
		t.Helper()
		return s.Do(consumer, "POST", base+"chat/completions", map[string]any{
			"model": "shared-chat", "stream": true, "messages": []map[string]string{{"role": "user", "content": prompt}},
		}, thread)
	}
	status, raw := turn("hello")
	if status != http.StatusOK || !bytes.Contains(raw, []byte("paired reply")) || !bytes.Contains(raw, []byte("data: [DONE]")) {
		t.Fatalf("first turn %s", describe(status, raw))
	}
	s.expectStatus(consumer, "GET", base+"status", nil, thread, http.StatusOK)
	s.Want(developer, "POST", path+"/revoke", nil, harness.Idempotent(), http.StatusOK)
	if len(teamAccounts()) != 0 {
		t.Fatal("private account visible after withdrawal")
	}
	blocked, refusal := turn("continue")
	if blocked != http.StatusServiceUnavailable || !bytes.Contains(refusal, []byte("code_account_unavailable")) || fetches.Load() != 1 {
		t.Fatalf("withdrawn thread %s, runner received %d requests", describe(blocked, refusal), fetches.Load())
	}
	privateKey := &harness.Caller{Name: "personal", Token: text(deviceKey, "secret")}
	status, raw = s.Do(privateKey, "POST", "/code/personal/v1/chat/completions", map[string]any{
		"model": "shared-chat", "stream": true, "messages": []map[string]string{{"role": "user", "content": "hello"}},
	}, thread)
	if status != http.StatusOK || !bytes.Contains(raw, []byte("paired reply")) || fetches.Load() != 2 {
		t.Fatalf("withdrawal affected the personal route: %s", describe(status, raw))
	}
	s.Want(developer, "POST", attach, map[string]any{"pool_id": personal["id"], "attached": false}, harness.Idempotent(), http.StatusOK)
	if rows := items(s.Want(privateKey, "GET", "/code/personal/v1/models", nil, nil, http.StatusOK)["data"]); len(rows) != 0 {
		t.Fatal("detached runner still offered on personal route")
	}

}

func TestCodePluginMeteredRunner(t *testing.T) {
	t.Parallel()
	s := startService(t)
	manager := s.Owner()
	project := text(s.Want(manager, "POST", "/api/v1/projects", map[string]string{"name": "metered"}, harness.Idempotent(), http.StatusCreated), "id")
	developer, _ := s.assignProjectMember(manager, "metered@example.com", authz.RoleDeveloper, project, "viewer")
	var fetches, providerCalls atomic.Int32
	share := requestPairedShare(t, s, manager, developer, project, "metered", vendor.Model, &fetches)
	s.Want(manager, "POST", share.path+"/approve", nil, harness.Idempotent(), http.StatusOK)
	target := pricedRunnerTarget(t, s, manager, project, share.runner, &providerCalls)
	setupCalls := providerCalls.Load()
	route := func(paid bool, targets map[string]code.PaidTarget) map[string]any {
		return map[string]any{
			"project_id": project, "slug": "metered", "pool_id": share.poolID, "models": []string{vendor.Model}, "enabled": true,
			"paid_participation": paid, "paid_targets": targets,
		}
	}
	draft := s.Want(manager, "POST", "/api/v1/code/routes", route(false, nil), harness.Idempotent(), http.StatusCreated)
	path := "/api/v1/code/routes/" + text(draft, "id")
	s.expectStatus(manager, "POST", path+"/publish", nil, harness.Idempotent(harness.ETag(draft)), http.StatusUnprocessableEntity)
	targets := map[string]code.PaidTarget{vendor.Model: target}
	s.expectStatus(manager, "PUT", path, route(false, targets), harness.Idempotent(harness.ETag(draft)), http.StatusUnprocessableEntity)
	paid := s.Want(manager, "PUT", path, route(true, targets), harness.Idempotent(harness.ETag(draft)), http.StatusOK)
	s.expectStatus(manager, "POST", path+"/publish", nil, harness.Idempotent(harness.ETag(paid)), http.StatusOK)

	deploy := s.Env
	deploy.Mode = "gateway"
	gateway := harness.StartProcess(t, s.Pool, deploy)
	const base = "/code/metered/v1/"
	models := gateway.Want(share.consumer, "GET", base+"models", nil, nil, http.StatusOK)
	if !slices.ContainsFunc(items(models["data"]), func(row map[string]any) bool { return row["id"] == vendor.Model }) {
		t.Fatalf("published metered model unavailable: %v", models)
	}
	status, raw := gateway.Do(share.consumer, "POST", base+"chat/completions", map[string]any{
		"model": vendor.Model, "stream": true, "max_tokens": 32, "stream_options": map[string]bool{"include_usage": true},
		"messages": []map[string]string{{"role": "user", "content": "hello"}},
	}, map[string]string{"X-OLP-Code-Affinity": uuid.NewString()})
	if status != http.StatusOK || !bytes.Contains(raw, []byte("paired reply")) || !bytes.Contains(raw, []byte("data: [DONE]")) {
		t.Fatalf("metered turn %s", describe(status, raw))
	}
	if fetches.Load() != 1 || providerCalls.Load() != setupCalls {
		t.Fatalf("runner received %d calls, billing provider received %d", fetches.Load(), providerCalls.Load()-setupCalls)
	}
	s.Eventually("priced runner usage", 20*time.Second, func() (bool, string) {
		var attempts, billed int
		err := s.Pool.QueryRow(t.Context(), `SELECT count(*), count(*) FILTER (
			WHERE provider_id=$2 AND input_tokens=1 AND output_tokens=2 AND estimated_cost=0.000005 AND charge=estimated_cost)
			FROM olp.attempt_usage_facts WHERE api_key_id=$1`, share.keyID, target.ProviderID).Scan(&attempts, &billed)
		if err != nil {
			t.Fatal(err)
		}
		return attempts == 1 && billed == 1, fmt.Sprintf("attempts=%d matching charges=%d", attempts, billed)
	})
}

func pricedRunnerTarget(t *testing.T, s *service, manager *harness.Caller, project, runner string, calls *atomic.Int32) code.PaidTarget {
	t.Helper()
	handler := vendor.Handler()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		handler.ServeHTTP(w, r)
	}))
	t.Cleanup(server.Close)
	id := text(s.activeProvider(manager, "billing", server.URL, project), "id")
	slots := s.Want(manager, "GET", "/api/v1/providers/"+id+"/credential-slots", nil, nil, http.StatusOK)
	s.Want(manager, "POST", "/api/v1/pricing/revisions", map[string]any{
		"effective_at": time.Now().UTC().Format(time.RFC3339),
		"prices": []map[string]string{{
			"provider_kind": "openai_compatible", "provider_id": id, "model": vendor.Model, "operation": "generation",
			"currency": "USD", "input_per_million": "1", "output_per_million": "2",
		}},
	}, harness.Idempotent(), http.StatusCreated)
	return code.PaidTarget{ProviderID: id, SlotID: text(items(slots["items"])[0], "id"), RunnerID: runner}
}

type pairedShare struct {
	runner, poolID, keyID, path string
	consumer                    *harness.Caller
}

func requestPairedShare(t *testing.T, s *service, manager, developer *harness.Caller, project, billing, model string, fetches *atomic.Int32) pairedShare {
	t.Helper()
	runner := activatePairedRunner(t, s, manager, developer, project, billing, model, fetches)
	key := s.Want(manager, "POST", "/api/v1/api-keys", map[string]any{
		"allow_all_routes": true, "name": "shared", "project_id": project, "scopes": []string{"inference"},
	}, harness.Idempotent(), http.StatusCreated)
	pool := s.Want(manager, "POST", "/api/v1/code/pools", map[string]any{
		"name": "shared", "project_id": project, "kind": "shared", "owner_user_id": nil,
		"account_ids": []string{}, "api_key_ids": []string{key["id"].(string)},
	}, harness.Idempotent(), http.StatusCreated)
	share := s.Want(developer, "POST", "/api/v1/code/plugin-shares", map[string]any{
		"runner_id": runner, "pool_id": pool["id"], "models": []string{model},
	}, harness.Idempotent(), http.StatusOK)
	path := "/api/v1/code/plugin-shares/" + share["id"].(string)
	return pairedShare{
		runner: runner, poolID: text(pool, "id"), keyID: text(key, "id"), path: path,
		consumer: &harness.Caller{Name: "shared key", Token: text(key, "secret")},
	}
}

func pairPluginRunner(t *testing.T, s *service, manager, owner *harness.Caller, project, placement string) (string, string) {
	t.Helper()
	manifest := protocol.Manifest{
		Name: "journey", Version: "1.0.0", Source: "local", Providers: []string{"chat"},
		PackageDigest: protocol.Digest([]byte("package")), RuntimeDigest: protocol.Digest([]byte("runtime")),
		Permissions: protocol.Permissions{Origins: []string{}, Files: []string{}, Executables: []string{}},
	}
	build := s.Want(manager, "POST", "/api/v1/code/plugin-builds", manifest, harness.Idempotent(), http.StatusOK)
	token := protocol.Digest([]byte(uuid.NewString()))
	pairing := protocol.Pairing{
		BuildDigest: build["digest"].(string), Provider: "chat", Placement: placement,
		Fingerprint: protocol.Digest([]byte(token)), SettingsDigest: protocol.Digest([]byte("{}")),
	}
	const runners = "/api/v1/code/plugin-runners"
	id := s.Want(owner, "POST", runners, map[string]any{
		"project_id": project, "name": "local chat", "pairing": pairing,
	}, harness.Idempotent(), http.StatusOK)["id"].(string)
	return id, token
}

func activatePairedRunner(t *testing.T, s *service, manager, developer *harness.Caller, project, billing, model string, fetches *atomic.Int32) string {
	t.Helper()
	id, token := pairPluginRunner(t, s, manager, developer, project, protocol.Paired)
	const runners = "/api/v1/code/plugin-runners"
	endpoint := "ws" + strings.TrimPrefix(s.Origin, "http") + protocol.ConnectPath
	done := make(chan error, 1)
	go func() { done <- link.Serve(t.Context(), endpoint, token, pairedChatHandler(model, fetches)) }()
	s.Eventually("signed-in paired runner", 10*time.Second, func() (bool, string) {
		select {
		case err := <-done:
			t.Fatalf("paired link closed %v", err)
		default:
		}
		items := s.Want(developer, "GET", runners, nil, nil, http.StatusOK)["items"].([]any)
		for _, item := range items {
			row := item.(map[string]any)
			if row["id"] == id && row["online"] == true && row["signed_in"] == true {
				return true, ""
			}
		}
		return false, "runner not signed in"
	})
	s.Want(developer, "POST", runners+"/"+id+"/activate", map[string]any{
		"billing": billing, "protocol": code.ProtocolChat, "models": []string{model, "private-chat"},
	}, harness.Idempotent(), http.StatusOK)
	return id
}

func pairedChatHandler(model string, fetches *atomic.Int32) http.Handler {
	snapshot := protocol.Snapshot{Identity: uuid.NewString(), Result: protocol.Result{Status: protocol.Status{
		SignedIn: true, Methods: []protocol.Method{}, Models: []protocol.Model{
			{ID: model, Protocol: code.ProtocolChat}, {ID: "private-chat", Protocol: code.ProtocolChat},
		},
	}}}
	mux := http.NewServeMux()
	state := func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(snapshot)
	}
	mux.HandleFunc("POST /initialize", state)
	mux.HandleFunc("POST /snapshot", state)
	mux.HandleFunc("POST /fetch", func(w http.ResponseWriter, r *http.Request) {
		fetches.Add(1)
		var in protocol.Inference
		if json.NewDecoder(r.Body).Decode(&in) != nil || in.Identity != snapshot.Identity || in.Protocol != code.ProtocolChat || in.Model != model || !bytes.Contains(in.Body, []byte("hello")) {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, `data: {"id":"chatcmpl-test","object":"chat.completion.chunk","model":"`+model+`","choices":[{"index":0,"delta":{"role":"assistant","content":"paired reply"},"finish_reason":null}]}

`)
		_ = http.NewResponseController(w).Flush()
		_, _ = io.WriteString(w, `data: {"id":"chatcmpl-test","object":"chat.completion.chunk","model":"`+model+`","choices":[{"index":0,"delta":{},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":2,"total_tokens":3}}

data: [DONE]

`)
	})
	return mux
}

func TestCodePluginManagedReconnect(t *testing.T) {
	t.Parallel()
	s := startService(t)
	owner := s.Owner()
	project := text(s.Want(owner, "POST", "/api/v1/projects", map[string]string{"name": "managed"}, harness.Idempotent(), http.StatusCreated), "id")
	id, token := pairPluginRunner(t, s, owner, owner, project, protocol.Managed)
	const runners = "/api/v1/code/plugin-runners"
	path := runners + "/" + id
	endpoint := "ws" + strings.TrimPrefix(s.Origin, "http") + protocol.ConnectPath
	states := map[protocol.CommandKind][]byte{protocol.KindStart: []byte(`"fake-initial-state"`), protocol.KindRefresh: []byte(`"fake-refreshed-state"`)}
	identity := uuid.NewString()
	checkReply := func(status int, raw []byte) {
		t.Helper()
		if status != http.StatusOK {
			t.Fatalf("managed runner request returned %d", status)
		}
		for _, state := range states {
			if bytes.Contains(raw, bytes.Trim(state, `"`)) || bytes.Contains(raw, []byte(base64.StdEncoding.EncodeToString(state))) {
				t.Fatal("management response exposed managed state")
			}
		}
	}
	wait := func(online, signedIn bool) {
		t.Helper()
		s.Eventually("managed runner discovery", 10*time.Second, func() (bool, string) {
			status, raw := s.Do(owner, "GET", runners, nil, nil)
			checkReply(status, raw)
			var list struct {
				Items []struct {
					ID       string           `json:"id"`
					Online   bool             `json:"online"`
					SignedIn bool             `json:"signed_in"`
					Status   *protocol.Status `json:"status"`
				} `json:"items"`
			}
			if json.Unmarshal(raw, &list) != nil || len(list.Items) != 1 || list.Items[0].ID != id {
				t.Fatal("expected the managed runner in discovery")
			}
			row := list.Items[0]
			return row.Status != nil && row.Online == online && row.SignedIn == signedIn, fmt.Sprintf("online=%t signed_in=%t", row.Online, row.SignedIn)
		})
	}
	connect := func(initial protocol.Initialize) context.CancelFunc {
		t.Helper()
		ctx, cancel := context.WithCancel(t.Context())
		t.Cleanup(cancel)
		received := make(chan protocol.Initialize, 1)
		done := make(chan error, 1)
		handler := managedRunnerHandler(received, identity, states)
		go func() { done <- link.Serve(ctx, endpoint, token, handler) }()
		select {
		case in := <-received:
			if in.Identity != initial.Identity || !bytes.Equal(in.State, initial.State) {
				t.Fatal("managed runner received unexpected identity or state")
			}
		case err := <-done:
			t.Fatalf("managed link closed before initialization: %v", err)
		case <-time.After(10 * time.Second):
			t.Fatal("managed runner did not initialize")
		}
		wait(true, initial.Identity != "")
		return cancel
	}
	disconnect := connect(protocol.Initialize{})
	for _, kind := range []protocol.CommandKind{protocol.KindStart, protocol.KindRefresh} {
		checkReply(s.Do(owner, "POST", path+"/commands", protocol.Command{Kind: kind}, harness.Idempotent()))
		wait(true, true)
	}
	s.Want(owner, "POST", path+"/activate", map[string]any{
		"billing": "included", "protocol": code.ProtocolChat, "models": []string{"managed-chat"},
	}, harness.Idempotent(), http.StatusOK)
	disconnect()
	wait(false, true)
	closeSecond := connect(protocol.Initialize{Identity: identity, State: states[protocol.KindRefresh]})
	closeSecond()
	wait(false, true)
	s.Want(owner, "POST", path+"/revoke", nil, harness.Idempotent(), http.StatusOK)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	conn, resp, err := websocket.Dial(ctx, endpoint, &websocket.DialOptions{
		HTTPHeader:   http.Header{"Authorization": {"Bearer " + token}},
		Subprotocols: []string{"olp.code.runner.v1"},
	})
	if err == nil {
		_ = conn.CloseNow()
		t.Fatal("revoked runner reconnected")
	}
	if resp == nil || resp.StatusCode != http.StatusUnauthorized {
		t.Fatal("expected revoked pairing to be rejected as unauthorized")
	}
}

func managedRunnerHandler(received chan<- protocol.Initialize, identity string, states map[protocol.CommandKind][]byte) http.Handler {
	reply := func(w http.ResponseWriter, id string, state []byte) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(protocol.Snapshot{Identity: id, State: state, Result: protocol.Result{Status: protocol.Status{
			SignedIn: id != "", Methods: []protocol.Method{}, Models: []protocol.Model{{ID: "managed-chat", Protocol: code.ProtocolChat}},
		}}})
	}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /initialize", func(w http.ResponseWriter, r *http.Request) {
		var in protocol.Initialize
		if json.NewDecoder(r.Body).Decode(&in) != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		received <- in
		reply(w, in.Identity, in.State)
	})
	mux.HandleFunc("POST /command", func(w http.ResponseWriter, r *http.Request) {
		var cmd protocol.Command
		if json.NewDecoder(r.Body).Decode(&cmd) != nil || states[cmd.Kind] == nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		reply(w, identity, states[cmd.Kind])
	})
	return mux
}

func TestCodePluginContainerJourney(t *testing.T) {
	t.Parallel()
	pool, url := harness.Database(t)
	env := harness.NewEnvironment(t, url, "Plugin container")
	stages := make(chan map[string]string, 2)
	initialized := make(chan protocol.Initialize, 4)
	launches := make(chan map[string]string, 4)
	disconnects := make(chan context.CancelFunc, 4)
	identity := uuid.NewString()
	state := map[protocol.CommandKind][]byte{protocol.KindStart: []byte(`{"active":true}`), protocol.KindRefresh: []byte(`{"active":true}`)}
	public, private := harness.FreeAddresses(t)
	egress, _ := harness.FreeAddresses(t)
	origin := "http://" + public
	endpoint, err := link.InternalEndpoint(origin)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case "GET":
			if strings.HasSuffix(r.URL.Path, "/logs") {
				_ = json.NewEncoder(w).Encode(dockerproxy.Logs{Stderr: "token=private"})
				return
			}
			_, _ = io.WriteString(w, "[]")
		case "POST":
			var req dockerproxy.CreateRequest
			if json.NewDecoder(r.Body).Decode(&req) != nil {
				w.WriteHeader(400)
				return
			}
			if strings.HasSuffix(r.URL.Path, "/stage") {
				stages <- req.Env
			} else {
				launches <- req.Env
				handler := managedRunnerHandler(initialized, identity, state)
				linkCtx, disconnect := context.WithCancel(ctx)
				disconnects <- disconnect
				go func() { _ = link.ServeInternal(linkCtx, endpoint, req.Env["OLP_RUNNER_TOKEN"], handler) }()
			}
			_ = json.NewEncoder(w).Encode(dockerproxy.Container{ID: protocol.Digest([]byte(uuid.NewString()))})
		}
	}))
	defer proxy.Close()
	env.Values["OLP_PLUGIN_RUNTIME_DRIVER"] = "docker"
	env.Values["OLP_PLUGIN_DOCKER_PROXY_URL"] = proxy.URL
	env.Values["OLP_PLUGIN_DOCKER_PROXY_TOKEN_FILE"] = env.Values["OLP_BOOTSTRAP_TOKEN_FILE"]
	env.Values["OLP_PLUGIN_CONTROL_INTERNAL_URL"] = origin
	env.Values["OLP_PLUGIN_EGRESS_PROXY_URL"] = "http://" + egress
	env.Values["OLP_PLUGIN_EGRESS_PROXY_LISTEN_ADDR"] = egress
	env.Values["OLP_PLUGIN_WAKE_TIMEOUT"] = "5s"
	s := &service{harness.StartProcessAttempt(t, pool, env, func(*testing.T) (string, string) { return public, private }, time.Now().Add(harness.StartupLimit), 1)}
	owner := s.Owner()
	project := s.Want(owner, "POST", "/api/v1/projects", map[string]string{"name": "containers"}, harness.Idempotent(), 201)
	const base = "/api/v1/code/plugin-"
	build, archive := approveUploadedPlugin(t, s, owner, stages)
	input := map[string]any{"project_id": project["id"], "build_id": build["id"], "provider": "chat", "name": "demo"}
	s.expectStatus(owner, "POST", base+"connect-tokens", input, harness.Idempotent(), 422)
	permissions := map[string]any{"egress_mode": "allowlist", "allowed_origins": []string{"https://approved.example.org"}}
	edit := base + "builds/" + text(build, "id") + "/permissions"
	allowlisted := s.Want(owner, "PATCH", edit, permissions, harness.Idempotent(harness.ETag(build)), 200)
	s.expectStatus(owner, "PATCH", edit, permissions, harness.Idempotent(harness.ETag(build)), 412)
	staleCode := s.Want(owner, "POST", base+"connect-tokens", input, harness.Idempotent(), 200)
	publicBuild := s.Want(owner, "PATCH", edit, map[string]any{"egress_mode": "public_https", "allowed_origins": []string{}}, harness.Idempotent(harness.ETag(allowlisted)), 200)
	s.expectStatus(nil, "POST", "/code-runners/v1/connect-tokens/redeem", map[string]any{"code": staleCode["code"]}, nil, 403)
	s.Want(owner, "PATCH", edit, permissions, harness.Idempotent(harness.ETag(publicBuild)), 200)
	checkPluginCode(t, s, owner, input, archive)
	runner := s.Want(owner, "POST", base+"runners/managed", input, harness.Idempotent(), 200)
	target := base + "runners/" + text(runner, "id")
	checkLaunch := func() protocol.Initialize {
		t.Helper()
		in := <-initialized
		env := <-launches
		if in.Pairing.SettingsDigest != protocol.Digest([]byte(env["OLP_OPTIONS_JSON"])) || in.Pairing.Fingerprint != protocol.Digest([]byte(env["OLP_RUNNER_TOKEN"])) {
			t.Fatal("runner cannot verify launch settings")
		}
		if in.Identity == "" {
			checkBlockedOrigin(t, s, owner, target, env["HTTP_PROXY"])
		}
		return in
	}
	before := checkLaunch()
	s.Want(owner, "POST", target+"/commands", protocol.Command{Kind: protocol.KindStart}, harness.Idempotent(), 200)
	(<-disconnects)()
	s.Eventually("runner disconnect", 5*time.Second, func() (bool, string) {
		rows := items(s.Want(owner, "GET", base+"runners", nil, nil, 200)["items"])
		return rows[0]["runtime_state"] == "offline", "waiting for offline"
	})
	s.Want(owner, "POST", target+"/commands", protocol.Command{Kind: protocol.KindRefresh}, harness.Idempotent(), 200)
	if wake := checkLaunch(); wake.Identity != identity || !bytes.Equal(wake.State, state[protocol.KindStart]) {
		t.Fatal("wake lost account state")
	}
	s.Want(owner, "POST", target+"/activate", map[string]any{"billing": "included", "protocol": code.ProtocolChat, "models": []string{"managed-chat"}}, harness.Idempotent(), 200)
	shared := s.Want(owner, "POST", "/api/v1/code/pools", map[string]any{"name": "managed", "kind": "shared", "project_id": project["id"], "account_ids": []any{runner["id"]}, "api_key_ids": []string{}}, harness.Idempotent(), 201)
	route := s.Want(owner, "POST", "/api/v1/code/routes", map[string]any{"project_id": project["id"], "slug": "managed", "pool_id": shared["id"], "models": []string{"managed-chat"}, "enabled": true}, harness.Idempotent(), 201)
	s.Want(owner, "POST", "/api/v1/code/routes/"+text(route, "id")+"/publish", nil, harness.Idempotent(harness.ETag(route)), 200)
	s.Want(owner, "POST", target+"/lifecycle", map[string]string{"action": "stop"}, harness.Idempotent(), 200)
	rows := items(s.Want(owner, "GET", base+"runners", nil, nil, 200)["items"])
	if len(rows) != 2 || rows[0]["runtime_state"] != "stopped" || rows[0]["online"] != false {
		t.Fatal("managed runner did not stop")
	}
	upgrade := s.Want(owner, "POST", target+"/upgrade", map[string]any{"options": map[string]bool{"fast": true}}, harness.Idempotent(), 200)
	affected := items(upgrade["affected_routes"])
	if upgrade["id"] != runner["id"] || upgrade["republish_required"] != true || len(affected) != 1 || affected[0]["id"] != route["id"] || affected[0]["slug"] != "managed" {
		t.Fatalf("wrong upgrade impact %v", upgrade)
	}
	after := checkLaunch()
	if after.Identity != identity || !bytes.Equal(after.State, state[protocol.KindStart]) {
		t.Fatal("upgrade lost account state")
	}
	if after.Pairing.SettingsDigest == before.Pairing.SettingsDigest || after.Pairing.Fingerprint == before.Pairing.Fingerprint {
		t.Fatal("upgrade reused settings or token")
	}
}

func checkBlockedOrigin(t *testing.T, s *service, owner *harness.Caller, path, proxy string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "GET", s.Origin+path+"/events", nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, cookie := range owner.Cookies {
		req.AddCookie(cookie)
	}
	req.Header.Set("Origin", s.Origin)
	stream, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = stream.Body.Close() }()
	if stream.StatusCode != 200 {
		t.Fatal(stream.Status)
	}
	u, err := url.Parse(proxy)
	if err != nil {
		t.Fatal("invalid proxy URL")
	}
	client := http.Client{Transport: &http.Transport{Proxy: http.ProxyURL(u), DisableKeepAlives: true}, Timeout: 3 * time.Second}
	resp, err := client.Get("http://blocked.example/test")
	if err != nil {
		t.Fatal("egress proxy unavailable")
	}
	_ = resp.Body.Close()
	if resp.StatusCode != 403 {
		t.Fatal(resp.Status)
	}
	frames := bufio.NewScanner(stream.Body)
	for frames.Scan() {
		if frames.Text() == "event: blocked_origin" && frames.Scan() && strings.Contains(frames.Text(), "blocked.example") {
			logs := s.Want(owner, "GET", path+"/logs", nil, nil, 200)
			if strings.Contains(text(logs, "stderr"), "private") || len(items(logs["blocked_origins"])) != 1 {
				t.Fatal("expected redacted logs and blocked origin")
			}
			return
		}
	}
	t.Fatal("missed blocked origin event", frames.Err())
}

func approveUploadedPlugin(t *testing.T, s *service, owner *harness.Caller, stages <-chan map[string]string) (map[string]any, []byte) {
	t.Helper()
	const base = "/api/v1/code/plugin-"
	upload := []byte("export default 1")
	job := s.Want(owner, "POST", base+"stage-jobs", map[string]any{"archive": upload, "filename": "demo.ts"}, harness.Idempotent(), 200)
	id := text(job, "id")
	var spec map[string]string
	select {
	case spec = <-stages:
	case <-time.After(5 * time.Second):
		t.Fatal("stage never launched")
	}
	stage := &harness.Caller{Token: spec["OLP_STAGE_TOKEN"]}
	path := "/code-runners/v1/stage-jobs/" + id
	status, data := s.Do(stage, "GET", path+"/upload", nil, nil)
	src := filepath.Join(t.TempDir(), "source")
	if status != 200 || bundles.Unpack(t.Context(), src, data) != nil {
		t.Fatal("stage upload unavailable", status)
	}
	file := filepath.Join(src, "demo.ts")
	if raw, err := os.ReadFile(file); err != nil || !bytes.Equal(raw, upload) {
		t.Fatal("upload changed")
	}
	dest := filepath.Join(t.TempDir(), "bundle")
	b, err := bundle.Stage(t.Context(), dest, file, false)
	if err != nil {
		t.Fatal(err)
	}
	m := protocol.Manifest{Name: b.Name, Source: b.Source, PackageDigest: b.Digest, RuntimeDigest: protocol.Digest(nil), Providers: []string{"chat"}, Permissions: protocol.Permissions{Origins: []string{}, Files: []string{}, Executables: []string{}}}
	if err := os.WriteFile(filepath.Join(dest, "manifest.json"), []byte(sameJSON(t, m)), 0600); err != nil {
		t.Fatal(err)
	}
	archive, digest, err := bundles.Pack(t.Context(), dest)
	if err != nil {
		t.Fatal(err)
	}
	s.expectStatus(stage, "POST", path+"/complete", runtime.StagePayload{Manifest: &m, Bundle: archive}, nil, 204)
	s.expectStatus(stage, "GET", path+"/upload", nil, nil, 403)
	ready := s.Want(owner, "GET", base+"stage-jobs/"+id, nil, nil, 200)
	if ready["status"] != "ready" || ready["bundle_digest"] != digest {
		t.Fatal("stage not ready for approval")
	}
	build := s.Want(owner, "POST", base+"stage-jobs/"+id+"/approve", map[string]any{"egress_mode": "public_https", "allowed_origins": []string{}}, harness.Idempotent(), 200)
	if build["bundle_digest"] != digest {
		t.Fatal("approved wrong bundle")
	}
	return build, archive
}

func checkPluginCode(t *testing.T, s *service, owner *harness.Caller, input map[string]any, archive []byte) {
	t.Helper()
	const base = "/api/v1/code/plugin-"
	digest := protocol.Digest(archive)
	code := s.Want(owner, "POST", base+"connect-tokens", input, harness.Idempotent(), 200)
	body := map[string]any{"code": code["code"]}
	const redeem = "/code-runners/v1/connect-tokens/redeem"
	pending := &harness.Caller{Token: text(code, "code")}
	s.expectStatus(pending, "GET", "/code-runners/v1/bundles/"+digest, nil, nil, 200)
	paired := s.Want(nil, "POST", redeem, body, nil, 200)
	if origins, ok := paired["allowed_origins"].([]any); !ok || len(origins) != 1 || origins[0] != "https://approved.example.org" {
		t.Fatal("missing approved origins")
	}
	s.expectStatus(pending, "GET", text(paired, "bundle_url"), nil, nil, 403)
	s.expectStatus(nil, "POST", redeem, body, nil, 403)
	status, bundleData := s.Do(&harness.Caller{Token: text(paired, "runner_token")}, "GET", text(paired, "bundle_url"), nil, nil)
	if status != 200 || !bytes.Equal(bundleData, archive) {
		t.Fatal("paired runner could not download its bundle")
	}
}
