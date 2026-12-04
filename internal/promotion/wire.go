package promotion

import (
	"crypto/sha256"
	"encoding"
	"encoding/hex"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"time"

	"github.com/oapi-codegen/nullable"
	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/management/contract"
)

const nullablePackage = "github.com/oapi-codegen/nullable"

func Convert[T any](from any) (T, error) {
	var to T
	data, err := json.Marshal(from)
	if err != nil {
		return to, err
	}
	if err := json.Unmarshal(data, &to); err != nil {
		return to, err
	}
	return to, nil
}

func ConvertUnique[T any](from any) (T, error) {
	var to T
	data, err := json.Marshal(from)
	if err != nil {
		return to, err
	}
	document, err := oif.ParseJSON(data, oif.Limits{MaxBytes: max(len(data), 1), MaxDepth: 128, MaxNodes: 1 << 20})
	if err != nil {
		return to, problem.Fail(400, "invalid_json", "Configuration must contain one valid, unambiguous JSON document within its structural limits.")
	}
	if err := validateUniqueMembers(document.Root(), reflect.TypeOf(&to), ""); err != nil {
		return to, problem.Fail(400, "invalid_json", "Configuration members must use their declared names and types; reset a default by removing it, not by replacing its definition with null.")
	}
	if err := oif.DecodeStrict(data, &to); err != nil {
		return to, problem.Fail(400, "invalid_json", "The request body is not valid for this operation.")
	}
	return to, nil
}

func validateUniqueMembers(value oif.Value, shape reflect.Type, fieldName string) error {
	if shape == nil || shape == reflect.TypeFor[json.RawMessage]() {
		return nil
	}
	for shape.Kind() == reflect.Pointer {
		if value.Kind() == oif.Null {
			return nil
		}
		shape = shape.Elem()
	}
	if shape == reflect.TypeFor[json.RawMessage]() {
		return nil
	}
	if shape.PkgPath() == nullablePackage && shape.Kind() == reflect.Map {
		if value.Kind() == oif.Null {
			return nil
		}
		return validateUniqueMembers(value, shape.Elem(), fieldName)
	}
	if isOpaqueScalar(shape) {
		if value.Kind() == oif.Null {
			return errors.New("scalar cannot be null")
		}
		return nil
	}
	switch shape.Kind() {
	case reflect.Interface:
		return nil
	case reflect.Struct:
		return validateStructMembers(value, shape)
	case reflect.Map:
		return validateMapMembers(value, shape, fieldName)
	case reflect.Slice, reflect.Array:
		return validateSliceMembers(value, shape, fieldName)
	default:
		if value.Kind() == oif.Null {
			return errors.New("scalar cannot be null")
		}
		return nil
	}
}

func validateStructMembers(value oif.Value, shape reflect.Type) error {
	if value.Kind() != oif.Object {
		return errors.New("object required")
	}
	fields := declaredJSONFields(shape)
	for _, member := range value.Members() {
		field, ok := fields[member.Name]
		if !ok {
			return errors.New("undeclared field")
		}
		if err := validateUniqueMembers(member.Value, field, member.Name); err != nil {
			return err
		}
	}
	return nil
}

func validateMapMembers(value oif.Value, shape reflect.Type, fieldName string) error {
	if value.Kind() == oif.Null {
		switch fieldName {
		case "semantic_headers", "query_settings", "operation_defaults", "bindings", "values", "native_options":
			return errors.New("configuration definition cannot be null")
		}
		return nil
	}
	if value.Kind() != oif.Object {
		return errors.New("object required")
	}
	for _, member := range value.Members() {
		if err := validateUniqueMembers(member.Value, shape.Elem(), member.Name); err != nil {
			return err
		}
	}
	return nil
}

func validateSliceMembers(value oif.Value, shape reflect.Type, fieldName string) error {
	if value.Kind() == oif.Null {
		return nil
	}
	if value.Kind() != oif.Array {
		return errors.New("array required")
	}
	for _, item := range value.Elements() {
		if err := validateUniqueMembers(item, shape.Elem(), fieldName); err != nil {
			return err
		}
	}
	return nil
}

func isOpaqueScalar(shape reflect.Type) bool {
	pointer := reflect.PointerTo(shape)
	custom := pointer.Implements(reflect.TypeFor[json.Unmarshaler]()) || pointer.Implements(reflect.TypeFor[encoding.TextUnmarshaler]())
	return custom && (shape.Kind() != reflect.Struct || len(declaredJSONFields(shape)) == 0)
}

func declaredJSONFields(root reflect.Type) map[string]reflect.Type {
	type level struct {
		shape reflect.Type
		depth int
	}
	type candidate struct {
		shape             reflect.Type
		depth             int
		tagged, ambiguous bool
	}
	queue := []level{{shape: root}}
	seen := map[reflect.Type]int{root: 0}
	candidates := map[string]candidate{}
	for len(queue) > 0 {
		current := queue[0]
		queue = queue[1:]
		for i := 0; i < current.shape.NumField(); i++ {
			field := current.shape.Field(i)
			nested := field.Type
			if nested.Kind() == reflect.Pointer {
				nested = nested.Elem()
			}
			if field.PkgPath != "" && (!field.Anonymous || nested.Kind() != reflect.Struct) {
				continue
			}
			tag := strings.Split(field.Tag.Get("json"), ",")[0]
			if tag == "-" {
				continue
			}
			if field.Anonymous && tag == "" && nested.Kind() == reflect.Struct {
				depth := current.depth + 1
				if previous, ok := seen[nested]; !ok || previous >= depth {
					seen[nested] = depth
					queue = append(queue, level{nested, depth})
				}
				continue
			}
			name := tag
			if name == "" {
				name = field.Name
			}
			next := candidate{shape: field.Type, depth: current.depth, tagged: tag != ""}
			previous, exists := candidates[name]
			switch {
			case !exists || next.depth < previous.depth || next.depth == previous.depth && next.tagged && !previous.tagged:
				candidates[name] = next
			case next.depth == previous.depth && next.tagged == previous.tagged:
				previous.ambiguous = true
				candidates[name] = previous
			}
		}
	}
	fields := make(map[string]reflect.Type, len(candidates))
	for name, field := range candidates {
		if !field.ambiguous {
			fields[name] = field.shape
		}
	}
	return fields
}

func Digest(document contract.ConfigurationDocument, routeDraftVersions map[string]string) (string, error) {
	data, err := json.Marshal(struct {
		contract.ConfigurationDocument
		ExportedAt         *time.Time        `json:"exported_at,omitempty"`
		RouteDraftVersions map[string]string `json:"route_draft_versions,omitempty"`
	}{ConfigurationDocument: document, RouteDraftVersions: routeDraftVersions})
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:]), nil
}

func Present[T any](value nullable.Nullable[T]) (T, bool) {
	present, err := value.Get()
	return present, err == nil
}

func Pointer[T any](value nullable.Nullable[T]) *T {
	present, ok := Present(value)
	if !ok {
		return nil
	}
	return &present
}

func Nullable[T any](value *T) nullable.Nullable[T] {
	if value == nil {
		return nullable.NewNullNullable[T]()
	}
	return nullable.NewNullableWithValue(*value)
}

func TupleKey(parts ...string) string {
	encoded, err := json.Marshal(parts)
	if err != nil {
		return strings.Join(parts, "\x00")
	}
	return string(encoded)
}
