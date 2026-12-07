package protocols

import (
	"bytes"
	"encoding/json"
	"regexp"

	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
)

var toolName = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

func encodeBedrock(c *Generation, model, operation string) (Object, error) {
	for _, k := range []string{"seed", "parallel_tool_calls"} {
		if present(c.Parameters[k]) {
			return nil, unsupported(k)
		}
	}
	if n := c.Parameters["n"]; present(n) && string(n) != "1" {
		return nil, unsupported("n")
	}
	var schemaFormat Object
	if v := c.Parameters["response_format"]; present(v) {
		var e error
		if schemaFormat, e = jsonSchemaFormat(v); e != nil {
			return nil, e
		}
		if operation == "token_count" && schemaFormat != nil {
			return nil, unsupported("response_format")
		}
	}
	inference, err := encodeBedrockInference(c.Parameters)
	if err != nil {
		return nil, err
	}
	messages, system, err := encodeBedrockMessages(c.Messages)
	if err != nil {
		return nil, err
	}
	f := Object{"messages": raw(messages)}
	if len(system) > 0 {
		f["system"] = raw(system)
	}
	if schemaFormat != nil {
		var compact bytes.Buffer
		if e := json.Compact(&compact, schemaFormat["schema"]); e != nil {
			return nil, unsupported("response_format schema")
		}
		jsonSchema := Object{"schema": raw(compact.String()), "name": raw(str(schemaFormat["name"]))}
		if d := schemaFormat["description"]; present(d) {
			jsonSchema["description"] = d
		}
		f["outputConfig"] = raw(Object{"textFormat": raw(Object{"type": raw("json_schema"), "structure": raw(Object{"jsonSchema": raw(jsonSchema)})})})
	}
	if operation != "token_count" && len(inference) > 0 {
		f["inferenceConfig"] = raw(inference)
	}
	toolConfig, err := encodeBedrockToolConfig(c.Tools, c.Parameters["tool_choice"])
	if err != nil {
		return nil, err
	}
	if toolConfig != nil {
		f["toolConfig"] = raw(toolConfig)
	}
	if operation == "token_count" {
		return Object{"input": raw(Object{"converse": raw(f)})}, nil
	}
	return f, nil
}

var bedrockInferenceParams = [...]paramPair{
	{"max_output_tokens", "maxTokens"},
	{"temperature", "temperature"},
	{"top_p", "topP"},
	{"stop", "stopSequences"},
}

type (
	bedrockTextPart struct {
		Text string `json:"text"`
	}
	bedrockByteSource struct {
		Bytes string `json:"bytes"`
	}
	bedrockMedia struct {
		Format string            `json:"format"`
		Source bedrockByteSource `json:"source"`
	}
	bedrockImgPart struct {
		Image bedrockMedia `json:"image"`
	}
	bedrockToolRes struct {
		Status    string `json:"status,omitempty"`
		Content   []any  `json:"content"`
		ToolUseID string `json:"toolUseId"`
	}
	bedrockToolResPart struct {
		ToolResult bedrockToolRes `json:"toolResult"`
	}
	bedrockToolUse struct {
		Input     json.RawMessage `json:"input"`
		Name      string          `json:"name"`
		ToolUseID string          `json:"toolUseId"`
	}
	bedrockToolUsePart struct {
		ToolUse bedrockToolUse `json:"toolUse"`
	}
	bedrockMsg struct {
		Content []any  `json:"content"`
		Role    string `json:"role"`
	}
	bedrockInputSchema struct {
		JSON json.RawMessage `json:"json"`
	}
	bedrockToolSpec struct {
		Description string             `json:"description,omitempty"`
		InputSchema bedrockInputSchema `json:"inputSchema"`
		Name        string             `json:"name"`
	}
	bedrockToolWrap struct {
		ToolSpec bedrockToolSpec `json:"toolSpec"`
	}
)

func encodeBedrockInference(params Object) (Object, error) {
	inference := Object{}
	for _, pair := range bedrockInferenceParams {
		if v := params[pair.canonical]; present(v) {
			if pair.canonical == "max_output_tokens" {
				n, ok := count(v)
				if !ok || n == 0 || n > 2147483647 {
					return nil, unsupported("max_output_tokens")
				}
			}
			if pair.canonical == "stop" && str(v) != "" {
				v = raw([1]string{str(v)})
			}
			inference[pair.wire] = v
		}
	}
	return inference, nil
}

