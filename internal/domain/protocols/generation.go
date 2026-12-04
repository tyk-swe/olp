package protocols

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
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
}
type Generation struct {
	Messages       []Message
	Tools          []Tool
	Parameters     Object
	Extensions     []string
	nullParameters []string
	reasoning      reasoningControls
	Stream         bool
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

// ignoreDefault removes k when its value, as compact JSON, is value: what the
// field means when absent. A client that spells the default out, such as
// `"strict": false` or an empty `include` list, asks the target to preserve
// nothing, so it is not a source extension.
func (r *reader) ignoreDefault(k, value string) {
	v, ok := r.f[k]
	if !ok {
		return
	}
	if bytes.Equal(bytes.TrimSpace(v), []byte(value)) {
		delete(r.f, k)
		return
	}
	var compact bytes.Buffer
	if json.Compact(&compact, v) == nil && compact.String() == value {
		delete(r.f, k)
	}
}
func (r *reader) parameter(from, to string) {
	v := r.take(from)
	if present(v) {
		r.c.Parameters[to] = v
	} else if len(v) != 0 {
		r.c.nullParameters = append(r.c.nullParameters, to)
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
	default:
		err = decodeGeminiGeneration(r)
	}
	if err != nil {
		return nil, err
	}
	r.finish()
	return r.c, nil
}

func decodeTool(t *reader) Tool {
	return Tool{Name: str(t.take("name")), Description: str(t.take("description")), Schema: t.take("parameters")}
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
	switch family {
	case wire.Bedrock, wire.BedrockCount:
		return encodeBedrock(c, model, operation)
	case wire.Chat, wire.InputTokens:
		return encodeOpenAIGeneration(c, model, count)
	case wire.Responses:
		for key := range c.Parameters {
			if key != "max_output_tokens" && key != "temperature" && key != "top_p" && key != "tool_choice" && key != "parallel_tool_calls" {
				return nil, unsupported(key)
			}
		}
		out, err := encodeOpenAIGeneration(c, model, true)
		if err != nil {
			return nil, err
		}
		return maps.Collect(func(yield func(string, json.RawMessage) bool) {
			for key, value := range out {
				if !yield(key, value) {
					return
				}
			}
			for key, value := range c.Parameters {
				if key == "tool_choice" || key == "parallel_tool_calls" {
					continue
				}
				if !yield(key, value) {
					return
				}
			}
			yield("stream", raw(c.Stream))
		}), nil
	case wire.Anthropic, wire.AnthropicCount:
		return encodeAnthropicGeneration(c, model, count)
	case wire.Gemini, wire.GeminiCount:
		return encodeGeminiGeneration(c, model, count, currentGeminiTurn(c.Messages))
	default:
		return nil, unsupported("operation")
	}
}

func encodeGeneration(c *Generation, family wire.Format, model, operation string) (Object, error) {
	if (family == wire.Bedrock || family == wire.BedrockCount) && c.reasoning.active() {
		if c.reasoning.effort != "" {
			return nil, reasoningLevelError("reasoning_effort", c.reasoning.effort)
		}
		return nil, unsupported("reasoning controls")
	}
	fields, err := encodeGenerationFields(c, family, model, operation)
	if err != nil {
		return nil, err
	}
	if err := c.reasoning.writeTo(fields, family); err != nil {
		return nil, err
	}
	return fields, nil
}

func joinText(parts []Part) string {
	var b strings.Builder
	for _, p := range parts {
		b.WriteString(p.Text)
	}
	return b.String()
}
