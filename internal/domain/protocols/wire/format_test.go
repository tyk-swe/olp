package wire

import "testing"

func TestCountDescriptorsUseTokenAccounting(t *testing.T) {
	for _, format := range []Format{InputTokens, AnthropicCount, GeminiCount, BedrockCount} {
		if got := Descriptor(format, false).Operation.ID; got != "token_count" {
			t.Fatalf("%s descriptor operation %q, want token_count", format, got)
		}
	}
}
