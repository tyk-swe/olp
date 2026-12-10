package cloak

import (
	"bytes"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/klauspost/compress/zstd"
	"github.com/tyk-swe/olp/internal/code"
)

func TestCodexCloakHeadersZstdTurnStateAndBodyShaping(t *testing.T) {
	t.Parallel()

	engine := NewEngine(nil)
	engine.turnStates.Capture("acct-A", "sess-1", http.Header{"X-Codex-Turn-State": {"turn-state-A"}})

	longCallID := strings.Repeat("x", 90)
	body := []byte(`{
		"model":"gpt-6.2-codex",
		"max_output_tokens":2048,
		"temperature":0.7,
		"service_tier":"fast",
		"instructions":"Keep it terse.",
		"input":[{"type":"function_call","call_id":"` + longCallID + `","name":"read","arguments":"{}"}]
	}`)

	resA, err := engine.Cloak(RequestInput{
		Profile:      ProfileCodexCLI,
		Method:       http.MethodPost,
		Path:         "responses",
		Headers:      http.Header{"User-Agent": {"curl/8.5"}, "Anthropic-Beta": {"oauth-2025-04-20"}},
		Body:         body,
		AccountID:    "acct-A",
		SessionID:    "sess-1",
		IsTranslated: true,
		Stream:       true,
		CompressZstd: true,
	})
	if err != nil {
		t.Fatalf("Cloak(Codex) error: %v", err)
	}
	if resA.Headers.Get("User-Agent") != code.CodexTUIUserAgent || resA.Headers.Get("Originator") != code.CodexTUIOriginator {
		t.Fatalf("unexpected codex identity headers: %v", resA.Headers)
	}
	if resA.Headers.Get("Anthropic-Beta") != "" {
		t.Fatalf("Anthropic-Beta leaked to codex")
	}
	if resA.Headers.Get("X-Codex-Turn-State") != "turn-state-A" {
		t.Fatalf("expected turn-state-A, got %q", resA.Headers.Get("X-Codex-Turn-State"))
	}
	if resA.Headers.Get("X-Codex-Routing-Hint") != "model=gpt-6.2-codex;tier=priority" {
		t.Fatalf("unexpected routing hint: %q", resA.Headers.Get("X-Codex-Routing-Hint"))
	}
	if resA.Headers.Get("Session-Id") != "sess-1" || resA.Headers.Get("Thread-Id") != "sess-1" || resA.SessionID != "sess-1" {
		t.Fatalf("missing session/thread headers or SessionID: headers=%v sessionID=%q", resA.Headers, resA.SessionID)
	}

	overrideBody := []byte(`{"model":"gpt-5.4","prompt_cache_key":"cache-key-42","input":"hi"}`)
	resOverride, err := engine.Cloak(RequestInput{
		Profile:        ProfileCodexCLI,
		Method:         http.MethodPost,
		Path:           "responses",
		Body:           overrideBody,
		AccountID:      "acct-A",
		ConversationID: "conv-different",
	})
	if err != nil {
		t.Fatalf("Cloak(Codex prompt_cache_key) error: %v", err)
	}
	if resOverride.SessionID != "cache-key-42" || resOverride.Headers.Get("Session-Id") != "cache-key-42" {
		t.Fatalf("expected resolved SessionID from prompt_cache_key, got SessionID=%q header=%q", resOverride.SessionID, resOverride.Headers.Get("Session-Id"))
	}

	plain := resA.Body
	if resA.ContentEncoded == "zstd" {
		dec, err := zstd.NewReader(nil)
		if err != nil {
			t.Fatalf("zstd reader: %v", err)
		}
		defer dec.Close()
		plain, err = dec.DecodeAll(resA.Body, nil)
		if err != nil {
			t.Fatalf("zstd decode: %v", err)
		}
	}
	var shaped map[string]any
	if err := json.Unmarshal(plain, &shaped); err != nil {
		t.Fatalf("unmarshal shaped codex body: %v", err)
	}
	if _, ok := shaped["temperature"]; ok {
		t.Fatalf("temperature should be stripped")
	}
	if _, ok := shaped["instructions"]; ok {
		t.Fatalf("GPT-6.2+ instructions must be moved into developer input message")
	}
	if shaped["service_tier"] != "priority" || shaped["store"] != false || shaped["stream"] != true {
		t.Fatalf("unexpected shaped fields: %+v", shaped)
	}
	items, ok := shaped["input"].([]any)
	if !ok || len(items) < 2 {
		t.Fatalf("unexpected input array: %#v", shaped["input"])
	}
	first, ok := items[0].(map[string]any)
	if !ok || first["role"] != "developer" {
		t.Fatalf("first input item should be developer instructions, got %+v", items[0])
	}
	call, ok := items[1].(map[string]any)
	if !ok {
		t.Fatalf("unexpected call item: %#v", items[1])
	}
	callID, ok := call["call_id"].(string)
	if !ok || len(callID) != 64 {
		t.Fatalf("long call_id was not bounded to 64 hex chars: %q", callID)
	}

	resB, err := engine.Cloak(RequestInput{
		Profile:     ProfileCodexCLI,
		Method:      http.MethodPost,
		Path:        "responses",
		Headers:     http.Header{"X-Codex-Turn-State": {"turn-state-A"}},
		Body:        body,
		AccountID:   "acct-B",
		SessionID:   "sess-1",
		IsWebSocket: true,
	})
	if err != nil {
		t.Fatalf("Cloak(acct-B) error: %v", err)
	}
	if resB.Headers.Get("X-Codex-Turn-State") != "" {
		t.Fatalf("turn-state from acct-A leaked to acct-B: %q", resB.Headers.Get("X-Codex-Turn-State"))
	}
	if resB.Headers.Get("Openai-Beta") != codexWebSocketBeta {
		t.Fatalf("expected WS beta %q, got %q", codexWebSocketBeta, resB.Headers.Get("Openai-Beta"))
	}
}

