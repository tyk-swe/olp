package promotion

import (
	"cmp"
	"maps"
	"slices"
)

func Map[T, U any](values []T, convert func(T) U) []U {
	out := make([]U, len(values))
	for i, value := range values {
		out[i] = convert(value)
	}
	return out
}

func Filter[T any](values []T, keep func(T) bool) []T {
	out := []T{}
	for _, value := range values {
		if keep(value) {
			out = append(out, value)
		}
	}
	return out
}

func Optional[T any](values []T) *[]T {
	if len(values) == 0 {
		return nil
	}
	return &values
}

func TryMap[T, U any](values []T, convert func(T) (U, error)) ([]U, error) {
	out := make([]U, len(values))
	for i, value := range values {
		converted, err := convert(value)
		if err != nil {
			return nil, err
		}
		out[i] = converted
	}
	return out, nil
}

func Index[T any, K comparable](values []T, key func(T) K) map[K]T {
	out := make(map[K]T, len(values))
	for _, value := range values {
		out[key(value)] = value
	}
	return out
}

func Associate[T any, K comparable, V any](values []T, entry func(T) (K, V)) map[K]V {
	out := make(map[K]V, len(values))
	for _, value := range values {
		k, v := entry(value)
		out[k] = v
	}
	return out
}

func MapValues[K comparable, V, W any](values map[K]V, convert func(V) W) map[K]W {
	out := make(map[K]W, len(values))
	for key, value := range values {
		out[key] = convert(value)
	}
	return out
}

func TryMapValues[K cmp.Ordered, V, W any](values map[K]V, convert func(K, V) (W, error)) (map[K]W, error) {
	keys := slices.Sorted(maps.Keys(values))
	out := make(map[K]W, len(keys))
	for _, key := range keys {
		converted, err := convert(key, values[key])
		if err != nil {
			return nil, err
		}
		out[key] = converted
	}
	return out, nil
}
