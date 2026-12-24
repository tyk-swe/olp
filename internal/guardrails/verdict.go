package guardrails

import (
	"cmp"
	"slices"
	"strconv"
	"strings"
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
	slices.SortStableFunc(redactions, func(a, b Redaction) int {
		if c := cmp.Compare(a.Segment, b.Segment); c != 0 {
			return c
		}
		return cmp.Compare(a.Start, b.Start)
	})
	var currentSeg, currentText string
	var hasSeg bool
	var lastEnd int
	for _, r := range redactions {
		if !hasSeg || r.Segment != currentSeg {
			text, ok := texts[r.Segment]
			if !ok || !utf8.ValidString(text) {
				return ErrEvaluation
			}
			currentSeg = r.Segment
			currentText = text
			hasSeg = true
			lastEnd = 0
		}
		if r.Start < lastEnd || r.End <= r.Start || r.End > len(currentText) {
			return ErrEvaluation
		}
		if !utf8.RuneStart(currentText[r.Start]) || (r.End < len(currentText) && !utf8.RuneStart(currentText[r.End])) {
			return ErrEvaluation
		}
		if len(r.Replacement) > 4096 || !utf8.ValidString(r.Replacement) {
			return ErrEvaluation
		}
		lastEnd = r.End
	}
	return nil
}

func applyRedactions(segments []Segment, edits []Redaction, action guardrail.Action, masks *Masking) ([]Segment, error) {
	bySegment := make(map[string][]Redaction, min(len(edits), len(segments)))
	for _, edit := range edits {
		bySegment[edit.Segment] = append(bySegment[edit.Segment], edit)
	}
	for id, segEdits := range bySegment {
		if len(segEdits) > 1 {
			slices.SortStableFunc(segEdits, func(a, b Redaction) int { return cmp.Compare(a.Start, b.Start) })
			bySegment[id] = segEdits
		}
	}
	out := make([]Segment, len(segments))
	for i, segment := range segments {
		segEdits := bySegment[segment.ID]
		if len(segEdits) == 0 {
			out[i] = segment
			continue
		}
		updated, err := applySegmentRedactions(segment, segEdits, action, masks)
		if err != nil {
			return nil, err
		}
		out[i] = updated
	}
	return out, nil
}

func applySegmentRedactions(segment Segment, sortedEdits []Redaction, action guardrail.Action, masks *Masking) (Segment, error) {
	if len(sortedEdits) == 0 {
		return segment, nil
	}
	text := segment.Text
	finalLen := len(text)
	var replacements []string
	if action == guardrail.Mask {
		replacements = make([]string, len(sortedEdits))
		for i, edit := range sortedEdits {
			if edit.Segment != segment.ID {
				continue
			}
			replacement, err := resolveReplacement(text[edit.Start:edit.End], edit.Replacement, action, masks)
			if err != nil {
				return Segment{}, err
			}
			replacements[i] = replacement
			finalLen += len(replacement) - (edit.End - edit.Start)
		}
	} else {
		for _, edit := range sortedEdits {
			if edit.Segment != segment.ID {
				continue
			}
			finalLen += len(edit.Replacement) - (edit.End - edit.Start)
		}
	}
	if finalLen > MaxContentBytes {
		return Segment{}, ErrEvaluation
	}
	var b strings.Builder
	b.Grow(finalLen)
	cursor := 0
	for i, edit := range sortedEdits {
		if edit.Segment != segment.ID {
			continue
		}
		b.WriteString(text[cursor:edit.Start])
		if replacements != nil {
			b.WriteString(replacements[i])
		} else {
			b.WriteString(edit.Replacement)
		}
		cursor = edit.End
	}
	b.WriteString(text[cursor:])
	return segment.withText(b.String()), nil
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
	if !retain || len(redactions) == 0 {
		return nil
	}
	redacted := make(map[string]struct{}, min(len(redactions), len(segments)))
	for _, r := range redactions {
		redacted[r.Segment] = struct{}{}
	}
	var originals []Segment
	for _, segment := range segments {
		if _, ok := redacted[segment.ID]; ok {
			originals = append(originals, segment)
		}
	}
	return originals
}

func appendRecoveryIDs(segments, originals []Segment, firstRecovery int) []Segment {
	indexes := make(map[string]int, len(originals))
	for i, original := range originals {
		if _, exists := indexes[original.ID]; !exists {
			indexes[original.ID] = i
		}
	}
	out := make([]Segment, len(segments))
	for i, segment := range segments {
		if index, ok := indexes[segment.ID]; ok {
			out[i] = segment.withText(segment.Text + "\n[recovery id: " + strconv.Itoa(firstRecovery+index) + "]")
			continue
		}
		out[i] = segment
	}
	return out
}
