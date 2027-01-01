package cloak

import (
	"bytes"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
)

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

func TestFindBillingStringSpan(t *testing.T) {
	t.Parallel()

	billing := `x-anthropic-billing-header: cc_version=2.1.321.abc; cc_entrypoint=cli; cch=00000;`
	wantQuoted := `"` + billing + `"`

	tests := []struct {
		name     string
		body     string
		wantSpan string
		wantOK   bool
	}{
		{
			name:     "string system payload",
			body:     `{"system":"` + billing + `"}`,
			wantSpan: wantQuoted,
			wantOK:   true,
		},
		{
			name:     "string system with preceding fields nested values and escaped key",
			body:     " \n\t { \"esc\\\"key\" : {\"system\":\"ignored\",\"arr\":[1,true,null]} , \"model\" : \"claude\" , \"system\" : \"" + billing + "\" }",
			wantSpan: wantQuoted,
			wantOK:   true,
		},
		{
			name:     "array system payload with preceding block fields",
			body:     `{"model":"claude","system":[{"type":"text","cache_control":{"type":"ephemeral"},"text":"` + billing + `"},{"type":"text","text":"other"}]}`,
			wantSpan: wantQuoted,
			wantOK:   true,
		},
		{
			name:     "array system payload with whitespace",
			body:     "{\n  \"system\": [\n    {\n      \"type\": \"text\",\n      \"text\" : \"" + billing + "\"\n    }\n  ]\n}",
			wantSpan: wantQuoted,
			wantOK:   true,
		},
		{
			name:   "missing system key",
			body:   `{"model":"claude","messages":[]}`,
			wantOK: false,
		},
		{
			name:   "empty root object",
			body:   `{}`,
			wantOK: false,
		},
		{
			name:   "system string without billing prefix",
			body:   `{"system":"regular system prompt"}`,
			wantOK: false,
		},
		{
			name:   "system array empty",
			body:   `{"system":[]}`,
			wantOK: false,
		},
		{
			name:   "system array first element missing text key",
			body:   `{"system":[{"type":"text","content":"` + billing + `"}]}`,
			wantOK: false,
		},
		{
			name:   "system array first element non-string text null",
			body:   `{"system":[{"type":"text","text":null}]}`,
			wantOK: false,
		},
		{
			name:   "system array first element non-string text object",
			body:   `{"system":[{"type":"text","text":{"nested":"` + billing + `"}}]}`,
			wantOK: false,
		},
		{
			name:   "system array first element text without billing prefix",
			body:   `{"system":[{"type":"text","text":"hello"},{"type":"text","text":"` + billing + `"}]}`,
			wantOK: false,
		},
		{
			name:   "system array first element not an object",
			body:   `{"system":["` + billing + `"]}`,
			wantOK: false,
		},
		{
			name:   "system non-string non-array",
			body:   `{"system":{"text":"` + billing + `"}}`,
			wantOK: false,
		},
		{
			name:   "malformed non-object root",
			body:   `[{"system":"` + billing + `"}]`,
			wantOK: false,
		},
		{
			name:   "malformed missing colon",
			body:   `{"system" "` + billing + `"}`,
			wantOK: false,
		},
		{
			name:   "malformed missing comma",
			body:   `{"model":"claude" "system":"` + billing + `"}`,
			wantOK: false,
		},
		{
			name:   "malformed unterminated billing string",
			body:   `{"system":"` + billing,
			wantOK: false,
		},
		{
			name:   "malformed truncated after text colon",
			body:   `{"system":[{"text":`,
			wantOK: false,
		},
		{
			name:   "empty body",
			body:   ``,
			wantOK: false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			start, end, ok := findBillingStringSpan([]byte(tc.body))
			if ok != tc.wantOK {
				t.Fatalf("findBillingStringSpan(%q) ok = %v, want %v", tc.body, ok, tc.wantOK)
			}
			if !tc.wantOK {
				if start != 0 || end != 0 {
					t.Fatalf("findBillingStringSpan(%q) = (%d, %d, false), want (0, 0, false)", tc.body, start, end)
				}
				return
			}
			if got := tc.body[start:end]; got != tc.wantSpan {
				t.Fatalf("findBillingStringSpan(%q) span = %q, want %q", tc.body, got, tc.wantSpan)
			}
		})
	}
}

