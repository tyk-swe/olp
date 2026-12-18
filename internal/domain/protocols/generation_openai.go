package protocols

import (
	"encoding/json"
	"fmt"
	"slices"

	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
)

var openAINeutralControls = map[wire.Format]map[string]string{
	wire.Chat: {
		"metadata": "{}", "service_tier": `"auto"`, "modalities": `["text"]`, "store": "false",
		"frequency_penalty": "0", "presence_penalty": "0", "logit_bias": "{}", "n": "1",
		"logprobs": "false", "top_logprobs": "0",
	},
	wire.Responses: {
		"metadata": "{}", "service_tier": `"auto"`, "truncation": `"disabled"`, "top_logprobs": "0",
	},
}

func neutralOpenAIControl(family wire.Format, field string, v json.RawMessage) bool {
	value, known := openAINeutralControls[family][field]
	return known && matchesDefault(v, value)
}

func decodeOpenAIGeneration(r *reader, family wire.Format) error {
	c := r.c
	if family == wire.Chat || family == wire.Responses {
		if id := r.f["safety_identifier"]; present(id) && str(id) != "" {
			r.take("safety_identifier")
		}
	}
	if family == wire.Chat {
		if err := decodeChatReasoning(r.take("reasoning_effort"), c); err != nil {
			return err
		}
	}
	if err := decodeOpenAIToolChoice(r.take("tool_choice"), family, c); err != nil {
		return err
	}
	for _, k := range []string{"temperature", "top_p", "stop", "seed", "n", "parallel_tool_calls", "response_format"} {
		r.parameter(k, k)
	}
	r.parameter("max_tokens", "max_output_tokens")
	r.parameter("max_completion_tokens", "max_output_tokens")
	r.parameter("max_output_tokens", "max_output_tokens")
	switch family {
	case wire.Completions:
		decodeCompletionsPrompt(r.take("prompt"), c)
	case wire.Chat:
		for i, v := range arr(r.take("messages")) {
			m, skip, e := decodeChatMessage(v, fmt.Sprintf("/messages/%d", i), c)
			if e != nil {
				return e
			}
			if !skip {
				c.Messages = append(c.Messages, m)
			}
		}
	default:
		if err := decodeResponsesBody(r, c); err != nil {
			return err
		}
	}
	if err := decodeOpenAITools(r, family, c); err != nil {
		return err
	}
	for name, value := range r.f {
		if neutralOpenAIControl(family, name, value) {
			r.omitParameter(name, name)
		}
	}
	return nil
}

func decodeOpenAIToolChoice(value json.RawMessage, family wire.Format, c *Generation) error {
	if !present(value) {
		return nil
	}
	switch str(value) {
	case "auto", "none", "required":
		c.Parameters["tool_choice"] = value
		return nil
	}
	choice, err := read(value, "/tool_choice", c)
	if err != nil {
		return err
	}
	if str(choice.take("type")) != "function" {
		return unsupported("/tool_choice/type")
	}
	function := choice
	if family == wire.Chat {
		nested, err := read(choice.take("function"), "/tool_choice/function", c)
		if err != nil {
			return err
		}
		function = nested
		choice.finish()
	}
	name := str(function.take("name"))
	if name == "" {
		return unsupported(function.path + "/name")
	}
	function.finish()
	c.Parameters["tool_choice"] = raw(Object{"type": raw("function"), "function": raw(Object{"name": raw(name)})})
	return nil
}

func decodeCompletionsPrompt(prompt json.RawMessage, c *Generation) {
	var text string
	if json.Unmarshal(prompt, &text) == nil {
		c.Messages = append(c.Messages, Message{Role: "user", Parts: []Part{{Kind: PartText, Text: text}}})
		return
	}
	c.Extensions = append(c.Extensions, "/prompt")
}

