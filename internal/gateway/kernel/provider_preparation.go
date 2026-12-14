package kernel

import (
	"encoding/json"
	"maps"
	"sync"

	"github.com/tyk-swe/olp/internal/connectors"
	"github.com/tyk-swe/olp/internal/connectors/contracts/interaction"
	"github.com/tyk-swe/olp/internal/domain/guardrail"
	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/operations/tokenization/estimate"
	"github.com/tyk-swe/olp/internal/domain/protocols"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/gateway/events"
	"github.com/tyk-swe/olp/internal/gateway/guardeval"
	"github.com/tyk-swe/olp/internal/gateway/quota"
	"github.com/tyk-swe/olp/internal/gateway/refs"
	"github.com/tyk-swe/olp/internal/gateway/respcache"
	"github.com/tyk-swe/olp/internal/guardrails"
	"github.com/tyk-swe/olp/internal/limits"
	"github.com/tyk-swe/olp/internal/providers/catalog"
	"github.com/tyk-swe/olp/internal/providers/invoke"
	"github.com/tyk-swe/olp/internal/routing"
)

type preparedProvider struct {
	invocation invoke.Invocation
	// admitted is what the attempt is admitted under: the larger of the
	// caller's request and the one this provider is sent.
	admitted           admittedEstimate
	parameters         routing.Names
	demand             *routing.TokenDemand
	plan               *interaction.Plan
	receipt            *oif.Receipt
	guardrailSegments  []guardrails.Segment
	guardrailDecisions []guardrail.Evidence
}

// admittedEstimate is the estimate one attempt is admitted under. Reserve is the
// tokens held for it, the input and the largest reply the request allows. Input
// is the input alone, which is what an attempt records beside the usage its
// upstream reports, so that reports compare like with like; the reply bound is
// no estimate of anything the upstream will say. Reply is that bound by itself,
// which is what the cost budget prices the output at, and is zero only for a
// request that has no reply to bound, such as an embedding or a native operation.
type admittedEstimate struct {
	reserve    int64
	input      int64
	reply      int64
	provenance estimate.Provenance
	family     estimate.Family
}

// A summary belongs to one source or one bound destination within an inference
// request. The same complete walk feeds routing and reservation, and each
// model family is counted once from it; the canonical parameter names still
// come from the effective request adapter, and only when a route policy asks
// for them, since reading them decodes the whole request.
type requestSummary struct {
	request    *wire.Request
	parameters routing.Names
	prompt     *estimate.Prompt
}

func (x *requestPreparation) summarize(request *wire.Request) requestSummary {
	prompt := estimate.Walk(request)
	if x.model.generation.resources != nil && x.model.generation.resources.CacheInput > 0 {
		prompt = prompt.WithRetainedInputTokens(x.model.generation.resources.CacheInput)
	}
	if x.counted != nil {
		prompt.Observe(x.counted)
	}
	return requestSummary{request: request, parameters: x.parametersFor(request), prompt: prompt}
}

func (x *requestPreparation) parametersFor(request *wire.Request) routing.Names {
	if !x.requiresParameters {
		return nil
	}
	return sync.OnceValue(func() []string { return protocols.ParameterNames(request) })
}

func (x *requestPreparation) summarizeSource() requestSummary {
	return x.summary(x.model.generation.parsed, func() requestSummary {
		return x.summarize(x.model.generation.parsed)
	})
}

// sourceDemand is what routing weighs a target's context window against: the
// caller's request as the model that would serve it counts it.
func (x *requestPreparation) sourceDemand(model string) *routing.TokenDemand {
	return demandOf(x.summarizeSource().prompt.Estimate(catalog.TokenCounter(model), nil))
}

func demandOf(e estimate.Estimate) *routing.TokenDemand {
	return &routing.TokenDemand{EstimatedInputTokens: e.ContextInput, MaxOutputTokens: e.Output, CostInputTokens: new(e.InputExposure())}
}

func (x *RoutePlan) Strict() bool {
	return x.Leg.Route != nil && x.Leg.Route.Fidelity.Strict()
}

func (x *requestPreparation) preparedProvider(provider *routing.Provider, targetID, model string) (preparedProvider, error) {
	return x.provider(provider, providerPreparationKey(provider, targetID, model), true, func() (preparedProvider, error) {
		return x.buildProvider(provider, targetID, model)
	})
}

