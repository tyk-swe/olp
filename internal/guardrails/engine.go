package guardrails

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"github.com/tyk-swe/olp/internal/domain/guardrailpolicy"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

// Evaluator is also the shared webhook, model and confined-plugin contract.
// Implementations must honor ctx; content-bearing diagnostics never escape it.
type Evaluator interface {
	Evaluate(context.Context, Revision, Spec, Evaluation) (Verdict, error)
}
type EvaluatorFunc func(context.Context, Revision, Spec, Evaluation) (Verdict, error)

func (f EvaluatorFunc) Evaluate(c context.Context, d Revision, s Spec, e Evaluation) (Verdict, error) {
	return f(c, d, s, e)
}

type detector interface {
	detect(context.Context, Evaluation) (Verdict, error)
	// A zero width means evaluation requires complete content.
	width() int
}
type compiledEntry struct {
	placement  Placement
	entry      Entry
	definition Revision
	kind       kind
	detector   detector
}
type Engine struct{ entries []compiledEntry }

func (e *Engine) HasCompression() bool {
	return e != nil && slices.ContainsFunc(e.entries, func(entry compiledEntry) bool {
		return entry.entry.Phase == guardrailpolicy.Input && !entry.entry.Monitor && entry.kind.compresses
	})
}

func (r compiledEntry) bound(external Evaluator) compiledEntry {
	d, ok := r.detector.(externalDetector)
	if !ok {
		return r
	}
	return compiledEntry{r.placement, r.entry, r.definition, r.kind, externalDetector{definition: d.definition, spec: d.spec, evaluator: external}}
}

func (e *Engine) entriesWhere(match func(compiledEntry) bool) bool {
	return e != nil && slices.ContainsFunc(e.entries, match)
}

// Bind returns an engine whose external entries evaluate through external.
// An engine without external entries is returned unchanged.
func (e *Engine) Bind(external Evaluator) *Engine {
	if !e.entriesWhere(func(r compiledEntry) bool { _, ok := r.detector.(externalDetector); return ok }) {
		return e
	}
	return &Engine{entries: slices.Collect(func(yield func(compiledEntry) bool) {
		for _, r := range e.entries {
			if !yield(r.bound(external)) {
				return
			}
		}
	})}
}

// WithoutModelGuardrails removes recursive evaluator calls before the gateway
// inspects native request surfaces. Local and external policy entries remain
// active, and the immutable release engine is never changed.
func (e *Engine) WithoutModelGuardrails() *Engine {
	if e == nil {
		return nil
	}
	entries := make([]compiledEntry, 0, len(e.entries))
	for _, entry := range e.entries {
		if !entry.kind.model {
			entries = append(entries, entry)
		}
	}
	if len(entries) == 0 {
		return nil
	}
	if len(entries) == len(e.entries) {
		return e
	}
	return &Engine{entries: entries}
}

// Compile copies configuration before compiling it. No live management object
// or PostgreSQL handle is reachable from a compiled engine.
func Compile(entries []Entry, definitions map[string]Revision) (*Engine, error) {
	return compile(slices.Collect(func(yield func(resolvedEntry) bool) {
		for _, entry := range entries {
			if !yield(resolvedEntry{entry: entry}) {
				return
			}
		}
	}), definitions)
}

func compile(entries []resolvedEntry, definitions map[string]Revision) (*Engine, error) {
	if len(entries) == 0 {
		return nil, nil
	}
	if len(entries) > guardrailpolicy.MaxEntries {
		return nil, errors.New("too many effective guardrails")
	}
	e := &Engine{}
	for _, item := range entries {
		entry := item.entry
		d, ok := definitions[entry.RevisionID]
		if !ok || d.ID != entry.RevisionID || d.GuardrailID != entry.GuardrailID || !entry.Phase.Valid() || !entry.Action.Valid() {
			return nil, errors.New("invalid guardrail revision or policy entry")
		}
		if entry.Action == guardrailpolicy.Mask && entry.Phase != guardrailpolicy.Input {
			return nil, errors.New("mask requires synchronous input")
		}
		if entry.Action == guardrailpolicy.Redact && entry.Phase == guardrailpolicy.InputParallel && !entry.Monitor {
			return nil, errors.New("parallel input cannot transform a dispatched request")
		}
		d.Configuration = slices.Clone(d.Configuration)
		k, spec, err := parse(d)
		if err != nil {
			return nil, err
		}
		if !k.supports(entry.Phase) {
			return nil, errors.New("this vendor does not support the configured phase")
		}
		if !entry.Monitor && (entry.Action == guardrailpolicy.Redact || entry.Action == guardrailpolicy.Mask) && !k.transforms {
			return nil, errors.New("this detector does not supply transformation spans")
		}
		e.entries = append(e.entries, compiledEntry{item.placement, entry, d, k, detectorOf(d, spec)})
	}
	return e, nil
}

