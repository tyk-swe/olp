package cloak

import (
	"bytes"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/tyk-swe/olp/internal/code"
	"github.com/tyk-swe/olp/internal/code/identity"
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
	if kimiChat.Headers.Get("User-Agent") != identity.KimiUserAgent || kimiChat.Headers.Get("X-Msh-Version") != identity.KimiClientVersion || kimiChat.Headers.Get("X-Msh-Platform") != "kimi_code_cli" || !isValidUUID(kimiChat.Headers.Get("X-Msh-Device-Id")) {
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
