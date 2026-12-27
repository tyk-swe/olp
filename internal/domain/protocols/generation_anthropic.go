package protocols

import (
	"encoding/json"
	"fmt"

	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
)

func decodeAnthropicGeneration(r *reader) error {
	c := r.c
	r.take("cache_control")
	if v := r.f["metadata"]; present(v) {
		fields, err := object(v)
		var id string
		if err == nil && len(fields) == 0 {
			r.omitParameter("metadata", "metadata")
		} else if err == nil && len(fields) == 1 && present(fields["user_id"]) && json.Unmarshal(fields["user_id"], &id) == nil {
			r.take("metadata")
		}
	}
	for _, pair := range anthropicParams {
		r.parameter(pair.wire, pair.canonical)
	}
	if err := decodeAnthropicOutputConfig(r.take("output_config"), c); err != nil {
		return err
	}
	if err := decodeAnthropicReasoning(r, c); err != nil {
		return err
	}
	if v := r.take("system"); present(v) {
		parts, e := decodeParts(v, "anthropic", "/system", c)
		if e != nil {
			return e
		}
		c.Messages = append(c.Messages, Message{Role: "system", Parts: parts})
	}
	for i, v := range arr(r.take("messages")) {
		if err := decodeAnthropicMessage(v, fmt.Sprintf("/messages/%d", i), c); err != nil {
			return err
		}
	}
	for i, v := range arr(r.take("tools")) {
		t, e := read(v, fmt.Sprintf("/tools/%d", i), c)
		if e != nil {
			return e
		}
		if err := t.decodeTool("input_schema"); err != nil {
			return err
		}
		// Eager input streaming only asks Anthropic to send the arguments of a
		// call as soon as they are generated, like stream_options a transport
		// option with no meaning to any other provider.
		t.take("eager_input_streaming")
		t.take("cache_control")
		t.ignoreDefault("type", `"custom"`)
		t.finish()
	}
	return decodeAnthropicToolChoice(r.take("tool_choice"), c)
}

func decodeAnthropicOutputConfig(v json.RawMessage, c *Generation) error {
	if !present(v) {
		return nil
	}
	config, err := read(v, "/output_config", c)
	if err != nil {
		return err
	}
	level, err := decodeReasoningLevel(config.take("effort"), "output_config.effort")
	if err != nil {
		return err
	}
	c.reasoning.effort = level
	if format := config.take("format"); present(format) {
		fo, err := read(format, "/output_config/format", c)
		if err != nil {
			return err
		}
		if str(fo.take("type")) == "json_schema" {
			schema := fo.take("schema")
			if _, err := object(schema); err != nil {
				return unsupported("/output_config/format/schema")
			}
			c.Parameters["response_format"] = raw(Object{"type": raw("json_schema"), "json_schema": raw(Object{"name": raw("response"), "schema": schema, "strict": raw(true)})})
		} else {
			c.Extensions = append(c.Extensions, "/output_config/format/type")
		}
		fo.finish()
	}
	config.finish()
	return nil
}

func decodeAnthropicMessage(v json.RawMessage, p string, c *Generation) error {
	m, e := read(v, p, c)
	if e != nil {
		return e
	}
	role := str(m.take("role"))
	content := m.take("content")
	var text string
	if json.Unmarshal(content, &text) == nil {
		c.Messages = append(c.Messages, Message{Role: role, Parts: []Part{{Kind: PartText, Text: text}}})
		m.finish()
		return nil
	}
	base := Message{Role: role}
	for j, part := range arr(content) {
		path := fmt.Sprintf("%s/content/%d", p, j)
		f, e := read(part, path, c)
		if e != nil {
			return e
		}
		f.take("cache_control")
		kind := str(f.take("type"))
		if role == "assistant" && (kind == "thinking" || kind == "redacted_thinking") {
			continue
		}
		switch kind {
		case "tool_use":
			input := f.take("input")
			if !present(input) {
				return requestError(path+"/input", "tool_use input must be a JSON object")
			}
			if _, err := object(input); err != nil {
				return requestError(path+"/input", "tool_use input must be a JSON object")
			}
			base.appendCall(wire.ToolCall{ID: str(f.take("id")), Name: str(f.take("name")), Arguments: string(input)})
		case "tool_result":
			if len(base.Parts) > 0 || len(base.Calls) > 0 {
				c.Messages = append(c.Messages, base)
				base = Message{Role: role}
			}
			result := Message{Role: "tool", ToolID: str(f.take("tool_use_id"))}
			if v := f.take("is_error"); present(v) && json.Unmarshal(v, &result.ToolError) != nil {
				return unsupported(path + "/is_error")
			}
			result.Parts, e = decodeParts(f.take("content"), "anthropic", path+"/content", c)
			if e != nil {
				return e
			}
			c.Messages = append(c.Messages, result)
		default:
			part, e := decodeTypedPart(f, kind, "anthropic")
			if e != nil {
				return e
			}
			base.Parts = append(base.Parts, part)
		}
		f.finish()
	}
	if len(base.Parts) > 0 || len(base.Calls) > 0 {
		c.Messages = append(c.Messages, base)
	}
	m.finish()
	return nil
}

