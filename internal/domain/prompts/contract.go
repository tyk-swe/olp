package prompts

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"regexp"
	"slices"
	"strconv"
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
	Type        string          `json:"type"`
	Enum        []string        `json:"enum,omitempty"`
	Default     json.RawMessage `json:"default,omitempty"`
	Description string          `json:"description,omitempty"`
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
	var props map[string]VariableProperty
	if schema.Properties != nil {
		props = make(map[string]VariableProperty, len(schema.Properties))
		for k, v := range schema.Properties {
			props[k] = VariableProperty{
				Type:        v.Type,
				Enum:        slices.Clone(v.Enum),
				Default:     slices.Clone(v.Default),
				Description: v.Description,
			}
		}
	}
	return &VariableSchema{Type: schema.Type, Properties: props, Required: slices.Clone(schema.Required), AdditionalProperties: schema.AdditionalProperties}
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

func validateProperty(name string, prop VariableProperty) error {
	switch prop.Type {
	case "string", "integer", "number", "boolean", "enum", "array":
	default:
		return fmt.Errorf("%w: variable %q has unsupported type %q", ErrTemplate, name, prop.Type)
	}
	if !utf8.ValidString(prop.Description) || len(prop.Description) > MaxDescriptionBytes {
		return fmt.Errorf("%w: variable %q description is invalid or too long", ErrTemplate, name)
	}
	if prop.Type == "enum" {
		if len(prop.Enum) == 0 || len(prop.Enum) > MaxEnumOptions {
			return fmt.Errorf("%w: enum variable %q must declare between 1 and %d options", ErrTemplate, name, MaxEnumOptions)
		}
	} else if len(prop.Enum) > 0 {
		if prop.Type != "string" || len(prop.Enum) > MaxEnumOptions {
			return fmt.Errorf("%w: variable %q of type %q cannot declare enum options", ErrTemplate, name, prop.Type)
		}
	}
	for i, option := range prop.Enum {
		if !utf8.ValidString(option) || option == "" || slices.Contains(prop.Enum[:i], option) {
			return fmt.Errorf("%w: variable %q has duplicate or invalid enum option", ErrTemplate, name)
		}
	}
	if len(bytes.TrimSpace(prop.Default)) > 0 {
		if _, err := parseJSONValue(name, prop, prop.Default); err != nil {
			return fmt.Errorf("%w: invalid default for variable %q", ErrTemplate, name)
		}
	}
	return nil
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
		if !namePattern.MatchString(name) {
			return fmt.Errorf("%w: invalid variable name %q", ErrTemplate, name)
		}
		if err := validateProperty(name, property); err != nil {
			return err
		}
	}
	for i, name := range schema.Required {
		if _, ok := schema.Properties[name]; !ok || slices.Contains(schema.Required[:i], name) {
			return fmt.Errorf("%w: invalid required variable %q", ErrTemplate, name)
		}
	}
	if !validParameters(d.DefaultParameters) || len(d.Messages) == 0 || len(d.Messages) > 256 || !validMessages(d.Messages, MaxTemplateBytes) {
		return ErrTemplate
	}
	for _, msg := range d.Messages {
		nodes, err := parseTemplate(msg.Content)
		if err != nil {
			return err
		}
		if err := validateNodes(nodes, schema, false); err != nil {
			return err
		}
	}
	return nil
}

