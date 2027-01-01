package cloak

import (
	"bytes"
	"net/http"
	"os"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/tyk-swe/olp/internal/code"
)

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
	if ocRes.Headers.Get("User-Agent") != code.OpenCodeUserAgent || ocRes.Headers.Get("X-Opencode-Request") != "" {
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

func TestSanitizeCrossClientHeadersAndFilterHeaderBetas(t *testing.T) {
	t.Parallel()

	src := http.Header{
		"Anthropic-Version":        {"2023-06-01"},
		"Anthropic-Beta":           {"keep-beta, drop-beta"},
		"X-Opencode-Session":       {"ses_123"},
		"X-Cursor-Checksum":        {"cursor"},
		"X-Cline-Task-Id":          {"cline"},
		"X-Litellm-Api-Key":        {"litellm"},
		"X-Claude-Code-Session-Id": {"claude-sess"},
	}
	sanitized := SanitizeCrossClientHeaders(src, ProfileOpenCodeCLI)
	if sanitized.Get("Anthropic-Version") != "2023-06-01" || sanitized.Get("Anthropic-Beta") != "keep-beta, drop-beta" || sanitized.Get("X-Opencode-Session") != "ses_123" {
		t.Fatalf("expected OpenCode/Anthropic headers preserved: %v", sanitized)
	}
	for _, key := range []string{"X-Cursor-Checksum", "X-Cline-Task-Id", "X-Litellm-Api-Key", "X-Claude-Code-Session-Id"} {
		if sanitized.Get(key) != "" {
			t.Errorf("%s should have been stripped: %v", key, sanitized)
		}
	}

	engine := NewEngine(nil)
	engine.RecordBetaRefusal("opencode_go:test", http.StatusBadRequest, []byte(`unsupported beta header(s): drop-beta`))
	engine.FilterHeaderBetas(sanitized, "opencode_go:test")
	if got := sanitized.Get("Anthropic-Beta"); got != "keep-beta" {
		t.Fatalf("Anthropic-Beta after FilterHeaderBetas = %q, want %q", got, "keep-beta")
	}
}

func TestKimiPerAccountDeviceHeaders(t *testing.T) {
	t.Parallel()

	engine := NewEngine(nil)
	hostname, _ := os.Hostname()
	hostname = strings.TrimSpace(hostname)

	cloakFor := func(in RequestInput) http.Header {
		t.Helper()
		in.Profile = ProfileKimiCode
		if in.Path == "" {
			in.Path = "v1/chat/completions"
		}
		res, err := engine.Cloak(in)
		if err != nil {
			t.Fatalf("Cloak(Kimi) error: %v", err)
		}
		return res.Headers
	}

	acct1First := cloakFor(RequestInput{AccountID: "kimi-acct-1"})
	acct1Second := cloakFor(RequestInput{AccountID: "kimi-acct-1"})
	acct2 := cloakFor(RequestInput{AccountID: "kimi-acct-2"})

	for _, hdr := range []string{"X-Msh-Device-Name", "X-Msh-Device-Model", "X-Msh-Device-Id", "X-Msh-Os-Version"} {
		if acct1First.Get(hdr) == "" {
			t.Fatalf("missing %s header", hdr)
		}
		if acct1First.Get(hdr) != acct1Second.Get(hdr) {
			t.Fatalf("%s not deterministic for same AccountID: %q vs %q", hdr, acct1First.Get(hdr), acct1Second.Get(hdr))
		}
	}
	if acct1First.Get("X-Msh-Device-Id") == acct2.Get("X-Msh-Device-Id") {
		t.Fatalf("distinct AccountIDs shared X-Msh-Device-Id: %q", acct1First.Get("X-Msh-Device-Id"))
	}
	if acct1First.Get("X-Msh-Device-Name") == acct2.Get("X-Msh-Device-Name") {
		t.Fatalf("distinct AccountIDs shared X-Msh-Device-Name: %q", acct1First.Get("X-Msh-Device-Name"))
	}

	models := make(map[string]bool)
	osVersions := make(map[string]bool)
	for _, id := range []string{"kimi-acct-1", "kimi-acct-2", "kimi-acct-3", "kimi-acct-4", "kimi-acct-5", "kimi-acct-6", "kimi-acct-7", "kimi-acct-8"} {
		h := cloakFor(RequestInput{AccountID: id})
		if !isValidUUID(h.Get("X-Msh-Device-Id")) {
			t.Fatalf("account %q X-Msh-Device-Id = %q is not a valid UUID", id, h.Get("X-Msh-Device-Id"))
		}
		if hostname != "" && h.Get("X-Msh-Device-Name") == hostname {
			t.Fatalf("account %q leaked gateway hostname %q in X-Msh-Device-Name", id, hostname)
		}
		if h.Get("X-Msh-Os-Version") == runtime.GOOS {
			t.Fatalf("account %q leaked runtime.GOOS %q in X-Msh-Os-Version", id, runtime.GOOS)
		}
		models[h.Get("X-Msh-Device-Model")] = true
		osVersions[h.Get("X-Msh-Os-Version")] = true
	}
	if len(models) < 2 || len(osVersions) < 2 {
		t.Fatalf("expected diverse synthetic profiles across pooled accounts, got models=%v osVersions=%v", models, osVersions)
	}

	// Empty AccountID falls back to AccountUUID -> SessionID -> fixed synthetic seed.
	fromUUID1 := cloakFor(RequestInput{AccountUUID: "uuid-a"})
	fromUUID2 := cloakFor(RequestInput{AccountUUID: "uuid-b"})
	if !isValidUUID(fromUUID1.Get("X-Msh-Device-Id")) || fromUUID1.Get("X-Msh-Device-Id") == fromUUID2.Get("X-Msh-Device-Id") {
		t.Fatalf("AccountUUID fallback failed: %q vs %q", fromUUID1.Get("X-Msh-Device-Id"), fromUUID2.Get("X-Msh-Device-Id"))
	}

	fromSess1 := cloakFor(RequestInput{SessionID: "sess-a"})
	fromSess2 := cloakFor(RequestInput{SessionID: "sess-b"})
	if !isValidUUID(fromSess1.Get("X-Msh-Device-Id")) || fromSess1.Get("X-Msh-Device-Id") == fromSess2.Get("X-Msh-Device-Id") {
		t.Fatalf("SessionID fallback failed: %q vs %q", fromSess1.Get("X-Msh-Device-Id"), fromSess2.Get("X-Msh-Device-Id"))
	}

	fromDefault1 := cloakFor(RequestInput{})
	fromDefault2 := cloakFor(RequestInput{})
	if !isValidUUID(fromDefault1.Get("X-Msh-Device-Id")) || fromDefault1.Get("X-Msh-Device-Id") != fromDefault2.Get("X-Msh-Device-Id") {
		t.Fatalf("static seed fallback failed: %q vs %q", fromDefault1.Get("X-Msh-Device-Id"), fromDefault2.Get("X-Msh-Device-Id"))
	}
	if hostname != "" && fromDefault1.Get("X-Msh-Device-Name") == hostname {
		t.Fatalf("static seed fallback leaked hostname %q", hostname)
	}

	// Messages path stays unchanged (no X-Msh-* headers injected).
	msgHeaders := cloakFor(RequestInput{Path: "v1/messages", AccountID: "kimi-acct-1"})
	if msgHeaders.Get("X-Msh-Device-Id") != "" || msgHeaders.Get("X-Msh-Device-Name") != "" {
		t.Fatalf("Messages path should not inject Kimi device headers: %v", msgHeaders)
	}
}

func TestOpenCodeProjectHeaderPrecedenceAndFallback(t *testing.T) {
	t.Parallel()

	engine := NewEngine(nil)
	now := time.Date(2026, 11, 29, 3, 0, 0, 0, time.UTC)
	workspaceHash := openCodeProjectHash("/workspace")

	// 1. Valid caller-supplied X-Opencode-Project wins over WorkingDir and AccountID.
	const callerProject = "a94a8fe5ccb19ba61c4c0873d391e987982fbbd3"
	resCaller, err := engine.Cloak(RequestInput{
		Profile:    ProfileOpenCodeCLI,
		Path:       "v1/chat/completions",
		Headers:    http.Header{"x-opencode-project": {"  " + callerProject + "  "}},
		AccountID:  "oc-acct-1",
		WorkingDir: "/repo/app",
		Now:        now,
	})
	if err != nil {
		t.Fatalf("Cloak(OpenCode caller project) error: %v", err)
	}
	if got := resCaller.Headers.Get("X-Opencode-Project"); got != callerProject {
		t.Fatalf("X-Opencode-Project = %q, want %q", got, callerProject)
	}

	// 2. Blank/whitespace-only X-Opencode-Project falls back to WorkingDir hash.
	resWorkdir, err := engine.Cloak(RequestInput{
		Profile:    ProfileOpenCodeCLI,
		Path:       "v1/chat/completions",
		Headers:    http.Header{"X-Opencode-Project": {"   \t "}},
		AccountID:  "oc-acct-1",
		WorkingDir: "/repo/custom",
		Now:        now,
	})
	if err != nil {
		t.Fatalf("Cloak(OpenCode workdir fallback) error: %v", err)
	}
	if want := openCodeProjectHash("/repo/custom"); resWorkdir.Headers.Get("X-Opencode-Project") != want {
		t.Fatalf("X-Opencode-Project = %q, want %q", resWorkdir.Headers.Get("X-Opencode-Project"), want)
	}

	// 3. Omitting both X-Opencode-Project and WorkingDir hashes per-account seed, never /workspace.
	resAcct1a, err := engine.Cloak(RequestInput{
		Profile:   ProfileOpenCodeCLI,
		Path:      "v1/chat/completions",
		AccountID: "oc-acct-1",
		Now:       now,
	})
	if err != nil {
		t.Fatalf("Cloak(OpenCode acct1a) error: %v", err)
	}
	resAcct1b, err := engine.Cloak(RequestInput{
		Profile:   ProfileOpenCodeCLI,
		Path:      "v1/chat/completions",
		AccountID: "oc-acct-1",
		Now:       now,
	})
	if err != nil {
		t.Fatalf("Cloak(OpenCode acct1b) error: %v", err)
	}
	resAcct2, err := engine.Cloak(RequestInput{
		Profile:   ProfileOpenCodeCLI,
		Path:      "v1/chat/completions",
		AccountID: "oc-acct-2",
		Now:       now,
	})
	if err != nil {
		t.Fatalf("Cloak(OpenCode acct2) error: %v", err)
	}
	p1a := resAcct1a.Headers.Get("X-Opencode-Project")
	p1b := resAcct1b.Headers.Get("X-Opencode-Project")
	p2 := resAcct2.Headers.Get("X-Opencode-Project")
	if p1a == "" || p1a != p1b {
		t.Fatalf("per-account X-Opencode-Project not stable: %q vs %q", p1a, p1b)
	}
	if p1a == p2 {
		t.Fatalf("distinct accounts shared X-Opencode-Project: %q", p1a)
	}
	if p1a == workspaceHash || p2 == workspaceHash {
		t.Fatalf("per-account fallback should not hash /workspace: p1=%q p2=%q", p1a, p2)
	}

	// 4. Empty AccountID falls back to AccountUUID, then sessionID.
	resUUID1, err := engine.Cloak(RequestInput{
		Profile:     ProfileOpenCodeCLI,
		Path:        "v1/chat/completions",
		AccountUUID: "uuid-1",
		Now:         now,
	})
	if err != nil {
		t.Fatalf("Cloak(OpenCode uuid1) error: %v", err)
	}
	resUUID2, err := engine.Cloak(RequestInput{
		Profile:     ProfileOpenCodeCLI,
		Path:        "v1/chat/completions",
		AccountUUID: "uuid-2",
		Now:         now,
	})
	if err != nil {
		t.Fatalf("Cloak(OpenCode uuid2) error: %v", err)
	}
	if resUUID1.Headers.Get("X-Opencode-Project") == resUUID2.Headers.Get("X-Opencode-Project") {
		t.Fatalf("distinct AccountUUIDs shared X-Opencode-Project: %q", resUUID1.Headers.Get("X-Opencode-Project"))
	}

	resSess1, err := engine.Cloak(RequestInput{
		Profile: ProfileOpenCodeCLI,
		Path:    "v1/chat/completions",
		Now:     now,
	})
	if err != nil {
		t.Fatalf("Cloak(OpenCode sess1) error: %v", err)
	}
	resSess2, err := engine.Cloak(RequestInput{
		Profile: ProfileOpenCodeCLI,
		Path:    "v1/chat/completions",
		Now:     now,
	})
	if err != nil {
		t.Fatalf("Cloak(OpenCode sess2) error: %v", err)
	}
	if resSess1.Headers.Get("X-Opencode-Project") == workspaceHash || resSess1.Headers.Get("X-Opencode-Project") == resSess2.Headers.Get("X-Opencode-Project") {
		t.Fatalf("session fallback failed: s1=%q s2=%q workspace=%q", resSess1.Headers.Get("X-Opencode-Project"), resSess2.Headers.Get("X-Opencode-Project"), workspaceHash)
	}
}