func decodeAnthropicToolChoice(v json.RawMessage, c *Generation) error {
	if !present(v) {
		return nil
	}
	t, e := read(v, "/tool_choice", c)
	if e != nil {
		return e
	}
	switch str(t.take("type")) {
	case "auto":
		c.Parameters["tool_choice"] = raw("auto")
	case "any":
		c.Parameters["tool_choice"] = raw("required")
	case "none":
		c.Parameters["tool_choice"] = raw("none")
	case "tool":
		c.Parameters["tool_choice"] = raw(map[string]any{"type": "function", "function": map[string]any{"name": str(t.take("name"))}})
	default:
		c.Extensions = append(c.Extensions, "/tool_choice/type")
	}
	if v := t.take("disable_parallel_tool_use"); present(v) {
		var disable bool
		if json.Unmarshal(v, &disable) != nil {
			return unsupported("disable_parallel_tool_use")
		}
		c.Parameters["parallel_tool_calls"] = raw(!disable)
	}
	t.finish()
	return nil
}

var anthropicParams = [...]paramPair{
	{"temperature", "temperature"},
	{"top_p", "top_p"},
	{"max_output_tokens", "max_tokens"},
	{"stop", "stop_sequences"},
}

type (
	anthToolDef struct {
		Strict      *bool           `json:"strict,omitempty"`
		Description string          `json:"description"`
		InputSchema json.RawMessage `json:"input_schema"`
		Name        string          `json:"name"`
	}
	anthToolResult struct {
		Content   []any  `json:"content,omitempty"`
		IsError   bool   `json:"is_error,omitempty"`
		ToolUseID string `json:"tool_use_id"`
		Type      string `json:"type"`
	}
	anthToolUse struct {
		ID    string          `json:"id"`
		Input json.RawMessage `json:"input"`
		Name  string          `json:"name"`
		Type  string          `json:"type"`
	}
	anthMsg struct {
		Content []any  `json:"content"`
		Role    string `json:"role"`
	}
)

var emptyObjectSchema = json.RawMessage(`{"type":"object","properties":{}}`)

const defaultAnthropicMaxTokens = 8192

