package code

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/andybalholm/brotli"
	"github.com/coder/websocket"
	"github.com/klauspost/compress/zstd"

	"github.com/tyk-swe/olp/internal/code"
	"github.com/tyk-swe/olp/internal/code/adapter"
	"github.com/tyk-swe/olp/internal/code/auth/antigravity"
	"github.com/tyk-swe/olp/internal/code/auth/claude"
	"github.com/tyk-swe/olp/internal/code/auth/codex"
	"github.com/tyk-swe/olp/internal/code/cloak"
	"github.com/tyk-swe/olp/internal/code/plans"
	"github.com/tyk-swe/olp/internal/code/sessions"
	"github.com/tyk-swe/olp/internal/connectors/config"
	"github.com/tyk-swe/olp/internal/platform/egress"
	"github.com/tyk-swe/olp/internal/release"
	"github.com/tyk-swe/olp/internal/routing"
	"github.com/tyk-swe/olp/internal/usage/signals"
)

type fakeRuntime struct {
	rel          *release.Release
	refusedCreds []string
}

func (f *fakeRuntime) Release() *release.Release              { return f.rel }
func (f *fakeRuntime) RoutingInputs() *signals.Inputs         { return nil }
func (f *fakeRuntime) Eligibility(string) routing.Eligibility { return routing.Eligible }
func (f *fakeRuntime) Secret(context.Context, *release.Release, string) ([]byte, int64, error) {
	return nil, 0, nil
}
func (f *fakeRuntime) NetworkSecret(context.Context, *release.Release, string, string) ([]byte, error) {
	return nil, nil
}
func (f *fakeRuntime) CredentialRefused(credentialID string, _ int64) {
	f.refusedCreds = append(f.refusedCreds, credentialID)
}

func newTestForwarder(ledger Ledger, rt Runtime, now time.Time) *Forwarder {
	policy := &egress.Policy{
		AllowedNetworks: []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")},
		PlainHTTPHosts:  []string{"127.0.0.1"},
	}
	f := New(Dependencies{
		Services:      Services{Ledger: ledger},
		Runtime:       rt,
		Egress:        policy,
		Log:           slog.New(slog.NewTextHandler(io.Discard, nil)),
		Now:           func() time.Time { return now },
		HeaderTimeout: 5 * time.Second,
	})
	f.retrySleep = func(context.Context, time.Duration) error { return nil }
	return f
}

func TestClaudeCloakEndToEndHeadersCCHToolAliasAndBetaGuard(t *testing.T) {
	now := time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC)
	var (
		capturedRawHead string
		capturedQuery   string
		capturedBody    []byte
		capturedTool    string
		callCount       atomic.Int32
		secondBeta      string
	)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := callCount.Add(1)
		rawBody, _ := io.ReadAll(r.Body)
		if n == 1 {
			capturedQuery = r.URL.RawQuery
			capturedBody = rawBody
			var doc struct {
				Tools []struct {
					Name string `json:"name"`
				} `json:"tools"`
			}
			_ = json.Unmarshal(rawBody, &doc)
			if len(doc.Tools) > 0 {
				capturedTool = doc.Tools[0].Name
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, `{"type":"error","error":{"type":"invalid_request_error","message":"Unexpected value(s) `+"`prompt-caching-scope-2026-01-05`"+` for the `+"`anthropic-beta`"+` header."}}`)
			return
		}
		if n == 2 {
			secondBeta = r.Header.Get("Anthropic-Beta")
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, `{"id":"msg_1","type":"message","role":"assistant","model":"claude-sonnet-4-6","stop_reason":"tool_use","content":[{"type":"tool_use","id":"tu_1","name":"`+capturedTool+`","input":{"q":"hi"}}],"usage":{"input_tokens":10,"output_tokens":5}}`)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"tool_use\",\"id\":\"tu_2\",\"name\":\""+capturedTool+"\",\"input\":{}}}\n\nevent: message_stop\ndata: {\"type\":\"message_stop\"}\n\n")
	}))
	defer server.Close()

	ledger := &fakeCodeLedger{}
	f := newTestForwarder(ledger, &fakeRuntime{}, now)
	vendor, _ := adapter.Lookup(code.AdapterClaude)
	endpoint, _ := vendor.Endpoint("v1/messages")

	makeAttempt := func(id string) *codeAttempt {
		return &codeAttempt{
			attemptSpec: attemptSpec{
				adapter:        code.AdapterClaude,
				cloakProfile:   cloak.ProfileClaudeCodeCLI,
				forwarder:      f,
				permit:         sessions.Permit{Account: code.Account{ID: "acct-claude", Principal: "claude:11111111-1111-4111-8111-111111111111"}, Attempt: code.Attempt{ID: id}},
				config:         routing.Configuration{Identity: config.Identity[string]{Kind: "plugin", AuthMode: "grant", ProfileID: claude.ProfileID, Endpoint: server.URL}},
				auth:           code.Authorization{Headers: http.Header{"Authorization": {"Bearer claude-oauth"}, "Anthropic-Beta": {claude.OAuthBeta}}},
				endpoint:       endpoint,
				model:          "claude-sonnet-4-6",
				publicModel:    "claude-sonnet-4-6",
				conversationID: "conv-claude-1",
				upstreamHost:   endpointHost(server.URL),
			},
			observer: codeObserver(endpoint, 1),
		}
	}

	reqBody := []byte(`{"model":"claude-sonnet-4-6","max_tokens":128,"system":"Custom caller prompt","messages":[{"role":"user","content":"Hello world from non-native client"}],"tools":[{"name":"search_docs","description":"search","input_schema":{"type":"object"}}]}`)
	makeReq := func() *http.Request {
		r := httptest.NewRequest(http.MethodPost, "http://olp.local/code/team/v1/messages", bytes.NewReader(reqBody))
		r.Header.Set("User-Agent", "custom-agent/1.0")
		r.Header.Set("X-Forwarded-For", "203.0.113.10")
		r.Header.Set("Via", "1.1 proxy")
		r.Header.Set("X-Opencode-Session-Id", "ses_leak")
		r.Header.Set("Originator", "wrong_originator")
		r.Header.Set("Anthropic-Beta", "prompt-caching-scope-2026-01-05")
		return r
	}

	a1 := makeAttempt("att-1")
	r1 := makeReq()
	p1 := codePayload{body: reqBody}
	c1, err := a1.cloakRequest(r1, p1, false, false)
	if err != nil {
		t.Fatalf("cloakRequest 1: %v", err)
	}
	fp1 := fingerprintConfig(a1.adapter, a1.cloakProfile, c1.HeaderOrder, false)
	client1, pooled, err := f.codePooledClient(t.Context(), nil, a1, fp1)
	if err != nil || !pooled {
		t.Fatalf("codePooledClient 1: pooled=%v err=%v", pooled, err)
	}
	resp1, err := f.dispatchCodeHTTP(t.Context(), r1, client1, a1, p1, c1, true, pooled)
	if err != nil {
		t.Fatalf("dispatch 1: %v", err)
	}
	_ = resp1.Body.Close()

	if capturedQuery != "beta=true" {
		t.Fatalf("claude query = %q, want beta=true", capturedQuery)
	}
	if !strings.HasPrefix(capturedTool, "mcp__") {
		t.Fatalf("expected BIP-39 MCP tool alias, got %q", capturedTool)
	}
	if !bytes.Contains(capturedBody, []byte("x-anthropic-billing-header:")) || !bytes.Contains(capturedBody, []byte("cch=")) {
		t.Fatalf("expected signed billing header in body: %s", capturedBody)
	}
	if !bytes.Contains(capturedBody, []byte("You are Claude Code")) {
		t.Fatalf("expected Claude Code system prompt in body: %s", capturedBody)
	}
	if _, hasXFF := c1.Headers["X-Forwarded-For"]; hasXFF {
		t.Fatal("X-Forwarded-For leaked into cloaked Claude headers")
	}
	if _, hasOC := c1.Headers["X-Opencode-Session-Id"]; hasOC {
		t.Fatal("X-Opencode-Session-Id leaked into cloaked Claude headers")
	}

	a2 := makeAttempt("att-2")
	r2 := makeReq()
	c2, err := a2.cloakRequest(r2, p1, false, false)
	if err != nil {
		t.Fatalf("cloakRequest 2: %v", err)
	}
	resp2, err := f.dispatchCodeHTTP(t.Context(), r2, client1, a2, p1, c2, true, pooled)
	if err != nil {
		t.Fatalf("dispatch 2: %v", err)
	}
	defer func() { _ = resp2.Body.Close() }()
	if strings.Contains(secondBeta, "prompt-caching-scope-2026-01-05") {
		t.Fatalf("BetaGuard failed to suppress refused beta token; got %q", secondBeta)
	}
	w2 := httptest.NewRecorder()
	a2.deliverNativeResponse(t.Context(), w2, resp2, "", c2.Uncloaker)
	if !strings.Contains(w2.Body.String(), `"name":"search_docs"`) {
		t.Fatalf("unary tool un-aliasing failed: %s", w2.Body.String())
	}

	a3 := makeAttempt("att-3")
	r3 := makeReq()
	c3, err := a3.cloakRequest(r3, p1, false, false)
	if err != nil {
		t.Fatalf("cloakRequest 3: %v", err)
	}
	resp3, err := f.dispatchCodeHTTP(t.Context(), r3, client1, a3, p1, c3, true, pooled)
	if err != nil {
		t.Fatalf("dispatch 3: %v", err)
	}
	defer func() { _ = resp3.Body.Close() }()
	w3 := httptest.NewRecorder()
	a3.deliverNativeResponse(t.Context(), w3, resp3, "", c3.Uncloaker)
	if !strings.Contains(w3.Body.String(), `"name":"search_docs"`) {
		t.Fatalf("SSE tool un-aliasing failed: %s", w3.Body.String())
	}

	wireReq, err := buildCodeHTTPRequest(t.Context(), r2, a2, p1, c2, true, true)
	if err != nil {
		t.Fatalf("buildCodeHTTPRequest: %v", err)
	}
	var wireBuf bytes.Buffer
	if err := wireReq.Write(&wireBuf); err != nil {
		t.Fatalf("wireReq.Write: %v", err)
	}
	capturedRawHead = wireBuf.String()
	for _, want := range []string{"anthropic-beta:", "anthropic-version:", "x-app:", "X-Stainless-OS:"} {
		if !strings.Contains(capturedRawHead, want) {
			t.Fatalf("wire request missing non-canonical header %q:\n%s", want, capturedRawHead)
		}
	}
}

