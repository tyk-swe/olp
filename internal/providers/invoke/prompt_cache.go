package invoke

import (
	"cmp"
	"encoding/json"
	"errors"
	"slices"
	"strconv"

	"github.com/tyk-swe/olp/internal/connectors"
	"github.com/tyk-swe/olp/internal/domain/cache"
	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
)

const promptCacheReason = "declared provider prompt-cache policy"

// ApplyPromptCache changes only omitted provider controls. It runs as part of
// transformed preparation, before input inspection and token estimation.
func ApplyPromptCache(inv Invocation, config connectors.Config, policy *cache.PromptPolicy, key string) (Invocation, error) {
	if policy == nil {
		return inv, nil
	}
	source := inv.Prepared.Document()
	root := source.Root()
	if root.Kind() != oif.Object {
		return inv, errors.New("prompt cache requires a JSON object request")
	}
	var changes []oif.Change
	if (inv.Wire == wire.Chat || inv.Wire == wire.Responses) && (config.Kind == "openai" || config.Kind == "azure_openai") {
		changes = openAIPromptCacheChanges(root, key)
	} else if inv.Wire == wire.Anthropic && (config.Kind == "anthropic" || config.Kind == "vertex_ai" || config.Kind == "bedrock") {
		changes = anthropicPromptCacheChanges(root, policy)
	}
	if len(changes) == 0 {
		return inv, nil
	}
	doc, err := oif.Apply(source, changes)
	if err != nil {
		return inv, err
	}
	p, err := oif.PrepareDestination(inv.Prepared.Request(), inv.Prepared.Descriptor(), doc, oif.ExplicitTransform, promptCacheReason)
	if err != nil {
		return inv, err
	}
	inv.Prepared = p.WithProvenance(inv.Prepared.Provenance()...)
	return inv, nil
}

func openAIPromptCacheChanges(root oif.Value, key string) []oif.Change {
	if key == "" {
		return nil
	}
	if _, exists := root.Lookup("prompt_cache_key"); exists {
		return nil
	}
	encoded, _ := json.Marshal(key)
	return []oif.Change{{
		Pointer: "/prompt_cache_key",
		Value:   string(encoded),
		Origin:  oif.ExplicitTransform,
		Reason:  promptCacheReason,
	}}
}

func anthropicPromptCacheChanges(root oif.Value, policy *cache.PromptPolicy) []oif.Change {
	positions := policy.Positions
	if len(positions) == 0 {
		positions = []string{"system", "tools", "last_user"}
	}
	ttl := policy.TTL
	if ttl == "" {
		ttl = "5m"
	}
	controlBytes, _ := json.Marshal(map[string]string{"type": "ephemeral", "ttl": ttl})
	control := string(controlBytes)
	// Respect caller-owned breakpoints and the provider's four-breakpoint
	// limit. A caller's top-level automatic policy owns all insertion.
	used, insertable := breakpointBudget(root, ttl)
	if !insertable {
		return nil
	}
	var changes []oif.Change
	if slices.Contains(positions, "tools") && used < 4 {
		if change, ok := toolBreakpointChange(root, control); ok {
			changes = append(changes, change)
			used++
		}
	}
	if slices.Contains(positions, "system") && used < 4 {
		if change, ok := systemBreakpointChange(root, control); ok {
			changes = append(changes, change)
			used++
		}
	}
	if slices.Contains(positions, "last_user") && used < 4 {
		if change, ok := lastUserBreakpointChange(root, control); ok {
			changes = append(changes, change)
		}
	}
	return changes
}

func toolBreakpointChange(root oif.Value, control string) (oif.Change, bool) {
	tools, ok := root.Lookup("tools")
	if !ok || tools.Kind() != oif.Array || tools.Len() == 0 {
		return oif.Change{}, false
	}
	lastIdx := tools.Len() - 1
	last := tools.Elem(lastIdx)
	if last.Kind() != oif.Object {
		return oif.Change{}, false
	}
	if _, exists := last.Lookup("cache_control"); exists {
		return oif.Change{}, false
	}
	return oif.Change{
		Pointer: "/tools/" + strconv.Itoa(lastIdx) + "/cache_control",
		Value:   control,
		Origin:  oif.ExplicitTransform,
		Reason:  promptCacheReason,
	}, true
}

