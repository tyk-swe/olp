package cloak

import (
	"bytes"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/tyk-swe/olp/internal/code"
	"github.com/tyk-swe/olp/internal/domain/protocols/sse"
)

func TestClaudeCCHSigningInvariantsAndZeroReserialization(t *testing.T) {
	t.Parallel()

	billing := generateBillingHeader(true, code.ClaudeCLIVersion, "Hello world, please inspect main.go!", "cli", "", false, "req_prev123", "11111111-2222-3333-4444-555555555555", "human")
	if !strings.HasPrefix(billing, "x-anthropic-billing-header: cc_version="+code.ClaudeCLIVersion+".") {
		t.Fatalf("unexpected billing header prefix: %q", billing)
	}
	if !strings.Contains(billing, "cch=00000;") || !strings.Contains(billing, "cc_turn_origin=human;") {
		t.Fatalf("billing header missing cch or turn origin: %q", billing)
	}

	bodyA := []byte(`{"model":"claude-sonnet-4-6","max_tokens":1024,"system":[{"type":"text","text":"` + billing + `"}],"messages":[{"role":"user","content":"hi"}]}`)
	bodyB := []byte(`{"model":"claude-opus-4-6","max_tokens":4096,"fallbacks":[{"model":"claude-opus-4-5"}],"system":[{"type":"text","text":"` + billing + `"}],"messages":[{"role":"user","content":"hi"}]}`)

	signedA, err := signClaudeBodyCCH(bodyA)
	if err != nil {
		t.Fatalf("SignClaudeBodyCCH(bodyA) error: %v", err)
	}
	signedB, err := signClaudeBodyCCH(bodyB)
	if err != nil {
		t.Fatalf("SignClaudeBodyCCH(bodyB) error: %v", err)
	}
	if len(signedA) != len(bodyA) {
		t.Fatalf("CCH signing changed body length: got %d, want %d", len(signedA), len(bodyA))
	}

	cchA := extractCCH(t, signedA)
	cchB := extractCCH(t, signedB)
	if cchA == "00000" {
		t.Fatalf("CCH remained placeholder 00000")
	}
	if cchA != cchB {
		t.Fatalf("CCH must ignore model, max_tokens, and fallbacks: %q vs %q", cchA, cchB)
	}

	bodyC := []byte(`{"model":"claude-sonnet-4-6","max_tokens":1024,"system":[{"type":"text","text":"` + billing + `"}],"messages":[{"role":"user","content":"different"}]}`)
	signedC, err := signClaudeBodyCCH(bodyC)
	if err != nil {
		t.Fatalf("SignClaudeBodyCCH(bodyC) error: %v", err)
	}
	if extractCCH(t, signedC) == cchA {
		t.Fatalf("CCH did not change when user message changed")
	}

	bodyTrailing := []byte(`{"model":"claude-sonnet-4-6","system":[{"type":"text","text":"` + billing + `"}],"messages":[{"role":"user","content":"hi"}],"fallbacks":[],"max_tokens":10}`)
	normalizedTrailing, err := normalizeCCHInput(bodyTrailing)
	if err != nil {
		t.Fatalf("normalizeCCHInput(bodyTrailing) error: %v", err)
	}
	if !json.Valid(normalizedTrailing) {
		t.Fatalf("normalized trailing excluded keys produced invalid JSON: %s", normalizedTrailing)
	}
	signedTrailing, err := signClaudeBodyCCH(bodyTrailing)
	if err != nil {
		t.Fatalf("SignClaudeBodyCCH(bodyTrailing) error: %v", err)
	}
	if got := extractCCH(t, signedTrailing); got != cchA {
		t.Fatalf("CCH with trailing consecutive excluded keys = %q, want %q", got, cchA)
	}
}