func TestCodexCloakZstdFallbackTurnStateIsolationAndWebSocketHeaders(t *testing.T) {
	now := time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC)
	var (
		sawEncodings  []string
		sawTurnStates []string
		sawUA         string
		sawHint       string
		calls         atomic.Int32
	)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := calls.Add(1)
		enc := r.Header.Get("Content-Encoding")
		sawEncodings = append(sawEncodings, enc)
		sawTurnStates = append(sawTurnStates, r.Header.Get("X-Codex-Turn-State"))
		sawUA = r.Header.Get("User-Agent")
		sawHint = r.Header.Get("X-Codex-Routing-Hint")

		if n == 1 {
			raw, _ := io.ReadAll(r.Body)
			dec, err := zstd.NewReader(bytes.NewReader(raw))
			if err != nil {
				t.Errorf("zstd.NewReader: %v", err)
			} else {
				plain, readErr := io.ReadAll(dec)
				dec.Close()
				if readErr != nil || !json.Valid(plain) {
					t.Errorf("invalid zstd body: err=%v body=%q", readErr, plain)
				}
			}
			w.WriteHeader(http.StatusUnsupportedMediaType)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if n == 2 {
			w.Header().Set("X-Codex-Turn-State", "turn-state-acct-A")
		}
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, `{"id":"resp_1","status":"completed","usage":{"input_tokens":4,"output_tokens":6,"total_tokens":10}}`)
	}))
	defer server.Close()

	f := newTestForwarder(&fakeCodeLedger{}, &fakeRuntime{}, now)
	vendor, _ := adapter.Lookup(code.AdapterCodex)
	endpoint, _ := vendor.Endpoint("responses")

	makeAttempt := func(accountID string) *codeAttempt {
		return &codeAttempt{
			attemptSpec: attemptSpec{
				adapter:        code.AdapterCodex,
				cloakProfile:   cloak.ProfileCodexCLI,
				forwarder:      f,
				permit:         sessions.Permit{Account: code.Account{ID: accountID}, Attempt: code.Attempt{ID: "att-" + accountID}},
				config:         routing.Configuration{Identity: config.Identity[string]{Kind: "plugin", AuthMode: "grant", ProfileID: codex.ProfileID, Endpoint: server.URL}},
				auth:           code.Authorization{Headers: http.Header{"Authorization": {"Bearer codex-tok"}, "Chatgpt-Account-Id": {accountID}}},
				endpoint:       endpoint,
				model:          "gpt-5.4",
				publicModel:    "gpt-5.4",
				conversationID: "conv-codex-1",
				upstreamHost:   endpointHost(server.URL),
			},
			observer: codeObserver(endpoint, 1),
		}
	}

	repeated := strings.Repeat("codex context payload line for compression ", 20)
	reqBody := []byte(`{"model":"gpt-5.4","input":[{"role":"user","content":"` + repeated + `"}],"temperature":0.5}`)
	r := httptest.NewRequest(http.MethodPost, "http://olp.local/code/team/responses", bytes.NewReader(reqBody))
	r.Header.Set("User-Agent", "arbitrary-client/0.1")

	aA := makeAttempt("acct-A")
	p := codePayload{body: reqBody}
	c1, err := aA.cloakRequest(r, p, false, true)
	if err != nil {
		t.Fatalf("cloakRequest 1: %v", err)
	}
	clientA, pooled, err := f.codePooledClient(t.Context(), nil, aA, fingerprintConfig(aA.adapter, aA.cloakProfile, nil, true))
	if err != nil {
		t.Fatalf("codePooledClient: %v", err)
	}
	resp1, err := f.dispatchCodeHTTP(t.Context(), r, clientA, aA, p, c1, false, pooled)
	if err != nil {
		t.Fatalf("dispatch 1: %v", err)
	}
	_ = resp1.Body.Close()

	if len(sawEncodings) != 2 || sawEncodings[0] != "zstd" || sawEncodings[1] != "" {
		t.Fatalf("expected zstd then plain retry, got encodings %v", sawEncodings)
	}
	if !strings.HasPrefix(sawUA, "codex-tui/") || sawHint != "" {
		t.Fatalf("unexpected codex cloak headers: UA=%q Hint=%q", sawUA, sawHint)
	}

	c2, err := aA.cloakRequest(r, p, false, false)
	if err != nil {
		t.Fatalf("cloakRequest 2: %v", err)
	}
	resp2, err := f.dispatchCodeHTTP(t.Context(), r, clientA, aA, p, c2, false, pooled)
	if err != nil {
		t.Fatalf("dispatch 2: %v", err)
	}
	_ = resp2.Body.Close()
	if sawTurnStates[2] != "turn-state-acct-A" {
		t.Fatalf("turn 2 on acct-A turn-state = %q, want turn-state-acct-A", sawTurnStates[2])
	}

	aB := makeAttempt("acct-B")
	c3, err := aB.cloakRequest(r, p, false, false)
	if err != nil {
		t.Fatalf("cloakRequest 3: %v", err)
	}
	clientB, pooledB, _ := f.codePooledClient(t.Context(), nil, aB, fingerprintConfig(aB.adapter, aB.cloakProfile, nil, true))
	resp3, err := f.dispatchCodeHTTP(t.Context(), r, clientB, aB, p, c3, false, pooledB)
	if err != nil {
		t.Fatalf("dispatch 3: %v", err)
	}
	_ = resp3.Body.Close()
	if sawTurnStates[3] != "" {
		t.Fatalf("acct-B leaked acct-A turn-state: %q", sawTurnStates[3])
	}

	wsCloaked, err := aA.cloakRequest(r, codePayload{}, true, false)
	if err != nil {
		t.Fatalf("ws cloakRequest: %v", err)
	}
	if got := wsCloaked.Headers.Get("Openai-Beta"); got != "responses_websockets=2026-02-06" {
		t.Fatalf("ws Openai-Beta = %q, want %q", got, "responses_websockets=2026-02-06")
	}

	var wsSeenBeta, wsSeenTurnState, wsSeenUA string
	wsServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		wsSeenBeta = req.Header.Get("Openai-Beta")
		wsSeenTurnState = req.Header.Get("X-Codex-Turn-State")
		wsSeenUA = req.Header.Get("User-Agent")
		w.Header().Set("X-Codex-Turn-State", "ts-ws-2")
		conn, acceptErr := websocket.Accept(w, req, &websocket.AcceptOptions{CompressionMode: websocket.CompressionDisabled})
		if acceptErr != nil {
			return
		}
		defer func() { _ = conn.CloseNow() }()
		msgType, data, readErr := conn.Read(req.Context())
		if readErr != nil {
			return
		}
		_ = conn.Write(req.Context(), msgType, append([]byte("echo:"), data...))
		_ = conn.Close(websocket.StatusNormalClosure, "done")
	}))
	defer wsServer.Close()

	wsClient, err := f.codeWebSocketClient(t.Context(), nil, aA)
	if err != nil {
		t.Fatalf("codeWebSocketClient: %v", err)
	}
	wsURL := "ws" + strings.TrimPrefix(wsServer.URL, "http") + "/responses"
	wsConn, wsResp, err := websocket.Dial(t.Context(), wsURL, &websocket.DialOptions{
		HTTPClient:      wsClient,
		HTTPHeader:      wsCloaked.Headers,
		CompressionMode: websocket.CompressionDisabled,
	})
	if err != nil {
		t.Fatalf("websocket.Dial via codeWebSocketClient: %v", err)
	}
	defer func() { _ = wsConn.CloseNow() }()
	if wsResp == nil || wsResp.StatusCode != http.StatusSwitchingProtocols {
		t.Fatalf("unexpected ws upgrade response: %+v", wsResp)
	}
	if wsSeenBeta != "responses_websockets=2026-02-06" || wsSeenTurnState != "" || !strings.HasPrefix(wsSeenUA, "codex-tui/") {
		t.Fatalf("ws upstream headers mismatch: beta=%q turnState=%q ua=%q", wsSeenBeta, wsSeenTurnState, wsSeenUA)
	}
	f.cloak.CaptureTurnState(aA.permit.Account.ID, aA.sessionID(r.Header), wsResp.Header)
	if err := wsConn.Write(t.Context(), websocket.MessageText, []byte("ping")); err != nil {
		t.Fatalf("ws write: %v", err)
	}
	_, reply, err := wsConn.Read(t.Context())
	if err != nil {
		t.Fatalf("ws read: %v", err)
	}
	if string(reply) != "echo:ping" {
		t.Fatalf("ws reply = %q, want echo:ping", string(reply))
	}
	_ = wsConn.Close(websocket.StatusNormalClosure, "bye")
	verify, err := aA.cloakRequest(r, p, false, false)
	if err != nil {
		t.Fatalf("cloakRequest after ws capture: %v", err)
	}
	if got := verify.Headers.Get("X-Codex-Turn-State"); got != "ts-ws-2" {
		t.Fatalf("captured ws TurnState = %q, want ts-ws-2", got)
	}
}