func systemBreakpointChange(root oif.Value, control string) (oif.Change, bool) {
	system, ok := root.Lookup("system")
	if !ok {
		return oif.Change{}, false
	}
	if system.Kind() == oif.String {
		text, _ := system.Chars()
		if text == "" {
			return oif.Change{}, false
		}
		return oif.Change{
			Pointer: "/system",
			Value:   `[{"type":"text","text":` + system.Raw() + `,"cache_control":` + control + `}]`,
			Origin:  oif.ExplicitTransform,
			Reason:  promptCacheReason,
		}, true
	}
	if system.Kind() != oif.Array || system.Len() == 0 {
		return oif.Change{}, false
	}
	lastIdx := system.Len() - 1
	last := system.Elem(lastIdx)
	if last.Kind() != oif.Object {
		return oif.Change{}, false
	}
	if _, exists := last.Lookup("cache_control"); exists {
		return oif.Change{}, false
	}
	return oif.Change{
		Pointer: "/system/" + strconv.Itoa(lastIdx) + "/cache_control",
		Value:   control,
		Origin:  oif.ExplicitTransform,
		Reason:  promptCacheReason,
	}, true
}

func lastUserBreakpointChange(root oif.Value, control string) (oif.Change, bool) {
	messages, ok := root.Lookup("messages")
	if !ok || messages.Kind() != oif.Array {
		return oif.Change{}, false
	}
	for i := messages.Len() - 1; i >= 0; i-- {
		message := messages.Elem(i)
		if message.Kind() != oif.Object {
			continue
		}
		role, _ := message.Lookup("role")
		if text, ok := role.Chars(); !ok || text != "user" {
			continue
		}
		content, ok := message.Lookup("content")
		if !ok {
			break
		}
		if content.Kind() == oif.String {
			return oif.Change{
				Pointer: "/messages/" + strconv.Itoa(i) + "/content",
				Value:   `[{"type":"text","text":` + content.Raw() + `,"cache_control":` + control + `}]`,
				Origin:  oif.ExplicitTransform,
				Reason:  promptCacheReason,
			}, true
		}
		if content.Kind() == oif.Array && content.Len() > 0 {
			lastIdx := content.Len() - 1
			last := content.Elem(lastIdx)
			if last.Kind() == oif.Object {
				if _, exists := last.Lookup("cache_control"); !exists {
					return oif.Change{
						Pointer: "/messages/" + strconv.Itoa(i) + "/content/" + strconv.Itoa(lastIdx) + "/cache_control",
						Value:   control,
						Origin:  oif.ExplicitTransform,
						Reason:  promptCacheReason,
					}, true
				}
			}
		}
		break
	}
	return oif.Change{}, false
}

// Mixing TTLs requires ordering the long-lived breakpoints before the short
// ones. Leave a caller's different TTL entirely in charge instead of inserting
// a breakpoint that could invalidate that ordering.
func breakpointBudget(root oif.Value, ttl string) (int, bool) {
	if _, automatic := root.Lookup("cache_control"); automatic {
		return 0, false
	}
	tools, _ := root.Lookup("tools")
	count, ok := cacheControls(tools, ttl)
	if !ok {
		return 0, false
	}
	system, _ := root.Lookup("system")
	n, ok := cacheControls(system, ttl)
	if !ok {
		return 0, false
	}
	count += n
	messages, _ := root.Lookup("messages")
	if messages.Kind() == oif.Array {
		for i := range messages.Len() {
			content, _ := messages.Elem(i).Lookup("content")
			n, ok := cacheControls(content, ttl)
			if !ok {
				return 0, false
			}
			count += n
		}
	}
	return count, true
}

func cacheControls(blocks oif.Value, ttl string) (int, bool) {
	if blocks.Kind() != oif.Array {
		return 0, true
	}
	count := 0
	for i := range blocks.Len() {
		block := blocks.Elem(i)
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
			nested, ok := cacheControls(content, ttl)
			if !ok {
				return 0, false
			}
			count += nested
		}
	}
	return count, true
}
