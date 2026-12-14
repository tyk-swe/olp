package guardeval

import (
	"context"
	"log/slog"
	"slices"

	"github.com/tyk-swe/olp/internal/domain/guardrail"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/gateway/guardstream"
	"github.com/tyk-swe/olp/internal/guardrails"
	"github.com/tyk-swe/olp/internal/platform/panics"
)

type Parallel struct {
	state    *State
	result   chan guardrailResult
	cancel   context.CancelFunc
	finished bool
	err      error
}

type guardrailResult struct {
	result guardrails.Result
	err    error
}

type parallelPrecheck struct {
	engine *guardrails.Engine
	input  []guardrails.Segment
}

func (g Inspection) CheckParallel(ctx context.Context, log *slog.Logger) error {
	p := g.StartParallel(ctx, log, func() {})
	if p == nil {
		return nil
	}
	defer p.Cancel()
	if err := p.Join(true); err != nil {
		return err
	}
	g.precheck = &parallelPrecheck{engine: g.Engine, input: slices.Clone(g.Input)}
	return nil
}

func (g Inspection) StartParallel(ctx context.Context, log *slog.Logger, cancelUpstream context.CancelFunc) *Parallel {
	engine := g.Engine
	if !engine.HasPhase(guardrail.InputParallel) {
		return nil
	}
	if checked := g.precheck; checked != nil && checked.engine == engine && slices.Equal(checked.input, g.Input) {
		return nil
	}
	evalctx, cancel := context.WithCancel(ctx)
	p := &Parallel{state: g.State, result: make(chan guardrailResult, 1), cancel: cancel}
	request := guardrails.Evaluation{RequestID: g.RequestID, Route: g.Route, Phase: guardrail.InputParallel, Segments: slices.Clone(g.Input), InternalModel: g.InternalModel}
	go func() {
		defer panics.Recover(log, "parallel guardrail", func(err error) {
			p.result <- guardrailResult{err: err}
			cancelUpstream()
		})
		result, err := engine.Evaluate(evalctx, request, nil)
		p.result <- guardrailResult{result, err}
		if err != nil {
			cancelUpstream()
		}
	}()
	return p
}

func (p *Parallel) Cancel() {
	if p != nil {
		p.cancel()
	}
}

func (p *Parallel) Join(wait bool) error {
	if p == nil {
		return nil
	}
	if p.finished {
		return p.err
	}
	var result guardrailResult
	if wait {
		result = <-p.result
	} else {
		select {
		case result = <-p.result:
		default:
			return nil
		}
	}
	p.finished = true
	p.err = result.err
	p.state.Record(result.result.Decisions)
	return p.err
}

func (p *Parallel) BeforeFrame(family wire.Format, frame []byte) error {
	if p == nil {
		return nil
	}
	if p.finished {
		return p.err
	}
	return p.Join(guardstream.Terminal(family, frame))
}