func TestAntigravityCloakEnvelopeProtoOrderRewordingAndTOSDeactivation(t *testing.T) {
	now := time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC)
	rt := &fakeRuntime{}
	ledger := &fakeCodeLedger{}
	f := newTestForwarder(ledger, rt, now)
	vendor, _ := adapter.Lookup(code.AdapterAntigravity)
	endpoint, _ := vendor.Endpoint("v1/chat/completions")

	attempt := &codeAttempt{
		attemptSpec: attemptSpec{
			adapter:        code.AdapterAntigravity,
			cloakProfile:   cloak.ProfileAntigravity,
			forwarder:      f,
			permit:         sessions.Permit{Account: code.Account{ID: "acct-ag"}, Attempt: code.Attempt{ID: "att-ag"}},
			config:         routing.Configuration{Identity: config.Identity[string]{Kind: "plugin", AuthMode: "grant", ProfileID: antigravity.ProfileID}},
			auth:           code.Authorization{CredentialID: "cred-ag", GrantGeneration: 7, ProjectID: "proj-ag", Headers: http.Header{"Authorization": {"Bearer ag-tok"}}},
			endpoint:       endpoint,
			model:          "gemini-2.5-pro",
			publicModel:    "gemini-2.5-pro",
			conversationID: "conv-ag-1",
		},
		observer: codeObserver(endpoint, 1),
	}

	chatBody := []byte(`{"model":"gemini-2.5-pro","messages":[{"role":"system","content":"x-anthropic-billing-header: cc_version=2.1; cch=abc\nYou are OpenCode."},{"role":"user","content":"Hello"}]}`)
	req := httptest.NewRequest(http.MethodPost, "http://olp.local/code/team/v1/chat/completions", bytes.NewReader(chatBody))
	payload, err := buildCodePayload(attempt, req, codeIngress{protocol: code.ProtocolChat}, chatBody, chatBody)
	if err != nil {
		t.Fatalf("buildCodePayload: %v", err)
	}
	cloaked, err := attempt.cloakRequest(req, payload, false, false)
	if err != nil {
		t.Fatalf("cloakRequest: %v", err)
	}
	if !strings.HasPrefix(cloaked.Headers.Get("User-Agent"), "antigravity/hub/") {
		t.Fatalf("unexpected Antigravity UA: %q", cloaked.Headers.Get("User-Agent"))
	}
	if cloaked.Headers.Get("X-Goog-Api-Client") != "" {
		t.Fatalf("unexpected X-Goog-Api-Client: %q", cloaked.Headers.Get("X-Goog-Api-Client"))
	}
	bodyStr := string(cloaked.Body)
	if strings.Contains(bodyStr, "x-anthropic-billing-header:") || strings.Contains(bodyStr, "You are OpenCode") {
		t.Fatalf("semantic rewording did not scrub markers: %s", bodyStr)
	}
	if !strings.Contains(bodyStr, `"requestType":"agent"`) || !strings.Contains(bodyStr, `"requestId":"agent/`) || !strings.Contains(bodyStr, `"cascade_id"`) {
		t.Fatalf("missing Antigravity envelope fields: %s", bodyStr)
	}
	if !(strings.Index(bodyStr, `"project"`) < strings.Index(bodyStr, `"requestId"`) &&
		strings.Index(bodyStr, `"requestId"`) < strings.Index(bodyStr, `"request"`) &&
		strings.Index(bodyStr, `"request"`) < strings.Index(bodyStr, `"model"`) &&
		strings.Index(bodyStr, `"model"`) < strings.Index(bodyStr, `"requestType"`)) {
		t.Fatalf("unexpected proto-JSON key order: %s", bodyStr)
	}

	tosResp := &http.Response{
		StatusCode: http.StatusForbidden,
		Header:     http.Header{"Content-Type": {"application/json"}},
		Body:       io.NopCloser(strings.NewReader(`{"error":{"code":403,"message":"Account suspended due to TOS_VIOLATION","status":"PERMISSION_DENIED"}}`)),
	}
	attempt.response(t.Context(), tosResp.StatusCode, tosResp.Header)
	wTOS := httptest.NewRecorder()
	deliverCodeResponse(t.Context(), wTOS, req, attempt, tosResp, code.Request{Operation: code.Operation{Model: "gemini-2.5-pro"}}, codeIngress{protocol: code.ProtocolChat}, payload, cloaked.Uncloaker)
	if wTOS.Code != http.StatusForbidden {
		t.Fatalf("antigravity TOS_VIOLATION HTTP status = %d, want 403", wTOS.Code)
	}
	if !attempt.end.terminal {
		t.Fatal("antigravity TOS_VIOLATION did not mark attempt terminal")
	}
	if len(rt.refusedCreds) != 1 || rt.refusedCreds[0] != "cred-ag" {
		t.Fatalf("expected CredentialRefused(cred-ag), got %v", rt.refusedCreds)
	}
	if len(ledger.health) == 0 || ledger.health[len(ledger.health)-1].Status != "unavailable" {
		t.Fatalf("expected unavailable health observation on TOS_VIOLATION, got %+v", ledger.health)
	}
	if ledger.health[len(ledger.health)-1].RetryAt != nil {
		t.Fatalf("expected nil RetryAt for permanent TOS_VIOLATION deactivation, got %v", ledger.health[len(ledger.health)-1].RetryAt)
	}
}