func TestAntigravityEnvelopeKeyOrderingAndSemanticRewording(t *testing.T) {
	t.Parallel()

	raw := []byte(`{
		"model":"gemini-3-pro",
		"project":"proj-123",
		"request":{
			"generationConfig":{"thinkingConfig":{"thinkingLevel":"HIGH","includeThoughts":true},"maxOutputTokens":4096},
			"systemInstruction":{"parts":[{"text":"x-anthropic-billing-header: cc_version=2.1.321.aaa;\nYou are OpenCode, built on Anthropic's Claude Agent SDK."}]},
			"contents":[{"role":"user","parts":[{"text":"You are Codex, an agent based on GPT-5. Help me."}]}]
		}
	}`)

	res, err := NewEngine(nil).Cloak(RequestInput{
		Profile:   ProfileAntigravity,
		Method:    http.MethodPost,
		Path:      "v1internal:streamGenerateContent",
		Body:      raw,
		AccountID: "ag-1",
		SessionID: "sess-ag",
		Now:       time.Date(2026, 11, 29, 0, 0, 0, 0, time.UTC),
	})
	if err != nil {
		t.Fatalf("Cloak(Antigravity) error: %v", err)
	}
	if res.Headers.Get("User-Agent") != antigravityUserAgent || res.Headers.Get("X-Goog-Api-Client") != antigravityAPIClientHeader {
		t.Fatalf("unexpected antigravity headers: %v", res.Headers)
	}

	text := string(res.Body)
	if strings.Contains(text, "\u200b") || strings.Contains(text, "\u2060") {
		t.Fatalf("zero-width characters must not be used in rewording")
	}
	if strings.Contains(strings.ToLower(text), "x-anthropic-billing-header") ||
		strings.Contains(strings.ToLower(text), "you are opencode") ||
		strings.Contains(strings.ToLower(text), "claude agent sdk") ||
		strings.Contains(strings.ToLower(text), "you are codex, an agent based on gpt-5") {
		t.Fatalf("rejected antigravity prompt markers survived: %s", text)
	}

	idxProject := strings.Index(text, `"project":`)
	idxReqID := strings.Index(text, `"requestId":`)
	idxReq := strings.Index(text, `"request":`)
	idxModel := strings.Index(text, `"model":`)
	idxUA := strings.Index(text, `"userAgent":`)
	idxType := strings.Index(text, `"requestType":`)
	if !(idxProject < idxReqID && idxReqID < idxReq && idxReq < idxModel && idxModel < idxUA && idxUA < idxType) {
		t.Fatalf("envelope proto-JSON key ordering broken: %s", text)
	}
	if !strings.Contains(text, `"requestId":"agent/`) || !strings.Contains(text, `"cascade_id":`) {
		t.Fatalf("missing agent envelope fields: %s", text)
	}
}

