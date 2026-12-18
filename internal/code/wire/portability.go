package wire

import (
	"net/http"
	"slices"

	"github.com/tyk-swe/olp/internal/code"
	"github.com/tyk-swe/olp/internal/domain/oif"
)

func PortableInitialRequest(body []byte, headers http.Header, request code.Request) bool {
	if request.Operation.Name != "responses" && request.Operation.Name != "messages" && request.Operation.Name != "chat" || request.Operation.Identity.Parent != "" || request.PreviousResponse != "" || len(headers.Values("X-Codex-Turn-State")) != 0 {
		return false
	}
	document, err := oif.ParseJSON(body, oif.Limits{MaxBytes: max(MaxBody, len(body))})
	if err != nil {
		return false
	}
	root := document.Root()
	if request.Operation.Name == "chat" {
		return portableInitialChat(root)
	}
	if request.Operation.Name == "messages" {
		if !portableFields(root, "model", "messages", "system", "max_tokens", "stream", "temperature", "top_p", "top_k", "stop_sequences", "metadata", "thinking", "output_config", "context_management", "tools", "tool_choice") {
			return false
		}
	} else if !portableFields(root, "model", "input", "instructions", "stream", "store", "background", "max_output_tokens", "temperature", "top_p", "parallel_tool_calls", "service_tier", "truncation", "max_tool_calls", "safety_identifier", "user", "prompt_cache_key", "prompt_cache_retention", "metadata", "client_metadata", "reasoning", "text", "include", "stream_options", "tools", "tool_choice", "conversation", "previous_response_id", "compaction_trigger") {
		return false
	}
	return !slices.ContainsFunc(root.Members(), func(member oif.Member) bool {
		if request.Operation.Name == "messages" {
			return !portableMessagesField(member)
		}
		return !portableInitialField(member)
	})
}

func portableMessagesField(member oif.Member) bool {
	if member.Value.Kind() == oif.Null {
		return portableInitialField(member)
	}
	switch member.Name {
	case "messages":
		return portableInitialInput(member.Value, code.ProtocolMessages)
	case "system":
		return portableTextContent(member.Value, true)
	case "tools":
		return member.Value.Kind() == oif.Array && !slices.ContainsFunc(member.Value.Elements(), func(tool oif.Value) bool {
			name, _ := field(tool, "name").Text()
			kind, _ := field(tool, "type").Text()
			return name == "" || kind != "" && kind != "custom" ||
				!portableFields(tool, "type", "name", "description", "input_schema", "eager_input_streaming", "cache_control") ||
				field(tool, "input_schema").Kind() != oif.Object || !optionalKind(tool, "type", oif.String) ||
				!optionalKind(tool, "description", oif.String) || !optionalKind(tool, "eager_input_streaming", oif.Boolean) ||
				!optionalKind(tool, "cache_control", oif.Object)
		})
	case "tool_choice":
		typeValue, _ := member.Value.Lookup("type")
		kind, _ := typeValue.Text()
		nameValue, hasName := member.Value.Lookup("name")
		name, _ := nameValue.Text()
		return slices.Contains([]string{"auto", "any", "none", "tool"}, kind) && (kind != "tool" || name != "") && (!hasName || kind == "tool") && portableFields(member.Value, "type", "name", "disable_parallel_tool_use") && !slices.ContainsFunc(member.Value.Members(), func(field oif.Member) bool {
			if field.Name == "disable_parallel_tool_use" {
				return field.Value.Kind() != oif.Boolean
			}
			return field.Value.Kind() != oif.String
		})
	default:
		return portableInitialField(member)
	}
}

func portableInitialField(member oif.Member) bool {
	value := member.Value
	switch member.Name {
	case "client_metadata", "thinking", "output_config", "context_management":
		return value.Kind() == oif.Object
	}
	if value.Kind() == oif.Null && member.Name != "input" && member.Name != "messages" {
		return true
	}
	switch member.Name {
	case "input":
		return portableInitialInput(value, code.ProtocolResponses)
	case "messages":
		return portableInitialInput(value, code.ProtocolChat)
	case "model", "instructions", "service_tier", "truncation", "safety_identifier", "user", "prompt_cache_key", "prompt_cache_retention":
		return value.Kind() == oif.String
	case "stream", "store", "background", "parallel_tool_calls":
		return value.Kind() == oif.Boolean
	case "max_output_tokens", "max_tokens", "max_tool_calls", "temperature", "top_p", "top_k":
		return value.Kind() == oif.Number
	case "metadata":
		return portableObjectValues(value, oif.String)
	case "reasoning":
		return portableFields(value, "effort", "summary") && portableObjectValues(value, oif.String)
	case "text":
		return portableFields(value, "verbosity") && portableObjectValues(value, oif.String)
	case "stream_options":
		return portableFields(value, "include_usage", "include_obfuscation", "reasoning_summary_delivery") &&
			optionalKind(value, "include_usage", oif.Boolean) && optionalKind(value, "include_obfuscation", oif.Boolean) &&
			optionalKind(value, "reasoning_summary_delivery", oif.String)
	case "include", "stop_sequences":
		return value.Kind() == oif.Array && !slices.ContainsFunc(value.Elements(), func(element oif.Value) bool { return element.Kind() != oif.String })
	case "tools":
		return value.Kind() == oif.Array && !slices.ContainsFunc(value.Elements(), func(tool oif.Value) bool {
			return !portableResponsesTool(tool)
		})
	case "tool_choice":
		name, _ := value.Text()
		if value.Kind() == oif.String {
			return slices.Contains([]string{"auto", "none", "required"}, name)
		}
		typeValue, _ := value.Lookup("type")
		typeName, _ := typeValue.Text()
		return typeName == "function" && portableFields(value, "type", "name") && portableObjectValues(value, oif.String)
	default:
		return false
	}
}

