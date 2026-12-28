package protocols

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
)

func decodeGeminiGeneration(r *reader) error {
	c := r.c
	r.ignoreDefault("safetySettings", "[]")
	if v := r.take("generateContentRequest"); present(v) {
		nested, e := object(v)
		if e != nil {
			return e
		}
		nestedC, e := decodeGenerationAt(wire.Gemini, nested, r.path+"/generateContentRequest")
		if e != nil {
			return e
		}
		c = nestedC
		r.c = c
	}
	if err := decodeGeminiConfig(r.take("generationConfig"), c); err != nil {
		return err
	}
	if v := r.take("systemInstruction"); present(v) {
		s, e := read(v, r.path+"/systemInstruction", c)
		if e != nil {
			return e
		}
		s.take("role")
		parts, e := decodeParts(s.take("parts"), "gemini", s.path+"/parts", c)
		if e != nil {
			return e
		}
		c.Messages = append(c.Messages, Message{Role: "system", Parts: parts})
		s.finish()
	}
	if err := decodeGeminiContents(arr(r.take("contents")), r.path+"/contents", c); err != nil {
		return err
	}
	if err := decodeGeminiTools(arr(r.take("tools")), c); err != nil {
		return err
	}
	return decodeGeminiToolChoice(r.take("toolConfig"), c)
}

var geminiParams = [...]paramPair{
	{"temperature", "temperature"},
	{"top_p", "topP"},
	{"max_output_tokens", "maxOutputTokens"},
	{"stop", "stopSequences"},
	{"n", "candidateCount"},
	{"seed", "seed"},
}

var geminiNeutralControls = map[string]struct{ wire, value string }{
	"frequency_penalty": {"frequencyPenalty", "0"},
	"presence_penalty":  {"presencePenalty", "0"},
	"logprobs":          {"responseLogprobs", "false"},
	"top_logprobs":      {"logprobs", "0"},
	"modalities":        {"responseModalities", `["TEXT"]`},
}

func decodeGeminiConfig(v json.RawMessage, c *Generation) error {
	if !present(v) {
		return nil
	}
	g, e := read(v, "/generationConfig", c)
	if e != nil {
		return e
	}
	for _, pair := range geminiParams {
		g.parameter(pair.wire, pair.canonical)
	}
	for name, control := range geminiNeutralControls {
		v := g.f[control.wire]
		if matchesDefault(v, control.value) || name == "modalities" && matchesDefault(v, "[]") {
			g.omitParameter(control.wire, name)
		}
	}
	if err := decodeGeminiReasoning(g.take("thinkingConfig"), c); err != nil {
		return err
	}
	mime := str(g.take("responseMimeType"))
	schema := jsonSchemaTypes(g.take("responseSchema"))
	// responseJsonSchema carries a standard JSON Schema where responseSchema
	// carries Gemini's OpenAPI subset; the generation form is JSON Schema.
	if jsonSchema := g.take("responseJsonSchema"); present(jsonSchema) {
		if present(schema) {
			return unsupported("/generationConfig/responseJsonSchema")
		}
		schema = jsonSchema
	}
	if present(schema) && mime != "application/json" {
		if mime == "" {
			return unsupported("responseSchema requires responseMimeType application/json")
		}
		c.Extensions = append(c.Extensions, "/generationConfig/responseSchema")
	}
	if mime == "application/json" {
		if present(schema) {
			c.Parameters["response_format"] = raw(map[string]any{"type": "json_schema", "json_schema": map[string]any{"name": "response", "schema": schema}})
		} else {
			c.Parameters["response_format"] = raw(map[string]any{"type": "json_object"})
		}
	} else if mime != "" && mime != "text/plain" {
		c.Extensions = append(c.Extensions, "/generationConfig/responseMimeType")
	}
	g.finish()
	return nil
}

func decodeGeminiContents(contents []json.RawMessage, path string, c *Generation) error {
	calls := map[string][]string{}
	for i, v := range contents {
		p := fmt.Sprintf("%s/%d", path, i)
		m, e := read(v, p, c)
		if e != nil {
			return e
		}
		role := str(m.take("role"))
		if role == "model" {
			role = "assistant"
		}
		if role == "" {
			role = "user"
		}
		base := Message{Role: role}
		for j, v := range arr(m.take("parts")) {
			path := fmt.Sprintf("%s/parts/%d", p, j)
			if err := decodeGeminiPart(v, path, i, j, c, calls, &base); err != nil {
				return err
			}
		}
		if len(base.Parts) > 0 || len(base.Calls) > 0 {
			c.Messages = append(c.Messages, base)
		}
		m.finish()
	}
	return nil
}