func TestClaudeResolveAccountUUIDNormalizesNonUUIDPrincipal(t *testing.T) {
	t.Parallel()

	principal := "claude:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	res, err := NewEngine(nil).Cloak(RequestInput{
		Profile:     ProfileClaudeCodeCLI,
		Method:      http.MethodPost,
		Path:        "v1/messages",
		Body:        []byte(`{"model":"claude-sonnet-4-6","max_tokens":128,"messages":[{"role":"user","content":"hello"}]}`),
		AccountID:   "acct-1",
		AccountUUID: principal,
		SessionID:   "11111111-2222-3333-4444-555555555555",
		IsOAuth:     true,
	})
	if err != nil {
		t.Fatalf("Cloak error: %v", err)
	}
	var parsed struct {
		Metadata struct {
			UserID string `json:"user_id"`
		} `json:"metadata"`
	}
	if err := json.Unmarshal(res.Body, &parsed); err != nil {
		t.Fatalf("unmarshal body: %v", err)
	}
	var uid struct {
		AccountUUID string `json:"account_uuid"`
	}
	if err := json.Unmarshal([]byte(parsed.Metadata.UserID), &uid); err != nil {
		t.Fatalf("unmarshal metadata.user_id: %v", err)
	}
	if strings.HasPrefix(uid.AccountUUID, "claude:") || len(uid.AccountUUID) != 36 {
		t.Fatalf("expected valid canonical UUID in account_uuid, got %q", uid.AccountUUID)
	}

	prefixedUUID := resolveClaudeAccountUUID(RequestInput{AccountUUID: "claude:aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee"})
	if prefixedUUID != "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee" {
		t.Fatalf("expected stripped claude: UUID, got %q", prefixedUUID)
	}
}

func TestClaudeComputeBuildHashUTF16Sampling(t *testing.T) {
	t.Parallel()

	short := computeClaudeBuildHash("abc", "2.1.321")
	if len(short) != 3 {
		t.Fatalf("build hash length = %d, want 3", len(short))
	}
	same := computeClaudeBuildHash("abc", "2.1.321")
	if short != same {
		t.Fatalf("build hash not deterministic: %q vs %q", short, same)
	}
	longA := computeClaudeBuildHash("0123A56B890123456789C", "2.1.321")
	longB := computeClaudeBuildHash("xxxxAxxBxxxxxxxxxxxxC", "2.1.321")
	if longA != longB {
		t.Fatalf("UTF-16 sampling at indices 4,7,20 should match: %q vs %q", longA, longB)
	}
}

func TestStripBillingHeaderRemovesAttributionAndPreservesOtherSystem(t *testing.T) {
	t.Parallel()

	in := []byte(`{"model":"kimi-k2","system":[{"type":"text","text":"x-anthropic-billing-header: cc_version=2.1.321.abc; cc_entrypoint=cli; cch=12345;"},{"type":"text","text":"Keep me"}],"messages":[]}`)
	out := stripBillingHeader(in)
	if bytes.Contains(out, []byte("x-anthropic-billing-header:")) {
		t.Fatalf("billing header was not stripped: %s", out)
	}
	if !bytes.Contains(out, []byte("Keep me")) {
		t.Fatalf("other system block was lost: %s", out)
	}

	single := []byte(`{"model":"kimi-k2","system":"x-anthropic-billing-header: cc_version=2.1.321.abc; cch=12345;","messages":[]}`)
	strippedSingle := stripBillingHeader(single)
	if bytes.Contains(strippedSingle, []byte(`"system"`)) {
		t.Fatalf("empty system field should be removed: %s", strippedSingle)
	}
}