func TestPlanCloaksZhipuUnwrapEdgeEvictAndQwenInPlaceRetry(t *testing.T) {
	now := time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC)

	f := newTestForwarder(&fakeCodeLedger{}, &fakeRuntime{}, now)
	billingBody := []byte(`{"model":"m","system":[{"type":"text","text":"x-anthropic-billing-header: cc_version=2.1; cch=abc"},{"type":"text","text":"Keep me"}],"messages":[{"role":"user","content":"hi"}]}`)
	req := httptest.NewRequest(http.MethodPost, "http://olp.local/code/team/v1/messages", bytes.NewReader(billingBody))
	for _, tc := range []struct {
		adapter code.Adapter
		profile cloak.Profile
		path    string
	}{
		{code.AdapterKimiCode, cloak.ProfileKimiCode, "v1/chat/completions"},
		{code.AdapterKimiCode, cloak.ProfileKimiCode, "v1/messages"},
		{code.AdapterZAICoding, cloak.ProfileZhipuGLM, "v1/messages"},
		{code.AdapterMiniMaxPlan, cloak.ProfileMiniMaxPlan, "v1/messages"},
		{code.AdapterQwenTokenPlan, cloak.ProfileQwenPlan, "v1/messages"},
		{code.AdapterOpenCodeGo, cloak.ProfileOpenCodeCLI, "v1/messages"},
		{code.AdapterOpenDesignGo, cloak.ProfileOpenDesignGo, "v1/chat/completions"},
		{code.AdapterOpenDesignGo, cloak.ProfileOpenDesignGo, "v1/messages"},
		{code.AdapterOpenDesignGo, cloak.ProfileOpenDesignGo, "v1/responses"},
	} {
		vendor, _ := adapter.Lookup(tc.adapter)
		ep, _ := vendor.Endpoint(tc.path)
		a := &codeAttempt{attemptSpec: attemptSpec{
			adapter: tc.adapter, cloakProfile: tc.profile, forwarder: f,
			permit: sessions.Permit{Account: code.Account{ID: "acct-plan"}}, endpoint: ep, model: "m", publicModel: "m",
		}}
		cloaked, err := a.cloakRequest(req, codePayload{body: billingBody}, false, false)
		if err != nil {
			t.Fatalf("%s/%s cloakRequest: %v", tc.adapter, tc.path, err)
		}
		if bytes.Contains(cloaked.Body, []byte("x-anthropic-billing-header:")) {
			t.Fatalf("%s/%s failed to strip billing header: %s", tc.adapter, tc.path, cloaked.Body)
		}
		if tc.adapter == code.AdapterKimiCode && tc.path == "v1/chat/completions" {
			if cloaked.Headers.Get("X-Msh-Platform") != "kimi_code_cli" {
				t.Fatalf("kimi chat missing X-Msh-Platform: %v", cloaked.Headers)
			}
		}
		if tc.adapter == code.AdapterOpenCodeGo {
			session := cloaked.Headers.Get("X-Opencode-Session")
			if !strings.HasPrefix(session, "ses_") || len(session) != 30 || cloaked.Headers.Get("X-Session-Affinity") != session || cloaked.Headers.Get("B3") == "" {
				t.Fatalf("opencode missing valid session/trace headers: %v", cloaked.Headers)
			}
		}
	}

	glmLedger := &fakeCodeLedger{}
	glmForwarder := newTestForwarder(glmLedger, &fakeRuntime{}, now)
	glmVendor, _ := adapter.Lookup(code.AdapterZAICoding)
	glmEP, _ := glmVendor.Endpoint("v1/messages")
	glmAttempt := &codeAttempt{
		attemptSpec: attemptSpec{
			adapter: code.AdapterZAICoding, cloakProfile: cloak.ProfileZhipuGLM, forwarder: glmForwarder,
			permit:   sessions.Permit{Account: code.Account{ID: "acct-glm"}, Attempt: code.Attempt{ID: "att-glm"}},
			config:   routing.Configuration{Identity: config.Identity[string]{Kind: "plugin", AuthMode: "grant", ProfileID: plans.ZAIProfile}},
			endpoint: glmEP, model: "glm-5", publicModel: "glm-5",
		},
		observer: codeObserver(glmEP, 1),
	}
	glmCloaked, _ := glmAttempt.cloakRequest(req, codePayload{body: billingBody}, false, false)
	glmResp := &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": {"application/json"}},
		Body:       io.NopCloser(strings.NewReader(`{"success":false,"code":1302,"msg":"rate limit exceeded"}`)),
	}
	wGLM := httptest.NewRecorder()
	glmAttempt.deliverNativeResponse(t.Context(), wGLM, glmResp, "", glmCloaked.Uncloaker)
	if wGLM.Code != http.StatusTooManyRequests || !strings.Contains(wGLM.Body.String(), `"code":"1302"`) {
		t.Fatalf("Zhipu 200 unwrap = %d %s, want 429 with code 1302", wGLM.Code, wGLM.Body.String())
	}
	if len(glmLedger.cooldowns) != 1 || glmLedger.cooldowns[0].classification.Envelope != "glm_1302" {
		t.Fatalf("Zhipu unwrapped 429 did not record glm_1302 cooldown: %+v", glmLedger.cooldowns)
	}

	var qwenCalls atomic.Int32
	qwenServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		n := qwenCalls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		if n <= 2 {
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = io.WriteString(w, `{"error":{"code":"Throttling.AllocationQuota","message":"Allocated quota exceeded"}}`)
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, `{"id":"msg_ok","type":"message","stop_reason":"end_turn","usage":{"input_tokens":1,"output_tokens":1}}`)
	}))
	defer qwenServer.Close()

	qwenForwarder := newTestForwarder(&fakeCodeLedger{}, &fakeRuntime{}, now)
	qwenVendor, _ := adapter.Lookup(code.AdapterQwenTokenPlan)
	qwenEP, _ := qwenVendor.Endpoint("v1/messages")
	qwenAttempt := &codeAttempt{
		attemptSpec: attemptSpec{
			adapter: code.AdapterQwenTokenPlan, cloakProfile: cloak.ProfileQwenPlan, forwarder: qwenForwarder,
			permit:   sessions.Permit{Account: code.Account{ID: "acct-qwen"}, Attempt: code.Attempt{ID: "att-qwen"}},
			config:   routing.Configuration{Identity: config.Identity[string]{Kind: "plugin", AuthMode: "grant", ProfileID: plans.QwenTokenPlanProfile, Endpoint: qwenServer.URL}},
			auth:     code.Authorization{Headers: http.Header{"Authorization": {"Bearer qwen-tok"}}},
			endpoint: qwenEP, model: "qwen3-coder", publicModel: "qwen3-coder", upstreamHost: endpointHost(qwenServer.URL),
		},
		observer: codeObserver(qwenEP, 1),
	}
	qwenPayload := codePayload{body: []byte(`{"model":"qwen3-coder","messages":[{"role":"user","content":"hi"}]}`)}
	qwenCloaked, _ := qwenAttempt.cloakRequest(req, qwenPayload, false, false)
	qwenClient, pooled, err := qwenForwarder.codePooledClient(t.Context(), nil, qwenAttempt, fingerprintConfig(qwenAttempt.adapter, qwenAttempt.cloakProfile, nil, true))
	if err != nil {
		t.Fatalf("qwen codePooledClient: %v", err)
	}
	qwenResp, err := qwenForwarder.dispatchCodeHTTP(t.Context(), req, qwenClient, qwenAttempt, qwenPayload, qwenCloaked, false, pooled)
	if err != nil {
		t.Fatalf("qwen dispatch: %v", err)
	}
	_ = qwenResp.Body.Close()
	if qwenResp.StatusCode != http.StatusOK || qwenCalls.Load() != 3 {
		t.Fatalf("qwen RetryInPlace = status %d after %d calls, want 200 after 3 calls", qwenResp.StatusCode, qwenCalls.Load())
	}

	cfResp := &http.Response{
		StatusCode: http.StatusForbidden,
		Header:     http.Header{"Cf-Mitigated": {"challenge"}},
		Body:       io.NopCloser(strings.NewReader(`<html>Just a moment...</html>`)),
	}
	retry, _ := qwenForwarder.inspectUpstreamStatus(t.Context(), qwenAttempt, cfResp, 0)
	if retry {
		t.Fatal("Cloudflare 403 challenge must not retry in place")
	}
	_ = cfResp.Body.Close()
}