func (e *Engine) HasPhase(phase guardrailpolicy.Phase) bool {
	return e.entriesWhere(func(r compiledEntry) bool { return r.entry.Phase == phase })
}

func (e *Engine) HasAction(phase guardrailpolicy.Phase, action guardrailpolicy.Action) bool {
	return e.entriesWhere(func(r compiledEntry) bool {
		return r.entry.Phase == phase && r.entry.Action == action && !r.entry.Monitor
	})
}

// Unavailable records an explicit lack of coverage. Monitoring and annotation
// cannot change the invocation; enforcing entries require a 422 refusal.
func (e *Engine) Unavailable(phases ...guardrailpolicy.Phase) (Result, error) {
	var result Result
	var err error
	if e != nil {
		for _, r := range e.entries {
			if len(phases) > 0 && !slices.Contains(phases, r.entry.Phase) {
				continue
			}
			outcome := guardrailpolicy.FailedOpen
			if r.enforcesUnavailable() {
				outcome = guardrailpolicy.FailedClosed
				err = ErrSurface
			}
			result.Decisions = append(result.Decisions, guardrailpolicy.Evidence{GuardrailID: r.definition.GuardrailID, Revision: r.definition.ID, Phase: r.entry.Phase, Action: r.entry.Action, Outcome: outcome, Categories: []string{"surface.unavailable"}})
		}
	}
	return result, err
}

// ValidateRoute is shared by activation, configuration planning and serving.
func (e *Engine) ValidateRoute(strict bool, deadlineMS int64) error {
	if e == nil {
		return nil
	}
	for _, r := range e.entries {
		if strict && !r.entry.Monitor && (r.entry.Action == guardrailpolicy.Redact || r.entry.Action == guardrailpolicy.Mask) {
			return errors.New("strict routes cannot redact or mask")
		}
		if r.definition.TimeoutMS > deadlineMS {
			return errors.New("guardrail timeout exceeds route deadline")
		}
	}
	return nil
}

func (e *Engine) ValidateStream(window int) error {
	if e == nil {
		return nil
	}
	if window < 1 || window > MaxWindowBytes {
		return ErrSurface
	}
	if e.entriesWhere(func(r compiledEntry) bool { return r.streamConflict(window) }) {
		return ErrSurface
	}
	return nil
}

func (r compiledEntry) streamConflict(window int) bool {
	if !r.enforcesUnavailable() || r.entry.Phase == guardrailpolicy.OutputStream && r.definition.Type == "builtin.tools" {
		return false
	}
	if r.entry.Phase == guardrailpolicy.Output {
		return true
	}
	if r.entry.Phase != guardrailpolicy.OutputStream {
		return false
	}
	width := r.detector.width()
	return width == 0 || width+utf8.UTFMax > window
}

// Masking belongs to a single caller request, including retries. It must never
// be persisted or placed on a process-wide cache.
type Masking struct {
	mu        sync.Mutex
	prefix    string
	values    map[string]string
	originals map[string]string
	replacer  *strings.Replacer
}

