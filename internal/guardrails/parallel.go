package guardrails

import (
	"context"
	"slices"
	"sync"

	"github.com/tyk-swe/olp/internal/domain/guardrail"
)

// External detectors may themselves fan out across segments. Bound concurrency
// per evaluation and avoid spawning workers for local-only policies.
const maxConcurrentDetectors = 4

func (e *Engine) evaluatePhase(ctx context.Context, request Evaluation, masks *Masking, postStream bool) (Result, error) {
	result := Result{Segments: request.Segments}
	var pending []compiledEntry
	var deadline syncDeadlineContext
	single := func(r compiledEntry) error {
		entryRequest := request
		entryRequest.Phase = r.entry.Phase
		var ev guardrail.Evidence
		result, ev = e.evaluateEntry(ctx, r, entryRequest, result, masks, &deadline)
		if blocks(ev.Outcome) {
			return ErrBlocked
		}
		return nil
	}
	flush := func() error {
		switch len(pending) {
		case 0:
			return nil
		case 1:
			r := pending[0]
			if err := single(r); err != nil {
				return err
			}
		default:
			var err error
			result, err = e.evaluateExternalGroup(ctx, pending, request, result)
			if err != nil {
				return err
			}
		}
		pending = pending[:0]
		return nil
	}
	for r := range e.all {
		if postStream && !r.postStream() || !postStream && r.entry.Phase != request.Phase {
			continue
		}
		// Local checks, transformations, and model calls using the synchronous
		// input memo are ordered barriers. Don't probe one circuit twice at once.
		eligible := r.concurrent(request.InternalModel)
		if !eligible || slices.ContainsFunc(pending, func(prev compiledEntry) bool { return prev.definition.ID == r.definition.ID }) {
			if err := flush(); err != nil {
				return result, err
			}
		}
		if !eligible || len(pending) == 0 && r.enforcesUnavailable() {
			if err := single(r); err != nil {
				return result, err
			}
			continue
		}
		if pending == nil {
			pending = make([]compiledEntry, 0, maxConcurrentDetectors)
		}
		pending = append(pending, r)
		// A blocking detector may end a group, never precede another check.
		// Otherwise content could be sent to an external service that policy
		// order would have prevented from seeing it.
		if len(pending) == maxConcurrentDetectors || r.enforcesUnavailable() {
			if err := flush(); err != nil {
				return result, err
			}
		}
	}
	err := flush()
	return result, err
}

func (r compiledEntry) concurrent(internalModel bool) bool {
	_, external := r.detector.(externalDetector)
	return external && (!r.kind.model || !internalModel && r.entry.Phase != guardrail.Input) &&
		(r.entry.Monitor || r.entry.Action == guardrail.Annotate || r.entry.Action == guardrail.Block)
}

func (e *Engine) evaluateExternalGroup(ctx context.Context, entries []compiledEntry, request Evaluation, result Result) (Result, error) {
	type check struct {
		finish   func(guardrail.Evidence, int64)
		evidence guardrail.Evidence
		panicked any
	}
	checks := make([]check, len(entries))
	var wg sync.WaitGroup
	for i, r := range entries {
		c := &checks[i]
		if e.observe != nil {
			c.finish = e.observe(ctx)
		}
		wg.Go(func() {
			// Re-raise on the evaluating goroutine, where the caller's usual
			// recovery boundary applies, after all workers have returned.
			defer func() { c.panicked = recover() }()
			input := request
			input.Phase = r.entry.Phase
			input.CompressionExemptIDs = slices.Clone(request.CompressionExemptIDs)
			_, c.evidence = (&Engine{}).evaluateEntry(ctx, r, input, Result{Segments: slices.Clone(result.Segments)}, nil, nil)
		})
	}
	wg.Wait()
	for i, c := range checks {
		if c.panicked != nil {
			panic(c.panicked)
		}
		if c.finish != nil {
			c.finish(c.evidence, entries[i].definition.Revision)
		}
		result.Decisions = append(result.Decisions, c.evidence)
		if blocks(c.evidence.Outcome) {
			return result, ErrBlocked
		}
	}
	return result, nil
}