func gzipBytes(t *testing.T, plain []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	gw := gzip.NewWriter(&buf)
	if _, err := gw.Write(plain); err != nil {
		t.Fatalf("gzip write: %v", err)
	}
	if err := gw.Close(); err != nil {
		t.Fatalf("gzip close: %v", err)
	}
	return buf.Bytes()
}

func TestInspectUpstreamStatusCompressedBodiesAndUserAgentGuard(t *testing.T) {
	now := time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC)

	claudeForwarder := newTestForwarder(&fakeCodeLedger{}, &fakeRuntime{}, now)
	claudeVendor, _ := adapter.Lookup(code.AdapterClaude)
	claudeEP, _ := claudeVendor.Endpoint("v1/messages")
	claudeAttempt := &codeAttempt{
		attemptSpec: attemptSpec{
			adapter:      code.AdapterClaude,
			cloakProfile: cloak.ProfileClaudeCodeCLI,
			forwarder:    claudeForwarder,
			permit:       sessions.Permit{Account: code.Account{ID: "acct-claude-gz"}},
			config:       routing.Configuration{Identity: config.Identity[string]{Kind: "plugin", AuthMode: "grant", ProfileID: claude.ProfileID, Endpoint: "https://api.anthropic.com"}},
			endpoint:     claudeEP,
			model:        "claude-sonnet-4-6",
			publicModel:  "claude-sonnet-4-6",
		},
	}
	rawGzip400 := gzipBytes(t, []byte("{\"type\":\"error\",\"error\":{\"type\":\"invalid_request_error\",\"message\":\"Unexpected value(s) `prompt-caching-scope-2026-01-05` for the `anthropic-beta` header\"}}"))
	resp400 := &http.Response{
		StatusCode: http.StatusBadRequest,
		Header:     http.Header{"Content-Encoding": {"gzip"}, "Content-Type": {"application/json"}},
		Body:       io.NopCloser(bytes.NewReader(rawGzip400)),
	}
	_, _ = claudeForwarder.inspectUpstreamStatus(t.Context(), claudeAttempt, resp400, 0)
	preserved, err := io.ReadAll(resp400.Body)
	_ = resp400.Body.Close()
	if err != nil || !bytes.Equal(preserved, rawGzip400) {
		t.Fatalf("inspectUpstreamStatus mutated compressed resp.Body: err=%v len=%d want=%d", err, len(preserved), len(rawGzip400))
	}
	probe, err := claudeForwarder.cloakEngine().Cloak(cloak.RequestInput{
		Profile:     cloak.ProfileZhipuGLM,
		Headers:     http.Header{"Anthropic-Beta": {"prompt-caching-scope-2026-01-05,interleaved-thinking-2025-05-14"}},
		Body:        []byte(`{"model":"m"}`),
		UpstreamKey: claudeAttempt.upstreamKey(),
	})
	if err != nil {
		t.Fatalf("cloak after compressed beta refusal: %v", err)
	}
	if got := probe.Headers.Get("Anthropic-Beta"); got != "interleaved-thinking-2025-05-14" {
		t.Fatalf("BetaGuard failed to suppress beta learned from gzip-compressed 400 body: got %q", got)
	}

	var qwenCalls atomic.Int32
	gz429 := gzipBytes(t, []byte(`{"error":{"code":"Throttling.AllocationQuota","message":"Allocated quota exceeded"}}`))
	qwenServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if qwenCalls.Add(1) <= 2 {
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Content-Encoding", "gzip")
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write(gz429)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, `{"id":"msg_ok","type":"message"}`)
	}))
	defer qwenServer.Close()

	qwenForwarder := newTestForwarder(&fakeCodeLedger{}, &fakeRuntime{}, now)
	qwenVendor, _ := adapter.Lookup(code.AdapterQwenTokenPlan)
	qwenEP, _ := qwenVendor.Endpoint("v1/messages")
	qwenAttempt := &codeAttempt{
		attemptSpec: attemptSpec{
			adapter:      code.AdapterQwenTokenPlan,
			cloakProfile: cloak.ProfileQwenPlan,
			forwarder:    qwenForwarder,
			permit:       sessions.Permit{Account: code.Account{ID: "acct-qwen-gz"}, Attempt: code.Attempt{ID: "att-qwen-gz"}},
			config:       routing.Configuration{Identity: config.Identity[string]{Kind: "plugin", AuthMode: "grant", ProfileID: plans.QwenTokenPlanProfile, Endpoint: qwenServer.URL}},
			auth:         code.Authorization{Headers: http.Header{"Authorization": {"Bearer qwen-tok"}}},
			endpoint:     qwenEP,
			model:        "qwen3-coder",
			publicModel:  "qwen3-coder",
			upstreamHost: endpointHost(qwenServer.URL),
		},
		observer: codeObserver(qwenEP, 1),
	}
	payload := codePayload{body: []byte(`{"model":"qwen3-coder","messages":[{"role":"user","content":"hi"}]}`)}
	req := httptest.NewRequest(http.MethodPost, "http://olp.local/code/team/v1/messages", bytes.NewReader(payload.body))
	cloaked, err := qwenAttempt.cloakRequest(req, payload, false, false)
	if err != nil {
		t.Fatalf("qwen cloakRequest: %v", err)
	}
	qwenClient, pooled, err := qwenForwarder.codePooledClient(t.Context(), nil, qwenAttempt, fingerprintConfig(qwenAttempt.adapter, qwenAttempt.cloakProfile, nil, true))
	if err != nil {
		t.Fatalf("qwen codePooledClient: %v", err)
	}
	qwenResp, err := qwenForwarder.dispatchCodeHTTP(t.Context(), req, qwenClient, qwenAttempt, payload, cloaked, false, pooled)
	if err != nil {
		t.Fatalf("qwen compressed dispatch: %v", err)
	}
	_ = qwenResp.Body.Close()
	if qwenResp.StatusCode != http.StatusOK || qwenCalls.Load() != 3 {
		t.Fatalf("qwen compressed RetryInPlace = status %d after %d calls, want 200 after 3 calls", qwenResp.StatusCode, qwenCalls.Load())
	}

	for _, ua := range []string{"", "Go-http-client/1.1", "go-http-client/2.0"} {
		h := http.Header{"Content-Type": {"application/json"}}
		if ua != "" {
			h.Set("User-Agent", ua)
		}
		built, err := buildCodeHTTPRequest(t.Context(), req, qwenAttempt, payload, cloak.CloakedRequest{
			Headers: h,
			Body:    payload.body,
		}, false, true)
		if err != nil {
			t.Fatalf("buildCodeHTTPRequest(%q): %v", ua, err)
		}
		var wire bytes.Buffer
		if err := built.Write(&wire); err != nil {
			t.Fatalf("built.Write(%q): %v", ua, err)
		}
		if strings.Contains(strings.ToLower(wire.String()), "go-http-client") {
			t.Fatalf("buildCodeHTTPRequest(%q) leaked Go-http-client on wire:\n%s", ua, wire.String())
		}
	}
}

func brotliBytes(t *testing.T, plain []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	bw := brotli.NewWriter(&buf)
	if _, err := bw.Write(plain); err != nil {
		t.Fatalf("brotli write: %v", err)
	}
	if err := bw.Close(); err != nil {
		t.Fatalf("brotli close: %v", err)
	}
	return buf.Bytes()
}

