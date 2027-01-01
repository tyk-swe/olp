package cloak

import (
	"bytes"
	"encoding/json"
	"slices"
	"testing"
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

func TestStripBillingHeader(t *testing.T) {
	t.Parallel()

	const billing = `x-anthropic-billing-header: cc_version=2.1.321.abc; cc_entrypoint=cli; cch=a1b2c;`

	tests := []struct {
		name        string
		body        string
		wantChanged bool
		check       func(t *testing.T, got []byte)
	}{
		{
			name:        "string system billing only removes system key",
			body:        `{"model":"m","system":"` + billing + `","messages":[{"role":"user","content":"hi"}]}`,
			wantChanged: true,
			check: func(t *testing.T, got []byte) {
				var parsed map[string]any
				if err := json.Unmarshal(got, &parsed); err != nil {
					t.Fatalf("unmarshal: %v", err)
				}
				if _, exists := parsed["system"]; exists {
					t.Fatalf("expected system key removed, got %s", got)
				}
			},
		},
		{
			name:        "string system billing line followed by prompt",
			body:        `{"model":"m","system":"` + billing + `\nYou are helpful.","messages":[]}`,
			wantChanged: true,
			check: func(t *testing.T, got []byte) {
				var parsed struct {
					System string `json:"system"`
				}
				if err := json.Unmarshal(got, &parsed); err != nil {
					t.Fatalf("unmarshal: %v", err)
				}
				if parsed.System != "You are helpful." {
					t.Fatalf("system = %q, want %q", parsed.System, "You are helpful.")
				}
			},
		},
		{
			name:        "array system drops billing block and keeps normal block",
			body:        `{"model":"m","system":[{"type":"text","text":"` + billing + `"},{"type":"text","text":"client instructions"}],"messages":[]}`,
			wantChanged: true,
			check: func(t *testing.T, got []byte) {
				var parsed struct {
					System []struct {
						Type string `json:"type"`
						Text string `json:"text"`
					} `json:"system"`
				}
				if err := json.Unmarshal(got, &parsed); err != nil {
					t.Fatalf("unmarshal: %v", err)
				}
				if len(parsed.System) != 1 || parsed.System[0].Text != "client instructions" {
					t.Fatalf("system = %+v, want single client instructions block", parsed.System)
				}
			},
		},
		{
			name:        "array system strips billing line inside mixed block",
			body:        `{"model":"m","system":[{"type":"text","text":"` + billing + `\nkeep me"}],"messages":[]}`,
			wantChanged: true,
			check: func(t *testing.T, got []byte) {
				var parsed struct {
					System []struct {
						Text string `json:"text"`
					} `json:"system"`
				}
				if err := json.Unmarshal(got, &parsed); err != nil {
					t.Fatalf("unmarshal: %v", err)
				}
				if len(parsed.System) != 1 || parsed.System[0].Text != "keep me" {
					t.Fatalf("system = %+v, want single keep me block", parsed.System)
				}
			},
		},
		{
			name:        "array system billing only removes system key",
			body:        `{"model":"m","system":[{"type":"text","text":"` + billing + `"}],"messages":[]}`,
			wantChanged: true,
			check: func(t *testing.T, got []byte) {
				var parsed map[string]any
				if err := json.Unmarshal(got, &parsed); err != nil {
					t.Fatalf("unmarshal: %v", err)
				}
				if _, exists := parsed["system"]; exists {
					t.Fatalf("expected system key removed, got %s", got)
				}
			},
		},
		{
			name:        "normal string system unchanged",
			body:        `{"model":"m","system":"regular system prompt","messages":[]}`,
			wantChanged: false,
		},
		{
			name:        "normal array system unchanged",
			body:        `{"model":"m","system":[{"type":"text","text":"regular prompt"}],"messages":[]}`,
			wantChanged: false,
		},
		{
			name:        "billing text outside system unchanged",
			body:        `{"model":"m","messages":[{"role":"user","content":"` + billing + `"}]}`,
			wantChanged: false,
		},
		{
			name:        "empty body unchanged",
			body:        ``,
			wantChanged: false,
		},
		{
			name:        "malformed json unchanged",
			body:        `{"model":"m","system":"` + billing,
			wantChanged: false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			input := []byte(tc.body)
			got, changed := StripBillingHeader(input)
			if changed != tc.wantChanged {
				t.Fatalf("StripBillingHeader() changed = %v, want %v (got=%s)", changed, tc.wantChanged, got)
			}
			if !tc.wantChanged {
				if !bytes.Equal(got, input) {
					t.Fatalf("unchanged body mutated: got %q, want %q", got, input)
				}
				return
			}
			if bytes.Contains(got, []byte(billingHeaderPrefix)) {
				t.Fatalf("billing header still present: %s", got)
			}
			if tc.check != nil {
				tc.check(t, got)
			}
		})
	}
}
