package guardrail

import (
	"encoding/json"
	"errors"
	"slices"
	"time"
)

// Evidence deliberately has no content, offsets, patterns, or replacements.
type Evidence struct {
	GuardrailID string   `json:"guardrail_id"`
	Revision    string   `json:"revision"`
	Phase       Phase    `json:"phase"`
	Action      Action   `json:"action"`
	Outcome     Outcome  `json:"outcome"`
	Categories  []string `json:"categories,omitempty"`
	LatencyMS   int64    `json:"latency_ms"`
}

func ValidateEvidence(values []Evidence) error {
	if len(values) > MaxEntries*4 {
		return errors.New("too many guardrail decisions")
	}
	for _, e := range values {
		if !ValidIdentifier(e.GuardrailID) || !ValidIdentifier(e.Revision) || !e.Phase.Valid() || !e.Action.Valid() || e.LatencyMS < 0 || e.LatencyMS > int64((24*time.Hour)/time.Millisecond) || len(e.Categories) > maxCategories {
			return errors.New("invalid guardrail evidence")
		}
		if !e.Outcome.Valid() {
			return errors.New("invalid guardrail outcome")
		}
		for _, c := range e.Categories {
			if !ValidCategory(c) {
				return errors.New("invalid guardrail category")
			}
		}
	}
	if len(values) > 0 {
		raw, _ := json.Marshal(values)
		if len(raw) > maxEvidenceBytes {
			return errors.New("guardrail evidence exceeds byte bound")
		}
	}
	return nil
}

func plainJSONString(s string) bool {
	for i := range len(s) {
		b := s[i]
		if b < 0x20 || b >= 0x80 || b == '"' || b == '\\' || b == '<' || b == '>' || b == '&' {
			return false
		}
	}
	return true
}

func int64DecimalLen(n int64) int {
	if n == 0 {
		return 1
	}
	size := 0
	var u uint64
	if n < 0 {
		size = 1
		u = uint64(-n)
	} else {
		u = uint64(n)
	}
	for u > 0 {
		size++
		u /= 10
	}
	return size
}

// evidenceSize gives the conservative JSON size, including an array separator.
func evidenceSize(value Evidence) int {
	if !plainJSONString(value.GuardrailID) || !plainJSONString(value.Revision) ||
		!plainJSONString(string(value.Phase)) || !plainJSONString(string(value.Action)) ||
		!plainJSONString(string(value.Outcome)) {
		raw, _ := json.Marshal(value)
		return len(raw) + 1
	}
	// Fixed JSON overhead:
	// {"guardrail_id":"","revision":"","phase":"","action":"","outcome":"","latency_ms":} (83) + comma (1)
	size := 84 + len(value.GuardrailID) + len(value.Revision) + len(value.Phase) + len(value.Action) + len(value.Outcome) + int64DecimalLen(value.LatencyMS)
	if len(value.Categories) > 0 {
		// ,"categories":[...] with quotes around each element and commas between them.
		size += 16 + len(value.Categories)*2 + (len(value.Categories) - 1)
		for _, c := range value.Categories {
			if !plainJSONString(c) {
				raw, _ := json.Marshal(value)
				return len(raw) + 1
			}
			size += len(c)
		}
	}
	return size
}

func MergeEvidence(decisions, values []Evidence) []Evidence {
	merged := slices.Clone(decisions)
	size := 2
	for _, d := range merged {
		size += evidenceSize(d)
	}
	for _, v := range values {
		i := slices.IndexFunc(merged, func(d Evidence) bool {
			return d.GuardrailID == v.GuardrailID && d.Revision == v.Revision && d.Phase == v.Phase && d.Action == v.Action && d.Outcome == v.Outcome
		})
		if i < 0 {
			if len(merged) < MaxEntries*4 && size+evidenceSize(v) <= maxEvidenceBytes {
				merged = append(merged, v)
				size += evidenceSize(v)
			}
			continue
		}
		next := merged[i]
		next.LatencyMS += v.LatencyMS
		if len(v.Categories) > 0 {
			next.Categories = slices.Compact(slices.Sorted(slices.Values(slices.Concat(next.Categories, v.Categories))))
		}
		if grown := evidenceSize(next) - evidenceSize(merged[i]); len(next.Categories) <= maxCategories && size+grown <= maxEvidenceBytes {
			merged[i] = next
			size += grown
		}
	}
	return merged
}