func (x *requestPreparation) providerAdmission(provider *routing.Provider, targetID, model string) (preparedProvider, error) {
	return x.provider(provider, providerPreparationKey(provider, targetID, model), false, func() (preparedProvider, error) {
		return x.buildProvider(provider, targetID, model)
	})
}

func (x *requestPreparation) preparedGuardrailInput(format wire.Format, document oif.Document) (guardeval.Input, error) {
	if x.inspection.State.Engine == nil {
		return guardeval.Input{Document: document}, nil
	}
	if coverage := interaction.CheckGuardrailCoverage(format, document); coverage != nil && (!x.tools || !x.inspection.State.Engine.OnlyTypeSafe()) {
		result, err := x.inspection.State.Engine.Unavailable()
		x.inspection.State.Record(result.Decisions)
		return guardeval.Input{Document: document, Decisions: result.Decisions}, err
	}
	return x.model.evaluateGuardrailInput(x.inspection.State.Context, x.inspection, document, true)
}

func (x *requestPreparation) buildProvider(provider *routing.Provider, targetID, model string) (preparedProvider, error) {
	if x.route != nil && x.route.Fidelity.Strict() {
		return x.buildStrict(provider, targetID, model)
	}
	return x.buildTransformed(provider, model)
}

func (x *requestPreparation) buildStrict(provider *routing.Provider, targetID, model string) (preparedProvider, error) {
	request := x.model.generation.parsed
	if _, changed, err := protocols.StripReplay(request.OIF().Document(), request.Family); err != nil || changed {
		return preparedProvider{}, &oif.Incompatibility{Code: "state_carrier", Requirement: "native_history", Message: "Remove translated reasoning state before using a strict route."}
	}
	template, _ := x.snapshot.InteractionTemplate(x.route.Slug, targetID)
	if template == nil {
		return preparedProvider{}, &oif.Incompatibility{Code: "target_capability", Requirement: "compiled_interaction", Message: "The selected target has no compiled strict interaction contract."}
	}
	binding := interaction.Context{Headers: x.semantics.semanticHeaders, Query: x.semantics.semanticQuery, AllowProviderState: x.caller.authority.Policy.AllowProviderState, RequiredServing: x.bindings.serving, RetainedResponses: x.bindings.providerState, ResolvedResources: x.model.generation.resources.Resolved()}
	if binding.AllowProviderState && (request.Family == wire.Gemini || request.Family == wire.GeminiStream) {
		if files := refs.GeminiFileURIs(request.OIF().Document().Root()); len(files) > 0 {
			maps.Copy(files, binding.ResolvedResources)
			binding.ResolvedResources = files
			if binding.RequiredServing == nil {
				serving := provider.Connector().ServingIdentity(provider.ID, provider.RevisionID, model)
				binding.RequiredServing = &serving
			}
		}
	}
	if x.model.generation.continuation != nil {
		binding.ContinuationVersion = x.model.generation.continuation.Version
		binding.DurableContinuation = true
		binding.Continuation = x.model.generation.continuation.Prior()
	}
	plan, err := template.Bind(x.model.generation.parsed, binding)
	if err != nil {
		return preparedProvider{}, err
	}
	input, err := x.preparedGuardrailInput(plan.Wire(), plan.EffectiveRequest().OIF().Document())
	if err != nil {
		return preparedProvider{guardrailDecisions: input.Decisions}, err
	}
	effective := x.summarize(plan.EffectiveRequest())
	receipt := plan.Receipt()
	admitted, demand := x.preparedEstimate(model, effective)
	return preparedProvider{
		plan: plan, receipt: &receipt, invocation: invoke.Invocation{Prepared: plan.Prepared(), Wire: plan.Wire()},
		parameters: effective.parameters, guardrailSegments: input.Segments,
		guardrailDecisions: input.Decisions, admitted: admitted, demand: demand,
	}, err
}