func parseJSONValue(name string, prop VariableProperty, raw json.RawMessage) (renderedValue, error) {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || !json.Valid(raw) {
		return renderedValue{}, fmt.Errorf("%w: variable %q must be valid JSON", ErrTemplate, name)
	}
	switch prop.Type {
	case "string":
		if trimmed[0] != '"' {
			return renderedValue{}, fmt.Errorf("%w: variable %q must be a string", ErrTemplate, name)
		}
		var s string
		if err := json.Unmarshal(raw, &s); err != nil || !utf8.ValidString(s) {
			return renderedValue{}, fmt.Errorf("%w: variable %q must be a valid UTF-8 string", ErrTemplate, name)
		}
		if len(prop.Enum) > 0 && !slices.Contains(prop.Enum, s) {
			return renderedValue{}, fmt.Errorf("%w: variable %q must be one of the allowed enum values", ErrTemplate, name)
		}
		return renderedValue{present: true, kind: "string", text: s, truthy: s != ""}, nil

	case "enum":
		if trimmed[0] != '"' {
			return renderedValue{}, fmt.Errorf("%w: variable %q must be a string enum value", ErrTemplate, name)
		}
		var s string
		if err := json.Unmarshal(raw, &s); err != nil || !utf8.ValidString(s) || !slices.Contains(prop.Enum, s) {
			return renderedValue{}, fmt.Errorf("%w: variable %q must be one of the allowed enum values", ErrTemplate, name)
		}
		return renderedValue{present: true, kind: "enum", text: s, truthy: s != ""}, nil

	case "integer":
		n, err := strconv.ParseInt(trimmed, 10, 64)
		if err != nil {
			return renderedValue{}, fmt.Errorf("%w: variable %q must be an integer", ErrTemplate, name)
		}
		return renderedValue{present: true, kind: "integer", text: strconv.FormatInt(n, 10), truthy: n != 0}, nil

	case "number":
		if trimmed[0] != '-' && (trimmed[0] < '0' || trimmed[0] > '9') {
			return renderedValue{}, fmt.Errorf("%w: variable %q must be a number", ErrTemplate, name)
		}
		var f float64
		if err := json.Unmarshal(raw, &f); err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
			return renderedValue{}, fmt.Errorf("%w: variable %q must be a finite number", ErrTemplate, name)
		}
		return renderedValue{present: true, kind: "number", text: trimmed, truthy: f != 0}, nil

	case "boolean":
		if trimmed != "true" && trimmed != "false" {
			return renderedValue{}, fmt.Errorf("%w: variable %q must be a boolean", ErrTemplate, name)
		}
		b := trimmed == "true"
		return renderedValue{present: true, kind: "boolean", text: trimmed, truthy: b}, nil

	case "array":
		if trimmed[0] != '[' {
			return renderedValue{}, fmt.Errorf("%w: variable %q must be a string array", ErrTemplate, name)
		}
		var items []string
		if err := json.Unmarshal(raw, &items); err != nil || len(items) > MaxArrayItems {
			return renderedValue{}, fmt.Errorf("%w: variable %q must be an array of at most %d strings", ErrTemplate, name, MaxArrayItems)
		}
		for _, item := range items {
			if !utf8.ValidString(item) {
				return renderedValue{}, fmt.Errorf("%w: variable %q contains invalid UTF-8", ErrTemplate, name)
			}
		}
		return renderedValue{present: true, kind: "array", text: strings.Join(items, ", "), truthy: len(items) > 0, items: items}, nil

	default:
		return renderedValue{}, fmt.Errorf("%w: variable %q has unsupported type %q", ErrTemplate, name, prop.Type)
	}
}

func parseStringValue(name string, prop VariableProperty, value string) (renderedValue, error) {
	if !utf8.ValidString(value) {
		return renderedValue{}, fmt.Errorf("%w: variable %q contains invalid UTF-8", ErrTemplate, name)
	}
	switch prop.Type {
	case "string":
		if len(prop.Enum) > 0 && !slices.Contains(prop.Enum, value) {
			return renderedValue{}, fmt.Errorf("%w: variable %q must be one of the allowed enum values", ErrTemplate, name)
		}
		return renderedValue{present: true, kind: "string", text: value, truthy: value != ""}, nil
	case "enum":
		if !slices.Contains(prop.Enum, value) {
			return renderedValue{}, fmt.Errorf("%w: variable %q must be one of the allowed enum values", ErrTemplate, name)
		}
		return renderedValue{present: true, kind: "enum", text: value, truthy: value != ""}, nil
	case "integer":
		return parseJSONValue(name, prop, json.RawMessage(strings.TrimSpace(value)))
	case "number":
		return parseJSONValue(name, prop, json.RawMessage(strings.TrimSpace(value)))
	case "boolean":
		return parseJSONValue(name, prop, json.RawMessage(strings.TrimSpace(value)))
	case "array":
		return parseJSONValue(name, prop, json.RawMessage(strings.TrimSpace(value)))
	default:
		return renderedValue{}, fmt.Errorf("%w: variable %q has unsupported type %q", ErrTemplate, name, prop.Type)
	}
}