func zstdBytes(t *testing.T, plain []byte) []byte {
	t.Helper()
	enc, err := zstd.NewWriter(nil)
	if err != nil {
		t.Fatalf("zstd writer: %v", err)
	}
	defer func() { _ = enc.Close() }()
	return enc.EncodeAll(plain, nil)
}

func TestNativeAcceptEncodingNegotiationAndCodexPromptCacheKeyTurnState(t *testing.T) {
	now := time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC)

	claudeVendor, _ := adapter.Lookup(code.AdapterClaude)
	claudeEP, _ := claudeVendor.Endpoint("v1/messages")
	makeClaudeAttempt := func() *codeAttempt {
		f := newTestForwarder(&fakeCodeLedger{}, &fakeRuntime{}, now)
		return &codeAttempt{
			attemptSpec: attemptSpec{
				adapter:      code.AdapterClaude,
				cloakProfile: cloak.ProfileClaudeCodeCLI,
				forwarder:    f,
				permit:       sessions.Permit{Account: code.Account{ID: "acct-ae"}, Attempt: code.Attempt{ID: "att-ae"}},
				config:       routing.Configuration{Identity: config.Identity[string]{Kind: "plugin", AuthMode: "grant", ProfileID: claude.ProfileID}},
				endpoint:     claudeEP,
				model:        "claude-sonnet-4-6",
				publicModel:  "claude-sonnet-4-6",
			},
			observer: codeObserver(claudeEP, 1),
		}
	}

	plainUnary := []byte(`{"id":"msg_br","type":"message","role":"assistant","model":"claude-sonnet-4-6","content":[{"type":"text","text":"hello brotli"}],"stop_reason":"end_turn","usage":{"input_tokens":5,"output_tokens":3}}`)
	brUnary := brotliBytes(t, plainUnary)

	for _, ae := range []string{"identity", "", "gzip", "gzip, br;q=0"} {
		a := makeClaudeAttempt()
		resp := &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": {"application/json"}, "Content-Encoding": {"br"}, "Content-Length": {"1234"}},
			Body:       io.NopCloser(bytes.NewReader(brUnary)),
		}
		a.response(t.Context(), resp.StatusCode, resp.Header)
		w := httptest.NewRecorder()
		a.deliverNativeResponse(t.Context(), w, resp, ae, nil)
		if w.Code != http.StatusOK {
			t.Fatalf("Accept-Encoding=%q status=%d", ae, w.Code)
		}
		if w.Header().Get("Content-Encoding") != "" {
			t.Fatalf("Accept-Encoding=%q leaked Content-Encoding=%q", ae, w.Header().Get("Content-Encoding"))
		}
		if w.Header().Get("Content-Length") == "1234" {
			t.Fatalf("Accept-Encoding=%q leaked stale Content-Length", ae)
		}
		if !bytes.Equal(w.Body.Bytes(), plainUnary) {
			t.Fatalf("Accept-Encoding=%q body=%q, want %q", ae, w.Body.String(), string(plainUnary))
		}
		if !a.end.terminal {
			t.Fatalf("Accept-Encoding=%q did not observe unary response", ae)
		}
	}

	plainSSE := []byte("event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_z\",\"model\":\"claude-sonnet-4-6\",\"usage\":{\"input_tokens\":4,\"output_tokens\":0}}}\n\nevent: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":2}}\n\nevent: message_stop\ndata: {\"type\":\"message_stop\"}\n\n")
	zstdSSE := zstdBytes(t, plainSSE)
	aSSE := makeClaudeAttempt()
	respSSE := &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": {"text/event-stream"}, "Content-Encoding": {"zstd"}},
		Body:       io.NopCloser(bytes.NewReader(zstdSSE)),
	}
	aSSE.response(t.Context(), respSSE.StatusCode, respSSE.Header)
	wSSE := httptest.NewRecorder()
	aSSE.deliverNativeResponse(t.Context(), wSSE, respSSE, "identity", nil)
	if wSSE.Header().Get("Content-Encoding") != "" {
		t.Fatalf("SSE identity leaked Content-Encoding=%q", wSSE.Header().Get("Content-Encoding"))
	}
	if !bytes.Equal(wSSE.Body.Bytes(), plainSSE) {
		t.Fatalf("SSE zstd decoded body=%q, want %q", wSSE.Body.String(), string(plainSSE))
	}
	if !aSSE.end.terminal {
		t.Fatal("SSE zstd decoded stream did not observe terminal event")
	}

	aPass := makeClaudeAttempt()
	respPass := &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": {"application/json"}, "Content-Encoding": {"br"}},
		Body:       io.NopCloser(bytes.NewReader(brUnary)),
	}
	aPass.response(t.Context(), respPass.StatusCode, respPass.Header)
	wPass := httptest.NewRecorder()
	aPass.deliverNativeResponse(t.Context(), wPass, respPass, "gzip, br", nil)
	if wPass.Header().Get("Content-Encoding") != "br" || !bytes.Equal(wPass.Body.Bytes(), brUnary) {
		t.Fatalf("Accept-Encoding=gzip,br did not preserve raw br body: encoding=%q len=%d", wPass.Header().Get("Content-Encoding"), wPass.Body.Len())
	}

	var sawTurnStates []string
	codexServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sawTurnStates = append(sawTurnStates, r.Header.Get("X-Codex-Turn-State"))
		w.Header().Set("Content-Type", "application/json")
		if len(sawTurnStates) == 1 {
			w.Header().Set("X-Codex-Turn-State", "ts-prompt-cache-key-1")
		}
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, `{"id":"resp_1","status":"completed"}`)
	}))
	defer codexServer.Close()

	fCodex := newTestForwarder(&fakeCodeLedger{}, &fakeRuntime{}, now)
	codexVendor, _ := adapter.Lookup(code.AdapterCodex)
	codexEP, _ := codexVendor.Endpoint("responses")
	codexAttempt := &codeAttempt{
		attemptSpec: attemptSpec{
			adapter:        code.AdapterCodex,
			cloakProfile:   cloak.ProfileCodexCLI,
			forwarder:      fCodex,
			permit:         sessions.Permit{Account: code.Account{ID: "acct-pck"}, Attempt: code.Attempt{ID: "att-pck"}},
			config:         routing.Configuration{Identity: config.Identity[string]{Kind: "plugin", AuthMode: "grant", ProfileID: codex.ProfileID, Endpoint: codexServer.URL}},
			auth:           code.Authorization{Headers: http.Header{"Authorization": {"Bearer tok"}}},
			endpoint:       codexEP,
			model:          "gpt-5.4",
			publicModel:    "gpt-5.4",
			conversationID: "thread-T",
			upstreamHost:   endpointHost(codexServer.URL),
		},
		observer: codeObserver(codexEP, 1),
	}
	codexBody := []byte(`{"model":"gpt-5.4","prompt_cache_key":"cache-key-K","input":"hello"}`)
	codexReq := httptest.NewRequest(http.MethodPost, "http://olp.local/code/team/responses", bytes.NewReader(codexBody))
	codexPayload := codePayload{body: codexBody}
	codexClient, pooled, err := fCodex.codePooledClient(t.Context(), nil, codexAttempt, fingerprintConfig(codexAttempt.adapter, codexAttempt.cloakProfile, nil, true))
	if err != nil {
		t.Fatalf("codex codePooledClient: %v", err)
	}
	for turn := 1; turn <= 2; turn++ {
		cloaked, cloakErr := codexAttempt.cloakRequest(codexReq, codexPayload, false, false)
		if cloakErr != nil {
			t.Fatalf("turn %d cloakRequest: %v", turn, cloakErr)
		}
		if cloaked.SessionID != "cache-key-K" {
			t.Fatalf("turn %d CloakedRequest.SessionID = %q, want cache-key-K", turn, cloaked.SessionID)
		}
		resp, dispErr := fCodex.dispatchCodeHTTP(t.Context(), codexReq, codexClient, codexAttempt, codexPayload, cloaked, false, pooled)
		if dispErr != nil {
			t.Fatalf("turn %d dispatchCodeHTTP: %v", turn, dispErr)
		}
		_ = resp.Body.Close()
	}
	if len(sawTurnStates) != 2 || sawTurnStates[0] != "" || sawTurnStates[1] != "ts-prompt-cache-key-1" {
		t.Fatalf("prompt_cache_key TurnState capture/replay mismatch: %v", sawTurnStates)
	}
}

