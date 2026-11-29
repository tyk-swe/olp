package codewire

import (
	"net/http"
	"strconv"

	"github.com/tyk-swe/olp/internal/codemode"
	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
)

func ClassifyResponses(body []byte, headers http.Header, path string, websocket bool) (codemode.Request, error) {
	return ClassifyResponsesWith(body, path, websocket, func(root oif.Value) (codemode.Identity, error) {
		return codexIdentityFrom(headers, root)
	}, headers)
}

func ClassifyResponsesWith(body []byte, path string, websocket bool, identity func(oif.Value) (codemode.Identity, error), headers http.Header) (codemode.Request, error) {
	var request codemode.Request
	document, err := oif.ParseJSON(body, oif.Limits{MaxBytes: MaxBody})
	if err != nil || document.Root().Kind() != oif.Object {
		return request, codemode.Refuse(400, "code_body_invalid")
	}
	root := document.Root()
	conversation := field(root, "conversation")
	if conversation.Kind() != oif.Absent && conversation.Kind() != oif.Null {
		return request, codemode.Refuse(409, "code_parent_unresolved")
	}
	compact := false
	for _, item := range field(root, "input").Elements() {
		kind, _ := field(item, "type").Text()
		compact = compact || kind == "compaction_trigger"
		_, hasID := item.Lookup("id")
		if wire.IsResponsesItemReference(kind, hasID) {
			return request, codemode.Refuse(409, "code_parent_unresolved")
		}
	}
	model, ok := field(root, "model").Text()
	if !ok || codemode.ValidateModels([]string{model}) != nil {
		return request, codemode.Refuse(400, "code_model_invalid")
	}
	opName, err := responsesOperationName(root, path, compact, websocket)
	if err != nil {
		return request, err
	}
	request.Operation.Name = opName
	for _, name := range []string{"background", "store"} {
		value := field(root, name)
		if value.Kind() != oif.Absent && value.Kind() != oif.Boolean {
			return request, codemode.Refuse(400, "code_body_invalid")
		}
		if name == "background" && value.Raw() == "true" {
			return request, codemode.Refuse(422, "code_operation_unsupported")
		}
	}
	request.Operation.Model = model
	identified, err := identity(root)
	if err != nil {
		return request, err
	}
	request.Operation.Identity = identified
	previous := field(root, "previous_response_id")
	if previous.Kind() != oif.Absent && previous.Kind() != oif.Null {
		request.PreviousResponse, ok = previous.Text()
		if !ok || (codemode.Identity{Conversation: request.PreviousResponse}).Validate() != nil {
			return request, codemode.Refuse(400, "code_reference_invalid")
		}
	}
	if err := ValidateGenericRequest(root, headers, request); err != nil {
		return request, err
	}
	request.Estimate = max(1, int64(len(body))/4)
	if capValue, err := strconv.ParseInt(field(root, "max_output_tokens").Raw(), 10, 64); err == nil && capValue > 0 && capValue <= 1<<32 {
		request.OutputCap = capValue
		request.Estimate += capValue
	}
	return request, nil
}

func responsesOperationName(root oif.Value, path string, compact, websocket bool) (string, error) {
	name := "responses"
	if path == "responses/compact" && !websocket || path == "responses" && compact {
		name = "compact"
	} else if path != "responses" {
		return "", codemode.Refuse(400, "code_operation_unsupported")
	}
	if !websocket {
		return name, nil
	}
	typ, _ := field(root, "type").Text()
	if typ != "response.create" {
		return "", codemode.Refuse(400, "code_operation_unsupported")
	}
	generate := field(root, "generate")
	if generate.Kind() != oif.Absent && generate.Kind() != oif.Boolean {
		return "", codemode.Refuse(400, "code_body_invalid")
	}
	if generate.Raw() == "false" {
		return "prewarm", nil
	}
	return name, nil
}

func CodexConnectionIdentity(headers http.Header) (codemode.Identity, error) {
	return codexIdentityFrom(headers, oif.Value{})
}

func codexIdentityFrom(headers http.Header, root oif.Value) (codemode.Identity, error) {
	if identity, generic, err := GenericIdentity(headers, root, CodexIdentity); generic || err != nil {
		return identity, err
	}
	var result codemode.Identity
	metadata := field(root, "client_metadata")
	if metadata.Kind() != oif.Absent && metadata.Kind() != oif.Null && metadata.Kind() != oif.Object {
		return result, codemode.Refuse(400, "code_identity_invalid")
	}
	merge := func(target *string, value string) bool {
		if value == "" {
			return true
		}
		if *target != "" && *target != value {
			return false
		}
		*target = value
		return true
	}
	readHeader := func(name string, target *string) bool {
		values := headers.Values(name)
		return len(values) == 0 || len(values) == 1 && values[0] != "" && merge(target, values[0])
	}
	readField := func(name string, target *string) bool {
		v := field(metadata, name)
		if v.Kind() == oif.Absent {
			return true
		}
		s, ok := v.Text()
		return ok && s != "" && merge(target, s)
	}
	if !readHeader("thread-id", &result.Conversation) || !readField("thread_id", &result.Conversation) || !readHeader("x-codex-parent-thread-id", &result.Parent) || !readField("x-codex-parent-thread-id", &result.Parent) {
		return result, codemode.Refuse(400, "code_identity_ambiguous")
	}
	if result.Conversation == "" && (!readHeader("session-id", &result.Conversation) || !readHeader("session_id", &result.Conversation)) {
		return result, codemode.Refuse(400, "code_identity_ambiguous")
	}
	var subagent string
	if !readHeader("x-openai-subagent", &subagent) || !readField("x-openai-subagent", &subagent) {
		return result, codemode.Refuse(400, "code_identity_ambiguous")
	}
	if subagent != "" && result.Parent == "" {
		return result, codemode.Refuse(409, "code_parent_unresolved")
	}
	if result.Generic() || (codemode.Identity{Conversation: result.Parent}).Generic() {
		return result, codemode.Refuse(400, "code_identity_ambiguous")
	}
	return result, result.Validate()
}