func portableObjectValues(value oif.Value, kind oif.Kind) bool {
	return value.Kind() == oif.Object && !slices.ContainsFunc(value.Members(), func(member oif.Member) bool { return member.Value.Kind() != kind })
}

func optionalKind(value oif.Value, name string, kind oif.Kind) bool {
	child, present := value.Lookup(name)
	return !present || child.Kind() == kind
}

func portableResponsesTool(tool oif.Value) bool {
	kind, _ := field(tool, "type").Text()
	switch kind {
	case "web_search":
		return portableFields(tool, "type", "external_web_access") && optionalKind(tool, "external_web_access", oif.Boolean)
	case "namespace":
		nested := field(tool, "tools")
		return portableFields(tool, "type", "name", "description", "tools") &&
			field(tool, "name").Kind() == oif.String && optionalKind(tool, "description", oif.String) &&
			nested.Kind() == oif.Array && !slices.ContainsFunc(nested.Elements(), func(child oif.Value) bool {
			return !portableClientTool(child)
		})
	default:
		return portableClientTool(tool)
	}
}

func portableClientTool(tool oif.Value) bool {
	kind, _ := field(tool, "type").Text()
	switch kind {
	case "function":
		return portableFunction(tool)
	case "custom":
		return portableFields(tool, "type", "name", "description", "format") &&
			field(tool, "name").Kind() == oif.String && optionalKind(tool, "description", oif.String) &&
			optionalKind(tool, "format", oif.Object)
	default:
		return false
	}
}

func portableInitialInput(input oif.Value, protocol code.Protocol) bool {
	if input.Kind() == oif.String {
		return true
	}
	if input.Kind() != oif.Array {
		return false
	}
	for _, item := range input.Elements() {
		kind, _ := item.Lookup("type")
		typeName, _ := kind.Text()
		role, _ := item.Lookup("role")
		roleName, _ := role.Text()
		if item.Kind() != oif.Object || typeName != "" && typeName != "message" || roleName != "user" && roleName != "system" && roleName != "developer" {
			return false
		}
		if protocol == code.ProtocolResponses {
			if !portableFields(item, "role", "content", "type", "id", "internal_chat_message_metadata_passthrough") ||
				!optionalKind(item, "id", oif.String) || !optionalKind(item, "internal_chat_message_metadata_passthrough", oif.Object) {
				return false
			}
		} else if !portableFields(item, "role", "content", "type") {
			return false
		}
		content, _ := item.Lookup("content")
		if !portableTextContent(content, protocol == code.ProtocolMessages) {
			return false
		}
	}
	return true
}

func portableTextContent(content oif.Value, allowCacheControl bool) bool {
	if content.Kind() == oif.String {
		return true
	}
	if content.Kind() != oif.Array {
		return false
	}
	return !slices.ContainsFunc(content.Elements(), func(part oif.Value) bool {
		kind, _ := part.Lookup("type")
		typeName, _ := kind.Text()
		text, _ := part.Lookup("text")
		if typeName != "input_text" && typeName != "text" || text.Kind() != oif.String {
			return true
		}
		if allowCacheControl {
			return !portableFields(part, "type", "text", "cache_control") || !optionalKind(part, "cache_control", oif.Object)
		}
		return !portableFields(part, "type", "text")
	})
}

func portableFields(value oif.Value, allowed ...string) bool {
	return value.Kind() == oif.Object && !slices.ContainsFunc(value.Members(), func(member oif.Member) bool {
		return !slices.Contains(allowed, member.Name)
	})
}

func portableInitialChat(root oif.Value) bool {
	if !portableFields(root, "model", "messages", "stream", "stream_options", "max_tokens", "max_completion_tokens", "temperature", "top_p", "parallel_tool_calls", "tools", "tool_choice", "reasoning_effort") {
		return false
	}
	return !slices.ContainsFunc(root.Members(), func(member oif.Member) bool {
		switch member.Name {
		case "reasoning_effort":
			value, _ := member.Value.Text()
			return !slices.Contains([]string{"low", "medium", "high"}, value)
		case "max_completion_tokens":
			return member.Value.Kind() != oif.Number
		case "tools":
			return member.Value.Kind() != oif.Array || slices.ContainsFunc(member.Value.Elements(), func(tool oif.Value) bool {
				typeValue, _ := tool.Lookup("type")
				kind, _ := typeValue.Text()
				function, _ := tool.Lookup("function")
				return kind != "function" || !portableFields(tool, "type", "function") || !portableFunction(function)
			})
		case "tool_choice":
			if member.Value.Kind() == oif.String || member.Value.Kind() == oif.Null {
				return !portableInitialField(member)
			}
			typeValue, _ := member.Value.Lookup("type")
			kind, _ := typeValue.Text()
			function, _ := member.Value.Lookup("function")
			return kind != "function" || !portableFields(member.Value, "type", "function") || !portableFields(function, "name") || !portableObjectValues(function, oif.String)
		case "stream_options":
			return !portableFields(member.Value, "include_usage") || !portableObjectValues(member.Value, oif.Boolean)
		default:
			return !portableInitialField(member)
		}
	})
}

func portableFunction(function oif.Value) bool {
	return portableFields(function, "type", "name", "description", "parameters", "strict") && !slices.ContainsFunc(function.Members(), func(field oif.Member) bool {
		switch field.Name {
		case "parameters":
			return field.Value.Kind() != oif.Object
		case "strict":
			return field.Value.Kind() != oif.Boolean && field.Value.Kind() != oif.Null
		default:
			return field.Value.Kind() != oif.String
		}
	})
}