func TestInspectUpstreamStatusStalledBodyAndCompressedInitialRecovery(t *testing.T) {
	now := time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC)

	releaseServer := make(chan struct{})
	stalledServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = io.WriteString(w, `{"error":`)
		if flusher, ok := w.(http.Flusher); ok {
			flusher.Flush()
		}
		select {
		case <-releaseServer:
		case <-r.Context().Done():
		}
	}))
	defer func() {
		close(releaseServer)
		stalledServer.Close()
	}()

	fStall := newTestForwarder(&fakeCodeLedger{}, &fakeRuntime{}, now)
	codexVendor, _ := adapter.Lookup(code.AdapterCodex)
	codexEP, _ := codexVendor.Endpoint("responses")
	stallAttempt := &codeAttempt{
		attemptSpec: attemptSpec{
			adapter:      code.AdapterCodex,
			cloakProfile: cloak.ProfileCodexCLI,
			forwarder:    fStall,
			permit:       sessions.Permit{Account: code.Account{ID: "acct-stall"}, Attempt: code.Attempt{ID: "att-stall"}},
			config:       routing.Configuration{Identity: config.Identity[string]{Kind: "plugin", AuthMode: "grant", ProfileID: codex.ProfileID, Endpoint: stalledServer.URL}},
			auth:         code.Authorization{Headers: http.Header{"Authorization": {"Bearer tok"}}},
			endpoint:     codexEP,
			model:        "gpt-5.4",
			publicModel:  "gpt-5.4",
			upstreamHost: endpointHost(stalledServer.URL),
		},
		observer: codeObserver(codexEP, 1),
	}
	body := []byte(`{"model":"gpt-5.4","input":"hello"}`)
	req := httptest.NewRequest(http.MethodPost, "http://olp.local/code/team/responses", bytes.NewReader(body))
	payload := codePayload{body: body}
	cloaked, err := stallAttempt.cloakRequest(req, payload, false, false)
	if err != nil {
		t.Fatalf("stall cloakRequest: %v", err)
	}
	client, pooled, err := fStall.codePooledClient(t.Context(), nil, stallAttempt, fingerprintConfig(stallAttempt.adapter, stallAttempt.cloakProfile, nil, true))
	if err != nil {
		t.Fatalf("stall codePooledClient: %v", err)
	}
	start := time.Now()
	resp, err := fStall.dispatchCodeHTTP(t.Context(), req, client, stallAttempt, payload, cloaked, false, pooled)
	elapsed := time.Since(start)
	if err != nil {
		t.Fatalf("dispatchCodeHTTP stalled 429: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("stalled status = %d, want 429", resp.StatusCode)
	}
	if elapsed >= 2*time.Second {
		t.Fatalf("dispatchCodeHTTP blocked on stalled 429 body for %v", elapsed)
	}

	recLedger := &fakeCodeLedger{}
	recAttempt := codexAttempt(t, recLedger, now)
	recAttempt.permit.InitialRecovery = true
	recAttempt.end.dispatched = true
	rawGzip := gzipBytes(t, []byte(`{"error":{"type":"usage_limit_reached","resets_in_seconds":600}}`))
	recResp := &http.Response{
		StatusCode: http.StatusTooManyRequests,
		Header:     http.Header{"Content-Type": {"application/json"}, "Content-Encoding": {"gzip"}},
		Body:       io.NopCloser(bytes.NewReader(rawGzip)),
	}
	recAttempt.response(t.Context(), recResp.StatusCode, recResp.Header)
	next, err := recAttempt.recover(t.Context(), recResp, code.Route{InitialRecoveryAttempts: 1}, nil, false)
	if err != nil {
		t.Fatalf("recover compressed 429: %v", err)
	}
	if next == nil || next.Envelope != "codex_usage_limit_reached" {
		t.Fatalf("compressed 429 recovery = %+v, want codex_usage_limit_reached", next)
	}
	if len(recLedger.cooldowns) != 1 || recLedger.cooldowns[0].classification.Envelope != "codex_usage_limit_reached" {
		t.Fatalf("compressed 429 cooldowns = %+v, want 1 codex_usage_limit_reached", recLedger.cooldowns)
	}
	preserved, err := io.ReadAll(recResp.Body)
	_ = recResp.Body.Close()
	if err != nil || !bytes.Equal(preserved, rawGzip) {
		t.Fatalf("recover mutated compressed response body: err=%v len=%d want=%d", err, len(preserved), len(rawGzip))
	}
}

