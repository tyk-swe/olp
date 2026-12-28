package prompts

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

func TestRenderOptionalAndPrimitiveVariables(t *testing.T) {
	t.Parallel()
	def := Definition{
		Messages: []Message{{Role: "user", Content: "{{count}} {{optional}}"}, {Role: "developer", Content: "{{active}} {{extra}}"}},
		VariableSchema: &VariableSchema{Type: "object", AdditionalProperties: true, Properties: map[string]VariableProperty{
			"count": {Type: "integer"}, "optional": {Type: "string"}, "active": {Type: "boolean"}, "unused": {Type: "number"},
		}, Required: []string{"count"}},
	}
	got, err := def.RenderJSONMessages(map[string]json.RawMessage{"count": []byte("42"), "active": []byte("true"), "extra": []byte("1")}, 1024)
	if err != nil || len(got) != 2 || got[0].Content != "42 " || got[1].Content != "true {{extra}}" {
		t.Fatalf("rendered = %+v, err=%v", got, err)
	}
}

func TestValidateTypedVariablesDefaultsAndUndeclared(t *testing.T) {
	t.Parallel()

	valid := Definition{
		Messages: []Message{{
			Role:    "user",
			Content: "Tone: {{tone}}, Count: {{count}}, Score: {{score}}, {{#include_examples}}Examples: {{#examples}}[{{.}}]{{/examples}}{{/include_examples}}{{^include_examples}}None{{/include_examples}} ({{note}})",
		}},
		VariableSchema: &VariableSchema{
			Type: "object",
			Properties: map[string]VariableProperty{
				"tone":             {Type: "enum", Enum: []string{"formal", "casual"}, Default: json.RawMessage(`"formal"`), Description: "Response tone"},
				"count":            {Type: "integer", Default: json.RawMessage(`3`)},
				"score":            {Type: "number", Default: json.RawMessage(`0.75`)},
				"include_examples": {Type: "boolean", Default: json.RawMessage(`false`)},
				"examples":         {Type: "array", Default: json.RawMessage(`["a","b"]`)},
				"note":             {Type: "string", Default: json.RawMessage(`"default note"`)},
			},
			Required: []string{},
		},
	}
	if err := valid.Validate(); err != nil {
		t.Fatalf("expected valid definition, got error: %v", err)
	}

	// Undeclared placeholder rejected when AdditionalProperties is false.
	undeclared := valid.Clone()
	undeclared.Messages = []Message{{Role: "user", Content: "Hello {{typo_var}}"}}
	if err := undeclared.Validate(); !errors.Is(err, ErrTemplate) || !strings.Contains(err.Error(), "typo_var") {
		t.Fatalf("expected undeclared variable error naming typo_var, got: %v", err)
	}

	// Invalid default type rejected.
	badDefault := valid.Clone()
	badDefault.VariableSchema.Properties["count"] = VariableProperty{Type: "integer", Default: json.RawMessage(`"not-an-int"`)}
	if err := badDefault.Validate(); !errors.Is(err, ErrTemplate) || !strings.Contains(err.Error(), "count") {
		t.Fatalf("expected invalid default error naming count, got: %v", err)
	}

	// Invalid enum default rejected.
	badEnumDefault := valid.Clone()
	badEnumDefault.VariableSchema.Properties["tone"] = VariableProperty{Type: "enum", Enum: []string{"formal", "casual"}, Default: json.RawMessage(`"angry"`)}
	if err := badEnumDefault.Validate(); !errors.Is(err, ErrTemplate) {
		t.Fatalf("expected invalid enum default error, got: %v", err)
	}

	// Unsupported type rejected.
	badType := valid.Clone()
	badType.VariableSchema.Properties["note"] = VariableProperty{Type: "object"}
	if err := badType.Validate(); !errors.Is(err, ErrTemplate) {
		t.Fatalf("expected unsupported type error, got: %v", err)
	}

	// Unclosed section rejected.
	unclosed := valid.Clone()
	unclosed.Messages = []Message{{Role: "user", Content: "{{#include_examples}}unclosed"}}
	if err := unclosed.Validate(); !errors.Is(err, ErrTemplate) {
		t.Fatalf("expected unclosed section error, got: %v", err)
	}

	// {{.}} outside array loop rejected.
	dotOutside := valid.Clone()
	dotOutside.Messages = []Message{{Role: "user", Content: "Item: {{.}}"}}
	if err := dotOutside.Validate(); !errors.Is(err, ErrTemplate) {
		t.Fatalf("expected {{.}} outside loop error, got: %v", err)
	}
}