func TestFindCCHDigitsOffset(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		body       string
		wantDigits string
		wantOK     bool
	}{
		{
			name:       "string system payload",
			body:       `{"model":"claude","system":"x-anthropic-billing-header: cc_entrypoint=cli; cch=a1b2c;"}`,
			wantDigits: "a1b2c",
			wantOK:     true,
		},
		{
			name:       "array system payload with skipped fields",
			body:       `{"meta":{"cch":"fffff"},"system":[{"type":"text","text":"x-anthropic-billing-header: cc_entrypoint=cli; cch=00000;"}]}`,
			wantDigits: "00000",
			wantOK:     true,
		},
		{
			name:   "missing cch field in billing header",
			body:   `{"system":[{"type":"text","text":"x-anthropic-billing-header: cc_entrypoint=cli;"}]}`,
			wantOK: false,
		},
		{
			name:   "uppercase hex cch is rejected",
			body:   `{"system":"x-anthropic-billing-header: cc_entrypoint=cli; cch=ABCDE;"}`,
			wantOK: false,
		},
		{
			name:   "non-string text ignores cch elsewhere in body",
			body:   `{"system":[{"text":123}],"other":"x-anthropic-billing-header: cch=00000;"}`,
			wantOK: false,
		},
		{
			name:   "malformed json",
			body:   `{"system":[{"text":"x-anthropic-billing-header: cch=00000;`,
			wantOK: false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			offset, ok := findCCHDigitsOffset([]byte(tc.body))
			if ok != tc.wantOK {
				t.Fatalf("findCCHDigitsOffset(%q) ok = %v, want %v", tc.body, ok, tc.wantOK)
			}
			if !tc.wantOK {
				if offset != 0 {
					t.Fatalf("findCCHDigitsOffset(%q) offset = %d, want 0", tc.body, offset)
				}
				return
			}
			if got := tc.body[offset : offset+claudeCCHLength]; got != tc.wantDigits {
				t.Fatalf("findCCHDigitsOffset(%q) digits = %q, want %q", tc.body, got, tc.wantDigits)
			}
		})
	}
}

func TestNormalizeCCHInputTopLevelOnly(t *testing.T) {
	t.Parallel()

	input := `{"model":"claude-sonnet-4-6","max_tokens":4096,"fallbacks":["claude-haiku-4-5"],"fallback_credit_token":"top-secret","tools":[{"name":"run","input_schema":{"type":"object","properties":{"model":{"type":"string","default":"nested-model"},"max_tokens":{"type":"integer"},"fallbacks":{"type":"array"},"fallback_credit_token":{"type":"string"}}}}],"messages":[{"role":"assistant","content":[{"type":"tool_use","id":"tu_1","name":"run","input":{"model":"inner-model","max_tokens":128,"fallbacks":["inner-fb"],"fallback_credit_token":"inner-tok","items":[{"model":"arr-model","max_tokens":64,"fallbacks":["arr-fb"],"fallback_credit_token":"arr-tok"}]}}]}]}`

	normalized, err := normalizeCCHInput([]byte(input))
	if err != nil {
		t.Fatalf("normalizeCCHInput error: %v", err)
	}

	var parsed map[string]any
	if err := json.Unmarshal(normalized, &parsed); err != nil {
		t.Fatalf("normalized JSON invalid: %v\n%s", err, normalized)
	}
	if parsed["model"] != "" {
		t.Fatalf("top-level model = %#v, want empty string", parsed["model"])
	}
	for _, key := range []string{"max_tokens", "fallbacks", "fallback_credit_token"} {
		if _, exists := parsed[key]; exists {
			t.Fatalf("top-level %q should be stripped, got %s", key, normalized)
		}
	}

	// Verify nested tool schema properties and tool_use inputs (including nested arrays of objects) are preserved verbatim.
	wantSubstrings := []string{
		`"properties":{"model":{"type":"string","default":"nested-model"},"max_tokens":{"type":"integer"},"fallbacks":{"type":"array"},"fallback_credit_token":{"type":"string"}}`,
		`"input":{"model":"inner-model","max_tokens":128,"fallbacks":["inner-fb"],"fallback_credit_token":"inner-tok","items":[{"model":"arr-model","max_tokens":64,"fallbacks":["arr-fb"],"fallback_credit_token":"arr-tok"}]}`,
	}
	for _, sub := range wantSubstrings {
		if !bytes.Contains(normalized, []byte(sub)) {
			t.Fatalf("normalized output missing nested substring %s\ngot: %s", sub, normalized)
		}
	}
}