func TestTranslatedPlanMessagesHeadersAndRateLimitEnvelope(t *testing.T) {
	vendor, _ := adapter.Lookup(code.AdapterZAICoding)
	endpoint, _ := vendor.Endpoint("v1/messages")
	address, _ := vendor.Address(plans.ZAIProfile)
	attempt := &codeAttempt{attemptSpec: attemptSpec{
		adapter: code.AdapterZAICoding, cloakProfile: cloak.ProfileZhipuGLM, forwarder: newTestForwarder(&fakeCodeLedger{}, &fakeRuntime{}, time.Now()),
		permit:   sessions.Permit{Account: code.Account{ID: "acct-glm"}, Attempt: code.Attempt{ID: "att-glm"}},
		config:   routing.Configuration{Identity: config.Identity[string]{Kind: "plugin", AuthMode: "grant", ProfileID: plans.ZAIProfile, Endpoint: address}},
		endpoint: endpoint, model: "glm-5", publicModel: "glm-5",
	}, observer: codeObserver(endpoint, 1)}
	body := []byte(`{"model":"glm-5","stream":true,"input":"hello"}`)
	r := httptest.NewRequest(http.MethodPost, "http://olp.local/code/team/responses", bytes.NewReader(body))
	r.Header.Set("Anthropic-Beta", "client-beta")
	payload, err := buildCodePayload(attempt, r, codeIngress{protocol: code.ProtocolResponses}, body, body)
	if err != nil {
		t.Fatal(err)
	}
	cloaked, err := attempt.cloakRequest(r, payload, false, false)
	if err != nil {
		t.Fatal(err)
	}
	request, err := buildCodeHTTPRequest(t.Context(), r, attempt, payload, cloaked, true, false)
	if err != nil {
		t.Fatal(err)
	}
	if request.Header.Get("Anthropic-Version") != anthropicMessagesVersion || request.Header.Get("Anthropic-Beta") != "" {
		t.Fatalf("translated plan headers = %v", request.Header)
	}
	reply := &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"success":false,"code":1302,"msg":"rate limit exceeded"}`))}
	w := httptest.NewRecorder()
	deliverCodeResponse(t.Context(), w, r, attempt, reply, code.Request{Operation: code.Operation{Model: "glm-5"}}, codeIngress{protocol: code.ProtocolResponses}, payload, cloaked.Uncloaker)
	if w.Code != http.StatusTooManyRequests {
		t.Fatalf("streamed rate-limit envelope = %d %s, want 429", w.Code, w.Body)
	}
}

func TestCodexPassthroughHygieneChromeFingerprintAndWebSocketMetadataModel(t *testing.T) {
	now := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	f := newTestForwarder(&fakeCodeLedger{}, &fakeRuntime{}, now)
	vendor, _ := adapter.Lookup(code.AdapterCodex)
	endpoint, _ := vendor.Endpoint("responses")

	if got := fingerprintConfig(code.AdapterCodex, cloak.ProfileNone, nil, true).Profile; got != egress.ProfileChromeAuto {
		t.Fatalf("Codex passthrough fingerprint = %q, want %q", got, egress.ProfileChromeAuto)
	}
	if got := fingerprintConfig(code.AdapterCodex, cloak.ProfileCodexCLI, nil, true).Profile; got != egress.ProfileChromeAuto {
		t.Fatalf("Codex cloaked fingerprint = %q, want %q", got, egress.ProfileChromeAuto)
	}

	f.cloak.CaptureTurnState("acct-A", "01a2865e-80b0-7440-8d03-ce8f77b1c532", http.Header{"X-Codex-Turn-State": {"ts-A"}})

	attemptB := &codeAttempt{
		attemptSpec: attemptSpec{
			adapter:        code.AdapterCodex,
			cloakProfile:   cloak.ProfileNone,
			forwarder:      f,
			permit:         sessions.Permit{Account: code.Account{ID: "acct-B"}, Attempt: code.Attempt{ID: "att-B"}},
			config:         routing.Configuration{Identity: config.Identity[string]{Kind: "plugin", AuthMode: "grant", ProfileID: codex.ProfileID, Endpoint: "http://127.0.0.1"}},
			auth:           code.Authorization{Headers: http.Header{"Authorization": {"Bearer tok-B"}, "Chatgpt-Account-Id": {"acct-B"}}},
			endpoint:       endpoint,
			model:          "gpt-5.4",
			publicModel:    "gpt-5.4",
			conversationID: "01a2865e-80b0-7440-8d03-ce8f77b1c532",
		},
		observer: codeObserver(endpoint, 1),
	}
	req := httptest.NewRequest(http.MethodPost, "http://olp.local/code/team/responses", strings.NewReader(`{"model":"gpt-5.4","input":"hi"}`))
	req.Header.Set("User-Agent", "codex_exec/0.178.0 (Ubuntu 26.4.0; x86_64)")
	req.Header.Set("Originator", "codex_exec")
	req.Header.Set("X-Codex-Turn-State", "ts-A")
	req.Header.Set("Anthropic-Beta", "leaked")
	req.Header.Set("Origin", "https://proxy.example")
	req.Header.Set("Cf-Ray", "cf-123")
	req.Header.Set("Accept-Encoding", "zstd,gzip")

	cloakedB, err := attemptB.cloakRequest(req, codePayload{body: []byte(`{"model":"gpt-5.4","input":"hi"}`)}, false, false)
	if err != nil {
		t.Fatalf("passthrough cloakRequest: %v", err)
	}
	if cloakedB.Headers.Get("X-Codex-Turn-State") != "" || cloakedB.Headers.Get("Anthropic-Beta") != "" || cloakedB.Headers.Get("Origin") != "" || cloakedB.Headers.Get("Cf-Ray") != "" {
		t.Fatalf("passthrough leaked forbidden headers: %v", cloakedB.Headers)
	}
	if cloakedB.Headers.Get("User-Agent") != "codex_exec/0.178.0 (Ubuntu 26.4.0; x86_64)" || cloakedB.Headers.Get("Authorization") != "Bearer tok-B" {
		t.Fatalf("passthrough altered genuine UA or auth: %v", cloakedB.Headers)
	}
	wireReq, err := buildCodeHTTPRequest(t.Context(), req, attemptB, codePayload{body: []byte(`{"model":"gpt-5.4","input":"hi"}`)}, cloakedB, true, true)
	if err != nil {
		t.Fatalf("buildCodeHTTPRequest: %v", err)
	}
	if wireReq.Header.Get("Accept-Encoding") != "zstd,gzip" {
		t.Fatalf("Codex Accept-Encoding = %q, want zstd,gzip", wireReq.Header.Get("Accept-Encoding"))
	}

	wsModel, err := codexWebSocketModel(http.Header{
		"X-Olp-Code-Model":      {"gpt-5.4"},
		"X-Codex-Turn-Metadata": {`{"model":"gpt-5.4-mini","turn_id":"t1"}`},
	})
	if err != nil || wsModel != "gpt-5.4-mini" {
		t.Fatalf("codexWebSocketModel(metadata override) = (%q, %v), want (gpt-5.4-mini, nil)", wsModel, err)
	}
	wsFallback, err := codexWebSocketModel(http.Header{"X-Olp-Code-Model": {"gpt-5.4"}})
	if err != nil || wsFallback != "gpt-5.4" {
		t.Fatalf("codexWebSocketModel(header fallback) = (%q, %v), want (gpt-5.4, nil)", wsFallback, err)
	}
	if _, err := codexWebSocketModel(http.Header{"X-Olp-Code-Model": {""}}); err == nil {
		t.Fatal("codexWebSocketModel should reject empty X-OLP-Code-Model")
	}

	nativeHeaders := http.Header{"User-Agent": {"codex-tui/0.179.0 (Mac OS 26.5.2; arm64)"}}
	nonCodexHeaders := http.Header{"User-Agent": {"openai-python/1.50.0"}}
	if got := resolveCloakProfile(code.AdapterCodex, code.Route{}, false, nativeHeaders); got != cloak.ProfileNone {
		t.Fatalf("native Codex without opt-in got profile %q, want none", got)
	}
	if got := resolveCloakProfile(code.AdapterCodex, code.Route{}, false, nonCodexHeaders); got != cloak.ProfileCodexCLI {
		t.Fatalf("non-Codex client hitting Codex got profile %q, want %q", got, cloak.ProfileCodexCLI)
	}
	if got := resolveCloakProfile(code.AdapterCodex, code.Route{CodexCLIIdentity: true}, false, nativeHeaders); got != cloak.ProfileCodexCLI {
		t.Fatalf("native Codex with opt-in got profile %q, want %q", got, cloak.ProfileCodexCLI)
	}

	shared := "01a2865e-80b0-7440-8d03-pass11111111"
	gzipBody := gzipBytes(t, []byte(`{"model":"gpt-5.4","prompt_cache_key":"`+shared+`","input":"hi"}`))
	passReq := httptest.NewRequest(http.MethodPost, "http://olp.local/code/team/responses", bytes.NewReader(gzipBody))
	passReq.Header.Set("User-Agent", "codex_exec/0.178.0 (Ubuntu 26.4.0; x86_64)")
	passReq.Header.Set("Originator", "codex_exec")
	passReq.Header.Set("Session-Id", shared)
	passReq.Header.Set("Thread-Id", shared)
	passReq.Header.Set("Content-Encoding", "gzip")
	attemptA := *attemptB
	attemptA.permit.Account.ID = "acct-pass-A"
	attemptA.conversationID = shared
	passA, err := attemptA.cloakRequest(passReq, codePayload{body: gzipBody, rawBody: true}, false, false)
	if err != nil || passA.SessionID != shared || !bytes.Equal(passA.Body, gzipBody) {
		t.Fatalf("first passthrough account mutated: sid=%q err=%v", passA.SessionID, err)
	}
	attemptC := *attemptB
	attemptC.permit.Account.ID = "acct-pass-C"
	attemptC.conversationID = shared
	passC, err := attemptC.cloakRequest(passReq, codePayload{body: gzipBody, rawBody: true}, false, false)
	if err != nil {
		t.Fatalf("colliding passthrough cloakRequest: %v", err)
	}
	if passC.SessionID == shared || passC.Headers.Get("Content-Encoding") != "" {
		t.Fatalf("colliding passthrough did not isolate or clear Content-Encoding: sid=%q enc=%q", passC.SessionID, passC.Headers.Get("Content-Encoding"))
	}
	if !bytes.Contains(passC.Body, []byte(`"prompt_cache_key":"`+passC.SessionID+`"`)) {
		t.Fatalf("colliding passthrough body kept shared prompt_cache_key: %s", passC.Body)
	}

	for _, msg := range []string{
		`{"error":{"message":"invalid model: zstd-test"}}`,
		`{"error":{"message":"invalid encoding for input image"}}`,
	} {
		plain400 := &http.Response{StatusCode: http.StatusBadRequest, Body: io.NopCloser(strings.NewReader(msg))}
		if f.isZstdEncodingRefusal(t.Context(), plain400) {
			t.Fatalf("ordinary 400 %s must not be treated as zstd refusal", msg)
		}
		_ = plain400.Body.Close()
	}
	zstd400 := &http.Response{StatusCode: http.StatusBadRequest, Body: io.NopCloser(strings.NewReader(`{"error":{"message":"unsupported content-encoding: zstd"}}`))}
	if !f.isZstdEncodingRefusal(t.Context(), zstd400) {
		t.Fatal("zstd encoding 400 must be detected")
	}
	_ = zstd400.Body.Close()
}
