package protocols

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"regexp"
	"strings"

	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
)

type Message struct {
	Role, Name, ToolID string
	ToolError          bool
	Parts              []Part
	Calls              []wire.ToolCall
	callOffsets        []int
}

func (m *Message) appendCall(call wire.ToolCall) {
	m.callOffsets = append(m.callOffsets, len(m.Parts))
	m.Calls = append(m.Calls, call)
}

func (m Message) callOffset(i, fallback int) int {
	if len(m.callOffsets) == 0 {
		return fallback
	}
	return m.callOffsets[i]
}

type Tool struct {
	Name, Description string
	Schema            json.RawMessage
	Strict            *bool
}

type paramPair struct {
	canonical, wire string
}

type Generation struct {
	Messages           []Message
	Tools              []Tool
	Parameters         Object
	Extensions         []string
	suppressedDefaults []string
	reasoning          reasoningControls
	Stream             bool
}

// reader consumes only represented semantics. Everything left over is a source
// extension, including unknown nested content and tool fields.
type reader struct {
	f    Object
	path string
	c    *Generation
}

func read(v json.RawMessage, path string, c *Generation) (*reader, error) {
	f, e := object(v)
	return &reader{f, path, c}, e
}
func (r *reader) take(k string) json.RawMessage { v := r.f[k]; delete(r.f, k); return v }

func (r *reader) finish() {
	for k, v := range r.f {
		if present(v) {
			r.c.Extensions = append(r.c.Extensions, r.path+"/"+k)
		}
	}
}

func (r *reader) ignoreDefault(k, value string) {
	if matchesDefault(r.f[k], value) {
		delete(r.f, k)
	}
}

func (r *reader) omitParameter(from, canonical string) {
	r.take(from)
	r.c.suppressedDefaults = append(r.c.suppressedDefaults, canonical)
	if canonical == "logprobs" {
		r.c.suppressedDefaults = append(r.c.suppressedDefaults, "top_logprobs")
	}
}

var zeroNumber = regexp.MustCompile(`^-?0(\.0+)?([eE][+-]?[0-9]+)?$`)

func matchesDefault(v json.RawMessage, value string) bool {
	if len(v) == 0 {
		return false
	}
	if bytes.Equal(bytes.TrimSpace(v), []byte(value)) {
		return true
	}
	if value == "0" {
		return zeroNumber.Match(bytes.TrimSpace(v))
	}
	var compact bytes.Buffer
	return json.Compact(&compact, v) == nil && compact.String() == value
}

func (r *reader) parameter(from, to string) {
	v := r.take(from)
	if present(v) {
		r.c.Parameters[to] = v
	} else if len(v) != 0 {
		r.c.suppressedDefaults = append(r.c.suppressedDefaults, to)
	}
}

func decodeGeneration(family wire.Format, fields Object) (*Generation, error) {
	return decodeGenerationAt(family, fields, "")
}

func decodeGenerationAt(family wire.Format, fields Object, path string) (*Generation, error) {
	c := &Generation{Parameters: Object{}}
	f := Object{}
	maps.Copy(f, fields)
	r := &reader{f: f, c: c, path: path}
	r.take("model")
	r.take("stream")
	r.take("stream_options")
	var err error
	switch family.Surface() {
	case "openai":
		err = decodeOpenAIGeneration(r, family)
	case "anthropic":
		err = decodeAnthropicGeneration(r)
	case "gemini":
		err = decodeGeminiGeneration(r)
	default:
		return nil, unsupported("operation")
	}
	if err != nil {
		return nil, err
	}
	r.finish()
	return r.c, nil
}

func (r *reader) decodeTool(schema string) error {
	var strict *bool
	if value := r.take("strict"); present(value) && json.Unmarshal(value, &strict) != nil {
		return requestError(r.path+"/strict", "The strict field on a tool must be a boolean.")
	}
	r.c.Tools = append(r.c.Tools, Tool{
		Name:        str(r.take("name")),
		Description: str(r.take("description")),
		Schema:      r.take(schema),
		Strict:      strict,
	})
	return nil
}