func decodeResponsesBody(r *reader, c *Generation) error {
	r.ignoreDefault("include", "[]")
	r.ignoreDefault("store", "false")
	r.ignoreDefault("background", "false")
	var include []string
	if json.Unmarshal(r.f["include"], &include) == nil && len(include) > 0 && !slices.ContainsFunc(include, func(field string) bool { return field != "reasoning.encrypted_content" }) {
		r.take("include")
	}
	if err := decodeResponsesReasoning(r.take("reasoning"), c); err != nil {
		return err
	}
	if instructions := r.take("instructions"); present(instructions) {
		c.Messages = append(c.Messages, Message{Role: "system", Parts: []Part{{Kind: PartText, Text: str(instructions)}}})
	}
	input := r.take("input")
	var text string
	if json.Unmarshal(input, &text) == nil {
		c.Messages = append(c.Messages, Message{Role: "user", Parts: []Part{{Kind: PartText, Text: text}}})
	} else {
		for i, v := range arr(input) {
			if err := decodeResponsesInputItem(v, fmt.Sprintf("/input/%d", i), c); err != nil {
				return err
			}
		}
	}
	if text := r.take("text"); present(text) {
		t, e := read(text, "/text", c)
		if e != nil {
			return e
		}
		if format := t.take("format"); present(format) {
			fo, e := object(format)
			if e != nil {
				return e
			}
			if str(fo["type"]) == "json_schema" {
				delete(fo, "type")
				c.Parameters["response_format"] = raw(Object{"type": raw("json_schema"), "json_schema": raw(fo)})
			} else {
				c.Parameters["response_format"] = format
			}
		}
		t.finish()
	}
	return nil
}

func decodeResponsesInputItem(v json.RawMessage, p string, c *Generation) error {
	item, e := read(v, p, c)
	if e != nil {
		return e
	}
	kind := str(item.take("type"))
	switch kind {
	case "reasoning":
		return nil
	case "", "message":
		item.take("status")
		item.take("id")
		item.take("internal_chat_message_metadata_passthrough")
		m := Message{Role: str(item.take("role"))}
		if m.Role == "assistant" {
			item.ignoreDefault("phase", `"commentary"`)
			item.ignoreDefault("phase", `"final_answer"`)
		}
		m.Parts, e = decodeParts(item.take("content"), "responses", p+"/content", c)
		if e != nil {
			return e
		}
		c.Messages = append(c.Messages, m)
	case "function_call":
		item.take("parsed_arguments")
		item.take("id")
		item.take("status")
		tc := wire.ToolCall{ID: str(item.take("call_id")), Name: str(item.take("name")), Arguments: str(item.take("arguments"))}
		if last := len(c.Messages) - 1; last >= 0 && c.Messages[last].Role == "assistant" {
			c.Messages[last].Calls = append(c.Messages[last].Calls, tc)
			break
		}
		c.Messages = append(c.Messages, Message{Role: "assistant", Calls: []wire.ToolCall{tc}})
	case "function_call_output":
		item.take("id")
		item.ignoreDefault("status", `"completed"`)
		m := Message{Role: "tool", ToolID: str(item.take("call_id"))}
		m.Parts, e = decodeParts(item.take("output"), "responses", p+"/output", c)
		if e != nil {
			return e
		}
		c.Messages = append(c.Messages, m)
	default:
		c.Extensions = append(c.Extensions, p+"/type")
	}
	item.finish()
	return nil
}

func decodeOpenAITools(r *reader, family wire.Format, c *Generation) error {
	for i, v := range arr(r.take("tools")) {
		p := fmt.Sprintf("/tools/%d", i)
		t, e := read(v, p, c)
		if e != nil {
			return e
		}
		if str(t.take("type")) != "function" {
			c.Extensions = append(c.Extensions, p+"/type")
		}
		switch family {
		case wire.Completions:
		case wire.Chat:
			nested, e := read(t.take("function"), p+"/function", c)
			if e != nil {
				return e
			}
			if err := nested.decodeTool("parameters"); err != nil {
				return err
			}
			nested.finish()
		default:
			if err := t.decodeTool("parameters"); err != nil {
				return err
			}
		}
		t.finish()
	}
	return nil
}

