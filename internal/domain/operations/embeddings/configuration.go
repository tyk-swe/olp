package embeddings

import (
	"slices"
	"strconv"
	"strings"

	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/operations"
)

func teiTruncationDirections() []string {
	return []string{"left", "right", "Left", "Right"}
}

func bedrockEmbeddingTypes() []string {
	return []string{"float", "binary"}
}

func voyageInputTypes() []string {
	return []string{"query", "document"}
}

func defaults(id string) map[string]operations.Field {
	fields := map[string]operations.Field{}
	boolean := operations.BooleanField("Use a boolean.")
	nullableBoolean := operations.NullableBooleanField()
	positive := operations.FieldSchema(map[string]any{"type": []string{"integer", "null"}, "minimum": 1}, operations.PositiveInt)
	text := operations.FieldSchema(map[string]any{"type": []string{"string", "null"}}, func(v oif.Value) error {
		if !operations.Optional(v) && v.Kind() != oif.String {
			return operations.Invalid("default", "Use text or native null.")
		}
		return nil
	})
	enum := func(values ...string) operations.Field {
		return operations.EnumField("default", "The native option is outside the declared enum.", values)
	}
	switch id {
	case "openai-embeddings":
		fields["dimensions"] = positive
		fields["encoding_format"] = enum("float", "base64")
	case "voyage-embeddings":
		fields["output_dimension"] = positive
		fields["truncation"] = boolean
		fields["output_dtype"] = enum("float", "int8", "uint8", "binary", "ubinary")
		inputTypeOptions := slices.Collect(func(yield func(any) bool) {
			for _, inputType := range voyageInputTypes() {
				if !yield(inputType) {
					return
				}
			}
			yield(nil)
		})
		fields["input_type"] = operations.FieldSchema(map[string]any{"type": []string{"string", "null"}, "enum": inputTypeOptions}, func(v oif.Value) error {
			if v.Kind() == oif.Null || slices.Contains(voyageInputTypes(), operations.String(v)) {
				return nil
			}
			return operations.Invalid("input_type", "Use query, document or native null.")
		})
		fields["encoding_format"] = operations.FieldSchema(map[string]any{"type": []string{"string", "null"}, "enum": []any{"base64", nil}}, func(v oif.Value) error {
			if v.Kind() == oif.Null || operations.String(v) == "base64" {
				return nil
			}
			return operations.Invalid("encoding_format", "Use base64 or native null.")
		})
	case "gemini-embeddings":
		fields["outputDimensionality"] = positive
		fields["taskType"] = text
		fields["title"] = text
	case "gemini-batch-embeddings":
		// Every batch member owns its controls; no root default can stand in for them.
	case "vertex-embeddings":
		fields["parameters"] = operations.FieldSchema(map[string]any{"type": "object"}, func(v oif.Value) error {
			if v.Kind() != oif.Object {
				return operations.Invalid("parameters", "Use a native parameter object.")
			}
			return nil
		})
	case "bedrock-embeddings":
		fields["dimensions"] = positive
		fields["normalize"] = boolean
		fields["embeddingTypes"] = operations.FieldSchema(map[string]any{"type": "array", "minItems": 1, "items": map[string]any{"enum": bedrockEmbeddingTypes()}}, func(v oif.Value) error {
			if v.Kind() != oif.Array || len(v.Elements()) == 0 {
				return operations.Invalid("embeddingTypes", "Use native embedding types.")
			}
			for _, e := range v.Elements() {
				if !slices.Contains(bedrockEmbeddingTypes(), operations.String(e)) {
					return operations.Invalid("embeddingTypes", "Use float or binary.")
				}
			}
			return nil
		})
	default:
		fields["truncate"] = nullableBoolean
		fields["truncation_direction"] = enum(teiTruncationDirections()...)
		fields["prompt_name"] = text
		if id == "tei-embeddings" {
			fields["normalize"] = boolean
			fields["dimensions"] = positive
		}
	}
	return fields
}

func inputText(request oif.Request, id string) ([]operations.Text, error) {
	field := inputField(id)
	if tokenIDs(id, operations.Member(request.Document().Root(), field)) > 0 {
		return nil, operations.Error("policy_conflict", "/"+field, "input_policy_coverage", "A text policy cannot inspect pre-tokenized embedding inputs.")
	}
	if strings.HasPrefix(id, "tei-") {
		v := operations.Member(request.Document().Root(), "prompt_name")
		if !operations.Optional(v) {
			return nil, operations.Error("policy_conflict", "/prompt_name", "native_prefix_scope", "The selected provider prefix is not available to this input policy.")
		}
	}
	known := map[string]bool{field: true, "model": true, "user": true}
	for name := range defaults(id) {
		known[name] = true
	}
	for _, field := range request.Document().Root().Members() {
		if !known[field.Name] {
			return nil, operations.Error("policy_conflict", "/native_extension", "input_policy_coverage", "The input policy has no inspection contract for an unknown native embedding control.")
		}
	}
	out := []operations.Text{}
	var visit func(oif.Value, string)
	visit = func(value oif.Value, path string) {
		switch value.Kind() {
		case oif.String:
			out = append(out, operations.Text{Pointer: path, Value: operations.String(value)})
		case oif.Array:
			for index, child := range value.Elements() {
				visit(child, operations.Pointer(path, strconv.Itoa(index)))
			}
		case oif.Object:
			for _, field := range value.Members() {
				if field.Name != "model" {
					visit(field.Value, operations.Pointer(path, field.Name))
				}
			}
		}
	}
	for _, name := range []string{field, "input_type", "prompt_name", "title"} {
		if value, present := request.Document().Root().Lookup(name); present {
			visit(value, "/"+name)
		}
	}
	if strings.HasPrefix(id, "gemini-") {
		for _, text := range out {
			if strings.Contains(text.Pointer, "inlineData") || strings.Contains(text.Pointer, "fileData") {
				return nil, operations.Error("policy_conflict", "/content", "input_policy_coverage", "This text policy cannot inspect native media embedding inputs.")
			}
		}
	}
	return out, nil
}