func decodeParts(v json.RawMessage, family, path string, c *Generation) ([]Part, error) {
	if !present(v) {
		return nil, nil
	}
	var text string
	if json.Unmarshal(v, &text) == nil {
		return []Part{{Kind: PartText, Text: text}}, nil
	}
	values := arr(v)
	if values == nil {
		return nil, unsupported(path)
	}
	parts := make([]Part, 0, len(values))
	for i, v := range values {
		p := fmt.Sprintf("%s/%d", path, i)
		r, e := read(v, p, c)
		if e != nil {
			return nil, e
		}
		part, err := decodePartReader(r, family)
		if err != nil {
			return nil, err
		}
		parts = append(parts, part)
		r.finish()
	}
	return parts, nil
}

func encodeGenerationFields(c *Generation, family wire.Format, model, operation string) (Object, error) {
	count := operation == "token_count"
	if !count && (family == wire.Bedrock || family == wire.Anthropic) && present(c.Parameters["seed"]) {
		return nil, unsupported("seed")
	}
	if len(c.Tools) > 0 && (family == wire.Bedrock || family == wire.Gemini) && matchesDefault(c.Parameters["parallel_tool_calls"], "false") {
		return nil, unsupported("parallel_tool_calls")
	}
	switch family {
	case wire.Bedrock, wire.BedrockCount:
		return encodeBedrock(c, model, operation)
	case wire.Chat:
		return encodeOpenAIChat(c, model)
	case wire.InputTokens:
		return encodeOpenAIResponses(c, model, true)
	case wire.Responses:
		return encodeOpenAIResponses(c, model, false)
	case wire.Anthropic, wire.AnthropicCount:
		return encodeAnthropicGeneration(c, model, count)
	case wire.Gemini, wire.GeminiCount:
		return encodeGeminiGeneration(c, model, count, currentGeminiTurn(c.Messages))
	default:
		return nil, unsupported("operation")
	}
}

func encodeGeneration(c *Generation, family wire.Format, model, operation string) (Object, error) {
	fields, err := encodeGenerationFields(c, family, model, operation)
	if err != nil {
		return nil, err
	}
	if err := c.reasoning.writeTo(fields, family); err != nil {
		return nil, err
	}
	return fields, nil
}

// declaredToolChoice returns the name in a function tool_choice object, which
// must be one of the declared tools.
func declaredToolChoice(v json.RawMessage, toolNames map[string]struct{}) (string, error) {
	choice, err := object(v)
	if err != nil || str(choice["type"]) != "function" {
		return "", unsupported("tool_choice")
	}
	function, err := object(choice["function"])
	name := str(function["name"])
	if err != nil || name == "" {
		return "", unsupported("tool_choice")
	}
	if _, ok := toolNames[name]; !ok {
		return "", unsupported("unknown named tool")
	}
	return name, nil
}

// checkToolChoiceWithoutTools permits only the choices that a request can drop
// when it declares no tools.
func checkToolChoiceWithoutTools(choice json.RawMessage) error {
	if present(choice) && str(choice) != "none" && str(choice) != "auto" {
		return unsupported("tool choice without tools")
	}
	return nil
}

type turnMessage struct {
	Content []any  `json:"content"`
	Role    string `json:"role"`
}

func encodeTurnMessages(
	input []Message,
	target wire.Format,
	wrapToolResult func(m Message, parts []any) any,
) ([]turnMessage, []any, error) {
	messages := make([]turnMessage, 0, len(input))
	system := []any{}
	for i, m := range input {
		if m.Role != "tool" && m.ToolID != "" {
			return nil, nil, unsupported("tool result ID on non-tool message")
		}
		parts, err := encodeParts(m, i, target)
		if err != nil {
			return nil, nil, err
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
			parts = []any{wrapToolResult(m, parts)}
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
		messages = append(messages, turnMessage{Content: parts, Role: role})
	}
	return messages, system, nil
}

func joinText(parts []Part) string {
	var b strings.Builder
	for _, p := range parts {
		b.WriteString(p.Text)
	}
	return b.String()
}
