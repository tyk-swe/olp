package simulate

import (
	"cmp"
	"slices"
	"sync"
	"time"

	"github.com/tyk-swe/olp/internal/connectors/contracts/interaction"
	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/operations/registry"
	"github.com/tyk-swe/olp/internal/domain/operations/tokenization/estimate"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/domain/protocols"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/domain/ptr"
	"github.com/tyk-swe/olp/internal/media"
	"github.com/tyk-swe/olp/internal/providers/catalog"
	"github.com/tyk-swe/olp/internal/routing"
	"github.com/tyk-swe/olp/internal/usage"
	"github.com/tyk-swe/olp/internal/usage/rates"
)

func resolveSimulationAttribution(input simulationInput, key *inspectionKeyContext) (simulationInput, error) {
	if key.id != "" {
		for name := range input.Attribution {
			if !slices.Contains(key.authority.Policy.AllowedAttributionKeys, name) && key.authority.Policy.AttributionDefaults[name] == "" && key.authority.ProjectAttributionPolicy.Defaults[name] == "" {
				return simulationInput{}, problem.Invalid("attribution", "An attribution label is not allowed by the selected key.")
			}
		}
	}
	labels, err := key.authority.ResolveAttribution(input.Attribution)
	if err != nil {
		return simulationInput{}, problem.Invalid("attribution", "Attribution does not satisfy the key and project policies.")
	}
	key.authority = key.authority.WithRequestContext(labels, key.authority.EndUserDigest)
	input.Attribution = labels
	return input, nil
}

type legPlan struct {
	sim                *simulation
	named              routing.Route
	route              routing.Route
	key                inspectionKeyContext
	eligibility        func(string) routing.Eligibility
	input              simulationInput
	via                usage.LegVia
	semantic           interaction.Context
	parsed             *wire.Request
	inspectionRequest  *wire.Request
	unary              *oif.Request
	mediaRequest       *media.Request
	counted            *simulatedDemand
	workflow           bool
	workflowCapability *routing.WorkflowCapability
}

func (p legPlan) prepare() (routing.PrepareCandidate, map[string]*interactionInspection) {
	if p.mediaRequest != nil {
		return inspectionMediaAccept(p.route, p.mediaRequest, p.input.Dialect, p.semantic, p.input.ClientContract, p.sim.demand)
	}
	var (
		prepare     routing.PrepareCandidate
		inspections map[string]*interactionInspection
	)
	if p.unary != nil {
		prepare, inspections = inspectionUnaryAccept(p.route, cmp.Or(p.sim.named, p.route.Slug), *p.unary, p.semantic, p.input.ClientContract, p.sim.demand)
	} else {
		inspected, found, effectiveRequests := inspectionAccept(p.route, p.inspectionRequest, p.semantic, p.counted, p.workflow)
		prepare, inspections = workflowInspectionAccept(p.workflow, inspected, effectiveRequests, p.sim, p.workflowCapability), found
	}
	if !registry.PolicyFor(p.input.Operation).BoundedWork {
		prior := prepare
		prepare = func(provider routing.Provider, target routing.Target) (*routing.CandidatePreparation, error) {
			costExempt := p.named.CallerCostExempt && provider.CredentialSource == "caller"
			budgeted := p.key.authority.UnboundedWorkBudgeted(p.named.Slug, costExempt) || routing.UnboundedWorkBudgeted(nil, nil, &p.named, costExempt) || routing.UnboundedWorkBudgeted(&provider, nil, &p.route, costExempt)
			for _, slot := range routing.SelectSlots(provider, target.ProviderModel, p.route, p.key.id, p.input.Operation, p.input.Surface, p.input.Mode, []byte(p.input.Seed)) {
				if p.eligibility != nil && slot.CredentialID != nil && p.eligibility(*slot.CredentialID) != routing.Eligible {
					continue
				}
				budgeted = budgeted || routing.UnboundedWorkBudgeted(&provider, &slot, &p.route, costExempt)
			}
			if budgeted {
				inspections[target.ID] = &interactionInspection{Status: "incompatible", Fidelity: p.route.Fidelity.Mode, Evidence: []string{}}
				return nil, &inspectionDiagnostic{"unbounded_work_budget", "/limits", "bounded_provider_work", "Decisions cannot enforce token or cost budgets."}
			}
			if prior != nil {
				return prior(provider, target)
			}
			return nil, nil
		}
	}
	return prepare, inspections
}