func resolvePartialValues(schema *VariableSchema, parent map[string]renderedValue) (map[string]renderedValue, error) {
	resolved := make(map[string]renderedValue, len(parent)+len(schema.Properties))
	maps.Copy(resolved, parent)
	for name, prop := range schema.Properties {
		if existing, ok := resolved[name]; ok && existing.present {
			continue
		}
		if len(bytes.TrimSpace(prop.Default)) > 0 {
			val, err := parseJSONValue(name, prop, prop.Default)
			if err != nil {
				return nil, err
			}
			resolved[name] = val
			continue
		}
		if slices.Contains(schema.Required, name) {
			return nil, fmt.Errorf("%w: missing required partial variable %q", ErrTemplate, name)
		}
		resolved[name] = renderedValue{present: false, kind: prop.Type}
	}
	return resolved, nil
}

func (d Definition) RenderMessages(vars map[string]string, limit int64) ([]Message, error) {
	if err := d.Validate(); err != nil {
		return nil, err
	}
	values := make(map[string]renderedValue, len(d.VariableSchema.Properties))
	for name, prop := range d.VariableSchema.Properties {
		raw, ok := vars[name]
		if ok {
			val, err := parseStringValue(name, prop, raw)
			if err != nil {
				return nil, err
			}
			values[name] = val
			continue
		}
		if len(bytes.TrimSpace(prop.Default)) > 0 {
			val, err := parseJSONValue(name, prop, prop.Default)
			if err != nil {
				return nil, err
			}
			values[name] = val
			continue
		}
		if slices.Contains(d.VariableSchema.Required, name) {
			return nil, fmt.Errorf("%w: missing required variable %q", ErrTemplate, name)
		}
		values[name] = renderedValue{present: false, kind: prop.Type}
	}
	return d.renderWithValues(values, limit, nil)
}

func (d Definition) RenderJSONMessages(vars map[string]json.RawMessage, limit int64) ([]Message, error) {
	return d.RenderJSONMessagesWithPartials(vars, limit, nil)
}

func (d Definition) RenderJSONMessagesWithPartials(vars map[string]json.RawMessage, limit int64, resolver PartialResolver) ([]Message, error) {
	if err := d.Validate(); err != nil {
		return nil, err
	}
	values := make(map[string]renderedValue, len(d.VariableSchema.Properties))
	for name, prop := range d.VariableSchema.Properties {
		raw, ok := vars[name]
		if ok {
			val, err := parseJSONValue(name, prop, raw)
			if err != nil {
				return nil, err
			}
			values[name] = val
			continue
		}
		if len(bytes.TrimSpace(prop.Default)) > 0 {
			val, err := parseJSONValue(name, prop, prop.Default)
			if err != nil {
				return nil, err
			}
			values[name] = val
			continue
		}
		if slices.Contains(d.VariableSchema.Required, name) {
			return nil, fmt.Errorf("%w: missing required variable %q", ErrTemplate, name)
		}
		values[name] = renderedValue{present: false, kind: prop.Type}
	}
	return d.renderWithValues(values, limit, resolver)
}

func (d Definition) renderWithValues(values map[string]renderedValue, limit int64, resolver PartialResolver) ([]Message, error) {
	remaining := limit
	rc := &renderContext{
		remaining: &remaining,
		resolver:  resolver,
		depth:     0,
		active:    make(map[string]bool),
	}
	rendered := make([]Message, 0, len(d.Messages))
	for _, msg := range d.Messages {
		nodes, err := parseTemplate(msg.Content)
		if err != nil {
			return nil, err
		}
		var out strings.Builder
		if err := rc.renderNodes(&out, nodes, values, nil); err != nil {
			return nil, err
		}
		rendered = append(rendered, Message{Role: msg.Role, Content: out.String()})
	}
	return rendered, nil
}
