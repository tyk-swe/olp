package keyauthority

import (
	"cmp"
	"maps"
	"slices"
)

func collectNormalized[K cmp.Ordered, V, W any](values map[K]V, convert func(K, V) (W, error)) (map[K]W, error) {
	if values == nil {
		return nil, nil
	}
	type entry struct {
		key   K
		value W
		err   error
	}
	entries := slices.AppendSeq(make([]entry, 0, len(values)), func(yield func(entry) bool) {
		for _, key := range slices.Sorted(maps.Keys(values)) {
			converted, err := convert(key, values[key])
			if !yield(entry{key: key, value: converted, err: err}) || err != nil {
				return
			}
		}
	})
	if last := len(entries) - 1; last >= 0 && entries[last].err != nil {
		return nil, entries[last].err
	}
	return maps.Collect(func(yield func(K, W) bool) {
		for _, item := range entries {
			if !yield(item.key, item.value) {
				return
			}
		}
	}), nil
}