func (x *requestPreparation) buildTransformed(provider *routing.Provider, model string) (preparedProvider, error) {
	invocation, err := x.prepareTransformed(provider, provider.Connector(), model)
	if err != nil {
		return preparedProvider{}, err
	}
	native, err := wire.NewRequest(invocation.Wire, x.model.generation.parsed.Route, x.model.generation.parsed.Stream, invocation.Prepared.Document())
	if err != nil {
		return preparedProvider{}, err
	}
	input, err := x.preparedGuardrailInput(invocation.Wire, native.OIF().Document())
	if err != nil {
		return preparedProvider{guardrailDecisions: input.Decisions}, err
	}
	if input.Document != native.OIF().Document() {
		native, err = wire.NewRequest(invocation.Wire, native.Route, native.Stream, input.Document)
		if err != nil {
			return preparedProvider{guardrailDecisions: input.Decisions}, err
		}
		changed, err := oif.PrepareDestination(invocation.Prepared.Request(), invocation.Prepared.Descriptor(), input.Document, oif.ExplicitTransform, "guardrail transformation")
		if err != nil {
			return preparedProvider{guardrailDecisions: input.Decisions}, err
		}
		invocation.Prepared = changed.WithProvenance(invocation.Prepared.Provenance()...)
	}
	effective := x.summarize(native)
	admitted, demand := x.preparedEstimate(model, effective)
	return preparedProvider{
		invocation: invocation, parameters: effective.parameters,
		guardrailSegments: input.Segments, guardrailDecisions: input.Decisions, admitted: admitted, demand: demand,
	}, nil
}

// preparedEstimate prices the request for a target that is sent a request of its
// own, because a profile, a strict contract or a guardrail rewrote it: the
// larger of the caller's request and that one, each counted for the family of
// the model it goes to. The reservation is the larger of the two; the input an
// attempt records is the larger input with the less trustworthy provenance of
// the two counts. When the provider's request reads the same as the caller's,
// which it usually does, the family is counted once for both.
func (x *requestPreparation) preparedEstimate(model string, effective requestSummary) (admittedEstimate, *routing.TokenDemand) {
	source := x.summarizeSource()
	effective.prompt.Follow(source.prompt)
	counter := catalog.TokenCounter(model)
	if x.inspection.State.Engine.HasAction(guardrail.Input, guardrail.Redact) || x.inspection.State.Engine.HasAction(guardrail.Input, guardrail.Mask) {
		to := effective.prompt.Estimate(counter, nil)
		return admittedEstimate{reserve: to.Tokens(), input: to.InputExposure(), reply: to.Reply(), provenance: to.Provenance, family: to.Family}, demandOf(to)
	}
	from, to := source.prompt.Estimate(counter, nil), effective.prompt.Estimate(counter, nil)
	// The qualified destination makes an omitted completion limit enforceable
	// (including the 16-token Chat mapping default). Do not retain the generic
	// unknown-output reservation once that effective bound is known.
	if source.request != nil && source.request.Family == wire.Completions && from.Output == nil && to.Output != nil {
		from.Output = to.Output
	}
	admitted := admittedEstimate{
		reserve:    max(from.Tokens(), to.Tokens()),
		input:      max(from.InputExposure(), to.InputExposure()),
		reply:      max(from.Reply(), to.Reply()),
		provenance: estimate.Weaker(from.Provenance, to.Provenance),
		family:     to.Family,
	}
	return admitted, demandOf(to)
}

const keptEncodings = 4

type generationRequest struct {
	document          oif.Document
	wire              wire.Format
	config            connectors.Config
	plan              *interaction.Plan
	guardrailSegments []guardrails.Segment
}

func (x *requestPreparation) prepareCandidate(provider *routing.Provider, targetID, model string) (*routing.CandidatePreparation, error) {
	if x.model.unary != nil {
		prepared, err := x.unaryAdmission(provider, targetID, model)
		return &routing.CandidatePreparation{Parameters: prepared.parameters}, err
	}
	prepared, err := x.preparedProvider(provider, targetID, model)
	return &routing.CandidatePreparation{Parameters: prepared.parameters, Demand: prepared.demand}, err
}

func (x *requestPreparation) generationRequest(provider *routing.Provider, targetID, model string) (generationRequest, error) {
	prepared, err := x.preparedProvider(provider, targetID, model)
	if err != nil {
		return generationRequest{}, err
	}
	config := provider.Connector()
	if prepared.plan != nil {
		config = prepared.plan.Config()
	}
	return generationRequest{
		document: prepared.invocation.Prepared.Document(), wire: prepared.invocation.Wire,
		config: config, plan: prepared.plan, guardrailSegments: prepared.guardrailSegments,
	}, nil
}

