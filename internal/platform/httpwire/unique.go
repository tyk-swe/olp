package httpwire

import (
	"bytes"
	"encoding"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"reflect"
	"strings"

	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/problem"
)

const nullablePackage = "github.com/oapi-codegen/nullable"

func requireJSONContentType(r *http.Request) error {
	mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mediaType != "application/json" {
		return problem.Fail(415, "unsupported_media_type", "Send an application/json request.")
	}
	return nil
}

func acceptJSONContentType(r *http.Request) error {
	raw := strings.TrimSpace(r.Header.Get("Content-Type"))
	if raw == "" {
		return nil
	}
	mediaType, _, err := mime.ParseMediaType(raw)
	if err != nil {
		return problem.Fail(415, "unsupported_media_type", "Send a JSON request.")
	}
	if mediaType == "application/json" || mediaType == "text/json" || mediaType == "text/plain" ||
		strings.HasPrefix(mediaType, "application/") && strings.HasSuffix(mediaType, "+json") {
		return nil
	}
	return problem.Fail(415, "unsupported_media_type", "Send a JSON request.")
}

func DecodeJSONBounded(r *http.Request, destination any, limit int64) error {
	if err := acceptJSONContentType(r); err != nil {
		return err
	}
	original := r.Body
	defer func() { _ = original.Close() }()
	data, err := io.ReadAll(io.LimitReader(original, limit+1))
	if err != nil || int64(len(data)) > limit {
		return problem.Fail(400, "invalid_json", "The request body exceeds this operation's bounded JSON contract.")
	}
	document, err := oif.ParseJSON(data, oif.Limits{MaxBytes: int(limit), MaxDepth: 128, MaxNodes: 1 << 20, AllowDuplicateKeys: true})
	if err != nil || document.Root().Kind() != oif.Object {
		return problem.Fail(400, "invalid_json", "The request body must be one valid JSON object within its structural limits.")
	}
	if err := json.Unmarshal(data, destination); err != nil {
		return problem.Fail(400, "invalid_json", "The request body is not valid for this operation.")
	}
	return nil
}

func DecodeJSON(r *http.Request, v any) error {
	if err := requireJSONContentType(r); err != nil {
		return err
	}
	d := json.NewDecoder(r.Body)
	d.DisallowUnknownFields()
	if err := d.Decode(v); err != nil {
		return problem.Fail(400, "invalid_json", "The request body is not valid for this operation.")
	}
	var extra any
	if d.Decode(&extra) != io.EOF {
		return problem.Fail(400, "invalid_json", "Send one JSON document.")
	}
	return nil
}

func NormalizeJSON(raw []byte) ([]byte, error) {
	var value any
	if err := oif.DecodeStrictUseNumber(raw, &value); err != nil {
		return nil, err
	}
	return json.Marshal(value)
}

// DecodeUnique is the bounded configuration boundary for model-significant
// documents. Validate original members before typed maps could turn ambiguous
// duplicate keys into last-writer-wins configuration. Source errors never echo
// values or names that might contain secrets.
func DecodeUnique(r *http.Request, destination any, limit int64) error {
	if err := requireJSONContentType(r); err != nil {
		return err
	}
	original := r.Body
	defer func() { _ = original.Close() }()
	data, err := io.ReadAll(io.LimitReader(original, limit+1))
	if err != nil || int64(len(data)) > limit {
		return problem.Fail(400, "invalid_json", "The request body exceeds this operation's bounded JSON contract.")
	}
	if err := ValidateUnique(data, destination, limit); err != nil {
		return err
	}
	r.Body = io.NopCloser(bytes.NewReader(data))
	return DecodeJSON(r, destination)
}

func ValidateUnique(data []byte, destination any, limit int64) error {
	document, err := oif.ParseJSON(data, oif.Limits{MaxBytes: int(limit), MaxDepth: 128, MaxNodes: 1 << 20})
	if err != nil {
		return problem.Fail(400, "invalid_json", "Configuration must contain one valid, unambiguous JSON document within its structural limits.")
	}
	if err := validateMembers(document.Root(), reflect.TypeOf(destination), false); err != nil {
		return problem.Fail(400, "invalid_json", "Configuration members must use their declared names and types; reset a default by removing it, not by replacing its definition with null.")
	}
	return nil
}

// Go's JSON decoder accepts case-insensitive field aliases and scalar null as a
// zero value. Those coercions are unsafe for explicit model configuration. Raw
// native JSON remains opaque here, so distinct schema properties foo/Foo and
// native null retain their meaning instead of being conflated by reflection.
func validateMembers(value oif.Value, shape reflect.Type, nonNull bool) error {
	if shape == nil {
		return nil
	}
	originalShape := shape
	for shape.Kind() == reflect.Pointer {
		shape = shape.Elem()
	}
	if shape == reflect.TypeFor[json.RawMessage]() {
		return nil
	}
	if value.Kind() == oif.Null {
		if nonNull && shape.Kind() == reflect.Map {
			return errors.New("configuration definition cannot be null")
		}
		if shape != originalShape {
			return nil
		}
	}
	if shape.PkgPath() == nullablePackage && shape.Kind() == reflect.Map {
		if value.Kind() == oif.Null {
			return nil
		}
		return validateMembers(value, shape.Elem(), nonNull)
	}
	if opaqueScalar(shape) {
		if value.Kind() == oif.Null {
			return errors.New("scalar cannot be null")
		}
		return nil
	}
	switch shape.Kind() {
	case reflect.Interface:
		return nil
	case reflect.Struct:
		if value.Kind() != oif.Object {
			return errors.New("object required")
		}
		fields := declaredFields(shape)
		for _, member := range value.Members() {
			field, ok := fields[member.Name]
			if !ok {
				return errors.New("undeclared field")
			}
			if err := validateMembers(member.Value, field.Type, field.Tag.Get("httpwire") == "nonnull"); err != nil {
				return err
			}
		}
	case reflect.Map:
		if value.Kind() == oif.Null {
			return nil
		}
		if value.Kind() != oif.Object {
			return errors.New("object required")
		}
		for _, member := range value.Members() {
			if err := validateMembers(member.Value, shape.Elem(), false); err != nil {
				return err
			}
		}
	case reflect.Slice, reflect.Array:
		if value.Kind() == oif.Null {
			return nil
		}
		if value.Kind() != oif.Array {
			return errors.New("array required")
		}
		for _, item := range value.Elements() {
			if err := validateMembers(item, shape.Elem(), false); err != nil {
				return err
			}
		}
	default:
		if value.Kind() == oif.Null {
			return errors.New("scalar cannot be null")
		}
	}
	return nil
}

func opaqueScalar(shape reflect.Type) bool {
	pointer := reflect.PointerTo(shape)
	custom := pointer.Implements(reflect.TypeFor[json.Unmarshaler]()) || pointer.Implements(reflect.TypeFor[encoding.TextUnmarshaler]())
	return custom && (shape.Kind() != reflect.Struct || len(declaredFields(shape)) == 0)
}

// declaredFields follows encoding/json's embedded-field selection: shallower
// fields win, explicit JSON names win at equal depth, and equally dominant
// names are ambiguous. Anonymous struct carriers are not wire members.
func declaredFields(root reflect.Type) map[string]reflect.StructField {
	type level struct {
		shape reflect.Type
		depth int
	}
	type candidate struct {
		field             reflect.StructField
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
			next := candidate{field: field, depth: current.depth, tagged: tag != ""}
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
	fields := make(map[string]reflect.StructField, len(candidates))
	for name, field := range candidates {
		if !field.ambiguous {
			fields[name] = field.field
		}
	}
	return fields
}