func TestSignClaudeBodyCCHPreservesNestedKeys(t *testing.T) {
	t.Parallel()

	billing := `x-anthropic-billing-header: cc_version=2.1.321.abc; cc_entrypoint=cli; cch=00000;`
	extractCCH := func(body []byte) string {
		t.Helper()
		offset, ok := findCCHDigitsOffset(body)
		if !ok {
			t.Fatalf("missing cch in %s", body)
		}
		return string(body[offset : offset+claudeCCHLength])
	}

	base := `{"model":"claude-sonnet-4-6","max_tokens":1024,"fallbacks":["a"],"fallback_credit_token":"tok1","system":[{"type":"text","text":"` + billing + `"}],"messages":[{"role":"assistant","content":[{"type":"tool_use","id":"tu_1","name":"call","input":{"model":"gpt-5","max_tokens":200,"fallbacks":["b"],"fallback_credit_token":"nested-tok"}}]}]}`
	topLevelChanged := `{"model":"claude-opus-4-6","max_tokens":8192,"fallbacks":["z"],"fallback_credit_token":"tok2","system":[{"type":"text","text":"` + billing + `"}],"messages":[{"role":"assistant","content":[{"type":"tool_use","id":"tu_1","name":"call","input":{"model":"gpt-5","max_tokens":200,"fallbacks":["b"],"fallback_credit_token":"nested-tok"}}]}]}`

	signedBase, err := signClaudeBodyCCH([]byte(base))
	if err != nil {
		t.Fatalf("signClaudeBodyCCH(base) error: %v", err)
	}
	signedTopChanged, err := signClaudeBodyCCH([]byte(topLevelChanged))
	if err != nil {
		t.Fatalf("signClaudeBodyCCH(topLevelChanged) error: %v", err)
	}
	baseDigest := extractCCH(signedBase)
	if got := extractCCH(signedTopChanged); got != baseDigest {
		t.Fatalf("changing top-level excluded/model keys changed cch: %q vs %q", got, baseDigest)
	}

	nestedVariants := []struct {
		name string
		body string
	}{
		{
			name: "nested model changed",
			body: string(bytes.Replace([]byte(base), []byte(`"gpt-5"`), []byte(`"gpt-5-mini"`), 1)),
		},
		{
			name: "nested max_tokens changed",
			body: string(bytes.Replace([]byte(base), []byte(`"max_tokens":200`), []byte(`"max_tokens":201`), 1)),
		},
		{
			name: "nested fallbacks changed",
			body: string(bytes.Replace([]byte(base), []byte(`"fallbacks":["b"]`), []byte(`"fallbacks":["c"]`), 1)),
		},
		{
			name: "nested fallback_credit_token changed",
			body: string(bytes.Replace([]byte(base), []byte(`"nested-tok"`), []byte(`"nested-tok-2"`), 1)),
		},
	}
	for _, tc := range nestedVariants {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			signed, err := signClaudeBodyCCH([]byte(tc.body))
			if err != nil {
				t.Fatalf("signClaudeBodyCCH error: %v", err)
			}
			if got := extractCCH(signed); got == baseDigest {
				t.Fatalf("%s did not affect cch digest (%q)", tc.name, got)
			}
		})
	}
}

func TestClaudeWireHeaderOrderIncludesXClaudeHeaders(t *testing.T) {
	t.Parallel()

	xClaudeHeaders := []string{
		"x-claude-1p-request-class",
		"x-claude-code-prompt-id",
		"x-claude-code-request-class",
		"x-claude-code-sandy-plover",
	}
	trailingHeaders := []string{"Connection", "Host", "Accept-Encoding", "Content-Length"}

	for _, target := range []string{"/v1/messages", "/v1/messages/count_tokens"} {
		t.Run(target, func(t *testing.T) {
			t.Parallel()
			order := claudeWireHeaderOrder("POST", target)
			firstTrailing := len(order)
			for _, h := range trailingHeaders {
				idx := slices.Index(order, h)
				if idx < 0 {
					t.Fatalf("%s missing trailing header %q in %v", target, h, order)
				}
				if idx < firstTrailing {
					firstTrailing = idx
				}
			}
			for _, h := range xClaudeHeaders {
				idx := slices.Index(order, h)
				if idx < 0 {
					t.Fatalf("%s missing header %q in %v", target, h, order)
				}
				if idx >= firstTrailing {
					t.Fatalf("%s placed %q at index %d, want before trailing headers at %d", target, h, idx, firstTrailing)
				}
			}
		})
	}
}

