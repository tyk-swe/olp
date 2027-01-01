package interaction

import (
	"slices"
	"strconv"

	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
)

type requestState struct {
	queued               bool
	retained             bool
	referenced           bool
	unsupportedReference bool
}

func applyStateObligations(document oif.Document, encodedWire wire.Format, context Context, base oif.Obligations) (oif.Obligations, error) {
	root := document.Root()
	state, err := inspectRequestState(root, encodedWire, context)
	if err != nil {
		return oif.Obligations{}, err
	}
	obligations, err := resolveStateObligations(state, encodedWire, context, base)
	if err != nil {
		return oif.Obligations{}, err
	}
	tools, err := declaredClientTools(root, encodedWire, context)
	if err != nil {
		return oif.Obligations{}, err
	}
	if tools {
		obligations.Effects = append(obligations.Effects, "client_tool_call")
	}
	return obligations, nil
}

func inspectRequestState(root oif.Value, encodedWire wire.Format, context Context) (requestState, error) {
	background, _ := root.Lookup("background")
	queued := background.Raw() == "true"
	if queued && (encodedWire != wire.Responses || member(root, "store").Raw() == "false") {
		return requestState{}, incompatible("state_carrier", "/background", "durable_lifecycle", "Background Responses require retained native state.")
	}
	retained := retainsProviderState(root, encodedWire, queued)
	referenced, conversationRetained, unsupportedReference, err := inspectStateReferences(root, context)
	if err != nil {
		return requestState{}, err
	}
	return requestState{
		queued:               queued,
		retained:             retained || conversationRetained,
		referenced:           referenced,
		unsupportedReference: unsupportedReference,
	}, nil
}

func retainsProviderState(root oif.Value, encodedWire wire.Format, queued bool) bool {
	if queued {
		return true
	}
	if encodedWire != wire.Responses {
		return member(root, "store").Raw() == "true"
	}
	store, present := root.Lookup("store")
	return !present || store.Kind() == oif.Null || store.Raw() != "false"
}

func inspectStateReferences(root oif.Value, context Context) (referenced, retains, unsupported bool, err error) {
	for _, name := range [...]string{"previous_response_id", "conversation"} {
		value, present := root.Lookup(name)
		if !present || value.Kind() == oif.Null {
			continue
		}
		referenced = true
		if name != "previous_response_id" && !stateReferenceResolved(name, value, context.ResolvedResources) {
			unsupported = true
		}
		if name == "conversation" {
			retains = true
		}
		if context.RequiredServing == nil {
			return false, false, false, incompatible("resource_affinity", "/"+name, "resolved_resource_affinity", "Provider resources require resolved historical serving authority.")
		}
	}
	for _, cache := range wire.GeminiCacheReferences(root) {
		referenced = true
		if !pointerReferenceResolved(cache.Pointer, cache.Value, context.ResolvedResources) {
			unsupported = true
		}
		if context.RequiredServing == nil {
			return false, false, false, incompatible("resource_affinity", cache.Pointer, "resolved_resource_affinity", "Provider resources require resolved historical serving authority.")
		}
	}
	return referenced, retains, unsupported, nil
}

func stateReferenceResolved(name string, value oif.Value, resolved map[string]string) bool {
	pointer := "/" + name
	target := value
	if name == "conversation" && value.Kind() == oif.Object {
		pointer += "/id"
		target, _ = value.Lookup("id")
	}
	return pointerReferenceResolved(pointer, target, resolved)
}

func pointerReferenceResolved(pointer string, target oif.Value, resolved map[string]string) bool {
	id, valid := target.Text()
	return valid && resolved[pointer] != "" && resolved[pointer] == id
}

func resolveStateObligations(state requestState, encodedWire wire.Format, context Context, base oif.Obligations) (oif.Obligations, error) {
	next := base
	next.Effects = slices.Clone(base.Effects)
	if state.queued {
		next.Submission = "queued"
	}
	if state.retained || state.referenced {
		if !context.AllowProviderState {
			return oif.Obligations{}, incompatible("policy_conflict", "/store", "provider_state_authorization", "The native invocation retains or reads provider state but the caller does not permit it.")
		}
		var err error
		next, err = applyProviderStateContract(next, state, encodedWire, context)
		if err != nil {
			return oif.Obligations{}, err
		}
	}
	if !state.referenced && len(context.ResolvedResources) > 0 {
		next.Effects = append(next.Effects, "resource_read")
	}
	return next, nil
}

