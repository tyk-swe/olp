package kernel

import (
	"context"
	"errors"
	"net/http"

	"github.com/tyk-swe/olp/internal/connectors"
	"github.com/tyk-swe/olp/internal/domain/ids"
	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/gateway/workflow"
	"github.com/tyk-swe/olp/internal/mcp"
	"github.com/tyk-swe/olp/internal/routing"
)

func (s *Planner) prepareInference(ctx context.Context, call *Run, authorize func(*routing.Route) *fault.Error) *fault.Error {
	call.Input.mode = "unary"
	if call.model.generation.parsed.Stream {
		call.Input.mode = "streaming"
	}
	requestedRoute := call.model.generation.parsed.Route
	if ids.IsWildcardRouteSlug(requestedRoute) {
		return fault.ModelNotFound(requestedRoute)
	}
	route, suffix, ok := call.Snapshot().MatchRoute(requestedRoute)
	if !ok {
		return fault.ModelNotFound(requestedRoute)
	}
	call.Plan.Leg.Route = &route
	call.Plan.Leg.modelSuffix = suffix
	if e := authorize(&route); e != nil {
		return e
	}
	if route.ToolExecution != "gateway" && len(call.model.generation.approval) > 0 {
		return workflow.InvalidApproval()
	}
	if route.ToolExecution == "gateway" && call.Plan.Strict() {
		return fault.InvalidRequest("tool_execution_strict_route", "Gateway tool execution requires a transformed route.", nil)
	}
	if route.ToolExecution == "gateway" && call.model.generation.controls == nil {
		call.Plan.Budget.mirrors = false
		controls, parsed, e := mcp.PrepareWorkflow(&route, call.Caller.authority.Policy.RunLimits, call.model.generation.parsed)
		if e != nil {
			return fault.InvalidRequest(e.Code, e.Message, nil)
		}
		call.model.generation.parsed = parsed
		call.model.generation.controls = controls
	}
	if route.ToolExecution == "gateway" && !s.core.flow.Ready() {
		return fault.ServerError(http.StatusServiceUnavailable, "tool_execution_unavailable", "Gateway tool execution requires durable accounting and tool services.")
	}
	if call.Bindings.pin != nil {
		if e := s.core.inference.pinAttempts(ctx, call); e != nil {
			return e
		}
	}
	// A pinned resource, a continuation and provider state belong to the
	// route that holds them, so those requests never leave it.
	call.bindPrimaryRoute(s.planInference, authorize, call.Bindings.pin != nil || call.model.generation.continuation != nil || call.Bindings.providerState)
	return s.planNamed(ctx, call)
}

func (s *Planner) checkInferenceLeg(ctx context.Context, call *Run) *fault.Error {
	if call.Plan.named().ToolExecution == "gateway" && call.Plan.Leg.Route.Fidelity.Strict() {
		return fault.InvalidRequest("tool_execution_strict_route", "Gateway tool execution requires a transformed route.", nil)
	}
	if e := s.core.inference.bindGuardrails(ctx, call); e != nil {
		return e
	}
	if call.model.prompt != nil && call.Plan.Leg.Route.Fidelity.Strict() {
		param := "olp_prompt"
		return fault.InvalidRequest("invalid_prompt", "Published prompts require a transformed route.", &param)
	}
	if e := s.CheckRouteFidelity(ctx, call.Plan.Leg.Route); e != nil {
		return e
	}
	if !call.Plan.Strict() {
		return checkTransformedCallerHeaders(call)
	}
	if call.Caller.actor == "playground" {
		return fault.InvalidRequest("state_carrier", "This playground projection does not yet preserve the strict native interaction; use the admitted native API client.", new("client_contract"))
	}
	if call.Input.semantics.semanticQueryInvalid {
		return fault.InvalidRequest("invalid_request", "The query must be unambiguous URL-encoded parameters.", new("query"))
	}
	return call.dropIngressQuery()
}

func (s *Planner) planInference(ctx context.Context, call *Run) *fault.Error {
	if failure := s.checkInferenceLeg(ctx, call); failure != nil {
		return failure
	}
	session := planningSession{
		kind:      inferencePlanning,
		operation: call.Identity.family.Operation(),
		surface:   call.Identity.family.Surface(),
		mode:      call.Input.mode,
	}
	options := s.selectionOptions(ctx, call)
	options.Live = call.Caller.actor == "api_key" && call.lineage.origin == ""
	options.LazyPrepare = options.Live && !options.WorkLimits.Tokens && (!options.WorkLimits.Costs || options.CallerCostExempt)
	options.Parameters = call.preparation().parametersFor(call.model.generation.parsed)
	options.Demand = func(target routing.Target) *routing.TokenDemand {
		preparation := call.preparation()
		if preparation.usesPreparedInputOnly() {
			return nil
		}
		return preparation.sourceDemand(target.ProviderModel)
	}
	options.Prepare = func(provider routing.Provider, target routing.Target) (*routing.CandidatePreparation, error) {
		if call.Plan.named().ToolExecution == "gateway" && !provider.SupportsToolCalls(target.ProviderModel, session.surface, session.mode) {
			return nil, uncertifiedCapability()
		}
		if provider.Network != nil && provider.Network.CredentialID != "" && s.Runtime.Eligibility(provider.Network.CredentialID) != routing.Eligible {
			return nil, errors.New("provider network credential unavailable")
		}
		if !provider.Connector().Supports(session.operation, session.surface, session.mode) {
			return nil, uncertifiedCapability()
		}
		if call.Bindings.providerState && !stateQualified(&provider, target.ProviderModel, session.operation, session.mode) {
			session.preparationErr = errors.New("provider-state capability unavailable")
			return nil, session.preparationErr
		}
		prepared, err := call.preparation().prepareCandidate(&provider, target.ID, target.ProviderModel)
		if err != nil {
			if target.Shadow == nil {
				session.preparationErr = err
			}
			return nil, err
		}
		return prepared, nil
	}
	failure := s.selectLeg(ctx, call, &session, options)
	if failure == nil && options.LazyPrepare {
		call.Plan.Leg.lazyPrepare = options.Prepare
	}
	return failure
}

func checkTransformedCallerHeaders(call *Run) *fault.Error {
	if !connectors.HasTransformedCallerHeaders(call.model.generation.parsed.Family, call.Input.semantics.semanticHeaders) {
		return nil
	}
	snapshot := call.Snapshot()
	targets := make([]connectors.Config, 0, len(call.Plan.Leg.Route.Targets))
	for _, target := range call.Plan.Leg.Route.Targets {
		provider, _ := snapshot.LookupProvider(target.ProviderID)
		targets = append(targets, provider.Connector())
	}
	param, message := connectors.CheckTransformedCallerHeaders(call.model.generation.parsed.Family, call.Input.semantics.semanticHeaders, targets)
	if param != "" {
		return fault.InvalidRequest("invalid_request", message, &param)
	}
	return nil
}
