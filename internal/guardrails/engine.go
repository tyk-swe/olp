package guardrails

import (
	"context"
	"errors"
	"maps"
	"slices"
	"time"
	"unicode/utf8"

	"github.com/tyk-swe/olp/internal/domain/guardrail"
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
type Observer func(context.Context) func(guardrail.Evidence, int64)

type Engine struct {
	entries, keyed []compiledEntry
	observe        Observer
}

func (e *Engine) all(yield func(compiledEntry) bool) {
	for _, entries := range [][]compiledEntry{e.entries, e.keyed} {
		for _, entry := range entries {
			if !yield(entry) {
				return
			}
		}
	}
}

func (e *Engine) ObservedBy(observe Observer) *Engine {
	if e == nil {
		return nil
	}
	return &Engine{entries: e.entries, keyed: e.keyed, observe: observe}
}

func (e *Engine) HasCompression() bool {
	return e.entriesWhere(func(entry compiledEntry) bool {
		return entry.entry.Phase == guardrail.Input && !entry.entry.Monitor && entry.kind.compresses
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
	return e != nil && (slices.ContainsFunc(e.entries, match) || slices.ContainsFunc(e.keyed, match))
}

// Bind returns an engine whose external entries evaluate through external.
// An engine without external entries is returned unchanged.
func (e *Engine) Bind(external Evaluator) *Engine {
	if !e.entriesWhere(func(r compiledEntry) bool { _, ok := r.detector.(externalDetector); return ok }) {
		return e
	}
	return &Engine{observe: e.observe, entries: slices.Collect(func(yield func(compiledEntry) bool) {
		for r := range e.all {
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
	entries := make([]compiledEntry, 0, len(e.entries)+len(e.keyed))
	for entry := range e.all {
		if !entry.kind.model {
			entries = append(entries, entry)
		}
	}
	if len(entries) == 0 {
		return nil
	}
	if len(entries) == len(e.entries)+len(e.keyed) {
		return e
	}
	return &Engine{entries: entries, observe: e.observe}
}

// Compile copies configuration before compiling it. No live management object
// or PostgreSQL handle is reachable from a compiled engine.
func Compile(entries []Entry, definitions map[string]Revision) (*Engine, error) {
	return compile(entries, definitions, make(map[string]compiledDefinition))
}

type compiledDefinition struct {
	revision Revision
	kind     kind
	detector detector
}

func compileDefinition(d Revision) (compiledDefinition, Spec, error) {
	owned := d
	owned.Configuration = slices.Clone(d.Configuration)
	k, spec, err := parse(owned)
	if err != nil {
		return compiledDefinition{}, nil, err
	}
	return compiledDefinition{owned, k, detectorOf(owned, spec)}, spec, nil
}

func compile(entries []Entry, definitions map[string]Revision, compiled map[string]compiledDefinition) (*Engine, error) {
	if len(entries) == 0 {
		return nil, nil
	}
	if len(entries) > guardrail.MaxEntries {
		return nil, errors.New("too many effective guardrails")
	}
	e := &Engine{entries: make([]compiledEntry, 0, len(entries))}
	for _, entry := range entries {
		d, ok := definitions[entry.RevisionID]
		if err := validatePolicyEntry(entry, d, ok); err != nil {
			return nil, err
		}
		def, err := resolveCompiledDefinition(d, compiled)
		if err != nil {
			return nil, err
		}
		if !def.kind.supports(entry.Phase) {
			return nil, errors.New("this vendor does not support the configured phase")
		}
		if !entry.Monitor && (entry.Action == guardrail.Redact || entry.Action == guardrail.Mask) && !def.kind.transforms {
			return nil, errors.New("this detector does not supply transformation spans")
		}
		e.entries = append(e.entries, compiledEntry{entry: entry, definition: def.revision, kind: def.kind, detector: def.detector})
	}
	return e, nil
}

func validatePolicyEntry(entry Entry, d Revision, found bool) error {
	if !found || d.ID != entry.RevisionID || d.GuardrailID != entry.GuardrailID || !entry.Phase.Valid() || !entry.Action.Valid() {
		return errors.New("invalid guardrail revision or policy entry")
	}
	if entry.Action == guardrail.Mask && entry.Phase != guardrail.Input {
		return errors.New("mask requires synchronous input")
	}
	if entry.Action == guardrail.Redact && entry.Phase == guardrail.InputParallel && !entry.Monitor {
		return errors.New("parallel input cannot transform a dispatched request")
	}
	if entry.Phase == guardrail.OutputAsync && !entry.Monitor && entry.Action != guardrail.Annotate {
		return errors.New("async output requires annotate or monitor mode")
	}
	return nil
}

func resolveCompiledDefinition(d Revision, compiled map[string]compiledDefinition) (compiledDefinition, error) {
	if def, found := compiled[d.ID]; found {
		return def, nil
	}
	parsed, _, err := compileDefinition(d)
	if err != nil {
		return compiledDefinition{}, err
	}
	compiled[d.ID] = parsed
	return parsed, nil
}

func (e *Engine) HasPhase(phase guardrail.Phase) bool {
	return e.entriesWhere(func(r compiledEntry) bool { return r.entry.Phase == phase })
}

func (e *Engine) HasAction(phase guardrail.Phase, action guardrail.Action) bool {
	return e.entriesWhere(func(r compiledEntry) bool {
		return r.entry.Phase == phase && r.entry.Action == action && !r.entry.Monitor
	})
}

// Unavailable records an explicit lack of coverage. Monitoring and annotation
// cannot change the invocation; enforcing entries require a 422 refusal.
func (e *Engine) Unavailable(phases ...guardrail.Phase) (Result, error) {
	var result Result
	var err error
	if e != nil {
		for r := range e.all {
			if len(phases) > 0 && !slices.Contains(phases, r.entry.Phase) {
				continue
			}
			outcome := guardrail.FailedOpen
			if r.entry.Phase == guardrail.OutputAsync {
				outcome = guardrail.Skipped
			} else if r.enforcesUnavailable() {
				outcome = guardrail.FailedClosed
				err = ErrSurface
			}
			result.Decisions = append(result.Decisions, guardrail.Evidence{GuardrailID: r.definition.GuardrailID, Revision: r.definition.ID, Phase: r.entry.Phase, Action: r.entry.Action, Outcome: outcome, Categories: []string{"surface.unavailable"}})
		}
	}
	return result, err
}

// ValidateRoute is shared by activation, configuration planning and serving.
func (e *Engine) ValidateRoute(strict bool, deadlineMS int64) error {
	if e == nil {
		return nil
	}
	for r := range e.all {
		if strict && !r.entry.Monitor && (r.entry.Action == guardrail.Redact || r.entry.Action == guardrail.Mask) {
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

func (r compiledEntry) postStream() bool {
	if r.entry.Phase != guardrail.Output && r.entry.Phase != guardrail.OutputStream {
		return false
	}
	if r.entry.Phase == guardrail.OutputStream && r.definition.Type == "builtin.tools" {
		return false
	}
	return r.detector.width() == 0
}

func (e *Engine) HasPostStream() bool {
	return e.entriesWhere(compiledEntry.postStream)
}

func (e *Engine) HasBlockingPostStream() bool {
	return e.entriesWhere(func(r compiledEntry) bool {
		return r.postStream() && r.enforcesUnavailable()
	})
}

func (e *Engine) HasInlineStream() bool {
	return e.entriesWhere(func(r compiledEntry) bool {
		return r.entry.Phase == guardrail.OutputStream && !r.postStream()
	})
}

func (r compiledEntry) streamConflict(window int) bool {
	if r.entry.Phase == guardrail.OutputAsync || !r.enforcesUnavailable() {
		return false
	}
	if r.entry.Phase == guardrail.OutputStream && r.definition.Type == "builtin.tools" {
		return false
	}
	if r.entry.Phase == guardrail.Output {
		return r.detector.width() > 0 || r.entry.Action != guardrail.Block
	}
	if r.entry.Phase != guardrail.OutputStream {
		return false
	}
	width := r.detector.width()
	if width == 0 {
		return r.entry.Action != guardrail.Block
	}
	return width+utf8.UTFMax > window
}

type syncDeadlineContext struct {
	parent   context.Context
	deadline time.Time
}

func (c *syncDeadlineContext) Deadline() (time.Time, bool) { return c.deadline, true }
func (c *syncDeadlineContext) Done() <-chan struct{}       { return c.parent.Done() }
func (c *syncDeadlineContext) Value(key any) any           { return c.parent.Value(key) }
func (c *syncDeadlineContext) Err() error {
	if err := c.parent.Err(); err != nil {
		return err
	}
	if !time.Now().Before(c.deadline) {
		return context.DeadlineExceeded
	}
	return nil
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
	if !request.validated {
		if err := ValidateSegments(request.Segments); err != nil {
			return result, err
		}
	}
	var deadlineCtx syncDeadlineContext
	for r := range e.all {
		if r.entry.Phase != request.Phase {
			continue
		}
		var ev guardrail.Evidence
		result, ev = e.evaluateEntry(ctx, r, request, result, masks, &deadlineCtx)
		if blocks(ev.Outcome) {
			return result, ErrBlocked
		}
	}
	return result, nil
}

// EvaluateInlineStream evaluates only inline OutputStream entries (excluding
// zero-width detectors that run post-stream on assembled output).
func (e *Engine) EvaluateInlineStream(ctx context.Context, request Evaluation, masks *Masking) (Result, error) {
	result := Result{Segments: request.Segments}
	if e == nil || !e.HasInlineStream() {
		return result, nil
	}
	request.Phase = guardrail.OutputStream
	if !request.validated {
		if err := ValidateSegments(request.Segments); err != nil {
			return result, err
		}
	}
	var deadlineCtx syncDeadlineContext
	for r := range e.all {
		if r.entry.Phase != guardrail.OutputStream || r.postStream() {
			continue
		}
		var ev guardrail.Evidence
		result, ev = e.evaluateEntry(ctx, r, request, result, masks, &deadlineCtx)
		if blocks(ev.Outcome) {
			return result, ErrBlocked
		}
	}
	return result, nil
}

// EvaluatePostStream evaluates zero-width output and output_stream entries
// against the complete assembled stream segments.
func (e *Engine) EvaluatePostStream(ctx context.Context, request Evaluation, masks *Masking) (Result, error) {
	result := Result{Segments: request.Segments}
	if e == nil || !e.HasPostStream() {
		return result, nil
	}
	if !request.validated {
		if err := ValidateSegments(request.Segments); err != nil {
			return result, err
		}
	}
	var deadlineCtx syncDeadlineContext
	for r := range e.all {
		if !r.postStream() {
			continue
		}
		entryReq := request
		entryReq.Phase = r.entry.Phase
		var ev guardrail.Evidence
		result, ev = e.evaluateEntry(ctx, r, entryReq, result, masks, &deadlineCtx)
		if blocks(ev.Outcome) {
			return result, ErrBlocked
		}
	}
	return result, nil
}

// PostStreamOverflow records fail-closed or fail-open decisions for post-stream
// entries when accumulated stream content exceeds MaxContentBytes.
func (e *Engine) PostStreamOverflow() (Result, error) {
	var result Result
	if e == nil {
		return result, nil
	}
	for r := range e.all {
		if !r.postStream() {
			continue
		}
		outcome := errorOutcome(r)
		result.Decisions = append(result.Decisions, guardrail.Evidence{
			GuardrailID: r.definition.GuardrailID,
			Revision:    r.definition.ID,
			Phase:       r.entry.Phase,
			Action:      r.entry.Action,
			Outcome:     outcome,
			Categories:  []string{"content.too_large"},
		})
		if blocks(outcome) {
			return result, ErrBlocked
		}
	}
	return result, nil
}

// AsyncOverflow records overflow decisions for output_async entries when
// accumulated stream content exceeds MaxContentBytes.
func (e *Engine) AsyncOverflow() Result {
	var result Result
	if e == nil {
		return result
	}
	for r := range e.all {
		if r.entry.Phase != guardrail.OutputAsync {
			continue
		}
		result.Decisions = append(result.Decisions, guardrail.Evidence{
			GuardrailID: r.definition.GuardrailID,
			Revision:    r.definition.ID,
			Phase:       r.entry.Phase,
			Action:      r.entry.Action,
			Outcome:     errorOutcome(r),
			Categories:  []string{"content.too_large"},
		})
	}
	return result
}

func (e *Engine) evaluateEntries(ctx context.Context, entries []compiledEntry, request Evaluation, masks *Masking, decisions []guardrail.Evidence, deadlineCtx *syncDeadlineContext) (Result, error) {
	result := Result{
		Segments:  request.Segments,
		Decisions: decisions[:0],
	}
	if e == nil || len(entries) == 0 {
		return result, nil
	}
	if !request.Phase.Valid() {
		return result, ErrSurface
	}
	if !request.validated {
		if err := ValidateSegments(request.Segments); err != nil {
			return result, err
		}
	}
	for _, r := range entries {
		var ev guardrail.Evidence
		result, ev = e.evaluateEntry(ctx, r, request, result, masks, deadlineCtx)
		if blocks(ev.Outcome) {
			return result, ErrBlocked
		}
	}
	return result, nil
}

func (e *Engine) evaluateEntry(ctx context.Context, r compiledEntry, request Evaluation, current Result, masks *Masking, deadlineCtx *syncDeadlineContext) (Result, guardrail.Evidence) {
	next := current
	ev := guardrail.Evidence{
		GuardrailID: r.definition.GuardrailID,
		Revision:    r.definition.ID,
		Phase:       request.Phase,
		Action:      r.entry.Action,
		Outcome:     guardrail.Passed,
	}
	if request.InternalModel && r.kind.model {
		ev.Outcome = guardrail.Skipped
		next.Decisions = append(next.Decisions, ev)
		return next, ev
	}
	segments := next.Segments
	if r.kind.compresses && len(request.CompressionExemptIDs) > 0 {
		segments = filterCompressionSegments(next.Segments, request.CompressionExemptIDs)
		if len(segments) == 0 {
			ev.Outcome = guardrail.Skipped
			next.Decisions = append(next.Decisions, ev)
			return next, ev
		}
	}
	started := time.Now()
	timeout := time.Duration(r.definition.TimeoutMS) * time.Millisecond
	var bounded context.Context
	if _, external := r.detector.(externalDetector); external {
		var cancel context.CancelFunc
		bounded, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	} else {
		deadline := started.Add(timeout)
		if parentDeadline, ok := ctx.Deadline(); ok && parentDeadline.Before(deadline) {
			deadline = parentDeadline
		}
		if deadlineCtx != nil {
			*deadlineCtx = syncDeadlineContext{parent: ctx, deadline: deadline}
			bounded = deadlineCtx
		} else {
			bounded = &syncDeadlineContext{parent: ctx, deadline: deadline}
		}
	}
	evaluation := request
	evaluation.Segments = segments
	var finish func(guardrail.Evidence, int64)
	if e.observe != nil {
		finish = e.observe(ctx)
	}
	verdict, err := r.detector.detect(bounded, evaluation)
	if err == nil {
		err = bounded.Err()
	}
	ev.LatencyMS = time.Since(started).Milliseconds()
	if err == nil {
		err = ValidateVerdict(verdict, evaluation.Segments)
	}
	if err != nil {
		ev.Outcome = errorOutcome(r)
	} else {
		next, ev = r.recordVerdict(next, request, verdict, ev, masks)
	}
	if finish != nil {
		finish(ev, r.definition.Revision)
	}
	next.Decisions = append(next.Decisions, ev)
	return next, ev
}

func (r compiledEntry) recordVerdict(current Result, request Evaluation, verdict Verdict, base guardrail.Evidence, masks *Masking) (Result, guardrail.Evidence) {
	next := current
	ev := base
	if len(verdict.pendingWords) > 0 && !r.entry.Monitor && r.entry.Action != guardrail.Annotate {
		next.pendingWords = mergePendingWords(next.pendingWords, verdict.pendingWords)
	}
	if categories := verdict.Categories(); len(categories) > 0 {
		ev.Categories = slices.Compact(slices.Sorted(slices.Values(categories)))
	}
	if verdict.Flagged() {
		next, ev.Outcome = r.applyFlagged(next, request, verdict, masks)
	}
	return next, ev
}

func filterCompressionSegments(segments []Segment, exemptIDs []string) []Segment {
	var eligible []Segment
	for _, segment := range segments {
		if !slices.Contains(exemptIDs, segment.ID) {
			eligible = append(eligible, segment)
		}
	}
	return eligible
}

func mergePendingWords(existing map[string]bool, ids []string) map[string]bool {
	merged := maps.Clone(existing)
	if merged == nil {
		merged = make(map[string]bool, len(ids))
	}
	for _, id := range ids {
		merged[id] = true
	}
	return merged
}

func errorOutcome(r compiledEntry) guardrail.Outcome {
	if r.definition.OnError == guardrail.FailClosed && r.enforcesUnavailable() {
		return guardrail.FailedClosed
	}
	return guardrail.FailedOpen
}

func blocks(outcome guardrail.Outcome) bool {
	return outcome == guardrail.Blocked || outcome == guardrail.FailedClosed
}
