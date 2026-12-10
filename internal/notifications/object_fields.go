package notifications

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"

	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/problem"
)

func decodeObject(raw json.RawMessage) (map[string]json.RawMessage, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return map[string]json.RawMessage{}, nil
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return nil, errors.New("must be a JSON object")
	}
	return fields, nil
}

func decodeKnownFields[T any](raw json.RawMessage) (T, error) {
	var value T
	err := oif.DecodeStrict(raw, &value)
	return value, err
}

func onlyFields(fields map[string]json.RawMessage, allowed ...string) error {
	for _, key := range slices.Sorted(maps.Keys(fields)) {
		if !slices.Contains(allowed, key) {
			return fmt.Errorf("%s is not supported", key)
		}
		if string(fields[key]) == "null" {
			return fmt.Errorf("%s must not be null", key)
		}
	}
	return nil
}

func objectFields(raw json.RawMessage, allowed ...string) (map[string]json.RawMessage, error) {
	fields, err := decodeObject(raw)
	if err != nil {
		return nil, err
	}
	if err := onlyFields(fields, allowed...); err != nil {
		return nil, err
	}
	return fields, nil
}

const configurationLimit = 4096

func DestinationConfiguration(raw json.RawMessage) (json.RawMessage, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return json.RawMessage(`{}`), nil
	}
	if len(raw) > configurationLimit {
		return nil, problem.Invalid("configuration", "Use a configuration object of at most 4096 bytes.")
	}
	if _, err := decodeObject(raw); err != nil {
		return nil, problem.Invalid("configuration", "Use a configuration object.")
	}
	return raw, nil
}
