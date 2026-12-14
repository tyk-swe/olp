package prompts

import (
	"encoding/json"
	"errors"
	"iter"
	"maps"
	"math"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/tyk-swe/olp/internal/domain/ptr"
)

const MaxTemplateBytes = 64 << 10

var namePattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,63}$`)
var ErrTemplate = errors.New("invalid prompt template or variables")
var ErrRenderTooLarge = errors.New("rendered prompt exceeds input limit")

type Message struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

type VariableProperty struct {
	Type string `json:"type"`
}

type VariableSchema struct {
	Type                 string                      `json:"type"`
	Properties           map[string]VariableProperty `json:"properties"`
	Required             []string                    `json:"required"`
	AdditionalProperties bool                        `json:"additionalProperties"`
}

type Parameters struct {
	Temperature     *float64 `json:"temperature,omitempty"`
	TopP            *float64 `json:"top_p,omitempty"`
	MaxOutputTokens *int64   `json:"max_output_tokens,omitempty"`
}

type Definition struct {
	Messages          []Message       `json:"messages"`
	VariableSchema    *VariableSchema `json:"variable_schema"`
	DefaultParameters *Parameters     `json:"default_parameters,omitempty"`
}

func (d Definition) Clone() Definition {
	return Definition{
		Messages:          slices.Clone(d.Messages),
		VariableSchema:    cloneSchema(d.VariableSchema),
		DefaultParameters: cloneParameters(d.DefaultParameters),
	}
}

func cloneSchema(schema *VariableSchema) *VariableSchema {
	if schema == nil {
		return nil
	}
	return &VariableSchema{Type: schema.Type, Properties: maps.Clone(schema.Properties), Required: slices.Clone(schema.Required), AdditionalProperties: schema.AdditionalProperties}
}

func cloneParameters(parameters *Parameters) *Parameters {
	if parameters == nil {
		return nil
	}
	return &Parameters{Temperature: ptr.Clone(parameters.Temperature), TopP: ptr.Clone(parameters.TopP), MaxOutputTokens: ptr.Clone(parameters.MaxOutputTokens)}
}

func validParameters(p *Parameters) bool {
	if p == nil {
		return true
	}
	return (p.Temperature == nil || !math.IsNaN(*p.Temperature) && *p.Temperature >= 0 && *p.Temperature <= 2) &&
		(p.TopP == nil || !math.IsNaN(*p.TopP) && *p.TopP >= 0 && *p.TopP <= 1) &&
		(p.MaxOutputTokens == nil || *p.MaxOutputTokens > 0 && *p.MaxOutputTokens <= 2147483647)
}

func validMessages(messages []Message, remaining int) bool {
	if len(messages) == 0 {
		return true
	}
	message := messages[0]
	if !slices.Contains([]string{"system", "developer", "user", "assistant"}, message.Role) || !utf8.ValidString(message.Content) || len(message.Content) > remaining {
		return false
	}
	return validMessages(messages[1:], remaining-len(message.Content))
}

func (d Definition) Validate() error {
	schema := d.VariableSchema
	if schema == nil || schema.Type != "object" || len(schema.Properties) > 256 || len(schema.Required) > len(schema.Properties) {
		return ErrTemplate
	}
	if encoded, err := json.Marshal(schema); err != nil || len(encoded) > MaxTemplateBytes {
		return ErrTemplate
	}
	for name, property := range schema.Properties {
		if !namePattern.MatchString(name) || property.Type == "" {
			return ErrTemplate
		}
	}
	for i, name := range schema.Required {
		if _, ok := schema.Properties[name]; !ok || slices.Contains(schema.Required[:i], name) {
			return ErrTemplate
		}
	}
	if !validParameters(d.DefaultParameters) || len(d.Messages) == 0 || len(d.Messages) > 256 || !validMessages(d.Messages, MaxTemplateBytes) {
		return ErrTemplate
	}
	return nil
}

func render(template string, vars map[string]string, limit int64) (string, error) {
	var out strings.Builder
	write := func(segment string) error {
		if int64(out.Len())+int64(len(segment)) > limit {
			return ErrRenderTooLarge
		}
		out.WriteString(segment)
		return nil
	}
	for i := 0; i < len(template); {
		rel := strings.Index(template[i:], "{{")
		if rel < 0 {
			if err := write(template[i:]); err != nil {
				return "", err
			}
			break
		}
		if err := write(template[i : i+rel]); err != nil {
			return "", err
		}
		start := i + rel
		if start+2 < len(template) && template[start+2] == '{' {
			if err := write("{"); err != nil {
				return "", err
			}
			i = start + 1
			continue
		}
		closeRel := strings.Index(template[start+2:], "}}")
		if closeRel < 0 {
			if err := write(template[start:]); err != nil {
				return "", err
			}
			break
		}
		candidate := strings.TrimSpace(template[start+2 : start+2+closeRel])
		if value, ok := vars[candidate]; ok {
			if err := write(value); err != nil {
				return "", err
			}
			i = start + 2 + closeRel + 2
			continue
		}
		if err := write("{{"); err != nil {
			return "", err
		}
		i = start + 2
	}
	return out.String(), nil
}

type renderedMessage struct {
	message Message
	err     error
}

func renderMessages(messages []Message, vars map[string]string, remaining int64) iter.Seq[renderedMessage] {
	return func(yield func(renderedMessage) bool) {
		if len(messages) == 0 {
			return
		}
		content, err := render(messages[0].Content, vars, remaining)
		if !yield(renderedMessage{message: Message{Role: messages[0].Role, Content: content}, err: err}) || err != nil {
			return
		}
		renderMessages(messages[1:], vars, remaining-int64(len(content)))(yield)
	}
}

func (d Definition) RenderMessages(vars map[string]string, limit int64) ([]Message, error) {
	if d.Validate() != nil {
		return nil, ErrTemplate
	}
	for _, name := range d.VariableSchema.Required {
		if _, ok := vars[name]; !ok {
			return nil, ErrTemplate
		}
	}
	values := make(map[string]string, len(d.VariableSchema.Properties))
	for name := range d.VariableSchema.Properties {
		if !utf8.ValidString(vars[name]) {
			return nil, ErrTemplate
		}
		values[name] = vars[name]
	}
	return collectMessages(d.Messages, values, limit)
}

func (d Definition) RenderJSONMessages(vars map[string]json.RawMessage, limit int64) ([]Message, error) {
	if d.VariableSchema == nil {
		return nil, ErrTemplate
	}
	values := make(map[string]string)
	for name := range d.VariableSchema.Properties {
		raw, ok := vars[name]
		if !ok {
			continue
		}
		value := strings.TrimSpace(string(raw))
		if !json.Valid(raw) || value[0] == '{' || value[0] == '[' {
			return nil, ErrTemplate
		}
		if value[0] == '"' {
			var decoded string
			if json.Unmarshal(raw, &decoded) != nil {
				return nil, ErrTemplate
			}
			values[name] = decoded
		} else {
			values[name] = value
		}
	}
	return d.RenderMessages(values, limit)
}

func collectMessages(messages []Message, vars map[string]string, limit int64) ([]Message, error) {
	results := slices.Collect(renderMessages(messages, vars, limit))
	if len(results) > 0 && results[len(results)-1].err != nil {
		return nil, results[len(results)-1].err
	}
	return slices.Collect(func(yield func(Message) bool) {
		for _, result := range results {
			if !yield(result.message) {
				return
			}
		}
	}), nil
}
