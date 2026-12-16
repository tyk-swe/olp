package simulate

import (
	"cmp"

	"github.com/tyk-swe/olp/internal/domain/operations/tokenization/estimate"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/providers/catalog"
	"github.com/tyk-swe/olp/internal/routing"
)

func tokenDemand(estimated, output *int64) (*routing.TokenDemand, error) {
	if estimated != nil && *estimated < 0 {
		return nil, problem.Invalid("estimated_input_tokens", "Use a non-negative token estimate.")
	}
	if output != nil && *output < 0 {
		return nil, problem.Invalid("max_output_tokens", "Use a non-negative output bound.")
	}
	if estimated == nil && output == nil {
		return nil, nil
	}
	demand := &routing.TokenDemand{MaxOutputTokens: output}
	if estimated != nil {
		demand.EstimatedInputTokens = *estimated
	}
	return demand, nil
}

type simulatedDemand struct {
	fixed                  *routing.TokenDemand
	fixedMultiReply        *int64
	uncappedCompletions    int64
	preparedReplies        map[string]*int64
	prompt                 *estimate.Prompt
	output                 *int64
	sampleGeneration       bool
	retainedContextUnknown bool
	estimates              map[string]simulatedEstimate
}

type simulatedEstimate struct {
	estimate.Estimate
	retainedContextUnknown bool
}

func newSimulatedDemand(parsed *wire.Request, input simulationInput, fixed *routing.TokenDemand) *simulatedDemand {
	d := &simulatedDemand{fixed: fixed, output: input.MaxOutputTokens, sampleGeneration: parsed != nil && input.Operation == "generation"}
	if d.sampleGeneration {
		d.retainedContextUnknown = hasUnmeasuredContext(parsed)
		if input.EstimatedInputTokens != nil {
			d.fixed = &routing.TokenDemand{EstimatedInputTokens: *input.EstimatedInputTokens, MaxOutputTokens: d.outputBound(parsed)}
		}
	}
	if parsed != nil && input.EstimatedInputTokens == nil {
		d.prompt = d.walk(parsed)
	} else if d.sampleGeneration {
		output, candidates := estimate.OutputBounds(parsed, nil)
		if parsed.Family == wire.Completions && d.fixed.MaxOutputTokens == nil {
			d.uncappedCompletions = candidates
		}
		if candidates > 1 {
			d.fixedMultiReply = new(estimate.ReplyTokens(cmp.Or(d.output, output), candidates))
		}
	}
	return d
}

func (d *simulatedDemand) forLeg() *simulatedDemand {
	leg := *d
	switch {
	case d.prompt != nil:
		leg.estimates = make(map[string]simulatedEstimate)
	case d.uncappedCompletions > 0:
		leg.preparedReplies = make(map[string]*int64)
	default:
		return d
	}
	return &leg
}

func (d *simulatedDemand) walk(request *wire.Request) *estimate.Prompt {
	if d.sampleGeneration {
		return estimate.WalkWithBreakdown(request)
	}
	return estimate.Walk(request)
}

func (d *simulatedDemand) outputBound(request *wire.Request) *int64 {
	if d.output != nil {
		return d.output
	}
	return routing.EffectiveOutputLimit(request)
}

func (d *simulatedDemand) request() *routing.TokenDemand {
	if d.prompt == nil {
		return d.fixed
	}
	e := d.prompt.Estimate(catalog.TokenCounter(""), nil)
	e.Output = cmp.Or(d.output, e.Output)
	return routing.DemandFromEstimate(e)
}

func (d *simulatedDemand) sourceDemand() func(routing.Provider, routing.Target) *routing.TokenDemand {
	if d.prompt == nil {
		return nil
	}
	return func(_ routing.Provider, target routing.Target) *routing.TokenDemand { return d.source(target) }
}

func (d *simulatedDemand) source(target routing.Target) *routing.TokenDemand {
	if d.prompt == nil {
		return d.fixed
	}
	return d.measure(target, d.prompt)
}

func (d *simulatedDemand) prepared(target routing.Target, request *wire.Request) *routing.TokenDemand {
	if d.preparedReplies != nil && request.Family == wire.Chat {
		output, candidates := estimate.OutputBounds(request, nil)
		d.preparedReplies[target.ID] = new(estimate.ReplyTokens(output, max(d.uncappedCompletions, candidates)))
	}
	if d.prompt == nil {
		return d.fixed
	}
	prompt := d.walk(request)
	prompt.Follow(d.prompt)
	return d.measure(target, prompt)
}

func (d *simulatedDemand) measure(target routing.Target, prompt *estimate.Prompt) *routing.TokenDemand {
	e := prompt.Estimate(catalog.TokenCounter(target.ProviderModel), nil)
	d.estimates[target.ID] = simulatedEstimate{Estimate: e, retainedContextUnknown: d.sampleGeneration && hasUnmeasuredContext(prompt.Request())}
	e.Output = cmp.Or(d.output, e.Output)
	return routing.DemandFromEstimate(e)
}

func (d *simulatedDemand) costTokens(target routing.Target, operation string) (input, reply int64, known bool) {
	if d.prompt != nil {
		source := d.prompt.Estimate(catalog.TokenCounter(target.ProviderModel), nil)
		prepared, found := d.estimates[target.ID]
		if !found {
			prepared.Estimate = source
		}
		if d.output != nil {
			source.Output, prepared.Output = d.output, d.output
		}
		bounds := estimate.PreparedBounds(d.prompt.Request(), source, prepared.Estimate)
		return bounds.Input, bounds.Reply, true
	}
	if d.fixed == nil {
		return 0, 0, false
	}
	output := cmp.Or(d.preparedReplies[target.ID], d.fixedMultiReply, d.fixed.MaxOutputTokens)
	if output != nil {
		return d.fixed.EstimatedInputTokens, *output, true
	}
	if operation == "generation" {
		return d.fixed.EstimatedInputTokens, estimate.DefaultOutputTokens, true
	}
	return d.fixed.EstimatedInputTokens, 0, true
}
