package promotion

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"
	"time"

	"github.com/oapi-codegen/nullable"
	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/management/contract"
	"github.com/tyk-swe/olp/internal/platform/httpwire"
)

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
	if err := httpwire.ValidateUnique(data, &to, int64(max(len(data), 1))); err != nil {
		return to, err
	}
	if err := oif.DecodeStrict(data, &to); err != nil {
		return to, problem.Fail(400, "invalid_json", "The request body is not valid for this operation.")
	}
	return to, nil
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

func ConvertPresent[To, From any](value nullable.Nullable[From]) (*To, error) {
	present, ok := Present(value)
	if !ok {
		return nil, nil
	}
	converted, err := Convert[To](present)
	if err != nil {
		return nil, err
	}
	return &converted, nil
}

func ConvertNullable[To, From any](value *From) (nullable.Nullable[To], error) {
	if value == nil {
		return nullable.Nullable[To]{}, nil
	}
	converted, err := Convert[To](*value)
	if err != nil {
		return nullable.Nullable[To]{}, err
	}
	return nullable.NewNullableWithValue(converted), nil
}

func Nullable[T any](value *T) nullable.Nullable[T] {
	if value == nil {
		return nullable.NewNullNullable[T]()
	}
	return nullable.NewNullableWithValue(*value)
}

func DerivedRef(prefix string, parts ...string) Ref {
	sum := sha256.Sum256([]byte(TupleKey(parts...)))
	return Ref(prefix + "/" + hex.EncodeToString(sum[:]))
}

func TupleKey(parts ...string) string {
	encoded, err := json.Marshal(parts)
	if err != nil {
		return strings.Join(parts, "\x00")
	}
	return string(encoded)
}
