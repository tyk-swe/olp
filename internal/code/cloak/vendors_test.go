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
	codexauth "github.com/tyk-swe/olp/internal/code/auth/codex"
)

func TestCodexCloakHeadersZstdTurnStateAndBodyShaping(t *testing.T) {
	t.Parallel()

	engine := NewEngine(nil)
	sessUUID := "01a2865e-80b0-7440-8d03-ce8f77b1c532"
	engine.turnStates.Capture("acct-A", sessUUID, http.Header{"X-Codex-Turn-State": {"turn-state-A"}})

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
		Headers:      http.Header{"User-Agent": {"curl/8.5"}, "Anthropic-Beta": {"oauth-2025-04-20"}, "Origin": {"https://proxy.example"}},
		Body:         body,
		AccountID:    "acct-A",
		SessionID:    sessUUID,
		IsTranslated: true,
		Stream:       true,
		CompressZstd: true,
	})
	if err != nil {
		t.Fatalf("Cloak(Codex) error: %v", err)
	}
	if resA.Headers.Get("User-Agent") != code.CodexTUIUserAgentForAccount("acct-A") || resA.Headers.Get("Originator") != code.CodexTUIOriginator {
		t.Fatalf("unexpected codex identity headers: %v", resA.Headers)
	}
	if resA.Headers.Get("Anthropic-Beta") != "" || resA.Headers.Get("Origin") != "" {
		t.Fatalf("Anthropic-Beta or Origin leaked to codex: %v", resA.Headers)
	}
	if resA.Headers.Get("X-Codex-Turn-State") != "turn-state-A" {
		t.Fatalf("expected turn-state-A, got %q", resA.Headers.Get("X-Codex-Turn-State"))
	}
	if resA.Headers.Get("X-Codex-Routing-Hint") != "" || resA.Headers.Get("Connection") != "" || resA.Headers.Get("Openai-Beta") != "" {
		t.Fatalf("unexpected synthetic headers on HTTP codex request: %v", resA.Headers)
	}
	if resA.Headers.Get("Accept-Encoding") != "zstd,gzip" {
		t.Fatalf("Accept-Encoding = %q, want zstd,gzip", resA.Headers.Get("Accept-Encoding"))
	}
	if resA.Headers.Get("Session-Id") != sessUUID || resA.Headers.Get("Thread-Id") != sessUUID || resA.Headers.Get("X-Client-Request-Id") != sessUUID || resA.Headers.Get("X-Codex-Window-Id") != sessUUID+":0" || resA.SessionID != sessUUID {
		t.Fatalf("missing session/thread/window headers or SessionID: headers=%v sessionID=%q", resA.Headers, resA.SessionID)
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
		Profile: ProfileAntigravity,
		Method:  http.MethodPost,
		Path:    "v1internal:streamGenerateContent",
		Headers: http.Header{
			"X-Goog-Api-Client":   {"gl-node/22.21.1"},
			"X-Goog-User-Project": {"projects/outside-of-project"},
		},
		Body:      raw,
		AccountID: "ag-1",
		SessionID: "sess-ag",
		Now:       time.Date(2026, 11, 29, 0, 0, 0, 0, time.UTC),
	})
	if err != nil {
		t.Fatalf("Cloak(Antigravity) error: %v", err)
	}
	if res.Headers.Get("User-Agent") != antigravityUserAgent || res.Headers.Get("X-Goog-Api-Client") != "" || res.Headers.Get("X-Goog-User-Project") != "" {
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
	if kimiChat.Headers.Get("User-Agent") != kimiUserAgent || kimiChat.Headers.Get("X-Msh-Platform") != "kimi_code_cli" || !isValidUUID(kimiChat.Headers.Get("X-Msh-Device-Id")) {
		t.Fatalf("unexpected Kimi Code CLI headers: %v", kimiChat.Headers)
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
		{name: "opendesign Go-http-client UA", profile: ProfileOpenDesignGo, path: "v1/chat/completions", headers: http.Header{"User-Agent": {"Go-http-client/1.1"}}, wantUA: ""},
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
	store := newTurnStateStoreWithClock(nil)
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

func TestCodexTurnStateRequiresCurrentAccountOwnership(t *testing.T) {
	t.Parallel()

	engine := NewEngine(nil)
	headers := http.Header{"X-Codex-Turn-State": {"state-A"}}
	engine.CaptureTurnState("acct-A", "session", headers)
	for _, state := range []string{"state-A", "unknown"} {
		result, err := engine.Cloak(RequestInput{
			Profile:   ProfileCodexCLI,
			AccountID: "acct-B",
			SessionID: "session",
			TurnState: state,
			Body:      []byte(`{"input":"hi"}`),
		})
		if err != nil {
			t.Fatal(err)
		}
		if got := result.Headers.Get("X-Codex-Turn-State"); got != "" {
			t.Errorf("forwarded unverified turn state %q", got)
		}
	}

	engine.CaptureTurnState("acct-B", "other-session", headers)
	if got := engine.turnStates.Get("acct-A", "session"); got != "" {
		t.Errorf("previous owner retained turn state %q", got)
	}
}

func TestCodexCloakNeverLeaksSyntheticOLPSessionAndPreservesNativeIdentity(t *testing.T) {
	t.Parallel()

	engine := NewEngine(nil)
	translated, err := engine.Cloak(RequestInput{
		Profile:        ProfileCodexCLI,
		Method:         http.MethodPost,
		Path:           "responses",
		AccountID:      "acct-A",
		ConversationID: "olp:request/not-a-real-codex-session",
		Body:           []byte(`{"model":"gpt-5.4","input":"hi"}`),
		IsTranslated:   true,
		Stream:         true,
	})
	if err != nil {
		t.Fatalf("Cloak(synthetic): %v", err)
	}
	if strings.Contains(translated.SessionID, "olp:") || !isValidUUID(translated.SessionID) {
		t.Fatalf("expected UUID session ID without olp prefix, got %q", translated.SessionID)
	}
	if bytes.Contains(translated.Body, []byte("olp:")) {
		t.Fatalf("body leaked internal olp identifier: %s", translated.Body)
	}

	engine.CaptureTurnState("acct-A", "01a2865e-80b0-7440-8d03-thread111111", http.Header{"X-Codex-Turn-State": {"state-native"}})
	nativeBody := []byte(`{"model":"gpt-5.4","stream":true,"prompt_cache_key":"01a2865e-80b0-7440-8d03-cache9999999","input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"hi"}]}]}`)
	nativeRes, err := engine.Cloak(RequestInput{
		Profile:     ProfileCodexCLI,
		Method:      http.MethodPost,
		Path:        "responses",
		AccountID:   "acct-A",
		CodexNative: true,
		Headers: http.Header{
			"User-Agent":            {"codex_exec/0.178.0 (Ubuntu 26.4.0; x86_64) dumb (codex_exec; 0.178.0)"},
			"Originator":            {"codex_exec"},
			"Session-Id":            {"01a2865e-80b0-7440-8d03-session22222"},
			"Thread-Id":             {"01a2865e-80b0-7440-8d03-thread111111"},
			"Openai-Beta":           {"native-http-beta=2026-03-01"},
			"X-Codex-Turn-Metadata": {`{"sandbox":"seccomp"}`},
			"Anthropic-Beta":        {"leaked-beta"},
			"Origin":                {"https://evil.example"},
		},
		Body:   nativeBody,
		Stream: true,
	})
	if err != nil {
		t.Fatalf("Cloak(native): %v", err)
	}
	if nativeRes.Headers.Get("User-Agent") != "codex_exec/0.178.0 (Ubuntu 26.4.0; x86_64) dumb (codex_exec; 0.178.0)" || nativeRes.Headers.Get("Originator") != "codex_exec" {
		t.Fatalf("native Codex UA/Originator was overwritten: %v", nativeRes.Headers)
	}
	if nativeRes.Headers.Get("Session-Id") != "01a2865e-80b0-7440-8d03-session22222" || nativeRes.Headers.Get("Thread-Id") != "01a2865e-80b0-7440-8d03-thread111111" {
		t.Fatalf("native Codex Session-Id/Thread-Id were overwritten: %v", nativeRes.Headers)
	}
	if nativeRes.Headers.Get("Openai-Beta") != "native-http-beta=2026-03-01" {
		t.Fatalf("native Codex Openai-Beta was dropped on HTTP: %v", nativeRes.Headers)
	}
	if nativeRes.Headers.Get("X-Codex-Turn-State") != "state-native" {
		t.Fatalf("native Codex turn-state lookup did not use Thread-Id: %v", nativeRes.Headers)
	}
	if nativeRes.Headers.Get("Anthropic-Beta") != "" || nativeRes.Headers.Get("Origin") != "" {
		t.Fatalf("cross-client or Origin header survived native Codex cloak: %v", nativeRes.Headers)
	}
	if !bytes.Equal(nativeRes.Body, nativeBody) {
		t.Fatalf("native Codex body was unnecessarily rewritten:\ngot:  %s\nwant: %s", nativeRes.Body, nativeBody)
	}

	nativeWS, err := engine.Cloak(RequestInput{
		Profile:     ProfileCodexCLI,
		Method:      http.MethodGet,
		Path:        "responses",
		AccountID:   "acct-A",
		CodexNative: true,
		IsWebSocket: true,
		Headers: http.Header{
			"User-Agent":  {"codex_exec/0.178.0"},
			"Openai-Beta": {"responses_websockets=2026-04-01"},
		},
	})
	if err != nil {
		t.Fatalf("Cloak(native WS): %v", err)
	}
	if nativeWS.Headers.Get("Openai-Beta") != "responses_websockets=2026-04-01" {
		t.Fatalf("native Codex WebSocket Openai-Beta was overwritten: %v", nativeWS.Headers)
	}

	engine.CaptureTurnState("acct-A", "sess-p", http.Header{"X-Codex-Turn-State": {"state-A"}})
	sanitizedB := engine.SanitizeCodexPassthrough("acct-B", "sess-p", http.Header{
		"User-Agent":         {"codex_exec/0.178.0 (Ubuntu 26.4.0; x86_64)"},
		"X-Codex-Turn-State": {"state-A"},
		"X-Stainless-OS":     {"Linux"},
		"Origin":             {"https://proxy.example"},
	}, false)
	if sanitizedB.Get("X-Codex-Turn-State") != "" || sanitizedB.Get("X-Stainless-OS") != "" || sanitizedB.Get("Origin") != "" {
		t.Fatalf("SanitizeCodexPassthrough leaked foreign turn-state, cross-client, or Origin header: %v", sanitizedB)
	}
	if sanitizedB.Get("User-Agent") != "codex_exec/0.178.0 (Ubuntu 26.4.0; x86_64)" {
		t.Fatalf("SanitizeCodexPassthrough altered native User-Agent: %v", sanitizedB)
	}
	sanitizedA := engine.SanitizeCodexPassthrough("acct-A", "sess-p", http.Header{
		"User-Agent": {"codex_exec/0.178.0 (Ubuntu 26.4.0; x86_64)"},
	}, false)
	if sanitizedA.Get("X-Codex-Turn-State") != "state-A" {
		t.Fatalf("SanitizeCodexPassthrough did not replay account's own turn-state: %v", sanitizedA)
	}
}

func TestCodexCloakAccountProfilesCrossAccountIsolationAndNonCodexShaping(t *testing.T) {
	t.Parallel()

	seenUAs := map[string]bool{}
	for i := range 32 {
		id := "acct-profile-" + strconv.Itoa(i)
		ua := code.CodexTUIUserAgentForAccount(id)
		if !strings.HasPrefix(ua, code.CodexTUIOriginator+"/"+code.CodexTUIVersion+" ") {
			t.Fatalf("unexpected per-account UA: %q", ua)
		}
		if ua != code.CodexTUIUserAgentForAccount(id) {
			t.Fatalf("CodexTUIUserAgentForAccount is not deterministic for %q", id)
		}
		if got := codexauth.AuthUserAgentForPrincipal(id); ua != got {
			t.Fatalf("UA mismatch between gateway and codex WASM plugin for %s: %q != %q", id, ua, got)
		}
		seenUAs[ua] = true
	}
	if len(seenUAs) < 2 {
		t.Fatalf("expected diverse per-account Codex UAs, got %d unique", len(seenUAs))
	}

	engine := NewEngine(nil)
	sharedSess := "01a2865e-80b0-7440-8d03-shared111111"
	firstA, err := engine.Cloak(RequestInput{
		Profile:     ProfileCodexCLI,
		Method:      http.MethodPost,
		Path:        "responses",
		AccountID:   "acct-A",
		SessionID:   sharedSess,
		CodexNative: true,
		Headers:     http.Header{"Session-Id": {sharedSess}, "Thread-Id": {sharedSess}},
		Body:        []byte(`{"model":"gpt-5.4","prompt_cache_key":"` + sharedSess + `","input":"hi"}`),
	})
	if err != nil {
		t.Fatalf("firstA Cloak error: %v", err)
	}
	secondA, err := engine.Cloak(RequestInput{
		Profile:     ProfileCodexCLI,
		Method:      http.MethodPost,
		Path:        "responses",
		AccountID:   "acct-A",
		SessionID:   sharedSess,
		CodexNative: true,
		Headers:     http.Header{"Session-Id": {sharedSess}, "Thread-Id": {sharedSess}},
		Body:        []byte(`{"model":"gpt-5.4","prompt_cache_key":"` + sharedSess + `","input":"hi again"}`),
	})
	if err != nil {
		t.Fatalf("secondA Cloak error: %v", err)
	}
	if firstA.SessionID != sharedSess || secondA.SessionID != sharedSess {
		t.Fatalf("same account session mutated: first=%q second=%q", firstA.SessionID, secondA.SessionID)
	}
	crossB, err := engine.Cloak(RequestInput{
		Profile:     ProfileCodexCLI,
		Method:      http.MethodPost,
		Path:        "responses",
		AccountID:   "acct-B",
		SessionID:   sharedSess,
		CodexNative: true,
		Headers:     http.Header{"Session-Id": {sharedSess}, "Thread-Id": {sharedSess}},
		Body:        []byte(`{"model":"gpt-5.4","prompt_cache_key":"` + sharedSess + `","input":"failover"}`),
	})
	if err != nil {
		t.Fatalf("crossB Cloak error: %v", err)
	}
	if crossB.SessionID == sharedSess || !isValidUUID(crossB.SessionID) {
		t.Fatalf("expected isolated UUID for acct-B, got %q", crossB.SessionID)
	}
	if crossB.Headers.Get("Session-Id") != crossB.SessionID || crossB.Headers.Get("Thread-Id") != crossB.SessionID {
		t.Fatalf("isolated headers mismatch: %v (want %q)", crossB.Headers, crossB.SessionID)
	}
	if !bytes.Contains(crossB.Body, []byte(`"prompt_cache_key":"`+crossB.SessionID+`"`)) {
		t.Fatalf("isolated prompt_cache_key missing from body: %s", crossB.Body)
	}

	nonCodexBody := []byte(`{"model":"gpt-5.4","previous_response_id":"resp_prev_1","store":true,"stream":false,"temperature":0.4,"max_output_tokens":512,"frequency_penalty":0.2,"seed":7,"instructions":"x-anthropic-billing-header: cc_version=2.1; cch=abc\nBe helpful.","input":[{"type":"message","role":"system","content":[{"type":"input_text","text":"x-anthropic-billing-header: cc_version=2.1; cch=def\nSystem rule."}]},{"type":"message","role":"user","content":[{"type":"input_text","text":"hello"}]}]}`)
	nonCodex, err := engine.Cloak(RequestInput{
		Profile:      ProfileCodexCLI,
		Method:       http.MethodPost,
		Path:         "responses",
		AccountID:    "acct-C",
		SessionID:    "non-codex-session",
		CodexNative:  false,
		IsTranslated: false,
		Headers: http.Header{
			"User-Agent":     {"custom-sdk/1.0"},
			"Referer":        {"https://app.example"},
			"Sec-Fetch-Site": {"cross-site"},
			"X-Title":        {"my-app"},
			"X-Cursor-Id":    {"cur-123"},
		},
		Body: nonCodexBody,
	})
	if err != nil {
		t.Fatalf("nonCodex Cloak error: %v", err)
	}
	for _, forbidden := range []string{"Referer", "Sec-Fetch-Site", "X-Title", "X-Cursor-Id"} {
		if nonCodex.Headers.Get(forbidden) != "" {
			t.Fatalf("header %s leaked: %v", forbidden, nonCodex.Headers)
		}
	}
	var shaped map[string]any
	if err := json.Unmarshal(nonCodex.Body, &shaped); err != nil {
		t.Fatalf("unmarshal nonCodex body: %v", err)
	}
	for _, stripped := range []string{"frequency_penalty", "seed"} {
		if _, exists := shaped[stripped]; exists {
			t.Fatalf("field %s was not stripped: %s", stripped, nonCodex.Body)
		}
	}
	if shaped["previous_response_id"] != "resp_prev_1" || shaped["store"] != true || shaped["stream"] != false || shaped["max_output_tokens"] != float64(512) || shaped["temperature"] != float64(0.4) {
		t.Fatalf("same-protocol fields altered: %s", nonCodex.Body)
	}
	if bytes.Contains(nonCodex.Body, []byte("x-anthropic-billing-header")) {
		t.Fatalf("billing header leaked into codex body: %s", nonCodex.Body)
	}

	wsMsg, err := engine.ShapeCodexWebSocketMessage("acct-C", "ws-sess-1", []byte(`{"type":"response.create","model":"gpt-5.4","temperature":0.5,"frequency_penalty":0.2,"input":"hi"}`), false)
	if err != nil {
		t.Fatalf("ShapeCodexWebSocketMessage error: %v", err)
	}
	var wsDecoded map[string]any
	if err := json.Unmarshal(wsMsg, &wsDecoded); err != nil {
		t.Fatalf("unmarshal wsMsg: %v", err)
	}
	if _, hasStream := wsDecoded["stream"]; hasStream {
		t.Fatalf("WebSocket response.create must not inject stream field: %s", wsMsg)
	}
	if _, hasFreq := wsDecoded["frequency_penalty"]; hasFreq {
		t.Fatalf("WebSocket response.create did not strip frequency_penalty: %s", wsMsg)
	}
	if wsDecoded["temperature"] != float64(0.5) {
		t.Fatalf("WebSocket response.create altered temperature: %s", wsMsg)
	}

	principal := "codex:acct-uuid-preferred"
	withUUID, err := engine.Cloak(RequestInput{
		Profile:     ProfileCodexCLI,
		Method:      http.MethodPost,
		Path:        "responses",
		AccountID:   "unrelated-account-id",
		AccountUUID: principal,
		Body:        []byte(`{"model":"gpt-5.4","input":"hi"}`),
	})
	if err != nil {
		t.Fatalf("Cloak(AccountUUID) error: %v", err)
	}
	if got, want := withUUID.Headers.Get("User-Agent"), codexauth.AuthUserAgentForPrincipal(principal); got != want {
		t.Fatalf("cloakCodex did not prefer AccountUUID for UA parity: got %q want %q", got, want)
	}
}