func encodeAnthropicGeneration(c *Generation, model string, count bool) (Object, error) {
	f := Object{"model": raw(model)}
	if v := c.Parameters["response_format"]; present(v) {
		spec, e := jsonSchemaFormat(v)
		if e != nil {
			return nil, e
		}
		if spec != nil {
			f["output_config"] = raw(Object{"format": raw(Object{"type": raw("json_schema"), "schema": spec["schema"]})})
		}
	}
	if n := c.Parameters["n"]; present(n) && !wire.IsOne(string(n)) {
		return nil, unsupported("n")
	}
	if !count && !present(c.Parameters["max_output_tokens"]) {
		f["max_tokens"] = raw(defaultAnthropicMaxTokens)
	}
	messages, system, err := encodeAnthropicMessages(c.Messages)
	if err != nil {
		return nil, err
	}
	f["messages"] = raw(messages)
	if len(system) > 0 {
		f["system"] = raw(system)
	}
	if !count {
		for _, pair := range anthropicParams {
			if v := c.Parameters[pair.canonical]; present(v) {
				if pair.canonical == "stop" && str(v) != "" {
					v = raw([1]string{str(v)})
				}
				f[pair.wire] = v
			}
		}
		f["stream"] = raw(c.Stream)
	}
	if len(c.Tools) > 0 {
		tools := make([]anthToolDef, len(c.Tools))
		for i, t := range c.Tools {
			schema := t.Schema
			if !present(schema) {
				schema = emptyObjectSchema
			}
			tools[i] = anthToolDef{Strict: t.Strict, Description: t.Description, InputSchema: schema, Name: t.Name}
		}
		f["tools"] = raw(tools)
		choice, err := encodeAnthropicToolChoice(c.Parameters)
		if err != nil {
			return nil, err
		}
		if choice != nil {
			f["tool_choice"] = raw(choice)
		}
	} else if err := validateAnthropicToolChoiceWithoutTools(c.Parameters); err != nil {
		return nil, err
	}
	return f, nil
}

func encodeAnthropicMessages(input []Message) ([]anthMsg, []any, error) {
	messages := make([]anthMsg, 0, len(input))
	system := []any{}
	for i, m := range input {
		if m.Role != "tool" && m.ToolID != "" {
			return nil, nil, unsupported("tool result ID on non-tool message")
		}
		parts, e := encodeParts(m, i, wire.Anthropic)
		if e != nil {
			return nil, nil, e
		}
		if m.Role == "system" || m.Role == "developer" {
			if m.ToolID != "" || len(m.Calls) > 0 {
				return nil, nil, unsupported("system tool metadata")
			}
			system = append(system, parts...)
			continue
		}
		role := m.Role
		if role == "tool" {
			if m.ToolID == "" || len(m.Calls) > 0 {
				return nil, nil, unsupported("tool result")
			}
			role = "user"
			result := anthToolResult{ToolUseID: m.ToolID, Type: "tool_result", IsError: m.ToolError}
			if len(parts) > 0 {
				result.Content = parts
			}
			parts = []any{result}
		}
		if role != "user" && role != "assistant" {
			return nil, nil, unsupported("message role")
		}
		if len(parts) == 0 {
			continue
		}
		if n := len(messages); n > 0 && messages[n-1].Role == role {
			messages[n-1].Content = append(messages[n-1].Content, parts...)
			continue
		}
		messages = append(messages, anthMsg{Content: parts, Role: role})
	}
	return messages, system, nil
}

func validateAnthropicToolChoiceWithoutTools(params Object) error {
	if v := params["parallel_tool_calls"]; present(v) {
		var parallel bool
		if json.Unmarshal(v, &parallel) != nil {
			return unsupported("parallel_tool_calls")
		}
	}
	if v := params["tool_choice"]; present(v) && str(v) != "none" && str(v) != "auto" {
		return unsupported("tool choice without tools")
	}
	return nil
}

func encodeAnthropicToolChoice(params Object) (Object, error) {
	if v := params["tool_choice"]; present(v) {
		choice := Object{}
		switch str(v) {
		case "auto", "none":
			choice["type"] = v
		case "required":
			choice["type"] = raw("any")
		default:
			o, e := object(v)
			if e != nil {
				return nil, e
			}
			fun, e := object(o["function"])
			if e != nil {
				return nil, e
			}
			choice["type"] = raw("tool")
			choice["name"] = fun["name"]
		}
		if v := params["parallel_tool_calls"]; present(v) {
			var parallel bool
			if json.Unmarshal(v, &parallel) != nil {
				return nil, unsupported("parallel_tool_calls")
			}
			if str(choice["type"]) != "none" {
				choice["disable_parallel_tool_use"] = raw(!parallel)
			}
		}
		return choice, nil
	}
	if v := params["parallel_tool_calls"]; present(v) {
		var parallel bool
		if json.Unmarshal(v, &parallel) != nil {
			return nil, unsupported("parallel_tool_calls")
		}
		return Object{"type": raw("auto"), "disable_parallel_tool_use": raw(!parallel)}, nil
	}
	return nil, nil
}
