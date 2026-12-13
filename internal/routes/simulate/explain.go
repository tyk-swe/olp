package simulate

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"sync"
	"time"

	"github.com/tyk-swe/olp/internal/connectors/contracts/interaction"
	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/operations/tokenization/estimate"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	keyauthority "github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/limits"
	"github.com/tyk-swe/olp/internal/mcp"
	"github.com/tyk-swe/olp/internal/media"
	"github.com/tyk-swe/olp/internal/release"
	"github.com/tyk-swe/olp/internal/routing"
	"github.com/tyk-swe/olp/internal/usage"
	"github.com/tyk-swe/olp/internal/usage/rates"
	"github.com/tyk-swe/olp/internal/usage/signals"
)

// fallbackStandby marks a fallback that only a failed attempt could start, so
// simulation, which dispatches nothing, can name it but not take it.
const fallbackStandby = "standby"

type simulationState struct {
	ctx             context.Context
	inputs          *signals.Inputs
	now             time.Time
	authority       keyauthority.Authority
	loadEligibility func(routing.Route) (func(string) routing.Eligibility, error)
	supply          routing.SupplyReader
	unhealthy       func(providerID string) bool
}

type simulation struct {
	*simulationState
	snapshot            *routing.Snapshot
	input               simulationInput
	named               routing.Route
	key                 keyauthority.Authority
	demand              *routing.TokenDemand
	semantic            interaction.Context
	region              string
	workflow            bool
	tools               mcp.WorkflowResolver
	serving             *release.Release
	strict, transformed func() (*sample, error)
}

type sample struct {
	parsed            *wire.Request
	inspectionRequest *wire.Request
	unary             *oif.Request
	mediaRequest      *media.Request
	sourceDemand      *simulatedDemand
}

// simulatedLeg is one route the request plans on.
type simulatedLeg struct {
	Route            string                      `json:"route"`
	Via              *string                     `json:"via"`
	Selectors        []routing.SelectorOutcome   `json:"selectors"`
	Affinity         *simulatedAffinity          `json:"affinity"`
	Decisions        []inspectedDecision         `json:"decisions"`
	GatewayExecution *routing.WorkflowCapability `json:"gateway_execution,omitempty"`
}

// simulatedAffinity says whether the request carried the session key the route
// keeps sessions by; when it does, that key seeds the target and slot ranking
// in place of the simulation seed.
type simulatedAffinity struct {
	Source  string  `json:"source"`
	Label   *string `json:"label"`
	Session bool    `json:"session"`
}

// explanation is a simulated request across routes: every leg it plans on, the
// named route first, and every fallback the gateway would consider.
type explanation struct {
	Legs      []simulatedLeg         `json:"legs"`
	Fallbacks []routing.FallbackStep `json:"fallbacks"`
}

func (e explanation) decisions() []inspectedDecision {
	if len(e.Legs) == 1 {
		return e.Legs[0].Decisions
	}
	decisions := []inspectedDecision{}
	for _, leg := range e.Legs {
		decisions = append(decisions, leg.Decisions...)
	}
	return decisions
}

func (s *Server) newSimulation(state *simulationState, snapshot *routing.Snapshot, named routing.Route, input simulationInput) (*simulation, error) {
	demand, err := tokenDemand(input.EstimatedInputTokens, input.MaxOutputTokens)
	if err != nil {
		return nil, err
	}
	key, err := resolveSimulationAttribution(input, state.authority)
	if err != nil {
		return nil, err
	}
	semantic, err := inspectionContext(input.SemanticHeaders, input.QuerySettings, key.Policy.AllowProviderState)
	if err != nil {
		return nil, err
	}
	if input.Operation == "generation" {
		if err := inspectionClientContract(input.ClientContract, &semantic, s.config.DurableContinuation); err != nil {
			return nil, err
		}
	}
	workflow := input.Operation == "generation" && named.ToolExecution == "gateway"
	decode := func(strict bool) (*sample, error) {
		parsed, unary, mediaRequest, err := s.inspectorAnyRequest(input.Request, input.Operation, input.Surface, input.Mode, input.Dialect, named.Slug, strict)
		if err != nil {
			return nil, err
		}
		inspectionRequest, err := workflowInspectionRequest(parsed, workflow)
		if err != nil {
			return nil, problem.Invalid("request", "The workflow controls could not be processed.")
		}
		return &sample{
			parsed: parsed, inspectionRequest: inspectionRequest, unary: unary, mediaRequest: mediaRequest,
			sourceDemand: newSimulatedDemand(parsed, input, demand),
		}, nil
	}
	var serving *release.Release
	if workflow && key.ID != "" && s.config.Release != nil {
		serving = s.config.Release()
	}
	return &simulation{
		simulationState: state, snapshot: snapshot, named: named, input: input, demand: demand, key: key,
		semantic: semantic, region: s.config.Region, workflow: workflow, tools: s.config.Workflows, serving: serving,
		strict:      sync.OnceValues(func() (*sample, error) { return decode(true) }),
		transformed: sync.OnceValues(func() (*sample, error) { return decode(false) }),
	}, nil
}