func TestOpenCodeKimiZhipuAndBetaSuppression(t *testing.T) {
	t.Parallel()

	engine := NewEngine(nil)
	now := time.Date(2026, 11, 29, 3, 0, 0, 0, time.UTC)

	ocRes, err := engine.Cloak(RequestInput{
		Profile:    ProfileOpenCodeCLI,
		Path:       "v1/chat/completions",
		Headers:    http.Header{"x-opencode-request": {"old"}, "Originator": {"codex-tui"}},
		Body:       []byte(`{"model":"minimax","system":"x-anthropic-billing-header: cc_version=2.1.321.aaa; cch=12345;","messages":[]}`),
		WorkingDir: "/repo/app",
		Now:        now,
	})
	if err != nil {
		t.Fatalf("Cloak(OpenCode) error: %v", err)
	}
	if ocRes.Headers.Get("User-Agent") != OpenCodeUserAgent || ocRes.Headers.Get("X-Opencode-Request") != "" {
		t.Fatalf("unexpected opencode headers: %v", ocRes.Headers)
	}
	sid := ocRes.Headers.Get("X-Opencode-Session")
	if !isValidOpenCodeSessionID(sid) || ocRes.Headers.Get("X-Session-Affinity") != sid {
		t.Fatalf("invalid OpenCode session ID: %q", sid)
	}
	if !strings.HasPrefix(ocRes.Headers.Get("Traceparent"), "00-") || ocRes.Headers.Get("B3") == "" {
		t.Fatalf("missing OpenCode trace headers: %v", ocRes.Headers)
	}
	if bytes.Contains(ocRes.Body, []byte("x-anthropic-billing-header")) {
		t.Fatalf("billing header leaked to OpenCode")
	}

	kimiChat, err := engine.Cloak(RequestInput{
		Profile:   ProfileKimiCode,
		Path:      "v1/chat/completions",
		AccountID: "kimi-1",
		Body:      []byte(`{"model":"kimi-k2","messages":[]}`),
	})
	if err != nil {
		t.Fatalf("Cloak(Kimi chat) error: %v", err)
	}
	for _, hdr := range []string{"X-Msh-Platform", "X-Msh-Version", "X-Msh-Device-Name", "X-Msh-Device-Model", "X-Msh-Device-Id", "X-Msh-Os-Version"} {
		if kimiChat.Headers.Get(hdr) == "" {
			t.Fatalf("missing Kimi header %s", hdr)
		}
	}

	glmRes, err := engine.Cloak(RequestInput{
		Profile: ProfileZhipuGLM,
		Path:    "v1/responses",
		Body:    []byte(`{"model":"glm-5"}`),
	})
	if err != nil || glmRes.Uncloaker == nil {
		t.Fatalf("Cloak(GLM) err=%v uncloaker=%v", err, glmRes.Uncloaker)
	}
	status, unwrapped, err := glmRes.Uncloaker.UncloakUnary(http.StatusOK, []byte(`{"code":1000,"msg":"身份验证失败。","success":false}`))
	if err != nil || status != http.StatusUnauthorized || !bytes.Contains(unwrapped, []byte(`"code":"1000"`)) {
		t.Fatalf("Zhipu 1000 unwrap failed: status=%d body=%s err=%v", status, unwrapped, err)
	}
	status429, _, ok429 := unwrapZhipuEnvelope(http.StatusOK, []byte(`{"code":1113,"msg":"quota","success":false}`))
	if !ok429 || status429 != http.StatusTooManyRequests {
		t.Fatalf("Zhipu 1113 unwrap failed: ok=%v status=%d", ok429, status429)
	}

	fresh := engine.betaGuard.RecordRefusal("copilot-1", http.StatusBadRequest, []byte(`unsupported beta header(s): tool-search-tool-2025-10-19, redact-thinking-2026-02-12`))
	if len(fresh) != 2 {
		t.Fatalf("expected 2 refused betas, got %v", fresh)
	}
	filtered := engine.betaGuard.Filter("copilot-1", []string{"interleaved-thinking-2025-05-14", "tool-search-tool-2025-10-19"})
	if len(filtered) != 1 || filtered[0] != "interleaved-thinking-2025-05-14" {
		t.Fatalf("unexpected filtered betas: %v", filtered)
	}
}