func (p legPlan) options(region string, prepare routing.PrepareCandidate) routing.Options {
	preferences := p.input.Preferences
	if p.via != "" {
		copied := ptr.Value(preferences)
		copied.MaxAttempts = new(min(p.sim.allowance, p.route.MaxAttempts))
		preferences = &copied
	}
	now := p.sim.now
	options := routing.Options{
		Region:  region,
		Context: p.sim.ctx, KeyID: p.key.id, Preferences: preferences, Inputs: p.sim.inputs, TokenDemand: p.counted.fixed, Demand: p.counted.sourceDemand(),
		CheckSlots: true, CredentialEligibility: p.eligibility,
		Prepare: prepare, Supply: p.sim.supply, Unhealthy: p.sim.unhealthy, Now: now,
		// A simulation reports what each target could cost and applies the
		// caller's cost ceiling to the same worst case.
		EstimateCost: true,
		WorstCost: func(provider routing.Provider, target routing.Target, price *rates.RoutingPrice, discount *rates.RoutingDiscount) (routing.CostBound, bool) {
			return simulatedWorstCost(p.input.Operation, p.mediaRequest, p.counted, provider, target, price, discount, now)
		},
		CallerCostExempt: p.named.CallerCostExempt,
	}
	if p.key.reason != "" {
		options.Prepare = nil
	}
	if p.parsed != nil {
		options.Parameters = sync.OnceValue(func() []string { return protocols.ParameterNames(p.parsed) })
	}
	if len(p.route.Selectors) > 0 {
		options.Features = routing.DescribeRequest(p.input.Operation, p.parsed, p.counted.request())
		if p.parsed == nil && p.input.Operation == "generation" {
			options.Features.Streaming = p.input.Mode == "streaming"
		}
		options.Evaluate, options.Permitted = p.sim.evaluate, p.sim.permitted
	}
	if p.route.Shadowed() {
		options.Mirror = []byte(p.input.Seed)
	}
	return options
}

func simulatedWorstCost(operation string, mediaRequest *media.Request, counted *simulatedDemand, provider routing.Provider, target routing.Target, price *rates.RoutingPrice, discount *rates.RoutingDiscount, now time.Time) (routing.CostBound, bool) {
	if !registry.PolicyFor(operation).BoundedWork || price == nil {
		return routing.CostBound{}, false
	}
	if provider.CommitmentAt(now) != nil {
		return routing.CostBound{}, true
	}
	if mediaRequest != nil {
		seconds, video := mediaRequest.VideoSeconds()
		if !video {
			return routing.CostBound{}, false
		}
		cost, ok := price.Cost(usage.AttemptUsage{Evidence: usage.EvidenceUnobservedComplete, UsageQuantities: usage.UsageQuantities{MediaUnits: &seconds}}, now, true, discount)
		return routing.CostBound{Cost: cost}, ok
	}
	if operation == "search" {
		cost, ok := price.Cost(usage.AttemptUsage{Evidence: usage.EvidenceUnobservedComplete}, now, true, discount)
		return routing.CostBound{Cost: cost}, ok
	}
	if counted.prompt != nil {
		from := counted.prompt.Estimate(catalog.TokenCounter(target.ProviderModel), nil)
		prepared, ok := counted.estimates[target.ID]
		to := prepared.Estimate
		if !ok {
			to = from
		}
		if counted.output != nil {
			from.Output, to.Output = counted.output, counted.output
		}
		if counted.prompt.Request().Family == wire.Completions && from.Output == nil && to.Output != nil {
			from.Output = to.Output
		}
		input, output := max(from.InputExposure(), to.InputExposure()), max(from.Reply(), to.Reply())
		cost, priced := price.CostBound(input, output, output > 0, now, discount)
		return routing.CostBound{Cost: cost, InputTokens: &input, OutputTokens: &output}, priced
	}
	d := counted.fixed
	if demand := counted.sourceDemand(); demand != nil {
		d = demand(provider, target)
	}
	if d == nil {
		return routing.CostBound{}, false
	}
	output := int64(0)
	if reply := cmp.Or(counted.fixedMultiReply, d.MaxOutputTokens); reply != nil {
		output = *reply
	} else if operation == "generation" {
		output = estimate.DefaultOutputTokens
	}
	input := d.EstimatedInputTokens
	cost, ok := price.CostBound(input, output, output > 0, now, discount)
	return routing.CostBound{Cost: cost, InputTokens: &input, OutputTokens: &output}, ok
}
