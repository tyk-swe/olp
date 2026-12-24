package cloak

import (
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