func (m *Masking) placeholder(value string) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.values == nil {
		var nonce [16]byte
		if _, err := rand.Read(nonce[:]); err != nil {
			return "", err
		}
		m.prefix = "[OLP_" + hex.EncodeToString(nonce[:]) + "_"
		m.values = map[string]string{}
		m.originals = map[string]string{}
	}
	if p, ok := m.originals[value]; ok {
		return p, nil
	}
	if len(m.values) >= MaxFindings {
		return "", errEvaluation
	}
	p := fmt.Sprintf("%s%d]", m.prefix, len(m.values))
	m.values[p] = value
	m.originals[value] = p
	m.replacer = nil
	return p, nil
}
func (m *Masking) Restore(text string) string {
	if m == nil {
		return text
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.prefix == "" || !strings.Contains(text, m.prefix) {
		return text
	}
	if m.replacer == nil {
		// Replace in a single pass: a restored value must never itself be treated
		// as a placeholder chosen by a caller.
		pairs := make([]string, 0, len(m.values)*2)
		for p, v := range m.values {
			pairs = append(pairs, p, v)
		}
		m.replacer = strings.NewReplacer(pairs...)
	}
	return m.replacer.Replace(text)
}

func (e *Engine) Evaluate(ctx context.Context, request Evaluation, masks *Masking) (Result, error) {
	result := Result{Segments: request.Segments}
	if e == nil {
		return result, nil
	}
	if !request.Phase.Valid() {
		return result, ErrSurface
	}
	if !e.HasPhase(request.Phase) {
		return result, nil
	}
	if err := ValidateSegments(request.Segments); err != nil {
		return result, err
	}
	for _, r := range e.entries {
		if r.entry.Phase != request.Phase {
			continue
		}
		ev := guardrailpolicy.Evidence{GuardrailID: r.definition.GuardrailID, Revision: r.definition.ID, Phase: request.Phase, Action: r.entry.Action, Outcome: guardrailpolicy.Passed}
		if request.InternalModel && r.kind.model {
			ev.Outcome = guardrailpolicy.Skipped
			result.Decisions = append(result.Decisions, ev)
			continue
		}
		started := time.Now()
		timeout := time.Duration(r.definition.TimeoutMS) * time.Millisecond
		_, isExternal := r.detector.(externalDetector)
		bounded := ctx
		var cancel context.CancelFunc
		if isExternal {
			bounded, cancel = context.WithTimeout(ctx, timeout)
		}
		evaluation := request
		evaluation.Segments = result.Segments
		if r.kind.compresses && len(request.CompressionExemptIDs) > 0 {
			evaluation.Segments = slices.Collect(func(yield func(Segment) bool) {
				for _, segment := range result.Segments {
					if !slices.Contains(request.CompressionExemptIDs, segment.ID) && !yield(segment) {
						return
					}
				}
			})
			if len(evaluation.Segments) == 0 {
				if cancel != nil {
					cancel()
				}
				ev.Outcome = guardrailpolicy.Skipped
				result.Decisions = append(result.Decisions, ev)
				continue
			}
		}
		verdict, err := r.detector.detect(bounded, evaluation)
		if err == nil {
			err = bounded.Err()
		}
		if cancel != nil {
			cancel()
		}
		elapsed := time.Since(started)
		if !isExternal && err == nil && timeout > 0 && elapsed > timeout {
			err = context.DeadlineExceeded
		}
		ev.LatencyMS = elapsed.Milliseconds()
		if err == nil {
			err = validateVerdict(verdict, evaluation.Segments)
		}
		if err != nil {
			ev.Outcome = guardrailpolicy.FailedOpen
			if r.definition.OnError == guardrailpolicy.FailClosed && !r.entry.Monitor {
				ev.Outcome = guardrailpolicy.FailedClosed
			}
			result.Decisions = append(result.Decisions, ev)
			if blocks(ev.Outcome) {
				return result, ErrBlocked
			}
			continue
		}
		if categories := verdict.Categories(); len(categories) > 0 {
			ev.Categories = slices.Compact(slices.Sorted(slices.Values(categories)))
		}
		if verdict.Flagged() {
			result, ev.Outcome = r.applyFlagged(result, request, verdict, masks)
		}
		result.Decisions = append(result.Decisions, ev)
		if blocks(ev.Outcome) {
			return result, ErrBlocked
		}
	}
	return result, nil
}

func blocks(outcome guardrailpolicy.Outcome) bool {
	return outcome == guardrailpolicy.Blocked || outcome == guardrailpolicy.FailedClosed
}

func validateVerdict(v Verdict, segments []Segment) error {
	if len(v.categories) > 32 || len(v.redactions) > MaxFindings {
		return errEvaluation
	}
	for _, c := range v.categories {
		if !guardrailpolicy.ValidCategory(c) {
			return errEvaluation
		}
	}
	if len(v.redactions) == 0 {
		return nil
	}
	texts := make(map[string]string, len(segments))
	for _, s := range segments {
		texts[s.ID] = s.Text
	}
	last := map[string]int{}
	redactions := slices.Clone(v.redactions)
	sort.SliceStable(redactions, func(i, j int) bool {
		if redactions[i].Segment == redactions[j].Segment {
			return redactions[i].Start < redactions[j].Start
		}
		return redactions[i].Segment < redactions[j].Segment
	})
	for _, r := range redactions {
		text, ok := texts[r.Segment]
		if !ok || r.Start < last[r.Segment] || r.End <= r.Start || r.End > len(text) || !utf8.ValidString(text[:r.Start]) || !utf8.ValidString(text[:r.End]) || !utf8.ValidString(r.Replacement) || len(r.Replacement) > 4096 {
			return errEvaluation
		}
		last[r.Segment] = r.End
	}
	return nil
}

func transform(segments []Segment, edits []Redaction, action guardrailpolicy.Action, masks *Masking) error {
	edits = slices.Clone(edits)
	sort.SliceStable(edits, func(i, j int) bool { return edits[i].Start > edits[j].Start })
	for i := range segments {
		text := segments[i].Text
		for _, r := range edits {
			if r.Segment != segments[i].ID {
				continue
			}
			replacement := r.Replacement
			if action == guardrailpolicy.Mask {
				if masks == nil {
					return errEvaluation
				}
				var err error
				replacement, err = masks.placeholder(text[r.Start:r.End])
				if err != nil {
					return err
				}
			}
			text = text[:r.Start] + replacement + text[r.End:]
			if len(text) > MaxContentBytes {
				return errEvaluation
			}
		}
		segments[i].Text = text
	}
	return nil
}

func (r compiledEntry) applyFlagged(result Result, request Evaluation, verdict Verdict, masks *Masking) (Result, guardrailpolicy.Outcome) {
	switch {
	case r.entry.Monitor:
		return result, guardrailpolicy.Monitored
	case r.entry.Action == guardrailpolicy.Annotate:
		return result, guardrailpolicy.Annotated
	case r.entry.Action == guardrailpolicy.Block:
		return result, guardrailpolicy.Blocked
	}
	if len(verdict.Redactions()) == 0 {
		return result, guardrailpolicy.FailedClosed
	}
	firstRecovery := len(result.Recovery)
	originals := func() []Segment {
		if !request.WorkflowRecovery || !r.kind.compresses {
			return nil
		}
		return slices.Collect(func(yield func(Segment) bool) {
			for _, segment := range result.Segments {
				if slices.ContainsFunc(verdict.Redactions(), func(redaction Redaction) bool { return redaction.Segment == segment.ID }) && !yield(segment) {
					return
				}
			}
		})
	}()
	if !result.Changed {
		result.Segments = slices.Clone(result.Segments)
	}
	if err := transform(result.Segments, verdict.Redactions(), r.entry.Action, masks); err != nil {
		return result, guardrailpolicy.FailedClosed
	}
	result.Recovery = slices.Concat(result.Recovery, originals)
	if len(originals) > 0 {
		result.Segments = slices.Collect(func(yield func(Segment) bool) {
			for _, segment := range result.Segments {
				index := slices.IndexFunc(originals, func(original Segment) bool { return original.ID == segment.ID })
				if index >= 0 {
					if !yield(segment.withText(fmt.Sprintf("%s\n[recovery id: %d]", segment.Text, firstRecovery+index))) {
						return
					}
					continue
				}
				if !yield(segment) {
					return
				}
			}
		})
	}
	result.Changed = true
	if r.entry.Action == guardrailpolicy.Mask {
		return result, guardrailpolicy.Masked
	}
	return result, guardrailpolicy.Redacted
}