type (
	oaiChatToolDef struct {
		Strict      *bool           `json:"strict,omitempty"`
		Description string          `json:"description"`
		Name        string          `json:"name"`
		Parameters  json.RawMessage `json:"parameters,omitempty"`
	}
	oaiChatTool struct {
		Function oaiChatToolDef `json:"function"`
		Type     string         `json:"type"`
	}
	oaiChatImgURL struct {
		Detail string `json:"detail,omitempty"`
		URL    string `json:"url"`
	}
	oaiChatImgPart struct {
		ImageURL oaiChatImgURL `json:"image_url"`
		Type     string        `json:"type"`
	}
	oaiChatTextPart struct {
		Text string `json:"text"`
		Type string `json:"type"`
	}
	oaiChatMsg struct {
		Content    any            `json:"content"`
		Name       string         `json:"name,omitempty"`
		Role       string         `json:"role"`
		ToolCallID string         `json:"tool_call_id,omitempty"`
		ToolCalls  []chatToolCall `json:"tool_calls,omitempty"`
	}
	oaiRespFnCall struct {
		Arguments string `json:"arguments"`
		CallID    string `json:"call_id"`
		Name      string `json:"name"`
		Type      string `json:"type"`
	}
	oaiRespFnOut struct {
		CallID string `json:"call_id"`
		Output any    `json:"output"`
		Type   string `json:"type"`
	}
	oaiRespImgPart struct {
		Detail   string `json:"detail,omitempty"`
		ImageURL string `json:"image_url"`
		Type     string `json:"type"`
	}
	oaiRespTextPart struct {
		Text string `json:"text"`
		Type string `json:"type"`
	}
	oaiRespMsg struct {
		Content []any  `json:"content"`
		Role    string `json:"role"`
	}
	oaiRespTool struct {
		Strict      *bool           `json:"strict,omitempty"`
		Description string          `json:"description"`
		Name        string          `json:"name"`
		Parameters  json.RawMessage `json:"parameters,omitempty"`
		Type        string          `json:"type"`
	}
)

func encodeOpenAIChat(c *Generation, model string) (Object, error) {
	f := Object{"model": raw(model)}
	for key, value := range c.Parameters {
		name := key
		if key == "max_output_tokens" {
			name = "max_completion_tokens"
		}
		f[name] = value
	}
	messages, err := encodeOpenAIChatMessages(c.Messages)
	if err != nil {
		return nil, err
	}
	f["messages"] = raw(messages)
	if len(c.Tools) > 0 {
		tools := make([]oaiChatTool, len(c.Tools))
		for i, t := range c.Tools {
			def := oaiChatToolDef{Strict: t.Strict, Description: t.Description, Name: t.Name}
			if present(t.Schema) {
				def.Parameters = t.Schema
			}
			tools[i] = oaiChatTool{Function: def, Type: "function"}
		}
		f["tools"] = raw(tools)
	}
	if c.Stream {
		f["stream"] = json.RawMessage("true")
		f["stream_options"] = json.RawMessage(`{"include_usage":true}`)
	} else {
		f["stream"] = json.RawMessage("false")
	}
	return f, nil
}

func encodeOpenAIChatMessages(input []Message) ([]oaiChatMsg, error) {
	messages := make([]oaiChatMsg, len(input))
	for i, m := range input {
		msg := oaiChatMsg{
			Name:       m.Name,
			Role:       m.Role,
			ToolCallID: m.ToolID,
		}
		switch {
		case len(m.Parts) == 1 && m.Parts[0].Kind == PartText:
			msg.Content = m.Parts[0].Text
		case len(m.Parts) == 0 && len(m.Calls) > 0:
			msg.Content = nil
		case len(m.Parts) == 0:
			msg.Content = ""
		default:
			content, err := encodeParts(m, i, wire.Chat)
			if err != nil {
				return nil, err
			}
			msg.Content = content
		}
		if len(m.Calls) > 0 {
			calls := make([]chatToolCall, len(m.Calls))
			for j, t := range m.Calls {
				calls[j] = chatToolCall{Function: chatToolFunction{Arguments: t.Arguments, Name: t.Name}, ID: t.ID, Type: "function"}
			}
			msg.ToolCalls = calls
		}
		messages[i] = msg
	}
	return messages, nil
}

func encodeResponsesInput(messages []Message) ([]any, error) {
	input := make([]any, 0, len(messages))
	for i, m := range messages {
		parts, err := encodeParts(m, i, wire.Responses)
		if err != nil {
			return nil, err
		}
		if m.Role == "tool" {
			var output any = parts
			if !slices.ContainsFunc(m.Parts, func(p Part) bool { return p.Kind != PartText }) {
				output = joinText(m.Parts)
			}
			input = append(input, oaiRespFnOut{CallID: m.ToolID, Output: output, Type: "function_call_output"})
			continue
		}
		start := 0
		for j, call := range m.Calls {
			offset := m.callOffset(j, 0)
			if offset > start {
				input = append(input, oaiRespMsg{Role: m.Role, Content: parts[start:offset]})
			}
			input = append(input, oaiRespFnCall{Arguments: call.Arguments, CallID: call.ID, Name: call.Name, Type: "function_call"})
			start = offset
		}
		if start < len(parts) {
			input = append(input, oaiRespMsg{Content: parts[start:], Role: m.Role})
		}
	}
	return input, nil
}

