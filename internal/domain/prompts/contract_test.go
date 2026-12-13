package prompts

import (
	"errors"
	"math"
	"strings"
	"testing"
)

func TestDefinitionValidationEnforcesSchemaMessageRolesAndVariableCoverage(t *testing.T) {
	t.Parallel()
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
	emptySchema := &VariableSchema{Type: "object", Properties: map[string]VariableProperty{}, Required: []string{}}
	nameSchema := &VariableSchema{Type: "object", Properties: map[string]VariableProperty{"name": {Type: "string"}}, Required: []string{"name"}}
	invalidDefs := map[string]Definition{
		"empty messages": {
			VariableSchema: emptySchema,
		},
		"messages without variable_schema": {
			Messages: []Message{{Role: "user", Content: "hi"}},
		},
		"system message after first turn": {
			Messages: []Message{
				{Role: "user", Content: "hi"},
				{Role: "system", Content: "late system"},
			},
			VariableSchema: emptySchema,
		},
		"declared variable never referenced": {
			Messages:       []Message{{Role: "user", Content: "Static prompt"}},
			VariableSchema: nameSchema,
		},
		"unclosed opening braces misses declared variable": {
			Messages:       []Message{{Role: "user", Content: "Hello {{name"}},
			VariableSchema: nameSchema,
		},
		"duplicate variable names": {
			Messages: []Message{{Role: "user", Content: "Hello {{name}}"}},
			VariableSchema: &VariableSchema{
				Type:       "object",
				Properties: map[string]VariableProperty{"name": {Type: "string"}},
				Required:   []string{"name", "name"},
			},
		},
		"additionalProperties allowed in schema": {
			Messages: []Message{{Role: "user", Content: "Hello {{name}}"}},
			VariableSchema: &VariableSchema{
				Type:                 "object",
				Properties:           map[string]VariableProperty{"name": {Type: "string"}},
				Required:             []string{"name"},
				AdditionalProperties: true,
			},
		},
		"NaN temperature": {
			Messages:          []Message{{Role: "user", Content: "Hi"}},
			VariableSchema:    emptySchema,
			DefaultParameters: &Parameters{Temperature: &nan},
		},
		"temperature above 2": {
			Messages:          []Message{{Role: "user", Content: "Hi"}},
			VariableSchema:    emptySchema,
			DefaultParameters: &Parameters{Temperature: &tooHighTemp},
		},
		"zero max_output_tokens": {
			Messages:          []Message{{Role: "user", Content: "Hi"}},
			VariableSchema:    emptySchema,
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
}

func TestPromptTemplatesPreserveLiteralBracesAndDeveloperRole(t *testing.T) {
	t.Parallel()
	def := Definition{
		Messages: []Message{
			{Role: "developer", Content: `Return JSON {"user":{"name":"{{ name }}"}} and JSX <Box style={{color:"red"}}/> or {{undeclared}}.`},
			{Role: "user", Content: `Also handle triple {{{name}}} and stray }} braces.`},
		},
		VariableSchema: &VariableSchema{
			Type:       "object",
			Properties: map[string]VariableProperty{"name": {Type: "string"}},
			Required:   []string{"name"},
		},
	}
	if err := def.Validate(); err != nil {
		t.Fatalf("Validate rejected prompt with literal braces and developer role: %v", err)
	}
	rendered, err := def.RenderMessages(map[string]string{"name": "Ada"}, 1024)
	if err != nil {
		t.Fatalf("RenderMessages failed: %v", err)
	}
	wantDev := `Return JSON {"user":{"name":"Ada"}} and JSX <Box style={{color:"red"}}/> or {{undeclared}}.`
	wantUser := `Also handle triple {Ada} and stray }} braces.`
	if rendered[0].Role != "developer" || rendered[0].Content != wantDev || rendered[1].Content != wantUser {
		t.Fatalf("rendered = %+v", rendered)
	}
}
