package prompts

import (
	"encoding/json"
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
