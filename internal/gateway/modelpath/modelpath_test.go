package modelpath

import (
	"errors"
	"testing"
)

func TestParseSlug(t *testing.T) {
	t.Parallel()
	valid := []string{
		"team-chat",
		"openai/gpt-4o",
		"anthropic/claude-sonnet-4-6",
		"gemini/gemini-2.5-pro",
		"accounts/fireworks/models/llama-v3p1-8b-instruct",
		"bedrock/us.anthropic.claude-3-5-sonnet-20241022-v2:0",
		"anthropic/*",
		"team/anthropic/*",
		"a",
	}
	for _, raw := range valid {
		got, ok := ParseSlug(raw)
		if !ok || got != raw {
			t.Errorf("ParseSlug(%q) = (%q, %v), want (%q, true)", raw, got, ok, raw)
		}
	}

	invalid := []string{
		"",
		"/",
		"/openai/gpt-4o",
		"openai/gpt-4o/",
		"openai//gpt-4o",
		"openai/./gpt-4o",
		"openai/../gpt-4o",
		"openai/..",
		"..",
		".",
		"../secret",
		"a..b",
		"openai/gpt-4o ",
		"openai%2Fgpt-4o",
		"anthropic/**",
	}
	for _, raw := range invalid {
		if got, ok := ParseSlug(raw); ok || got != "" {
			t.Errorf("ParseSlug(%q) = (%q, %v), want (\"\", false)", raw, got, ok)
		}
	}
}

func TestParseGeminiAction(t *testing.T) {
	t.Parallel()
	valid := []struct {
		raw        string
		wantSlug   string
		wantAction string
	}{
		{"gemini-2.5-pro:generateContent", "gemini-2.5-pro", "generateContent"},
		{"gemini/gemini-2.5-pro:generateContent", "gemini/gemini-2.5-pro", "generateContent"},
		{"team/gemini/gemini-2.5-pro:streamGenerateContent", "team/gemini/gemini-2.5-pro", "streamGenerateContent"},
		{"bedrock/us.anthropic.claude-3-5-sonnet-20241022-v2:0:countTokens", "bedrock/us.anthropic.claude-3-5-sonnet-20241022-v2:0", "countTokens"},
		{"gemini/embed-001:embedContent", "gemini/embed-001", "embedContent"},
		{"gemini/embed-001:batchEmbedContents", "gemini/embed-001", "batchEmbedContents"},
		{"gemini/gemini-2.5-pro:batchGenerateContent", "gemini/gemini-2.5-pro", "batchGenerateContent"},
	}
	for _, tc := range valid {
		slug, action, ok := ParseGeminiAction(tc.raw)
		if !ok || slug != tc.wantSlug || action != tc.wantAction {
			t.Errorf("ParseGeminiAction(%q) = (%q, %q, %v), want (%q, %q, true)", tc.raw, slug, action, ok, tc.wantSlug, tc.wantAction)
		}
	}

	invalid := []string{
		"",
		"gemini-2.5-pro",
		":generateContent",
		"gemini-2.5-pro:",
		"gemini/gemini-2.5-pro:generateContent/extra",
		"gemini/../secret:generateContent",
		"gemini//pro:generateContent",
		"gemini/:generateContent",
		"/gemini/pro:generateContent",
	}
	for _, raw := range invalid {
		if slug, action, ok := ParseGeminiAction(raw); ok || slug != "" || action != "" {
			t.Errorf("ParseGeminiAction(%q) = (%q, %q, %v), want (\"\", \"\", false)", raw, slug, action, ok)
		}
	}
}

func TestParseBedrockOperation(t *testing.T) {
	t.Parallel()
	valid := []struct {
		raw      string
		wantSlug string
		wantOp   string
	}{
		{"claude-3-5-sonnet/converse", "claude-3-5-sonnet", BedrockConverse},
		{"bedrock/claude-3-5-sonnet/converse", "bedrock/claude-3-5-sonnet", BedrockConverse},
		{"bedrock/claude-3-5-sonnet/converse-stream", "bedrock/claude-3-5-sonnet", BedrockConverseStream},
		{"team/bedrock/us.anthropic.claude-3-5-sonnet-20241022-v2:0/invoke", "team/bedrock/us.anthropic.claude-3-5-sonnet-20241022-v2:0", BedrockInvoke},
		{"bedrock/claude-3-5-sonnet/invoke-with-response-stream", "bedrock/claude-3-5-sonnet", BedrockInvokeStream},
	}
	for _, tc := range valid {
		slug, op, err := ParseBedrockOperation(tc.raw)
		if err != nil || slug != tc.wantSlug || op != tc.wantOp {
			t.Errorf("ParseBedrockOperation(%q) = (%q, %q, %v), want (%q, %q, nil)", tc.raw, slug, op, err, tc.wantSlug, tc.wantOp)
		}
	}

	invalid := []struct {
		raw     string
		wantErr error
	}{
		{"", ErrUnknownOperation},
		{"converse", ErrUnknownOperation},
		{"/converse", ErrUnknownOperation},
		{"bedrock/claude-3-5-sonnet/unknown", ErrUnknownOperation},
		{"bedrock/claude-3-5-sonnet/converse/", ErrUnknownOperation},
		{"bedrock/claude-3-5-sonnet/", ErrUnknownOperation},
		{"bedrock/../secret/converse", ErrInvalidSlug},
		{"bedrock//claude/converse", ErrInvalidSlug},
		{"bedrock/./claude/converse", ErrInvalidSlug},
		{"bad slug/invoke", ErrInvalidSlug},
	}
	for _, tc := range invalid {
		if slug, op, err := ParseBedrockOperation(tc.raw); !errors.Is(err, tc.wantErr) || slug != "" || op != "" {
			t.Errorf("ParseBedrockOperation(%q) = (%q, %q, %v), want (\"\", \"\", %v)", tc.raw, slug, op, err, tc.wantErr)
		}
	}
}