func (m *simulation) source(route routing.Route) (*sample, error) {
	if route.Fidelity.Strict() {
		return m.strict()
	}
	return m.transformed()
}

// evaluate answers a selector's classifier from the labels the caller supplied.
// Plugin predicates are not simulated.
func (m *simulation) evaluate(selector routing.Selector) routing.PredicateResult {
	classifier := selector.When.Classifier
	if classifier == nil || selector.When.Plugin != nil {
		return routing.PredicateResult{Failure: "plugin_not_simulated"}
	}
	label, ok := m.input.ClassifierLabels[selector.ID]
	if !ok {
		return routing.PredicateResult{Failure: "classifier_not_simulated"}
	}
	return routing.PredicateResult{Matched: classifier.Accepts(label, nil), Label: label}
}

func (s *Server) explain(state *simulationState, snapshot *routing.Snapshot, named routing.Route, input simulationInput) (explanation, error) {
	m, err := s.newSimulation(state, snapshot, named, input)
	if err != nil {
		return explanation{}, err
	}
	first, err := m.leg(named, "", 0)
	if err != nil {
		return explanation{}, err
	}
	w := walk{
		m: m, allowance: first.plan.Budget, traversal: routing.NewRouteWalk(&named),
		out: explanation{Legs: []simulatedLeg{first.leg}, Fallbacks: []routing.FallbackStep{}},
	}
	outcome, err := w.settle(first)
	if err != nil {
		return explanation{}, err
	}
	for outcome != routing.FallbackPlanned {
		next, step, ok := w.traversal.Next()
		if !ok {
			return w.out, nil
		}
		w.traversal = next
		outcome, err = w.adopt(step.Route, usage.ViaFallback)
		if err != nil {
			return explanation{}, err
		}
		step.Outcome = outcome
		w.out.Fallbacks = append(w.out.Fallbacks, step)
	}
	for _, pending := range w.traversal.Pending() {
		step := pending
		_, reason := w.destination(step.Route)
		step.Outcome = cmp.Or(reason, fallbackStandby)
		w.out.Fallbacks = append(w.out.Fallbacks, step)
	}
	return w.out, nil
}

type walk struct {
	m         *simulation
	allowance int
	traversal routing.RouteWalk
	out       explanation
}

func (w *walk) settle(result legResult) (string, error) {
	if !result.permitted {
		return routing.NoEligibleTargets, nil
	}
	if result.plan.Delegate != "" {
		outcome, err := w.adopt(result.plan.Delegate, usage.ViaSelector)
		if err != nil || outcome == routing.FallbackPlanned {
			return outcome, err
		}
		return routing.NoEligibleTargets, nil
	}
	if len(result.plan.Attempts) > 0 {
		return routing.FallbackPlanned, nil
	}
	if conditions := result.plan.Conditions(); len(conditions) != 0 {
		w.traversal = w.traversal.Failed(conditions)
	}
	return routing.NoEligibleTargets, nil
}

func (w *walk) destination(slug string) (routing.Route, string) {
	if w.traversal.Visited(slug) {
		return routing.Route{}, routing.FallbackRepeated
	}
	route, ok := w.m.snapshot.Routes[slug]
	if !ok {
		return routing.Route{}, routing.FallbackUnavailable
	}
	if !w.m.permitted(route) {
		return routing.Route{}, routing.FallbackForbidden
	}
	return route, ""
}

func (w *walk) adopt(slug string, via usage.LegVia) (string, error) {
	route, reason := w.destination(slug)
	if reason != "" {
		return reason, nil
	}
	w.traversal = w.traversal.Move(&route, via == usage.ViaSelector)
	result, err := w.m.leg(route, via, w.allowance)
	if err != nil {
		if refusal, ok := errors.AsType[*routing.SelectionError](err); ok {
			return refusal.Code, nil
		}
		if _, ok := errors.AsType[*routing.ValidationError](err); ok {
			return routing.NoEligibleTargets, nil
		}
		if invalid, ok := errors.AsType[*problem.Problem](err); ok && invalid.Status == 422 {
			return routing.NoEligibleTargets, nil
		}
		return "", err
	}
	w.out.Legs = append(w.out.Legs, result.leg)
	return w.settle(result)
}