func encodeOpenAIResponses(c *Generation, model string, count bool) (Object, error) {
	if !count {
		for key, value := range c.Parameters {
			switch key {
			case "max_output_tokens", "temperature", "top_p", "tool_choice", "parallel_tool_calls", "response_format":
			case "n":
				if !wire.IsOne(string(value)) {
					return nil, unsupported(key)
				}
			default:
				return nil, unsupported(key)
			}
		}
	}
	input, err := encodeResponsesInput(c.Messages)
	if err != nil {
		return nil, err
	}
	f := Object{"model": raw(model), "input": raw(input)}
	if !count {
		for _, key := range [...]string{"max_output_tokens", "temperature", "top_p"} {
			if value := c.Parameters[key]; present(value) {
				f[key] = value
			}
		}
		f["stream"] = raw(c.Stream)
	}
	if value := c.Parameters["response_format"]; present(value) {
		formatObject, err := object(value)
		if err != nil {
			return nil, err
		}
		format := value
		if str(formatObject["type"]) == "json_schema" {
			schema, err := object(formatObject["json_schema"])
			if err != nil {
				return nil, err
			}
			schema["type"] = json.RawMessage(`"json_schema"`)
			format = raw(schema)
		}
		f["text"] = raw(struct {
			Format json.RawMessage `json:"format"`
		}{Format: format})
	}
	if value := c.Parameters["tool_choice"]; present(value) {
		choice := value
		if encoded, err := object(value); err == nil {
			if fn, err := object(encoded["function"]); err == nil && present(fn["name"]) {
				choice = raw(struct {
					Name json.RawMessage `json:"name"`
					Type string          `json:"type"`
				}{Name: fn["name"], Type: "function"})
			}
		}
		f["tool_choice"] = choice
	}
	if value := c.Parameters["parallel_tool_calls"]; present(value) {
		f["parallel_tool_calls"] = value
	}
	if len(c.Tools) > 0 {
		tools := make([]oaiRespTool, len(c.Tools))
		for i, t := range c.Tools {
			tool := oaiRespTool{Strict: t.Strict, Description: t.Description, Name: t.Name, Type: "function"}
			if present(t.Schema) {
				tool.Parameters = t.Schema
			}
			tools[i] = tool
		}
		f["tools"] = raw(tools)
	}
	return f, nil
}

func decodeChatMessage(v json.RawMessage, path string, c *Generation) (Message, bool, error) {
	r, e := read(v, path, c)
	if e != nil {
		return Message{}, false, e
	}
	m := Message{Role: str(r.take("role")), Name: str(r.take("name")), ToolID: str(r.take("tool_call_id"))}
	assistantReasoning := false
	if m.Role == "assistant" {
		r.take("parsed")
		r.ignoreDefault("annotations", "[]")
		for _, field := range []string{"reasoning_content", "reasoning", "reasoning_details", "encrypted_content"} {
			if present(r.take(field)) {
				assistantReasoning = true
			}
		}
		if v := r.f["olp"]; present(v) {
			ext, err := read(v, path+"/olp", c)
			if err != nil {
				return Message{}, false, err
			}
			ext.take("reasoning_state")
			ext.finish()
			r.take("olp")
		}
	}
	if m.Role == "tool" {
		// A tool message answers the call its tool_call_id names, and a name
		// repeats that call's tool name, so there is nothing to preserve.
		m.Name = ""
	}
	content := r.take("content")
	m.Parts, e = decodeParts(content, "chat", path+"/content", c)
	if e != nil {
		return m, false, e
	}
	for i, v := range arr(r.take("tool_calls")) {
		t, e := read(v, fmt.Sprintf("%s/tool_calls/%d", path, i), c)
		if e != nil {
			return m, false, e
		}
		kind := str(t.take("type"))
		if kind != "function" {
			c.Extensions = append(c.Extensions, t.path+"/type")
		}
		id := str(t.take("id"))
		f, e := read(t.take("function"), t.path+"/function", c)
		if e != nil {
			return m, false, e
		}
		f.take("parsed_arguments")
		m.Calls = append(m.Calls, wire.ToolCall{ID: id, Name: str(f.take("name")), Arguments: str(f.take("arguments"))})
		f.finish()
		t.finish()
	}
	r.finish()
	skip := assistantReasoning && (len(m.Parts) == 0 || string(content) == `""`) && len(m.Calls) == 0 && m.Name == "" && m.ToolID == ""
	return m, skip, nil
}
