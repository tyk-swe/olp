package providerinvoke

import (
	"cmp"
	"encoding/json"
	"errors"
	"slices"

	"github.com/tyk-swe/olp/internal/connectors"
	"github.com/tyk-swe/olp/internal/domain/cachepolicy"
	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
)

// ApplyPromptCache changes only omitted provider controls. It runs as part of
// transformed preparation, before input inspection and token estimation.
func ApplyPromptCache(inv Invocation, config connectors.Config, policy *cachepolicy.PromptPolicy, key string) (Invocation, error) {
	if policy == nil {
		return inv, nil
	}
	source := inv.Prepared.Document()
	if source.Root().Kind() != oif.Object {
		return inv, errors.New("prompt cache requires a JSON object request")
	}
	root := source.Fields()
	changed := false
	if (inv.Wire == wire.Chat || inv.Wire == wire.Responses) && (config.Kind == "openai" || config.Kind == "azure_openai") {
		changed = applyOpenAIPromptCache(root, key)
	} else if inv.Wire == wire.Anthropic && (config.Kind == "anthropic" || config.Kind == "vertex_ai" || config.Kind == "bedrock") {
		changed = applyAnthropicPromptCache(root, source.Root(), policy)
	}
	if !changed {
		return inv, nil
	}
	body, err := json.Marshal(root)
	if err != nil {
		return inv, err
	}
	doc, err := oif.ParseJSON(body, inv.Prepared.Document().Limits())
	if err != nil {
		return inv, err
	}
	p, err := oif.PrepareDestination(inv.Prepared.Request(), inv.Prepared.Descriptor(), doc, oif.ExplicitTransform, "declared provider prompt-cache policy")
	if err != nil {
		return inv, err
	}
	inv.Prepared = p.WithProvenance(inv.Prepared.Provenance()...)
	return inv, nil
}

func applyOpenAIPromptCache(root map[string]json.RawMessage, key string) bool {
	if _, exists := root["prompt_cache_key"]; exists || key == "" {
		return false
	}
	root["prompt_cache_key"], _ = json.Marshal(key)
	return true
}

func applyAnthropicPromptCache(root map[string]json.RawMessage, source oif.Value, policy *cachepolicy.PromptPolicy) bool {
	positions := policy.Positions
	if len(positions) == 0 {
		positions = []string{"system", "tools", "last_user"}
	}
	ttl := policy.TTL
	if ttl == "" {
		ttl = "5m"
	}
	control, _ := json.Marshal(map[string]string{"type": "ephemeral", "ttl": ttl})
	// Respect caller-owned breakpoints and the provider's four-breakpoint
	// limit. A caller's top-level automatic policy owns all insertion.
	used, insertable := breakpointBudget(source, ttl)
	if !insertable {
		return false
	}
	changed := false
	if slices.Contains(positions, "tools") && used < 4 && markToolBreakpoint(root, control) {
		changed = true
		used++
	}
	if slices.Contains(positions, "system") && used < 4 && markSystemBreakpoint(root, control) {
		changed = true
		used++
	}
	if slices.Contains(positions, "last_user") && used < 4 && markLastUserBreakpoint(root, control) {
		changed = true
	}
	return changed
}

func markToolBreakpoint(root map[string]json.RawMessage, control json.RawMessage) bool {
	var blocks []map[string]json.RawMessage
	if json.Unmarshal(root["tools"], &blocks) != nil || !markLast(blocks, control) {
		return false
	}
	root["tools"], _ = json.Marshal(blocks)
	return true
}

func markSystemBreakpoint(root map[string]json.RawMessage, control json.RawMessage) bool {
	blocks := promptBlocks(root["system"], false)
	if !markLast(blocks, control) {
		return false
	}
	root["system"], _ = json.Marshal(blocks)
	return true
}

func markLastUserBreakpoint(root map[string]json.RawMessage, control json.RawMessage) bool {
	var messages []map[string]json.RawMessage
	if json.Unmarshal(root["messages"], &messages) != nil {
		return false
	}
	for i := len(messages) - 1; i >= 0; i-- {
		if string(messages[i]["role"]) != `"user"` {
			continue
		}
		blocks := promptBlocks(messages[i]["content"], true)
		if markLast(blocks, control) {
			messages[i]["content"], _ = json.Marshal(blocks)
			root["messages"], _ = json.Marshal(messages)
			return true
		}
		break
	}
	return false
}

func promptBlocks(raw json.RawMessage, allowEmptyText bool) []map[string]json.RawMessage {
	var text string
	if json.Unmarshal(raw, &text) == nil && (allowEmptyText || text != "") {
		encoded, _ := json.Marshal(text)
		return []map[string]json.RawMessage{{"type": json.RawMessage(`"text"`), "text": encoded}}
	}
	var blocks []map[string]json.RawMessage
	_ = json.Unmarshal(raw, &blocks)
	return blocks
}

// Mixing TTLs requires ordering the long-lived breakpoints before the short
// ones. Leave a caller's different TTL entirely in charge instead of inserting
// a breakpoint that could invalidate that ordering.
func breakpointBudget(root oif.Value, ttl string) (int, bool) {
	if _, automatic := root.Lookup("cache_control"); automatic {
		return 0, false
	}
	tools, _ := root.Lookup("tools")
	system, _ := root.Lookup("system")
	count, ok := cacheControls(slices.Concat(tools.Elements(), system.Elements()), ttl)
	if !ok {
		return 0, false
	}
	messages, _ := root.Lookup("messages")
	for _, message := range messages.Elements() {
		content, _ := message.Lookup("content")
		n, ok := cacheControls(content.Elements(), ttl)
		if !ok {
			return 0, false
		}
		count += n
	}
	return count, true
}

func cacheControls(blocks []oif.Value, ttl string) (int, bool) {
	count := 0
	for _, block := range blocks {
		control, exists := block.Lookup("cache_control")
		if exists {
			callerTTL, _ := control.Lookup("ttl")
			text, _ := callerTTL.Chars()
			if control.Kind() != oif.Object || cmp.Or(text, "5m") != ttl {
				return 0, false
			}
			count++
		}
		kind, _ := block.Lookup("type")
		switch text, _ := kind.Chars(); text {
		case "tool_result", "search_result", "mcp_tool_result":
			content, _ := block.Lookup("content")
			nested, ok := cacheControls(content.Elements(), ttl)
			if !ok {
				return 0, false
			}
			count += nested
		}
	}
	return count, true
}

func markLast(blocks []map[string]json.RawMessage, control json.RawMessage) bool {
	if len(blocks) == 0 {
		return false
	}
	last := blocks[len(blocks)-1]
	if last == nil {
		return false
	}
	if _, ok := last["cache_control"]; ok {
		return false
	}
	last["cache_control"] = control
	return true
}