func TestClaudeMCPToolAliasingUnaryAndSSERoundTrip(t *testing.T) {
	t.Parallel()

	reqBody := []byte(`{
		"model":"claude-sonnet-4-6",
		"tools":[
			{"name":"Read","input_schema":{"type":"object"}},
			{"name":"mcp__linear__list_issues","input_schema":{"type":"object"}},
			{"name":"custom_deploy_tool","input_schema":{"type":"object","properties":{"record_id":{"const":9007199254740993}}}}
		],
		"tool_choice":{"type":"tool","name":"custom_deploy_tool"},
		"messages":[{"role":"assistant","content":[{"type":"tool_use","id":"t1","name":"custom_deploy_tool","input":{"record_id":9007199254740993}}]}]
	}`)

	rewritten, table, err := aliasClaudeTools(reqBody, "acct-secret-1")
	if err != nil {
		t.Fatalf("AliasClaudeTools error: %v", err)
	}
	type tool struct{ Name string }
	var sent struct {
		Tools    []tool
		Choice   tool `json:"tool_choice"`
		Messages []struct{ Content []tool }
	}
	if err := json.Unmarshal(rewritten, &sent); err != nil {
		t.Fatal(err)
	}
	if len(sent.Tools) != 3 || sent.Tools[0].Name != "Read" || sent.Tools[1].Name != "mcp__linear__list_issues" {
		t.Fatalf("unexpected tools: %+v", sent.Tools)
	}
	alias := sent.Tools[2].Name
	if !isClaudeMCPToolName(alias) || sent.Choice.Name != alias || len(sent.Messages) != 1 || len(sent.Messages[0].Content) != 1 || sent.Messages[0].Content[0].Name != alias {
		t.Fatalf("inconsistent tool alias: %s", rewritten)
	}
	if bytes.Count(rewritten, []byte("9007199254740993")) != 2 {
		t.Fatalf("large 64-bit integer corrupted during request aliasing: %s", rewritten)
	}

	unaryResp := []byte(`{"id":"msg_1","content":[{"type":"tool_use","id":"tu_1","name":"` + alias + `","input":{"env":"prod","record_id":9007199254740993}}]}`)
	status, restoredUnary, err := table.UncloakUnary(http.StatusOK, unaryResp)
	if err != nil || status != http.StatusOK {
		t.Fatalf("UncloakUnary err=%v status=%d", err, status)
	}
	if !bytes.Contains(restoredUnary, []byte(`"name":"custom_deploy_tool"`)) {
		t.Fatalf("unary tool name not restored: %s", restoredUnary)
	}
	if !bytes.Contains(restoredUnary, []byte(`"record_id":9007199254740993`)) {
		t.Fatalf("large 64-bit integer corrupted during unary un-aliasing: %s", restoredUnary)
	}

	ssePayload := "event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"tool_use\",\"id\":\"tu_1\",\"name\":\"" + alias + "\",\"input\":{\"record_id\":9007199254740993}}}\n\n"
	dec := sse.NewRawDecoder(strings.NewReader(ssePayload), 64<<10)
	var restoredStream bytes.Buffer
	for {
		frame, err := dec.Next()
		if err != nil {
			break
		}
		outFrame, err := table.UncloakSSEFrame(frame)
		if err != nil {
			t.Fatalf("UncloakSSEFrame error: %v", err)
		}
		restoredStream.Write(outFrame)
	}
	if !bytes.Contains(restoredStream.Bytes(), []byte(`"name":"custom_deploy_tool"`)) {
		t.Fatalf("SSE tool name not restored: %s", restoredStream.String())
	}
	if !bytes.Contains(restoredStream.Bytes(), []byte(`"record_id":9007199254740993`)) {
		t.Fatalf("large 64-bit integer corrupted during SSE un-aliasing: %s", restoredStream.String())
	}

	multiline := "data: {\"type\":\"content_block_start\",\r\ndata: \"content_block\":{\"type\":\"tool_use\",\"name\":\"" + alias + "\",\"input\":{}}}\r\n\r\n"
	frame, err := sse.NewRawDecoder(strings.NewReader(multiline), 64<<10).Next()
	if err != nil {
		t.Fatal(err)
	}
	restored, err := table.UncloakSSEFrame(frame)
	if err != nil || string(restored) != strings.Replace(multiline, alias, "custom_deploy_tool", 1) {
		t.Fatalf("multiline tool name not restored: %s, %v", restored, err)
	}
}

