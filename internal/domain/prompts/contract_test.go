package prompts

import (
	"errors"
	"math"
	"strings"
	"testing"
)

func TestDefinitionValidationEnforcesSchemaMessageRolesAndVariableCoverage(t *testing.T) {
	t.Parallel()
	legacy := Definition{
		Template:  "Hello {{user_name}}, welcome to {{topic}}.",
		Variables: []string{"user_name", "topic"},
	}
	if err := legacy.Validate(); err != nil {
		t.Fatalf("valid legacy prompt rejected: %v", err)
	}

	temp := 0.7
	topP := 0.9
	maxOut := int64(512)
	structured := Definition{
		Messages: []Message{
			{Role: "system", Content: "Act as {{persona}}."},
			{Role: "user", Content: "Summarize {{document}}."},
		},
		VariableSchema: &VariableSchema{
			Type: "object",
			Properties: map[string]VariableProperty{
				"persona":  {Type: "string"},
				"document": {Type: "string"},
			},
			Required: []string{"persona", "document"},
		},
		DefaultParameters: &Parameters{Temperature: &temp, TopP: &topP, MaxOutputTokens: &maxOut},
	}
	if err := structured.Validate(); err != nil {
		t.Fatalf("valid structured prompt rejected: %v", err)
	}

	cloned := structured.Clone()
	cloned.Messages[0].Content = "mutated"
	*cloned.DefaultParameters.Temperature = 1.9
	if structured.Messages[0].Content == "mutated" || *structured.DefaultParameters.Temperature == 1.9 {
		t.Fatal("Clone shared mutable backing state with original Definition")
	}

	nan := math.NaN()
	tooHighTemp := 2.1
	zeroTokens := int64(0)
	invalidDefs := map[string]Definition{
		"messages combined with legacy template": {
			Template:       "hi",
			Messages:       []Message{{Role: "user", Content: "hi"}},
			VariableSchema: &VariableSchema{Type: "object"},
		},
		"messages without variable_schema": {
			Messages: []Message{{Role: "user", Content: "hi"}},
		},
		"variable_schema combined with legacy variables": {
			Template:       "hi {{x}}",
			Variables:      []string{"x"},
			VariableSchema: &VariableSchema{Type: "object", Properties: map[string]VariableProperty{"x": {Type: "string"}}, Required: []string{"x"}},
		},
		"system message after first turn": {
			Messages: []Message{
				{Role: "user", Content: "hi"},
				{Role: "system", Content: "late system"},
			},
			VariableSchema: &VariableSchema{Type: "object"},
		},
		"undeclared placeholder in template": {
			Template:  "Hello {{undeclared}}",
			Variables: []string{},
		},
		"declared variable never referenced": {
			Template:  "Static prompt",
			Variables: []string{"unused"},
		},
		"unclosed opening braces": {
			Template:  "Hello {{name",
			Variables: []string{"name"},
		},
		"stray closing braces": {
			Template:  "Hello }} world {{name}}",
			Variables: []string{"name"},
		},
		"duplicate variable names": {
			Template:  "Hello {{name}}",
			Variables: []string{"name", "name"},
		},
		"additionalProperties allowed in schema": {
			Template: "Hello {{name}}",
			VariableSchema: &VariableSchema{
				Type:                 "object",
				Properties:           map[string]VariableProperty{"name": {Type: "string"}},
				Required:             []string{"name"},
				AdditionalProperties: true,
			},
		},
		"NaN temperature": {
			Template:          "Hi",
			DefaultParameters: &Parameters{Temperature: &nan},
		},
		"temperature above 2": {
			Template:          "Hi",
			DefaultParameters: &Parameters{Temperature: &tooHighTemp},
		},
		"zero max_output_tokens": {
			Template:          "Hi",
			DefaultParameters: &Parameters{MaxOutputTokens: &zeroTokens},
		},
	}
	for name, def := range invalidDefs {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if err := def.Validate(); !errors.Is(err, ErrTemplate) {
				t.Fatalf("%s: Validate() = %v, want ErrTemplate", name, err)
			}
		})
	}
}

func TestRenderMessagesPreventsSecondPassInjectionAndEnforcesCumulativeLimit(t *testing.T) {
	t.Parallel()
	def := Definition{
		Messages: []Message{
			{Role: "system", Content: "System {{a}}"},
			{Role: "user", Content: "User {{b}}"},
		},
		VariableSchema: &VariableSchema{
			Type: "object",
			Properties: map[string]VariableProperty{
				"a": {Type: "string"},
				"b": {Type: "string"},
			},
			Required: []string{"a", "b"},
		},
	}

	rendered, err := def.RenderMessages(map[string]string{
		"a": "{{b}}",
		"b": "secret",
	}, 1024)
	if err != nil {
		t.Fatalf("RenderMessages failed: %v", err)
	}
	if len(rendered) != 2 || rendered[0].Content != "System {{b}}" || rendered[1].Content != "User secret" {
		t.Fatalf("RenderMessages = %+v, want literal {{b}} in first turn without recursive expansion", rendered)
	}

	if _, err := def.RenderMessages(map[string]string{"a": "only-one"}, 1024); !errors.Is(err, ErrTemplate) {
		t.Fatalf("missing variable error = %v, want ErrTemplate", err)
	}
	if _, err := def.RenderMessages(map[string]string{"a": "x", "extra": "y"}, 1024); !errors.Is(err, ErrTemplate) {
		t.Fatalf("extra variable error = %v, want ErrTemplate", err)
	}

	if _, err := def.RenderMessages(map[string]string{"a": strings.Repeat("x", 20), "b": strings.Repeat("y", 20)}, 30); !errors.Is(err, ErrRenderTooLarge) {
		t.Fatalf("cumulative limit error = %v, want ErrRenderTooLarge", err)
	}

	legacy := Definition{Template: "Hi {{x}}", Variables: []string{"x"}}
	if _, err := legacy.RenderMessages(map[string]string{"x": strings.Repeat("z", MaxTemplateBytes)}, MaxTemplateBytes*2); !errors.Is(err, ErrTemplate) {
		t.Fatalf("legacy MaxTemplateBytes overflow error = %v, want ErrTemplate", err)
	}
}