func decodeGeminiPart(v json.RawMessage, path string, i, j int, c *Generation, calls map[string][]string, base *Message) error {
	part, e := read(v, path, c)
	if e != nil {
		return e
	}
	if base.Role == "assistant" {
		signature := part.take("thoughtSignature")
		if other := part.take("thought_signature"); !present(signature) {
			signature = other
		}
		if thought := part.take("thought"); present(thought) {
			var private bool
			if json.Unmarshal(thought, &private) != nil {
				return requestError(path+"/thought", "thought must be a boolean")
			}
			if private {
				return nil
			}
		}
		if present(signature) {
			if len(part.f) == 0 {
				return nil
			}
			if len(part.f) == 1 {
				var text string
				if json.Unmarshal(part.f["text"], &text) == nil && text == "" {
					return nil
				}
			}
		}
	}
	if fc := part.take("functionCall"); present(fc) {
		f, e := read(fc, path+"/functionCall", c)
		if e != nil {
			return e
		}
		name, id := str(f.take("name")), str(f.take("id"))
		if id == "" {
			id = fmt.Sprintf("call_%d_%d", i, j)
		}
		calls[name] = append(calls[name], id)
		base.appendCall(wire.ToolCall{ID: id, Name: name, Arguments: string(geminiArguments(f.take("args")))})
		f.finish()
	} else if fr := part.take("functionResponse"); present(fr) {
		f, e := read(fr, path+"/functionResponse", c)
		if e != nil {
			return e
		}
		name, id := str(f.take("name")), str(f.take("id"))
		if id == "" && len(calls[name]) > 0 {
			id = calls[name][0]
		}
		for n, pending := range calls[name] {
			if pending == id {
				calls[name] = append(calls[name][:n], calls[name][n+1:]...)
				break
			}
		}
		if id == "" {
			if name != "" {
				id = "call_" + name
			} else {
				id = fmt.Sprintf("call_%d", len(c.Messages))
			}
		}
		if len(base.Parts) > 0 || len(base.Calls) > 0 {
			c.Messages = append(c.Messages, *base)
			*base = Message{Role: base.Role}
		}
		c.Messages = append(c.Messages, Message{Role: "tool", ToolID: id, Parts: []Part{{Kind: PartText, Text: string(f.take("response"))}}})
		f.finish()
	} else {
		decoded, e := decodePartReader(part, "gemini")
		if e != nil {
			return e
		}
		base.Parts = append(base.Parts, decoded)
	}
	part.finish()
	return nil
}

func decodeGeminiTools(tools []json.RawMessage, c *Generation) error {
	for i, v := range tools {
		p := fmt.Sprintf("/tools/%d", i)
		t, e := read(v, p, c)
		if e != nil {
			return e
		}
		for j, v := range arr(t.take("functionDeclarations")) {
			f, e := read(v, fmt.Sprintf("%s/functionDeclarations/%d", p, j), c)
			if e != nil {
				return e
			}
			tool := Tool{Name: str(f.take("name")), Description: str(f.take("description")), Schema: jsonSchemaTypes(f.take("parameters"))}
			// parametersJsonSchema is the same schema as parameters in standard
			// JSON Schema; current Google SDKs send it for every tool.
			if schema := f.take("parametersJsonSchema"); present(schema) {
				if present(tool.Schema) {
					return unsupported(fmt.Sprintf("%s/functionDeclarations/%d/parametersJsonSchema", p, j))
				}
				tool.Schema = schema
			}
			c.Tools = append(c.Tools, tool)
			f.finish()
		}
		t.finish()
	}
	return nil
}

func decodeGeminiToolChoice(v json.RawMessage, c *Generation) error {
	if !present(v) {
		return nil
	}
	t, e := read(v, "/toolConfig", c)
	if e != nil {
		return e
	}
	fc, e := read(t.take("functionCallingConfig"), "/toolConfig/functionCallingConfig", c)
	if e != nil {
		return e
	}
	switch str(fc.take("mode")) {
	case "AUTO":
		c.Parameters["tool_choice"] = raw("auto")
	case "NONE":
		c.Parameters["tool_choice"] = raw("none")
	case "ANY":
		names := arr(fc.take("allowedFunctionNames"))
		if len(names) == 1 {
			c.Parameters["tool_choice"] = raw(map[string]any{"type": "function", "function": map[string]string{"name": str(names[0])}})
		} else if len(names) == 0 {
			c.Parameters["tool_choice"] = raw("required")
		} else {
			c.Extensions = append(c.Extensions, "/toolConfig/functionCallingConfig/allowedFunctionNames")
		}
	default:
		c.Extensions = append(c.Extensions, "/toolConfig/functionCallingConfig/mode")
	}
	fc.finish()
	t.finish()
	return nil
}

