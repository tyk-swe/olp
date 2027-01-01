package protocols

import (
	"bytes"

	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/protocols/openai"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
)

// DecodeUsage decodes a provider-formatted usage JSON object for the given
// wire format using the canonical protocol usage decoder. It returns (nil, nil)
// when usageJSON is empty/null, the format has no usage codec, or the object
// omits the required token fields for that codec.
func DecodeUsage(format wire.Format, usageJSON []byte) (*wire.Usage, error) {
	trimmed := bytes.TrimSpace(usageJSON)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil, nil
	}
	doc, err := oif.ParseJSON(trimmed, oif.Limits{AllowDuplicateKeys: true})
	if err != nil {
		return nil, protocolError("usage is not valid JSON")
	}
	root := doc.Root()
	switch format {
	case wire.Anthropic:
		return anthropicUsageValue(root)
	case wire.Responses:
		return openai.DecodeResponseUsage(root)
	case wire.Chat, wire.Completions, wire.MistralFIM:
		return openai.DecodeChatUsage(root)
	case wire.Gemini, wire.GeminiStream:
		return geminiUsageValue(root)
	case wire.Bedrock:
		if !wire.Present(root) {
			return nil, nil
		}
		if root.Kind() != oif.Object {
			return nil, protocolError("expected response object")
		}
		obs, err := observedBedrockUsage(root, converseUsageNames, false, false)
		if err != nil {
			return nil, err
		}
		if !obs.InputPresent || !obs.OutputPresent {
			return nil, nil
		}
		return obs.Value, nil
	default:
		return nil, nil
	}
}
