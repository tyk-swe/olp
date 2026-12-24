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

type evidenceKey struct {
	guardrailID string
	revision    string
	phase       Phase
	action      Action
	outcome     Outcome
}

// EvidenceAccumulator incrementally folds guardrail decisions by
// (GuardrailID, Revision, Phase, Action, Outcome) while enforcing the same
// entry count, category count, and serialized JSON byte limits as
// MergeEvidence. The zero value is ready for use.
type EvidenceAccumulator struct {
	decisions []Evidence
	sizes     []int
	index     map[evidenceKey]int
	bytes     int
}

func (a *EvidenceAccumulator) Add(v Evidence) {
	key := evidenceKey{
		guardrailID: v.GuardrailID,
		revision:    v.Revision,
		phase:       v.Phase,
		action:      v.Action,
		outcome:     v.Outcome,
	}
	if i, ok := a.index[key]; ok {
		prev := a.decisions[i]
		next := prev
		next.LatencyMS += v.LatencyMS
		var nextSize int
		if len(v.Categories) > 0 {
			next.Categories = slices.Compact(slices.Sorted(slices.Values(slices.Concat(prev.Categories, v.Categories))))
			nextSize = evidenceSize(next)
		} else {
			nextSize = a.sizes[i] + int64DecimalLen(next.LatencyMS) - int64DecimalLen(prev.LatencyMS)
		}
		grown := nextSize - a.sizes[i]
		if len(next.Categories) <= maxCategories && 2+a.bytes+grown <= maxEvidenceBytes {
			a.decisions[i] = next
			a.sizes[i] = nextSize
			a.bytes += grown
		}
		return
	}
	if len(a.decisions) >= MaxEntries*4 {
		return
	}
	itemSize := evidenceSize(v)
	if 2+a.bytes+itemSize > maxEvidenceBytes {
		return
	}
	if a.index == nil {
		a.index = make(map[evidenceKey]int)
	}
	if len(v.Categories) > 0 {
		v.Categories = slices.Clone(v.Categories)
	}
	a.index[key] = len(a.decisions)
	a.decisions = append(a.decisions, v)
	a.sizes = append(a.sizes, itemSize)
	a.bytes += itemSize
}

func (a *EvidenceAccumulator) AddAll(values []Evidence) {
	for _, v := range values {
		a.Add(v)
	}
}

func (a *EvidenceAccumulator) Decisions() []Evidence {
	if len(a.decisions) == 0 {
		return nil
	}
	out := slices.Clone(a.decisions)
	for i := range out {
		if len(out[i].Categories) > 0 {
			out[i].Categories = slices.Clone(out[i].Categories)
		}
	}
	return out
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