func TestPlanProfilesSuppressGoDefaultUserAgent(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name    string
		profile Profile
		path    string
		headers http.Header
		wantUA  string
	}{
		{name: "kimi messages absent UA", profile: ProfileKimiCode, path: "v1/messages", wantUA: ""},
		{name: "kimi messages Go-http-client UA", profile: ProfileKimiCode, path: "v1/messages", headers: http.Header{"User-Agent": {"Go-http-client/1.1"}}, wantUA: ""},
		{name: "kimi messages preserves client UA", profile: ProfileKimiCode, path: "v1/messages", headers: http.Header{"User-Agent": {"claude-cli/2.1.321 (external, cli)"}}, wantUA: "claude-cli/2.1.321 (external, cli)"},
		{name: "zhipu absent UA", profile: ProfileZhipuGLM, path: "v1/messages", wantUA: ""},
		{name: "qwen Go-http-client UA", profile: ProfileQwenPlan, path: "v1/chat/completions", headers: http.Header{"User-Agent": {"Go-http-client/2.0"}}, wantUA: ""},
		{name: "minimax absent UA", profile: ProfileMiniMaxPlan, path: "v1/messages", wantUA: ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			res, err := NewEngine(nil).Cloak(RequestInput{Profile: tc.profile, Path: tc.path, Headers: tc.headers, Body: []byte(`{"model":"m"}`)})
			if err != nil {
				t.Fatalf("Cloak error: %v", err)
			}
			vals, present := res.Headers["User-Agent"]
			if !present || len(vals) != 1 || vals[0] != tc.wantUA {
				t.Fatalf("User-Agent = %#v (present=%v), want [%q]", vals, present, tc.wantUA)
			}
		})
	}
}

func TestTurnStateStoreBoundsSessionIndexWithReusedState(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC)
	store := newTurnStateStore()
	store.now = func() time.Time { return now }
	hdr := http.Header{"X-Codex-Turn-State": {"shared-turn-state"}}

	for i := range turnStateMaxEntries {
		store.Capture("acct-1", "sess-"+strconv.Itoa(i), hdr)
	}
	if len(store.byTurn) != turnStateMaxEntries {
		t.Fatalf("byTurn len = %d, want %d", len(store.byTurn), turnStateMaxEntries)
	}

	now = now.Add(turnStateTTL + time.Second)
	store.Capture("acct-1", "sess-fresh", hdr)
	if len(store.byTurn) != 1 {
		t.Fatalf("byTurn len after expired sweep = %d, want 1", len(store.byTurn))
	}
	if got := store.Get("acct-1", "sess-fresh"); got != "shared-turn-state" {
		t.Fatalf("fresh session state = %q, want shared-turn-state", got)
	}

	for i := range turnStateMaxEntries + 50 {
		store.Capture("acct-1", "live-"+strconv.Itoa(i), hdr)
	}
	if len(store.byTurn) > turnStateMaxEntries {
		t.Fatalf("byTurn exceeded cap: %d > %d", len(store.byTurn), turnStateMaxEntries)
	}
	if !store.BelongsToAccount("acct-1", "shared-turn-state") {
		t.Fatalf("expected active state ownership to remain intact after byTurn cap reset")
	}
}
