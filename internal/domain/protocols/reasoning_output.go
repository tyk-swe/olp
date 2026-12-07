package protocols

import (
	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
)

func ReasoningVisibility(target wire.Format, caller *wire.Request) bool {
	if target == wire.Chat {
		if caller != nil && caller.Family == wire.Chat {
			if effort, ok := wire.FieldString(caller.OIF().Document().Root(), "reasoning_effort"); ok && effort == "none" {
				return false
			}
		}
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
	zeroBudget, hasBudget := wire.Count(wire.Field(thinking, "thinkingBudget"))
	return !hasBudget || zeroBudget != 0 || wire.Present(wire.Field(thinking, "thinkingLevel"))
}
