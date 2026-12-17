package guardrails

import (
	"fmt"
	"slices"
	"sort"
	"unicode/utf8"

	"github.com/tyk-swe/olp/internal/domain/guardrail"
)

func ValidateVerdict(v Verdict, segments []Segment) error {
	if len(v.categories) > 32 || len(v.redactions) > MaxFindings {
		return ErrEvaluation
	}
	for _, c := range v.categories {
		if !guardrail.ValidCategory(c) {
			return ErrEvaluation
		}
	}
	if len(v.redactions) == 0 {
		return nil
	}
	return validateRedactionSpans(v.redactions, segments)
}

func validateRedactionSpans(raw []Redaction, segments []Segment) error {
	texts := make(map[string]string, len(segments))
	for _, s := range segments {
		texts[s.ID] = s.Text
	}
	redactions := slices.Clone(raw)
	sort.SliceStable(redactions, func(i, j int) bool {
		if redactions[i].Segment == redactions[j].Segment {
			return redactions[i].Start < redactions[j].Start
		}
		return redactions[i].Segment < redactions[j].Segment
	})
	last := map[string]int{}
	for _, r := range redactions {
		text, ok := texts[r.Segment]
		if !ok || r.Start < last[r.Segment] || r.End <= r.Start || r.End > len(text) {
			return ErrEvaluation
		}
		if !utf8.ValidString(text[:r.Start]) || !utf8.ValidString(text[:r.End]) || !utf8.ValidString(r.Replacement) || len(r.Replacement) > 4096 {
			return ErrEvaluation
		}
		last[r.Segment] = r.End
	}
	return nil
}

func applyRedactions(segments []Segment, edits []Redaction, action guardrail.Action, masks *Masking) ([]Segment, error) {
	sorted := slices.Clone(edits)
	sort.SliceStable(sorted, func(i, j int) bool { return sorted[i].Start > sorted[j].Start })
	out := make([]Segment, len(segments))
	for i, segment := range segments {
		updated, err := applySegmentRedactions(segment, sorted, action, masks)
		if err != nil {
			return nil, err
		}
		out[i] = updated
	}
	return out, nil
}

func applySegmentRedactions(segment Segment, sortedEdits []Redaction, action guardrail.Action, masks *Masking) (Segment, error) {
	text := segment.Text
	for _, edit := range sortedEdits {
		if edit.Segment != segment.ID {
			continue
		}
		replacement, err := resolveReplacement(text[edit.Start:edit.End], edit.Replacement, action, masks)
		if err != nil {
			return Segment{}, err
		}
		text = text[:edit.Start] + replacement + text[edit.End:]
		if len(text) > MaxContentBytes {
			return Segment{}, ErrEvaluation
		}
	}
	return segment.withText(text), nil
}

func resolveReplacement(original, fallback string, action guardrail.Action, masks *Masking) (string, error) {
	if action != guardrail.Mask {
		return fallback, nil
	}
	if masks == nil {
		return "", ErrEvaluation
	}
	return masks.placeholder(original)
}

func (r compiledEntry) applyFlagged(result Result, request Evaluation, verdict Verdict, masks *Masking) (Result, guardrail.Outcome) {
	switch {
	case r.entry.Monitor:
		return result, guardrail.Monitored
	case r.entry.Action == guardrail.Annotate:
		return result, guardrail.Annotated
	case r.entry.Action == guardrail.Block:
		return result, guardrail.Blocked
	}
	redactions := verdict.Redactions()
	if len(redactions) == 0 {
		return result, guardrail.FailedClosed
	}
	transformed, err := applyRedactions(result.Segments, redactions, r.entry.Action, masks)
	if err != nil {
		return result, guardrail.FailedClosed
	}
	firstRecovery := len(result.Recovery)
	originals := recoveryOriginals(result.Segments, redactions, request.WorkflowRecovery && r.kind.compresses)
	if len(originals) > 0 {
		transformed = appendRecoveryIDs(transformed, originals, firstRecovery)
	}
	next := result
	next.Segments = transformed
	next.Recovery = slices.Concat(result.Recovery, originals)
	next.Changed = true
	if r.entry.Action == guardrail.Mask {
		return next, guardrail.Masked
	}
	return next, guardrail.Redacted
}

func recoveryOriginals(segments []Segment, redactions []Redaction, retain bool) []Segment {
	if !retain {
		return nil
	}
	var originals []Segment
	for _, segment := range segments {
		if slices.ContainsFunc(redactions, func(r Redaction) bool { return r.Segment == segment.ID }) {
			originals = append(originals, segment)
		}
	}
	return originals
}

func appendRecoveryIDs(segments, originals []Segment, firstRecovery int) []Segment {
	out := make([]Segment, len(segments))
	for i, segment := range segments {
		index := slices.IndexFunc(originals, func(original Segment) bool { return original.ID == segment.ID })
		if index >= 0 {
			out[i] = segment.withText(fmt.Sprintf("%s\n[recovery id: %d]", segment.Text, firstRecovery+index))
			continue
		}
		out[i] = segment
	}
	return out
}