func extractClaudeCloakIDs(t *testing.T, req CloakedRequest) (sessionHeader, metadataSession, ccPromptID, promptHeader, clientReqID string) {
	t.Helper()

	sessionHeader = req.Headers.Get("X-Claude-Code-Session-Id")
	promptHeader = req.Headers.Get("X-Claude-Code-Prompt-Id")
	clientReqID = req.Headers.Get("X-Client-Request-Id")

	var body struct {
		Metadata struct {
			UserID string `json:"user_id"`
		} `json:"metadata"`
		System []struct {
			Text string `json:"text"`
		} `json:"system"`
	}
	if err := json.Unmarshal(req.Body, &body); err != nil {
		t.Fatalf("unmarshal cloaked body: %v\nbody=%s", err, req.Body)
	}
	var uid struct {
		SessionID string `json:"session_id"`
	}
	if err := json.Unmarshal([]byte(body.Metadata.UserID), &uid); err != nil {
		t.Fatalf("unmarshal metadata.user_id %q: %v", body.Metadata.UserID, err)
	}
	metadataSession = uid.SessionID

	for _, blk := range body.System {
		const marker = "cc_prompt_id="
		if idx := strings.Index(blk.Text, marker); idx >= 0 {
			rest := blk.Text[idx+len(marker):]
			if end := strings.IndexByte(rest, ';'); end >= 0 {
				ccPromptID = rest[:end]
			} else {
				ccPromptID = rest
			}
			break
		}
	}
	return sessionHeader, metadataSession, ccPromptID, promptHeader, clientReqID
}

func TestClaudeCloakFailoverIsolatesSessionAndRequestIDs(t *testing.T) {
	t.Parallel()

	const (
		callerSessionID = "99999999-8888-7777-6666-555555555555"
		callerReqID     = "11111111-2222-3333-4444-555555555555"
		callerPromptID  = "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee"
		payload         = `{"model":"claude-sonnet-4-6","max_tokens":64,"messages":[{"role":"user","content":"hello world"}]}`
	)

	for _, tc := range []struct {
		name         string
		native       bool
		wantCCPrompt bool
	}{
		{name: "non-native", native: false, wantCCPrompt: true},
		{name: "native-oauth", native: true, wantCCPrompt: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			engine := NewEngine(nil)
			makeInput := func(accountID string) RequestInput {
				return RequestInput{
					Profile:          ProfileClaudeCodeCLI,
					Path:             "/v1/messages",
					AccountID:        accountID,
					IsOAuth:          true,
					ClaudeCodeNative: tc.native,
					Headers: http.Header{
						"X-Claude-Code-Session-Id": {callerSessionID},
						"X-Client-Request-Id":      {callerReqID},
						"X-Claude-Code-Prompt-Id":  {callerPromptID},
					},
					Body: []byte(payload),
				}
			}

			acct1Attempt1, err := engine.Cloak(makeInput("acct-1"))
			if err != nil {
				t.Fatalf("Cloak(acct-1 attempt 1): %v", err)
			}
			acct1Attempt2, err := engine.Cloak(makeInput("acct-1"))
			if err != nil {
				t.Fatalf("Cloak(acct-1 attempt 2): %v", err)
			}
			acct2Attempt1, err := engine.Cloak(makeInput("acct-2"))
			if err != nil {
				t.Fatalf("Cloak(acct-2 attempt 1): %v", err)
			}

			s1a, m1a, cc1a, p1a, r1a := extractClaudeCloakIDs(t, acct1Attempt1)
			s1b, m1b, cc1b, p1b, r1b := extractClaudeCloakIDs(t, acct1Attempt2)
			s2a, m2a, cc2a, p2a, r2a := extractClaudeCloakIDs(t, acct2Attempt1)

			for label, val := range map[string]string{
				"acct1#1 session": s1a,
				"acct1#1 meta":    m1a,
				"acct1#1 prompt":  p1a,
				"acct1#1 request": r1a,
				"acct1#2 request": r1b,
				"acct2#1 session": s2a,
				"acct2#1 meta":    m2a,
				"acct2#1 prompt":  p2a,
				"acct2#1 request": r2a,
			} {
				if _, err := uuid.Parse(val); err != nil {
					t.Fatalf("%s = %q is not a valid UUID: %v", label, val, err)
				}
			}

			// Never forward caller-supplied identifiers verbatim.
			if s1a == callerSessionID || s2a == callerSessionID {
				t.Fatalf("X-Claude-Code-Session-Id leaked caller UUID: acct1=%q acct2=%q", s1a, s2a)
			}
			if p1a == callerPromptID || p2a == callerPromptID {
				t.Fatalf("X-Claude-Code-Prompt-Id leaked caller UUID: acct1=%q acct2=%q", p1a, p2a)
			}
			if r1a == callerReqID || r1b == callerReqID || r2a == callerReqID {
				t.Fatalf("X-Client-Request-Id leaked caller UUID: r1a=%q r1b=%q r2a=%q", r1a, r1b, r2a)
			}

			// Header and metadata.user_id.session_id must stay in sync.
			if s1a != m1a || s1b != m1b || s2a != m2a {
				t.Fatalf("session header/metadata mismatch: acct1#1=(%q,%q) acct1#2=(%q,%q) acct2#1=(%q,%q)", s1a, m1a, s1b, m1b, s2a, m2a)
			}

			// Same account remains deterministic for session and prompt IDs, but mints a fresh request ID per attempt.
			if s1a != s1b {
				t.Fatalf("same-account session ID not deterministic: %q vs %q", s1a, s1b)
			}
			if p1a != p1b {
				t.Fatalf("same-account X-Claude-Code-Prompt-Id not deterministic: %q vs %q", p1a, p1b)
			}
			if r1a == r1b {
				t.Fatalf("same-account X-Client-Request-Id was reused across attempts: %q", r1a)
			}

			// Distinct accounts must produce distinct session, prompt, and request IDs.
			if s1a == s2a {
				t.Fatalf("distinct accounts shared X-Claude-Code-Session-Id: %q", s1a)
			}
			if m1a == m2a {
				t.Fatalf("distinct accounts shared metadata.user_id.session_id: %q", m1a)
			}
			if p1a == p2a {
				t.Fatalf("distinct accounts shared X-Claude-Code-Prompt-Id: %q", p1a)
			}
			if r1a == r2a {
				t.Fatalf("distinct accounts shared X-Client-Request-Id: %q", r1a)
			}

			if tc.wantCCPrompt {
				if cc1a == "" || cc2a == "" {
					t.Fatalf("expected cc_prompt_id in billing header: acct1=%q acct2=%q", cc1a, cc2a)
				}
				if cc1a != cc1b {
					t.Fatalf("same-account cc_prompt_id not deterministic: %q vs %q", cc1a, cc1b)
				}
				if cc1a == cc2a {
					t.Fatalf("distinct accounts shared cc_prompt_id: %q", cc1a)
				}
			}
		})
	}
}

