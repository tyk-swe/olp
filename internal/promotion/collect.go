package promotion

import (
	"cmp"
	"maps"
	"slices"
)

func OptionalMap[K comparable, V any](values map[K]V) *map[K]V {
	if len(values) == 0 {
		return nil
	}
	return &values
}

func When[T any](condition bool, value T) []T {
	if !condition {
		return []T{}
	}
	return []T{value}
}

func Map[T, U any](values []T, convert func(T) U) []U {
	out := make([]U, len(values))
	for i, value := range values {
		out[i] = convert(value)
	}
	return out
}

func MapIndex[T, U any](values []T, convert func(int, T) U) []U {
	out := make([]U, len(values))
	for i, value := range values {
		out[i] = convert(i, value)
	}
	return out
}

func ConcatMap[T, U any](values []T, convert func(T) []U) []U {
	var out []U
	for _, value := range values {
		out = append(out, convert(value)...)
	}
	return out
}

func ConcatMapIndex[T, U any](values []T, convert func(int, T) []U) []U {
	var out []U
	for i, value := range values {
		out = append(out, convert(i, value)...)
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

func Compact[T any](values []*T) []T {
	out := make([]T, 0, len(values))
	for _, value := range values {
		if value != nil {
			out = append(out, *value)
		}
	}
	return out
}

func PointerIf[T any](value T, present bool) *T {
	if !present {
		return nil
	}
	return &value
}

func Optional[T any](values []T) *[]T {
	if len(values) == 0 {
		return nil
	}
	return &values
}

func TryMap[T, U any](values []T, convert func(T) (U, error)) ([]U, error) {
	return TryMapIndex(values, func(_ int, value T) (U, error) { return convert(value) })
}

func TryMapIndex[T, U any](values []T, convert func(int, T) (U, error)) ([]U, error) {
	out := make([]U, len(values))
	for i, value := range values {
		converted, err := convert(i, value)
		if err != nil {
			return nil, err
		}
		out[i] = converted
	}
	return out, nil
}

func Every[T any](values []T, check func(T) error) error {
	for _, value := range values {
		if err := check(value); err != nil {
			return err
		}
	}
	return nil
}

func EveryIndex[T any](values []T, check func(int, T) error) error {
	for i, value := range values {
		if err := check(i, value); err != nil {
			return err
		}
	}
	return nil
}

func Index[T any, K comparable](values []T, key func(T) K) map[K]T {
	out := make(map[K]T, len(values))
	for _, value := range values {
		out[key(value)] = value
	}
	return out
}

func AssociateIndex[T any, K comparable, V any](values []T, entry func(int, T) (K, V)) map[K]V {
	out := make(map[K]V, len(values))
	for i, value := range values {
		k, v := entry(i, value)
		out[k] = v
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

func FirstIndex[T any, K comparable](values []T, key func(T) K) map[K]int {
	out := make(map[K]int, len(values))
	for i, value := range values {
		k := key(value)
		if _, exists := out[k]; !exists {
			out[k] = i
		}
	}
	return out
}

func FirstRepeat[T any, K comparable](values []T, key func(T) K) (T, bool) {
	seen := make(map[K]struct{}, len(values))
	for _, value := range values {
		k := key(value)
		if _, dup := seen[k]; dup {
			return value, true
		}
		seen[k] = struct{}{}
	}
	var zero T
	return zero, false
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
