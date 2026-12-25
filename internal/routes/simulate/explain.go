package simulate

import (
	"cmp"
	"context"
	"errors"
	"sync"
	"time"

	"github.com/tyk-swe/olp/internal/connectors/contracts/interaction"
	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	keyauthority "github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/mcp"
	"github.com/tyk-swe/olp/internal/media"
	"github.com/tyk-swe/olp/internal/release"
	"github.com/tyk-swe/olp/internal/routing"
	"github.com/tyk-swe/olp/internal/usage/signals"
)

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
	preview previewState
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
	parsed         *wire.Request
	controls       *mcp.WorkflowControls
	controlFailure *mcp.WorkflowError
	unary          *oif.Request
	mediaRequest   *media.Request
	sourceDemand   *simulatedDemand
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
		parsed, unary, mediaRequest, err := s.inspectorAnyRequest(input.Request, input.Operation, input.Surface, input.Mode, input.Dialect, cmp.Or(input.requestedSlug, named.Slug), strict)
		if err != nil {
			return nil, err
		}
		var controls *mcp.WorkflowControls
		var failure *mcp.WorkflowError
		if workflow {
			controls, parsed, failure = mcp.PrepareWorkflow(&named, key.Policy.RunLimits, parsed)
			if failure != nil && failure.Code == "invalid_request" {
				return nil, problem.Invalid("request", failure.Message)
			}
		}
		return &sample{
			parsed: parsed, controls: controls, controlFailure: failure, unary: unary, mediaRequest: mediaRequest,
			sourceDemand: newSimulatedDemand(parsed, input, demand),
		}, nil
	}
	var serving *release.Release
	preview := previewState{Source: "published", Published: snapshot.Generation.Ordinal}
	if s.config.Release != nil {
		if local := s.config.Release(); local != nil && local.ID != "" {
			preview.Installed = &local.Sequence
			// A stale local workflow resolver cannot attest the published toolset.
			if workflow && key.ID != "" && local.ID == snapshot.Generation.ID && local.Sequence == snapshot.Generation.Ordinal {
				serving = local
			}
		}
	}
	return &simulation{
		preview: preview, simulationState: state, snapshot: snapshot, named: named, input: input, demand: demand, key: key,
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

func (s *Server) explain(state *simulationState, snapshot *routing.Snapshot, named routing.Route, input simulationInput) ([]inspectedDecision, error) {
	m, err := s.newSimulation(state, snapshot, named, input)
	if err != nil {
		return nil, err
	}
	first, err := m.leg(named, 0)
	if err != nil {
		return nil, err
	}
	w := walk{
		m: m, allowance: first.plan.Budget, traversal: routing.NewRouteWalk(&named),
		decisions: first.decisions,
	}
	planned, err := w.settle(first)
	if err != nil {
		return nil, err
	}
	for !planned {
		next, step, ok := w.traversal.Next()
		if !ok {
			break
		}
		w.traversal = next
		planned, err = w.adopt(step.Route, false)
		if err != nil {
			return nil, err
		}
	}
	for i := range w.decisions {
		w.decisions[i].Preview = &m.preview
	}
	return w.decisions, nil
}

type walk struct {
	m         *simulation
	allowance int
	traversal routing.RouteWalk
	decisions []inspectedDecision
}

func (w *walk) settle(result legResult) (bool, error) {
	if !result.permitted {
		return false, nil
	}
	if result.plan.Delegate != "" {
		return w.adopt(result.plan.Delegate, true)
	}
	if len(result.plan.Attempts) > 0 {
		return true, nil
	}
	if conditions := result.plan.Conditions(); len(conditions) != 0 {
		w.traversal = w.traversal.Failed(conditions)
	}
	return false, nil
}

func (w *walk) adopt(slug string, delegated bool) (bool, error) {
	route, ok := w.m.snapshot.Routes[slug]
	if !ok || w.traversal.Visited(slug) || !w.m.permitted(route) {
		return false, nil
	}
	w.traversal = w.traversal.Move(&route, delegated)
	result, err := w.m.leg(route, w.allowance)
	if err != nil {
		if _, ok := errors.AsType[*routing.SelectionError](err); ok {
			return false, nil
		}
		if _, ok := errors.AsType[*routing.ValidationError](err); ok {
			return false, nil
		}
		if invalid, ok := errors.AsType[*problem.Problem](err); ok && invalid.Status == 422 {
			return false, nil
		}
		return false, err
	}
	w.decisions = append(w.decisions, result.decisions...)
	return w.settle(result)
}

func (m *simulation) refusal(route routing.Route, source *sample, keyReason string) string {
	if keyReason != "" || !m.workflow {
		return keyReason
	}
	if m.named.Fidelity.Strict() || route.Fidelity.Strict() {
		return "tool_execution_requires_transformed"
	}
	if m.key.ID == "" || m.tools == nil || m.serving == nil {
		return "tool_execution_unavailable"
	}
	if failure := source.controlFailure; failure != nil {
		if failure.Code == "invalid_toolsets" {
			return "toolset_not_permitted"
		}
		return failure.Code
	}
	if _, err := m.tools.Resolve(m.ctx, m.key, m.serving, source.controls.Toolsets); err != nil {
		return "toolset_not_authorized"
	}
	return ""
}

func (m *simulation) workflowInspectionCapability(route routing.Route, controls *mcp.WorkflowControls) *routing.WorkflowCapability {
	if m.serving == nil || controls == nil {
		return nil
	}
	return mcp.DescribeWorkflow(m.ctx, mcp.WorkflowDiscoveryInput{
		Resolver:  m.tools,
		Authority: m.key,
		Release:   m.serving,
		Route:     m.named,
		Serving:   route,
		Surface:   m.input.Surface,
		Bounds:    controls.Bounds,
		Available: m.tools != nil,
		Now:       m.now,
	})
}

func (p legPlan) workflowModelInspectionCost(provider routing.Provider, target routing.Target, prepared *routing.CandidatePreparation) error {
	if p.controls == nil || p.controls.Bounds.MaxRunCost == nil {
		return nil
	}
	budget := mcp.WorkflowBudget{Limit: *p.controls.Bounds.MaxRunCost}
	price := p.inputs.Price(string(provider.Kind), provider.ID, provider.VendorID, target.ProviderModel, "generation", p.now)
	discount := p.inputs.Discount(string(provider.Kind), provider.ID, provider.VendorID, p.now)
	demand := p.counted.fixed
	if prepared != nil {
		demand = prepared.Demand
	}
	failure := budget.CheckModel(provider, target.ProviderModel, price, discount, cmp.Or(demand, &routing.TokenDemand{}))
	if failure == nil {
		return nil
	}
	if failure.Code == "run_cost_limit" {
		return &inspectionDiagnostic{failure.Code, "/olp_run_limits/max_run_cost", "remaining_run_cost", "The model cost exceeds the run limit."}
	}
	return &inspectionDiagnostic{failure.Code, "/olp_run_limits/max_run_cost", "bounded_model_cost", "The model cost cannot be bounded."}
}