func workflowInspectionRequest(request *wire.Request, workflow bool) (*wire.Request, error) {
	if !workflow || request == nil {
		return request, nil
	}
	toolsets := oif.Change{Pointer: oif.Pointer("", "olp_toolsets"), Remove: true, Reason: "gateway toolset selection"}
	limits := oif.Change{Pointer: oif.Pointer("", "olp_run_limits"), Remove: true, Reason: "gateway workflow bounds"}
	switch {
	case len(request.Field("olp_toolsets")) > 0 && len(request.Field("olp_run_limits")) > 0:
		return request.WithResourceBindings(toolsets, limits)
	case len(request.Field("olp_toolsets")) > 0:
		return request.WithResourceBindings(toolsets)
	case len(request.Field("olp_run_limits")) > 0:
		return request.WithResourceBindings(limits)
	default:
		return request, nil
	}
}

func workflowInspectionAccept(workflow bool, prior routing.PrepareCandidate, requests map[string]*wire.Request, m *simulation, capability *routing.WorkflowCapability) routing.PrepareCandidate {
	if !workflow {
		return prior
	}
	return func(provider routing.Provider, target routing.Target) (*routing.CandidatePreparation, error) {
		defer delete(requests, target.ID)
		if !provider.SupportsToolCalls(target.ProviderModel, m.input.Surface, m.input.Mode) {
			return nil, &inspectionDiagnostic{"tool_execution_unsupported", "/tools", "certified_tool_calls", "The target is not certified for gateway tool execution."}
		}
		var prepared *routing.CandidatePreparation
		if prior != nil {
			result, err := prior(provider, target)
			if err != nil {
				return nil, err
			}
			prepared = result
		}
		if err := workflowModelInspectionCost(m, provider, target, requests[target.ID], capability); err != nil {
			return nil, err
		}
		return prepared, nil
	}
}

func (m *simulation) refusal(route routing.Route, request *wire.Request, keyReason string) string {
	if keyReason != "" || !m.workflow {
		return keyReason
	}
	if m.named.Fidelity.Strict() || route.Fidelity.Strict() {
		return "tool_execution_requires_transformed"
	}
	if m.key.ID == "" || m.tools == nil || m.serving == nil {
		return "tool_execution_unavailable"
	}
	if refusal := mcp.WorkflowRequestRefusal(request); refusal != "" {
		return refusal
	}
	if _, valid := workflowCallerBounds(request); !valid {
		return "invalid_run_limits"
	}
	var raw []byte
	if request != nil {
		raw = request.Field("olp_toolsets")
	}
	selected, err := mcp.SelectWorkflowToolsets(m.named.Toolsets, raw)
	if err != nil {
		return "toolset_not_permitted"
	}
	if _, err := m.tools.Resolve(m.ctx, m.key, m.serving, selected); err != nil {
		return "toolset_not_authorized"
	}
	return ""
}

func workflowCallerBounds(request *wire.Request) (*limits.WorkflowBounds, bool) {
	if request == nil || len(request.Field("olp_run_limits")) == 0 {
		return nil, true
	}
	bounds, valid := limits.ParseWorkflowBounds(request.Field("olp_run_limits"))
	return &bounds, valid
}

func (m *simulation) workflowInspectionCapability(route routing.Route, request *wire.Request) *routing.WorkflowCapability {
	if m.serving == nil {
		return nil
	}
	caller, valid := workflowCallerBounds(request)
	if !valid {
		return nil
	}
	return mcp.DescribeWorkflow(m.ctx, m.tools, m.key, m.serving, m.named, route, m.input.Surface, caller, m.tools != nil, m.now)
}

func workflowModelInspectionCost(m *simulation, provider routing.Provider, target routing.Target, request *wire.Request, capability *routing.WorkflowCapability) error {
	if capability == nil || capability.Limits.MaxRunCost == nil {
		return nil
	}
	limit, ok := rates.ParseCost(*capability.Limits.MaxRunCost)
	if !ok || request == nil {
		return workflowUnboundedInspection()
	}
	var metadata routing.ModelMetadata
	if err := json.Unmarshal(provider.Models[target.ProviderModel], &metadata); err != nil || metadata.ContextLength == nil || *metadata.ContextLength < 1 {
		return workflowUnboundedInspection()
	}
	output, _ := estimate.OutputBounds(request, nil)
	if output == nil || *output < 1 {
		return workflowUnboundedInspection()
	}
	now := m.now
	price := m.inputs.Price(string(provider.Kind), provider.ID, provider.VendorID, target.ProviderModel, "generation", now)
	discount := m.inputs.Discount(string(provider.Kind), provider.ID, provider.VendorID, now)
	bound, priced := price.WorkflowModelCostBound(*metadata.ContextLength, *output, discount)
	if !priced {
		return workflowUnboundedInspection()
	}
	if bound.Cmp(limit) > 0 {
		return &inspectionDiagnostic{"run_cost_limit", "/olp_run_limits/max_run_cost", "remaining_run_cost", "The model cost exceeds the run limit."}
	}
	return nil
}

func workflowUnboundedInspection() error {
	return &inspectionDiagnostic{"run_cost_unbounded", "/olp_run_limits/max_run_cost", "bounded_model_cost", "The model cost cannot be bounded."}
}
