package wire

import (
	"net/http"
	"slices"
	"strings"

	"github.com/tyk-swe/olp/internal/code"
	"github.com/tyk-swe/olp/internal/domain/oif"
)

func ValidateGenericRequest(root oif.Value, headers http.Header, request code.Request) error {
	if !request.Operation.Identity.Generic() {
		return nil
	}
	if hasHeader(headers, "X-Codex-Turn-State") || request.PreviousResponse != "" && !strings.HasPrefix(request.Operation.Identity.Conversation, "olp:affinity/") {
		return code.Refuse(409, "code_parent_unresolved")
	}
	if stateField(root, "conversation", "container", "context_management") || request.Operation.Name != "responses" && stateField(root, "previous_response_id") {
		return code.Refuse(409, "code_parent_unresolved")
	}
	switch request.Operation.Name {
	case "responses":
		if stateField(root, "prompt") || stateContent(field(root, "input")) || stateContent(field(root, "instructions")) {
			return code.Refuse(409, "code_parent_unresolved")
		}
	case "messages":
		if stateContent(field(root, "messages")) || stateContent(field(root, "system")) {
			return code.Refuse(409, "code_parent_unresolved")
		}
	case string(code.ProtocolChat):
		if stateContent(field(root, "messages")) {
			return code.Refuse(409, "code_parent_unresolved")
		}
	default:
		return code.Refuse(409, "code_parent_unresolved")
	}
	if slices.ContainsFunc(field(root, "tools").Elements(), stateTool) {
		return code.Refuse(409, "code_parent_unresolved")
	}
	return nil
}

func stateTool(tool oif.Value) bool {
	if stateField(tool, "vector_store_ids", "container", "file_id") {
		return true
	}
	kind, _ := field(tool, "type").Text()
	if kind == "file_search" || kind == "code_interpreter" {
		return true
	}
	return kind == "" && field(tool, "name").Kind() != oif.String
}

func stateContent(value oif.Value) bool {
	if value.Kind() == oif.Array {
		return slices.ContainsFunc(value.Elements(), stateContent)
	}
	if value.Kind() != oif.Object {
		return false
	}
	kind, _ := field(value, "type").Text()
	switch kind {
	case "", "message", "tool_result":
		return stateContent(field(value, "content"))
	case "text", "input_text", "output_text", "tool_use", "function_call", "custom_tool_call",
		"image_url", "thinking", "redacted_thinking", "reasoning", "refusal", "input_audio", "compaction_trigger":
		return false
	case "function_call_output", "custom_tool_call_output":
		return stateContent(field(value, "output"))
	case "input_image", "input_file":
		return stateField(value, "file_id")
	case "file":
		return stateField(value, "file_id") || stateField(field(value, "file"), "file_id")
	case "image", "document":
		source := field(value, "source")
		typeName, _ := field(source, "type").Text()
		if typeName == "content" {
			return stateField(source, "file_id") || stateContent(field(source, "content"))
		}
		return typeName != "base64" && typeName != "url" && typeName != "text" || stateField(source, "file_id")
	default:
		return true
	}
}

func stateField(value oif.Value, names ...string) bool {
	return slices.ContainsFunc(names, func(name string) bool {
		kind := field(value, name).Kind()
		return kind != oif.Absent && kind != oif.Null
	})
}