func TestClaudeFullCloakHeadersBetasMetadataPromptAndDatePinning(t *testing.T) {
	t.Parallel()

	engine := NewEngine(nil)
	engine.betaGuard.RecordRefusal("anthropic-primary", http.StatusBadRequest, []byte("Unexpected value(s) `thinking-token-count-2026-05-13` for the `anthropic-beta` header"))

	t1 := time.Date(2026, 11, 28, 23, 55, 0, 0, time.UTC)
	t2 := time.Date(2026, 11, 29, 0, 5, 0, 0, time.UTC)

	body := []byte(`{"model":"claude-opus-4-6","max_tokens":1024,"system":"You are a custom assistant.","thinking":{"type":"enabled","budget_tokens":1024},"messages":[{"role":"user","content":"Inspect the build"}]}`)
	incoming := http.Header{
		"Originator":         {"codex_cli_rs"},
		"X-Opencode-Session": {"ses_leak"},
		"X-Msh-Platform":     {"kimi_cli"},
		"Anthropic-Beta":     {"structured-outputs-2025-12-15"},
	}

	res1, err := engine.Cloak(RequestInput{
		Profile:     ProfileClaudeCodeCLI,
		Method:      http.MethodPost,
		Path:        "v1/messages",
		Headers:     incoming,
		Body:        body,
		AccountID:   "acct-1",
		AccountUUID: "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee",
		SessionID:   "11111111-2222-3333-4444-555555555555",
		UpstreamKey: "anthropic-primary",
		IsOAuth:     true,
		Now:         t1,
	})
	if err != nil {
		t.Fatalf("Cloak error: %v", err)
	}

	if res1.Headers.Get("Originator") != "" || res1.Headers.Get("X-Opencode-Session") != "" || res1.Headers.Get("X-Msh-Platform") != "" {
		t.Fatalf("cross-client headers leaked: %v", res1.Headers)
	}
	if res1.Headers.Get("User-Agent") != code.ClaudeCLIUserAgent {
		t.Fatalf("User-Agent = %q, want %q", res1.Headers.Get("User-Agent"), code.ClaudeCLIUserAgent)
	}
	if res1.Query != "beta=true" {
		t.Fatalf("Query = %q, want beta=true", res1.Query)
	}
	betas := res1.Headers.Get("Anthropic-Beta")
	if !strings.Contains(betas, "claude-code-20250219,oauth-2025-04-20") || !strings.Contains(betas, "extended-cache-ttl-2025-04-11") || !strings.Contains(betas, betaToolProvenance) {
		t.Fatalf("unexpected Anthropic-Beta: %q", betas)
	}
	if strings.Contains(betas, "thinking-token-count-2026-05-13") {
		t.Fatalf("suppressed beta was not omitted: %q", betas)
	}

	var parsed struct {
		System []struct {
			Text string `json:"text"`
		} `json:"system"`
		Metadata struct {
			UserID string `json:"user_id"`
		} `json:"metadata"`
		Messages []struct {
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(res1.Body, &parsed); err != nil {
		t.Fatalf("unmarshal cloaked body: %v", err)
	}
	if len(parsed.System) != 2 || parsed.System[1].Text != claudeCodeIdentityPrompt {
		t.Fatalf("expected billing + identity in top-level system on OAuth, got %+v", parsed.System)
	}
	if !strings.HasPrefix(parsed.Metadata.UserID, `{"device_id":"`) || !strings.Contains(parsed.Metadata.UserID, `,"account_uuid":"aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee","session_id":"11111111-2222-3333-4444-555555555555"}`) {
		t.Fatalf("metadata.user_id ordering/format mismatch: %q", parsed.Metadata.UserID)
	}
	if len(parsed.Messages) == 0 || !strings.Contains(parsed.Messages[0].Content[0].Text, "2026-11-28") {
		t.Fatalf("pinned date missing from relocated reminder: %+v", parsed.Messages)
	}

	res2, err := engine.Cloak(RequestInput{
		Profile:     ProfileClaudeCodeCLI,
		Method:      http.MethodPost,
		Path:        "v1/messages",
		Body:        body,
		AccountID:   "acct-1",
		AccountUUID: "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee",
		SessionID:   "11111111-2222-3333-4444-555555555555",
		IsOAuth:     true,
		Now:         t2,
	})
	if err != nil {
		t.Fatalf("Cloak(t2) error: %v", err)
	}
	if !bytes.Contains(res2.Body, []byte("2026-11-28")) {
		t.Fatalf("session date pin did not hold across midnight: %s", res2.Body)
	}

	res1.Headers.Set("X-Claude-1p-Request-Class", "interactive")
	res1.ApplyWireHeaderCasing(res1.Headers)
	if _, ok := res1.Headers["anthropic-beta"]; !ok { //nolint:staticcheck // SA1008: asserts raw non-canonical wire header key
		t.Fatalf("wire header casing did not lowercase anthropic-beta")
	}
	if _, ok := res1.Headers["x-claude-1p-request-class"]; !ok { //nolint:staticcheck // SA1008: asserts raw non-canonical wire header key
		t.Fatalf("wire header casing did not lowercase x-claude-1p-request-class")
	}
	if _, ok := res1.Headers["X-Stainless-OS"]; !ok { //nolint:staticcheck // SA1008: asserts raw non-canonical wire header key
		t.Fatalf("wire header casing did not restore X-Stainless-OS")
	}
	if order := res1.HeaderOrder(http.MethodPost, "/v1/messages/count_tokens"); len(order) >= len(res1.HeaderOrder(http.MethodPost, "/v1/messages")) {
		t.Fatalf("count_tokens order should omit X-Stainless-Timeout")
	}
}

func TestClaudeIdentityCacheControlRespectsBreakpointBudget(t *testing.T) {
	t.Parallel()

	fourBreakpoints := []byte(`{
		"model":"claude-sonnet-4-6",
		"tools":[{"name":"search","input_schema":{"type":"object"},"cache_control":{"type":"ephemeral"}}],
		"system":[{"type":"text","text":"Caller system","cache_control":{"type":"ephemeral"}}],
		"messages":[
			{"role":"user","content":[{"type":"text","text":"turn 1","cache_control":{"type":"ephemeral"}}]},
			{"role":"user","content":[{"type":"tool_result","tool_use_id":"t1","content":[{"type":"text","text":"result","cache_control":{"type":"ephemeral"}}]}]}
		]
	}`)

	keptOut, err := relocateClaudeSystemPrompt(fourBreakpoints, "x-anthropic-billing-header: cc_version=2.1.321.abc; cch=00000;", "", false)
	if err != nil {
		t.Fatalf("RelocateClaudeSystemPrompt(keep=true, 4 breakpoints) error: %v", err)
	}
	if hasIdentityCacheControl(t, keptOut) {
		t.Fatalf("identity block must omit cache_control when 4 breakpoints already exist: %s", keptOut)
	}

	relocatedOut, err := relocateClaudeSystemPrompt(fourBreakpoints, "x-anthropic-billing-header: cc_version=2.1.321.abc; cch=00000;", "2026-11-29", true)
	if err != nil {
		t.Fatalf("RelocateClaudeSystemPrompt(relocate=true, 3 surviving) error: %v", err)
	}
	if !hasIdentityCacheControl(t, relocatedOut) {
		t.Fatalf("identity block should attach cache_control when relocated caller system leaves 3 surviving breakpoints: %s", relocatedOut)
	}

	underBudget := []byte(`{
		"model":"claude-sonnet-4-6",
		"tools":[{"name":"schema_prop","input_schema":{"type":"object","properties":{"cache_control":{"type":"string"}}}},{"name":"cached_tool","input_schema":{"type":"object"},"cache_control":{"type":"ephemeral"}}],
		"system":"Caller system",
		"messages":[{"role":"user","content":[{"type":"text","text":"turn 1","cache_control":{"type":"ephemeral"}}]}]
	}`)
	underOut, err := relocateClaudeSystemPrompt(underBudget, "x-anthropic-billing-header: cc_version=2.1.321.abc; cch=00000;", "", false)
	if err != nil {
		t.Fatalf("RelocateClaudeSystemPrompt(under budget) error: %v", err)
	}
	if !hasIdentityCacheControl(t, underOut) {
		t.Fatalf("identity block should attach cache_control when <4 breakpoints exist: %s", underOut)
	}

	autoPolicy := []byte(`{"model":"claude-sonnet-4-6","cache_control":{"type":"ephemeral"},"messages":[{"role":"user","content":"hi"}]}`)
	autoOut, err := relocateClaudeSystemPrompt(autoPolicy, "x-anthropic-billing-header: cc_version=2.1.321.abc; cch=00000;", "", true)
	if err != nil {
		t.Fatalf("RelocateClaudeSystemPrompt(top-level cache_control) error: %v", err)
	}
	if hasIdentityCacheControl(t, autoOut) {
		t.Fatalf("identity block must omit cache_control when top-level automatic cache_control is set: %s", autoOut)
	}

	longTTL := []byte(`{"model":"claude-sonnet-4-6","messages":[{"role":"user","content":[{"type":"text","text":"hi","cache_control":{"type":"ephemeral","ttl":"1h"}}]}]}`)
	longTTLOut, err := relocateClaudeSystemPrompt(longTTL, "x-anthropic-billing-header: cc_version=2.1.321.abc; cch=00000;", "", true)
	if err != nil {
		t.Fatalf("RelocateClaudeSystemPrompt(1h ttl) error: %v", err)
	}
	if hasIdentityCacheControl(t, longTTLOut) {
		t.Fatalf("identity block must omit 5m cache_control ahead of caller 1h ttl breakpoint: %s", longTTLOut)
	}
}

func hasIdentityCacheControl(t *testing.T, body []byte) bool {
	t.Helper()
	var parsed struct {
		System []struct {
			Text         string          `json:"text"`
			CacheControl json.RawMessage `json:"cache_control"`
		} `json:"system"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		t.Fatalf("unmarshal system blocks: %v", err)
	}
	for _, blk := range parsed.System {
		if blk.Text == claudeCodeIdentityPrompt {
			return len(bytes.TrimSpace(blk.CacheControl)) > 0
		}
	}
	t.Fatalf("identity prompt block missing from system: %s", body)
	return false
}

func extractCCH(t *testing.T, body []byte) string {
	t.Helper()
	idx := bytes.Index(body, []byte("cch="))
	if idx < 0 || idx+4+5 > len(body) {
		t.Fatalf("cch= not found in %s", body)
	}
	return string(body[idx+4 : idx+9])
}