func applyProviderStateContract(base oif.Obligations, state requestState, encodedWire wire.Format, context Context) (oif.Obligations, error) {
	next := base
	isGeminiCacheRead := (encodedWire == wire.Gemini || encodedWire == wire.GeminiStream) && !state.retained && state.referenced && !state.unsupportedReference
	if isGeminiCacheRead {
		next.Effects = append(next.Effects, "resource_read")
		return next, nil
	}
	if encodedWire != wire.Responses || !context.RetainedResponses || state.unsupportedReference {
		return oif.Obligations{}, incompatible("state_carrier", "/resources", "historical_resource_contract", "Provider-retained strict continuation requires a qualified historical serving and resource reconstruction contract.")
	}
	next.Lifetime = "durable"
	next.Continuation = "native_response_resource"
	if state.retained {
		next.Effects = append(next.Effects, "resource_mutation")
	}
	if state.referenced {
		next.Effects = append(next.Effects, "resource_read")
	}
	return next, nil
}

func rejectHostedTool() error {
	return incompatible("state_carrier", "/tools", "hosted_tool_effects", "Provider-hosted or unregistered tool effects require a separately qualified lifecycle contract.")
}

func declaredClientTools(root oif.Value, encodedWire wire.Format, context Context) (bool, error) {
	hasTools, err := hasDeclaredToolsField(root, encodedWire, context.ResolvedResources)
	if err != nil {
		return false, err
	}
	hasBedrock, err := hasDeclaredBedrockTools(root, encodedWire)
	if err != nil {
		return false, err
	}
	if hasTools || hasBedrock {
		return true, nil
	}
	for _, name := range [...]string{"messages", "contents", "input"} {
		if hasToolHistory(member(root, name)) {
			return true, nil
		}
	}
	return false, nil
}

func hasDeclaredToolsField(root oif.Value, encodedWire wire.Format, resolved map[string]string) (bool, error) {
	tools, present := root.Lookup("tools")
	if !present || tools.Kind() == oif.Null {
		return false, nil
	}
	if tools.Kind() != oif.Array {
		return false, rejectHostedTool()
	}
	client := false
	for index := range tools.Len() {
		matched, err := isDeclaredClientTool(tools.Elem(index), index, encodedWire, resolved)
		if err != nil {
			return false, err
		}
		if matched {
			client = true
		}
	}
	return client, nil
}

func isDeclaredClientTool(tool oif.Value, index int, encodedWire wire.Format, resolved map[string]string) (bool, error) {
	kind := valueText(member(tool, "type"))
	switch encodedWire {
	case wire.Chat, wire.Responses:
		if encodedWire == wire.Responses && kind == "file_search" {
			return false, validateFileSearchVectorStores(tool, index, resolved)
		}
		return kind == "function", nil
	case wire.Anthropic:
		return (kind == "" || kind == "custom") && member(tool, "name").Kind() == oif.String, nil
	case wire.Gemini, wire.GeminiStream:
		return member(tool, "functionDeclarations").Kind() == oif.Array ||
			member(tool, "function_declarations").Kind() == oif.Array, nil
	default:
		return false, nil
	}
}

func validateFileSearchVectorStores(tool oif.Value, index int, resolved map[string]string) error {
	ids := member(tool, "vector_store_ids")
	if ids.Kind() != oif.Array || len(resolved) == 0 {
		return nil
	}
	prefix := "/tools/" + strconv.Itoa(index) + "/vector_store_ids/"
	for i := range ids.Len() {
		pointer := prefix + strconv.Itoa(i)
		text, valid := ids.Elem(i).Text()
		if !valid || text == "" || (resolved[pointer] != "" && resolved[pointer] != text) {
			return rejectHostedTool()
		}
	}
	return nil
}

func hasDeclaredBedrockTools(root oif.Value, encodedWire wire.Format) (bool, error) {
	if encodedWire != wire.Bedrock {
		return false, nil
	}
	config, present := root.Lookup("toolConfig")
	if !present || config.Kind() == oif.Null {
		return false, nil
	}
	tools, present := config.Lookup("tools")
	if !present {
		return false, nil
	}
	if tools.Kind() != oif.Array {
		return false, rejectHostedTool()
	}
	for i := range tools.Len() {
		if member(tools.Elem(i), "toolSpec").Kind() == oif.Object {
			return true, nil
		}
	}
	return false, nil
}

func hasToolHistory(value oif.Value) bool {
	switch value.Kind() {
	case oif.Object:
		for i := range value.Len() {
			m := value.MemberAt(i)
			if isToolHistoryMember(m) || hasToolHistory(m.Value) {
				return true
			}
		}
	case oif.Array:
		for i := range value.Len() {
			if hasToolHistory(value.Elem(i)) {
				return true
			}
		}
	}
	return false
}

func isToolHistoryMember(m oif.Member) bool {
	switch m.Name {
	case "tool_calls", "function_call", "functionCall", "functionResponse", "function_response", "toolUse", "toolResult":
		return true
	case "type":
		switch valueText(m.Value) {
		case "tool_use", "tool_result", "function_call", "function_call_output":
			return true
		}
	}
	return false
}
