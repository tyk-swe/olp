package protocols

import (
	"slices"

	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/domain/vendors"
)

func ReasoningVisibility(target wire.Format, caller *wire.Request) bool {
	switch target {
	case wire.Chat, wire.Responses, wire.Anthropic, wire.Gemini, wire.GeminiStream:
	default:
		return false
	}
	if caller == nil || caller.Family != target {
		return true
	}
	doc := caller.OIF().Document()
	switch target {
	case wire.Chat:
		return wire.StringValue(wire.Field(doc.Root(), "reasoning_effort")) != "none"
	case wire.Responses:
		reasoning, _ := doc.Lookup("/reasoning")
		return wire.StringValue(wire.Field(reasoning, "effort")) != "none"
	case wire.Anthropic:
		thinking, _ := doc.Lookup("/thinking")
		return wire.StringValue(wire.Field(thinking, "type")) != "disabled" && wire.StringValue(wire.Field(thinking, "display")) != "omitted"
	default:
		thinking, _ := doc.Lookup("/generationConfig/thinkingConfig")
		budget, set := wire.Count(wire.Field(thinking, "thinkingBudget"))
		return wire.Field(thinking, "includeThoughts").Raw() != "false" && (!set || budget != 0 || wire.Present(wire.Field(thinking, "thinkingLevel")))
	}
}

func HasReplayOutput(family wire.Format, root oif.Value, vendor string) bool {
	switch family {
	case wire.Chat:
		for _, choice := range wire.Field(root, "choices").Elements() {
			for _, key := range []string{"message", "delta"} {
				v := wire.Field(choice, key)
				if wire.Present(wire.Field(v, "encrypted_content")) || wire.Present(wire.Field(v, "reasoning_details")) || vendors.ChatReasoning(vendor) != vendors.NoReasoningHistory && wire.Present(wire.Field(v, "reasoning_content")) {
					return true
				}
			}
		}
	case wire.Responses:
		if wire.Present(wire.Field(wire.Field(root, "item"), "encrypted_content")) {
			return true
		}
		for _, v := range []oif.Value{root, wire.Field(root, "response")} {
			for _, item := range wire.Field(v, "output").Elements() {
				if wire.Present(wire.Field(item, "encrypted_content")) {
					return true
				}
			}
		}
	case wire.Anthropic:
		if wire.Present(wire.Field(wire.Field(root, "delta"), "signature")) {
			return true
		}
		signed := func(b oif.Value) bool {
			return fieldText(b, "type") == "redacted_thinking" || wire.Present(wire.Field(b, "signature"))
		}
		return signed(wire.Field(root, "content_block")) || slices.ContainsFunc(wire.Field(root, "content").Elements(), signed)
	case wire.Gemini:
		for _, candidate := range wire.Field(root, "candidates").Elements() {
			for _, part := range wire.Field(wire.Field(candidate, "content"), "parts").Elements() {
				if wire.Present(wire.Field(part, "thoughtSignature")) || wire.Present(wire.Field(part, "thought_signature")) {
					return true
				}
			}
		}
	case wire.Bedrock:
		signed := func(b oif.Value) bool { return wire.Present(wire.Field(b, "reasoningContent")) }
		message := wire.Field(wire.Field(root, "output"), "message")
		return signed(wire.Field(root, "delta")) || slices.ContainsFunc(wire.Field(message, "content").Elements(), signed)
	}
	return false
}