func TestRenderJSONTypedDefaultsConditionalsLoopsAndNonRecursive(t *testing.T) {
	t.Parallel()

	def := Definition{
		Messages: []Message{{
			Role:    "user",
			Content: "Tone={{tone}};N={{count}};R={{ratio}};{{#flag}}YES:{{note}}{{/flag}}{{^flag}}NO{{/flag}};{{#items}}[{{.}}]{{/items}}{{^items}}EMPTY{{/items}}",
		}},
		VariableSchema: &VariableSchema{
			Type: "object",
			Properties: map[string]VariableProperty{
				"tone":  {Type: "enum", Enum: []string{"formal", "casual"}, Default: json.RawMessage(`"formal"`)},
				"count": {Type: "integer", Default: json.RawMessage(`5`)},
				"ratio": {Type: "number", Default: json.RawMessage(`0.5`)},
				"flag":  {Type: "boolean", Default: json.RawMessage(`false`)},
				"note":  {Type: "string", Default: json.RawMessage(`"ok"`)},
				"items": {Type: "array", Default: json.RawMessage(`["one","two"]`)},
			},
			Required: []string{},
		},
	}

	// Omitted optional variables use declared defaults.
	got, err := def.RenderJSONMessages(map[string]json.RawMessage{}, 1024)
	if err != nil {
		t.Fatalf("render defaults failed: %v", err)
	}
	want := "Tone=formal;N=5;R=0.5;NO;[one][two]"
	if got[0].Content != want {
		t.Fatalf("got %q, want %q", got[0].Content, want)
	}

	// Explicit values + non-recursive substitution (template injection guard).
	got, err = def.RenderJSONMessages(map[string]json.RawMessage{
		"tone":  json.RawMessage(`"casual"`),
		"count": json.RawMessage(`10`),
		"ratio": json.RawMessage(`1.25`),
		"flag":  json.RawMessage(`true`),
		"note":  json.RawMessage(`"{{tone}} {{> 11111111-1111-4111-8111-111111111111@production}}"`),
		"items": json.RawMessage(`[]`),
	}, 1024)
	if err != nil {
		t.Fatalf("render explicit failed: %v", err)
	}
	want = "Tone=casual;N=10;R=1.25;YES:{{tone}} {{> 11111111-1111-4111-8111-111111111111@production}};EMPTY"
	if got[0].Content != want {
		t.Fatalf("got %q, want %q", got[0].Content, want)
	}

	// Type / enum mismatches must return ErrTemplate.
	badInputs := []map[string]json.RawMessage{
		{"tone": json.RawMessage(`"unknown"`)},
		{"count": json.RawMessage(`3.14`)},
		{"count": json.RawMessage(`"5"`)},
		{"flag": json.RawMessage(`"true"`)},
		{"items": json.RawMessage(`"not-an-array"`)},
		{"items": json.RawMessage(`null`)},
	}
	for _, vars := range badInputs {
		if _, err := def.RenderJSONMessages(vars, 1024); !errors.Is(err, ErrTemplate) {
			t.Fatalf("expected ErrTemplate for %v, got %v", vars, err)
		}
	}
}

func TestRenderPartialsDepthCycleAndLimit(t *testing.T) {
	t.Parallel()

	p1 := "11111111-1111-4111-8111-111111111111"
	p2 := "22222222-2222-4222-8222-222222222222"
	p3 := "33333333-3333-4333-8333-333333333333"
	p4 := "44444444-4444-4444-8444-444444444444"
	r1 := "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"

	emptySchema := func() *VariableSchema {
		return &VariableSchema{Type: "object", Properties: map[string]VariableProperty{}, Required: []string{}}
	}

	defs := map[string]*Definition{
		p1 + "@" + r1: {
			Messages: []Message{{Role: "system", Content: "L1({{tone}})->{{> " + p2 + "@production}}"}},
			VariableSchema: &VariableSchema{
				Type:       "object",
				Properties: map[string]VariableProperty{"tone": {Type: "string", Default: json.RawMessage(`"strict"`)}},
				Required:   []string{},
			},
		},
		p2 + "@production": {
			Messages:       []Message{{Role: "system", Content: "L2->{{> " + p3 + "@staging}}"}},
			VariableSchema: emptySchema(),
		},
		p3 + "@staging": {
			Messages:       []Message{{Role: "system", Content: "L3"}},
			VariableSchema: emptySchema(),
		},
	}
	resolver := func(ref PartialRef) (*Definition, error) {
		if d, ok := defs[ref.String()]; ok {
			return d, nil
		}
		return nil, ErrTemplate
	}

	root := Definition{
		Messages:       []Message{{Role: "user", Content: "Root->{{> " + p1 + "@" + r1 + "}}"}},
		VariableSchema: emptySchema(),
	}

	// Depth 3 succeeds.
	got, err := root.RenderJSONMessagesWithPartials(map[string]json.RawMessage{}, 1024, resolver)
	if err != nil {
		t.Fatalf("expected depth-3 partial render to succeed, got: %v", err)
	}
	if got[0].Content != "Root->L1(strict)->L2->L3" {
		t.Fatalf("got %q, want %q", got[0].Content, "Root->L1(strict)->L2->L3")
	}

	// Output limit exceeded returns ErrRenderTooLarge.
	if _, err := root.RenderJSONMessagesWithPartials(map[string]json.RawMessage{}, 10, resolver); !errors.Is(err, ErrRenderTooLarge) {
		t.Fatalf("expected ErrRenderTooLarge, got %v", err)
	}

	// Depth 4 fails.
	defs[p3+"@staging"] = &Definition{
		Messages:       []Message{{Role: "system", Content: "L3->{{> " + p4 + "@production}}"}},
		VariableSchema: emptySchema(),
	}
	defs[p4+"@production"] = &Definition{
		Messages:       []Message{{Role: "system", Content: "L4"}},
		VariableSchema: emptySchema(),
	}
	if _, err := root.RenderJSONMessagesWithPartials(map[string]json.RawMessage{}, 1024, resolver); !errors.Is(err, ErrTemplate) {
		t.Fatalf("expected depth-4 partial error, got %v", err)
	}

	// Cycle fails.
	defs[p2+"@production"] = &Definition{
		Messages:       []Message{{Role: "system", Content: "Cycle->{{> " + p1 + "@" + r1 + "}}"}},
		VariableSchema: emptySchema(),
	}
	if _, err := root.RenderJSONMessagesWithPartials(map[string]json.RawMessage{}, 1024, resolver); !errors.Is(err, ErrTemplate) {
		t.Fatalf("expected circular partial error, got %v", err)
	}
}