func TestResolveClaudeSessionUUIDEdgeCases(t *testing.T) {
	t.Parallel()

	// Non-UUID string candidate is account-scoped and deterministic.
	a1 := resolveClaudeSessionUUID(RequestInput{AccountID: "acct-1", SessionID: "conv-abc"})
	a1Again := resolveClaudeSessionUUID(RequestInput{AccountID: "acct-1", SessionID: "conv-abc"})
	a2 := resolveClaudeSessionUUID(RequestInput{AccountID: "acct-2", SessionID: "conv-abc"})
	if a1 != a1Again {
		t.Fatalf("non-UUID candidate not deterministic for same account: %q vs %q", a1, a1Again)
	}
	if a1 == a2 {
		t.Fatalf("non-UUID candidate collided across accounts: %q", a1)
	}

	// Empty AccountID falls back to AccountUUID, then "default".
	u1 := resolveClaudeSessionUUID(RequestInput{AccountUUID: "uuid-1", SessionID: "conv-abc"})
	u2 := resolveClaudeSessionUUID(RequestInput{AccountUUID: "uuid-2", SessionID: "conv-abc"})
	if u1 == u2 {
		t.Fatalf("AccountUUID fallback collided across accounts: %q", u1)
	}
	d1 := resolveClaudeSessionUUID(RequestInput{SessionID: "conv-abc"})
	d2 := resolveClaudeSessionUUID(RequestInput{SessionID: "conv-abc"})
	if d1 != d2 {
		t.Fatalf("default seed not deterministic: %q vs %q", d1, d2)
	}

	// Empty candidates continue to generate fresh random UUIDs.
	r1 := resolveClaudeSessionUUID(RequestInput{AccountID: "acct-1"})
	r2 := resolveClaudeSessionUUID(RequestInput{AccountID: "acct-1"})
	if _, err := uuid.Parse(r1); err != nil {
		t.Fatalf("empty candidate result %q not a valid UUID: %v", r1, err)
	}
	if r1 == r2 {
		t.Fatalf("empty candidates reused random UUID: %q", r1)
	}

	// Absent X-Claude-Code-Prompt-Id is not synthesized.
	req, err := NewEngine(nil).Cloak(RequestInput{
		Profile:   ProfileClaudeCodeCLI,
		Path:      "/v1/messages",
		AccountID: "acct-1",
		Body:      []byte(`{"model":"claude-sonnet-4-6","max_tokens":16,"messages":[{"role":"user","content":"hi"}]}`),
	})
	if err != nil {
		t.Fatalf("Cloak without prompt header: %v", err)
	}
	if got := req.Headers.Get("X-Claude-Code-Prompt-Id"); got != "" {
		t.Fatalf("unexpected synthesized X-Claude-Code-Prompt-Id: %q", got)
	}
}