func encodeBedrockMessages(input []Message) ([]bedrockMsg, []any, error) {
	type turn struct {
		role    string
		content []any
	}
	turns := make([]turn, 0, len(input))
	system := []any{}
	for i, m := range input {
		if m.Name != "" {
			return nil, nil, unsupported("message name")
		}
		if m.Role != "tool" && m.ToolID != "" {
			return nil, nil, unsupported("tool result ID on non-tool message")
		}
		parts, err := encodeParts(m, i, wire.Bedrock)
		if err != nil {
			return nil, nil, err
		}
		if m.Role == "system" || m.Role == "developer" {
			if len(turns) > 0 {
				return nil, nil, unsupported("late system message")
			}
			if m.ToolID != "" || len(m.Calls) > 0 {
				return nil, nil, unsupported("system tool metadata")
			}
			system = append(system, parts...)
			continue
		}
		role := m.Role
		if role == "tool" {
			if m.ToolID == "" || len(m.Calls) > 0 || len(parts) == 0 {
				return nil, nil, unsupported("tool result")
			}
			result := bedrockToolRes{Content: parts, ToolUseID: m.ToolID}
			if m.ToolError {
				result.Status = "error"
			}
			parts = []any{bedrockToolResPart{ToolResult: result}}
			role = "user"
		}
		if role != "user" && role != "assistant" {
			return nil, nil, unsupported("message role")
		}
		if len(parts) == 0 {
			return nil, nil, unsupported("empty message content")
		}
		if n := len(turns); n > 0 && turns[n-1].role == role {
			turns[n-1].content = append(turns[n-1].content, parts...)
		} else {
			turns = append(turns, turn{role, parts})
		}
	}
	messages := make([]bedrockMsg, len(turns))
	for i, t := range turns {
		if err := validateBedrockDocumentTurn(t.content); err != nil {
			return nil, nil, err
		}
		messages[i] = bedrockMsg{Content: t.content, Role: t.role}
	}
	return messages, system, nil
}

func encodeBedrockToolConfig(input []Tool, choice json.RawMessage) (Object, error) {
	if len(input) == 0 {
		if present(choice) && str(choice) != "none" && str(choice) != "auto" {
			return nil, unsupported("tool choice without tools")
		}
		return nil, nil
	}
	tools := make([]bedrockToolWrap, 0, len(input))
	names := make(map[string]bool, len(input))
	for _, t := range input {
		if !toolName.MatchString(t.Name) || names[t.Name] {
			return nil, unsupported("tool name")
		}
		names[t.Name] = true
		if _, e := object(t.Schema); e != nil {
			return nil, unsupported("tool schema")
		}
		tools = append(tools, bedrockToolWrap{ToolSpec: bedrockToolSpec{
			Description: t.Description,
			InputSchema: bedrockInputSchema{JSON: t.Schema},
			Name:        t.Name,
		}})
	}
	cfg := Object{"tools": raw(tools)}
	if present(choice) {
		switch str(choice) {
		case "auto":
			cfg["toolChoice"] = json.RawMessage(`{"auto":{}}`)
		case "required":
			cfg["toolChoice"] = json.RawMessage(`{"any":{}}`)
		case "none":
			return nil, unsupported("tool_choice none with tools")
		default:
			ch, e := object(choice)
			if e != nil {
				return nil, e
			}
			fn, e := object(ch["function"])
			if e != nil {
				return nil, e
			}
			name := str(fn["name"])
			if !names[name] {
				return nil, unsupported("unknown named tool")
			}
			cfg["toolChoice"] = raw(struct {
				Tool struct {
					Name string `json:"name"`
				} `json:"tool"`
			}{Tool: struct {
				Name string `json:"name"`
			}{Name: name}})
		}
	}
	return cfg, nil
}

func bedrockFinish(reason string) string {
	switch reason {
	case "tool_use":
		return "tool_calls"
	case "max_tokens", "model_context_window_exceeded":
		return "length"
	case "content_filtered", "guardrail_intervened":
		return "content_filter"
	default:
		return "stop"
	}
}
