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
	requestSource          *wire.Request
	fixedEstimate          estimate.Estimate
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
	d := &simulatedDemand{fixed: fixed, requestSource: parsed, output: input.MaxOutputTokens, sampleGeneration: parsed != nil && input.Operation == "generation"}
	if parsed == nil {
		return d
	}
	d.retainedContextUnknown = d.sampleGeneration && hasUnmeasuredContext(parsed)
	if input.EstimatedInputTokens == nil {
		d.prompt = d.walk(parsed)
	} else if d.sampleGeneration {
		d.fixedEstimate = d.fixedInput(parsed)
		d.fixed = routing.DemandFromEstimate(d.fixedEstimate)
	}
	return d
}

func (d *simulatedDemand) fixedInput(request *wire.Request) estimate.Estimate {
	e := estimate.FixedInput(request, d.fixed.EstimatedInputTokens)
	e.Output = cmp.Or(d.output, e.Output)
	return e
}

func (d *simulatedDemand) forLeg() *simulatedDemand {
	if d.prompt == nil {
		return d
	}
	leg := *d
	leg.estimates = make(map[string]simulatedEstimate)
	return &leg
}

func (d *simulatedDemand) walk(request *wire.Request) *estimate.Prompt {
	if d.sampleGeneration {
		return estimate.WalkWithBreakdown(request)
	}
	return estimate.Walk(request)
}

func (d *simulatedDemand) request() *routing.TokenDemand {
	if d.prompt == nil {
		return d.fixed
	}
	e := d.prompt.Estimate(catalog.TokenCounter(""), nil)
	e.Output = cmp.Or(d.output, e.Output)
	return routing.DemandFromEstimate(e)
}

func (d *simulatedDemand) sourceDemand() func(routing.Target) *routing.TokenDemand {
	if d.prompt == nil {
		return nil
	}
	return func(target routing.Target) *routing.TokenDemand {
		return routing.DemandFromEstimate(d.measure(target, d.prompt))
	}
}

func (d *simulatedDemand) prepared(target routing.Target, request *wire.Request) (*routing.TokenDemand, routing.PricingInput) {
	if d.prompt == nil {
		if !d.sampleGeneration {
			return d.fixed, routing.PricingInput{}
		}
		return d.preparedDemand(d.fixedEstimate, d.fixedInput(request))
	}
	source := d.estimates[target.ID].Estimate
	prompt := d.walk(request)
	prompt.Follow(d.prompt)
	return d.preparedDemand(source, d.measure(target, prompt))
}

func (d *simulatedDemand) preparedDemand(source, effective estimate.Estimate) (*routing.TokenDemand, routing.PricingInput) {
	bounds := estimate.PreparedBounds(d.requestSource, source, effective)
	return routing.DemandFromEstimate(effective), routing.TokenExposure(bounds.Input, bounds.Reply)
}

func (d *simulatedDemand) measure(target routing.Target, prompt *estimate.Prompt) estimate.Estimate {
	e := prompt.Estimate(catalog.TokenCounter(target.ProviderModel), nil)
	e.Output = cmp.Or(d.output, e.Output)
	d.estimates[target.ID] = simulatedEstimate{Estimate: e, retainedContextUnknown: d.sampleGeneration && hasUnmeasuredContext(prompt.Request())}
	return e
}