func (x *requestPreparation) attemptEstimate(provider *routing.Provider, targetID, model string) (admittedEstimate, error) {
	if x.model.unary != nil {
		admission, err := x.unaryAdmission(provider, targetID, model)
		if err != nil {
			return admittedEstimate{}, err
		}
		tokens := admission.estimate
		return admittedEstimate{reserve: tokens, input: tokens, provenance: estimate.ProvenanceHeuristic, family: estimate.FamilyOf(model)}, nil
	}
	prepared, err := x.providerAdmission(provider, targetID, model)
	if err != nil {
		return admittedEstimate{}, err
	}
	return prepared.admitted, nil
}

func (x *Run) attemptDemand(a routing.Attempt, provider *routing.Provider) quota.TokenDemand {
	admitted, err := x.preparation().attemptEstimate(provider, a.TargetID, a.UpstreamModel)
	if err != nil {
		return quota.CombinedDemand(limits.MaxCounter)
	}
	return quota.TokenDemand{Input: admitted.input, Output: admitted.reply, Total: max(admitted.reserve, 1)}
}

// attemptReservation is what the gate holds for one attempt.
func (x *requestPreparation) attemptReservation(a routing.Attempt, provider *routing.Provider) int64 {
	admitted, err := x.attemptEstimate(provider, a.TargetID, a.UpstreamModel)
	if err != nil {
		return limits.MaxCounter
	}
	return max(admitted.reserve, 1)
}

// recordEstimate puts on an attempt the estimate it was admitted under, which
// is the input alone: the reservation also holds the reply the caller allowed,
// and that is a bound, not a guess at what the upstream will say. The model
// family is recorded whether or not an estimate was. Requests the gateway reads
// no prompt of, such as a stored-response lifecycle call, a realtime session
// or a job poll, record none.
func (x *Run) recordEstimate(fact *events.AttemptFact, a routing.Attempt) {
	fact.ModelFamily = string(estimate.FamilyOf(a.UpstreamModel))
	if x.Input.sizedInput != nil {
		fact.EstimatedInputTokens, fact.EstimateProvenance = *x.Input.sizedInput, string(estimate.ProvenanceHeuristic)
		return
	}
	if x.model.generation.parsed == nil && x.model.unary == nil {
		return
	}
	if x.model.unary == nil {
		preparation := x.preparation()
		admitted := preparation.targets[attemptPreparationKey(a)].provider.admitted
		if admitted.provenance != "" {
			fact.EstimatedInputTokens, fact.EstimateProvenance = admitted.input, string(admitted.provenance)
			return
		}
		if preparation.sourceSummary == nil {
			return
		}
	}
	provider, _ := x.attemptProvider(a)
	if admitted, err := x.preparation().attemptEstimate(&provider, a.TargetID, a.UpstreamModel); err == nil {
		fact.EstimatedInputTokens, fact.EstimateProvenance = admitted.input, string(admitted.provenance)
	}
}

func (x *requestPreparation) prepareTransformed(provider *routing.Provider, cfg connectors.Config, model string) (invoke.Invocation, error) {
	invocation, err := invoke.Prepare(x.model.generation.parsed, cfg, model, x.route != nil && x.route.ProviderFetchedDocuments)
	if err == nil {
		err = x.model.generation.resources.CheckDestination(provider, model, invocation.Wire, invocation.Prepared.Document(), x.caller.authority.Policy.AllowProviderState)
	}
	if err == nil && x.route != nil && x.route.PromptCache != nil {
		invocation, err = invoke.ApplyPromptCache(invocation, cfg, x.route.PromptCache, respcache.PromptKey(x.route, x.project, x.caller.keyID, x.caller.attribution))
	}
	if err != nil || invocation.Wire != wire.Responses || x.caller.authority.Policy.AllowProviderState && x.model.generation.parsed.Family == wire.Responses {
		return invocation, err
	}
	native, err := wire.NewRequest(invocation.Wire, x.model.generation.parsed.Route, x.model.generation.parsed.Stream, invocation.Prepared.Document())
	if err != nil {
		return invoke.Invocation{}, err
	}
	native, err = native.WithField("store", json.RawMessage(`false`))
	if err != nil {
		return invoke.Invocation{}, err
	}
	prepared, err := oif.PrepareDestination(invocation.Prepared.Request(), invocation.Prepared.Descriptor(), native.OIF().Document(), oif.ExplicitTransform, "stateless Responses invocation")
	if err != nil {
		return invoke.Invocation{}, err
	}
	invocation.Prepared = prepared.WithProvenance(invocation.Prepared.Provenance()...)
	return invocation, nil
}
