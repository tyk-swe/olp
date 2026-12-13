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
}

type paramPair struct {
	canonical, wire string
}

type Generation struct {
	Messages           []Message
	Tools              []Tool
	Parameters         Object
	Extensions         []string
	Dropped            []string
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

var statefulTopLevel = map[string]bool{
	"store":                true,
	"background":           true,
	"previous_response_id": true,
	"conversation":         true,
	"prompt":               true,
}

func (r *reader) finish() {
	for k, v := range r.f {
		if !present(v) {
			continue
		}
		if r.path == "" && statefulTopLevel[k] {
			r.c.Extensions = append(r.c.Extensions, "/"+k)
		} else {
			r.c.Dropped = append(r.c.Dropped, r.path+"/"+k)
		}
	}
}

// ignoreDefault removes k when its value, as compact JSON, is value: what the
// field means when absent. A client that spells the default out, such as
// `"strict": false` or an empty `include` list, asks the target to preserve
// nothing, so it is not a source extension.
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
	if family == wire.Bedrock || family == wire.BedrockCount {
		return fields, nil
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