type (
	gemToolDecl struct {
		Description          string          `json:"description"`
		Name                 string          `json:"name"`
		Parameters           json.RawMessage `json:"parameters,omitempty"`
		ParametersJsonSchema json.RawMessage `json:"parametersJsonSchema,omitempty"`
	}
	gemToolsWrap struct {
		FunctionDeclarations []gemToolDecl `json:"functionDeclarations"`
	}
	gemContentMsg struct {
		Parts []any  `json:"parts"`
		Role  string `json:"role"`
	}
	gemFnCallVal struct {
		Args json.RawMessage `json:"args"`
		ID   string          `json:"id"`
		Name string          `json:"name"`
	}
	gemFnCallPart struct {
		FunctionCall     gemFnCallVal `json:"functionCall"`
		ThoughtSignature string       `json:"thoughtSignature,omitempty"`
	}
	gemFnRespVal struct {
		Name     string            `json:"name"`
		ID       string            `json:"id,omitempty"`
		Response map[string]string `json:"response"`
	}
	gemFnRespPart struct {
		FunctionResponse gemFnRespVal `json:"functionResponse"`
	}
)

func encodeGeminiGeneration(c *Generation, model string, count bool, signatureFrom int) (Object, error) {
	contents, system, err := encodeGeminiContents(c.Messages, signatureFrom)
	if err != nil {
		return nil, err
	}
	f := Object{"contents": raw(contents)}
	if len(system) > 0 {
		f["systemInstruction"] = raw(struct {
			Parts []any `json:"parts"`
		}{Parts: system})
	}
	config, err := encodeGeminiConfig(c.Parameters)
	if err != nil {
		return nil, err
	}
	if len(config) > 0 {
		f["generationConfig"] = raw(config)
	}
	if len(c.Tools) > 0 {
		tools := make([]gemToolDecl, len(c.Tools))
		toolNames := make(map[string]struct{}, len(c.Tools))
		for i, t := range c.Tools {
			if t.Strict != nil && *t.Strict {
				return nil, requestError("tools.strict", "The selected protocol cannot guarantee strict tool validation.")
			}
			toolNames[t.Name] = struct{}{}
			decl := gemToolDecl{Description: t.Description, Name: t.Name}
			if present(t.Schema) {
				if geminiSchemaField(t.Schema, "parameters", "parametersJsonSchema") == "parameters" {
					decl.Parameters = t.Schema
				} else {
					decl.ParametersJsonSchema = t.Schema
				}
			}
			tools[i] = decl
		}
		f["tools"] = raw([1]gemToolsWrap{{FunctionDeclarations: tools}})
		if v := c.Parameters["tool_choice"]; present(v) {
			choice, err := encodeGeminiToolChoice(v, toolNames)
			if err != nil {
				return nil, err
			}
			f["toolConfig"] = raw(Object{"functionCallingConfig": raw(choice)})
		}
	} else if v := c.Parameters["tool_choice"]; present(v) && str(v) != "none" && str(v) != "auto" {
		return nil, unsupported("tool choice without tools")
	}
	if count {
		delete(f, "generationConfig")
		f["model"] = raw("models/" + strings.TrimPrefix(model, "models/"))
		f = Object{"generateContentRequest": raw(f)}
	}
	return f, nil
}

func encodeGeminiConfig(params Object) (Object, error) {
	config := Object{}
	for _, pair := range geminiParams {
		if v := params[pair.canonical]; present(v) {
			if pair.canonical == "stop" && str(v) != "" {
				v = raw([1]string{str(v)})
			}
			config[pair.wire] = v
		}
	}
	if v := params["response_format"]; present(v) {
		format, e := object(v)
		if e != nil {
			return nil, e
		}
		switch str(format["type"]) {
		case "text":
		case "json_object":
			config["responseMimeType"] = raw("application/json")
		case "json_schema":
			schema, e := object(format["json_schema"])
			if e != nil {
				return nil, e
			}
			config["responseMimeType"] = raw("application/json")
			config[geminiSchemaField(schema["schema"], "responseSchema", "responseJsonSchema")] = schema["schema"]
		default:
			return nil, unsupported("response_format")
		}
	}
	return config, nil
}

func encodeGeminiToolChoice(v json.RawMessage, toolNames map[string]struct{}) (Object, error) {
	choice := Object{}
	switch str(v) {
	case "auto":
		choice["mode"] = raw("AUTO")
	case "none":
		choice["mode"] = raw("NONE")
	case "required":
		choice["mode"] = raw("ANY")
	default:
		o, e := object(v)
		if e != nil {
			return nil, unsupported("tool_choice")
		}
		if str(o["type"]) != "function" {
			return nil, unsupported("tool_choice")
		}
		fun, e := object(o["function"])
		if e != nil {
			return nil, unsupported("tool_choice")
		}
		name := str(fun["name"])
		if name == "" {
			return nil, unsupported("tool_choice")
		}
		if _, ok := toolNames[name]; !ok {
			return nil, unsupported("unknown named tool")
		}
		choice["mode"] = raw("ANY")
		choice["allowedFunctionNames"] = raw([]string{name})
	}
	return choice, nil
}

func geminiFunctionResponse(name, id, output string) Object {
	response := gemFnRespVal{Name: name, ID: id, Response: map[string]string{"output": output}}
	return Object{"functionResponse": raw(response)}
}

func geminiArguments(args json.RawMessage) json.RawMessage {
	if !present(args) {
		return json.RawMessage(`{}`)
	}
	return args
}
