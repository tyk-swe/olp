package protocols

import (
	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
)

func ReasoningVisibility(target wire.Format, caller *wire.Request) bool {
	if target == wire.Chat {
		return true
	}
	if target != wire.Gemini && target != wire.GeminiStream || caller == nil {
		return false
	}
	if caller.Family != wire.Gemini && caller.Family != wire.GeminiStream {
		return false
	}
	thinking, ok := caller.OIF().Document().Lookup("/generationConfig/thinkingConfig")
	if !ok || thinking.Kind() != oif.Object {
		return false
	}
	include, ok := thinking.Lookup("includeThoughts")
	if !ok || include.Raw() != "true" {
		return false
	}
	zeroBudget, hasBudget := valueCount(field(thinking, "thinkingBudget"))
	return !hasBudget || zeroBudget != 0 || presentValue(field(thinking, "thinkingLevel"))
}
