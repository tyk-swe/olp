package kernel

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/gateway/health"
	"github.com/tyk-swe/olp/internal/gateway/quota"
	"github.com/tyk-swe/olp/internal/gateway/workflow"
	"github.com/tyk-swe/olp/internal/guardrails"
	"github.com/tyk-swe/olp/internal/routing"
	"github.com/tyk-swe/olp/internal/usage"
)

type RoutePlan struct {
	Leg                RouteLeg
	Budget             attemptBudget
	preferences        *routing.Preferences
	primary            *routing.Route
	planLeg            func(context.Context, *Run) *fault.Error
	deadline           time.Time
	authorize          func(*routing.Route) *fault.Error
	historicalSnapshot *routing.View
}

type RouteLeg struct {
	grantGeneration int64
	prepared        *requestPreparation
	affinity        []byte
	Route           *routing.Route
	modelSuffix     string
	attempts        []routing.Attempt
	budget          int
	decisions       []routing.Decision
	policy          routing.EffectivePolicy
	leg             *usage.RouteLeg
	selector        string
	baseline        *usage.Baseline
	planConditions  []string
	costExcluded    bool
	shadows         []routing.Attempt
	lazyPrepare     routing.PrepareCandidate
}

// BindRoute records the resolved route and any captured wildcard model suffix
// on the current leg so downstream target selection binds wildcard targets.
func (l *RouteLeg) BindRoute(route *routing.Route, suffix string) {
	l.Route = route
	l.modelSuffix = suffix
}

type attemptBudget struct {
	requiredGuards *guardrails.Engine
	fixed          bool
	spent          int
	allowance      int
	seed           []byte
	walk           routing.RouteWalk
	fallbacks      []routing.FallbackStep
	classified     map[string]classification
	mirrors        bool
}

type Planner struct {
	Admission *quota.Admission
	Config    Config
	Now       func() time.Time
	Runtime   Runtime
	health    *health.Coordinator
	flow      *workflow.Engine
	inference *Inference
}

// selectionOptions supplies the shared routing authority and measurements.
// Each operation adds its own source demand and semantic preparation.
func (s *Planner) selectionOptions(ctx context.Context, x *Run) routing.Options {
	inputs := s.Runtime.RoutingInputs()
	x.Pricing.routingInputs = inputs
	options := routing.Options{
		Region: s.Config.Region,
		KeyID:  x.Caller.keyID, Preferences: x.Plan.legPreferences(),
		Inputs: inputs, Now: s.Now(),
		CheckSlots: true, CredentialEligibility: s.Runtime.Eligibility,
		Context:          ctx,
		CallerCostExempt: x.CallerCostExempt(),
		ModelSuffix:      x.Plan.Leg.modelSuffix,
	}
	x.Pricing.commitmentsAt = options.Now
	if s.Admission.Ready() {
		options.Supply = s.Admission
	}
	options.Unhealthy = s.health.Unhealthy()
	options.Mirror = x.mirrorSeed()
	options.StartedAt = x.Identity.startedAt
	options.Pricing = x.pricingInput()
	if named := x.Plan.named(); named != nil && (x.model.unary != nil || x.model.generation.parsed != nil) {
		caller := x.Caller.authority.WithRequestContext(x.Caller.attribution, x.Caller.authority.EndUserDigest)
		applicable := caller.LimitsFor(named.Slug)
		options.WorkLimits = routing.WorkLimits{Tokens: applicable.TokenBudgeted(), Costs: applicable.CostBudgeted(), NamedBudget: named.Budget}
		if len(caller.Policy.ModelLimits) != 0 {
			options.ModelWorkLimits = func(model string) routing.WorkLimits {
				resolved := caller.LimitsForModel(named.Slug, model)
				return routing.WorkLimits{Tokens: resolved.TokenBudgeted(), Costs: resolved.CostBudgeted(), NamedBudget: named.Budget}
			}
		}
	}
	// Only a route with selectors pays to describe the request to them.
	if x.Plan.Leg.Route != nil && len(x.Plan.Leg.Route.Selectors) > 0 {
		options.Features = x.features()
		options.Evaluate = s.inference.evaluator(ctx, x, options.Features)
		if x.Plan.authorize != nil || x.Plan.Budget.fixed {
			options.Permitted = func(route routing.Route) bool {
				return !x.Plan.Budget.fixed && (x.Plan.authorize == nil || x.Plan.authorize(&route) == nil)
			}
		}
	}
	return options
}

// features describe the caller's request to route selectors:
// its estimated size, whether it streams, the tools, modalities,
// structured output and reasoning effort it asks for, and the caller's
// policy-resolved attribution labels.
func (x *Run) features() *routing.Features {
	if x.model.generation.parsed == nil {
		return routing.DescribeRequest(x.OperationName(), x.Input.Mode(), nil, x.model.unary.selectorDemand(), x.Caller.attribution)
	}
	return routing.DescribeRequest(x.OperationName(), x.Input.Mode(), x.model.generation.parsed, x.preparation().sourceDemand(""), x.Caller.attribution)
}

type planningKind uint8

const (
	inferencePlanning planningKind = iota
	unaryPlanning
	surfacePlanning
)

type SurfacePlanRequest struct {
	Operation  string
	Surface    string
	Mode       string
	Parameters []string
	Eligible   func(routing.Provider, routing.Target) error
	Prepare    func(routing.Provider, routing.Target) (*routing.CandidatePreparation, error)
}

func (s *Planner) SelectSurfacePlan(ctx context.Context, x *Run, req SurfacePlanRequest) *fault.Error {
	session := planningSession{kind: surfacePlanning, operation: req.Operation, surface: req.Surface, mode: req.Mode}
	options := s.selectionOptions(ctx, x)
	options.Parameters = routing.Listed(req.Parameters)
	if req.Eligible != nil || req.Prepare != nil {
		options.Prepare = func(p routing.Provider, t routing.Target) (*routing.CandidatePreparation, error) {
			if req.Eligible != nil {
				if err := req.Eligible(p, t); err != nil {
					return nil, err
				}
			}
			if req.Prepare == nil {
				return &routing.CandidatePreparation{Parameters: options.Parameters}, nil
			}
			prep, err := req.Prepare(p, t)
			if err != nil {
				session.preparationErr = err
				return nil, err
			}
			return prep, nil
		}
	}
	return s.selectLeg(ctx, x, &session, options)
}

type planningSession struct {
	kind           planningKind
	operation      string
	surface        string
	mode           string
	preparationErr error
	unbounded      bool
}

func (s *Planner) selectLeg(ctx context.Context, call *Run, session *planningSession, options routing.Options) *fault.Error {
	route := call.Plan.Leg.Route
	plan, err := routing.Select(call.Snapshot(), route.Slug, session.operation, session.surface, session.mode, call.Plan.Leg.affinity, options)
	if err != nil {
		selection, known := errors.AsType[*routing.SelectionError](err)
		if session.kind != unaryPlanning && known && selection.Code != routing.NoEligibleTargets && selection.Code != "attempt_budget_increase_forbidden" {
			return selectionError(err, route.Slug)
		}
		return fault.Request(err)
	}
	if plan.Delegate != "" {
		return s.delegate(ctx, call, plan)
	}
	call.adoptPlan(plan)
	if len(plan.Attempts) == 0 {
		return session.refusal(&call.Plan, plan)
	}
	if session.kind == inferencePlanning && call.Bindings.pin != nil {
		call.Plan.Leg.budget = call.Plan.Budget.spent + 1
		call.Plan.Budget.allowance = call.Plan.Leg.budget
	}
	return nil
}

func (p *planningSession) refusal(route *RoutePlan, plan routing.Plan) *fault.Error {
	if p.unbounded {
		for _, decision := range plan.Decisions {
			if !decision.Shadow && decision.Incompatibility != nil && decision.Incompatibility.Code == routing.UnboundedWorkBudget {
				return quota.UnboundedWorkBudget()
			}
		}
	}
	if p.preparationErr != nil {
		problem := fault.Request(p.preparationErr)
		if p.unbounded && problem.Code == "target_capability" {
			problem.Status = http.StatusUnprocessableEntity
		}
		return problem
	}
	if p.kind == inferencePlanning && route.Strict() {
		for _, decision := range plan.Decisions {
			if decision.Reason != nil && (*decision.Reason == "max_output_tokens_exceeded" || *decision.Reason == "context_length_exceeded") {
				return fault.InvalidRequest(*decision.Reason, "The effective invocation exceeds a declared model limit; its controls were not reduced.", nil)
			}
		}
	}
	if failure := p.unsupportedRequest(plan.Decisions); failure != nil {
		return failure
	}
	return route.noEligibleTargets(plan, route.Leg.Route.Slug)
}

func uncertifiedCapability() error {
	return &oif.Incompatibility{Code: "capability_not_certified", Field: "model", Requirement: "connector_capability", Message: "Choose a model certified for this request mode."}
}

func (p *planningSession) unsupportedRequest(decisions []routing.Decision) *fault.Error {
	var detail *routing.Incompatibility
	uncertified := false
	for _, decision := range decisions {
		if decision.Shadow || decision.Reason == nil {
			continue
		}
		switch *decision.Reason {
		case "selector_excluded", "outside_preferred_order", "provider_not_allowed", "provider_ignored", "region_not_allowed", "quantization_not_allowed", "data_collection_not_allowed", "zero_data_retention_required":
			continue
		case "capability_not_certified":
			uncertified = true
		case "parameter_not_supported", "parameters_unknown":
			detail = decision.Incompatibility
		case "max_output_tokens_exceeded", "context_length_exceeded":
			detail = &routing.Incompatibility{Code: *decision.Reason, Field: "model", Message: "Shorten the prompt, reduce the output limit or choose a model with a larger token limit."}
		default:
			return nil
		}
	}
	if detail != nil {
		return fault.InvalidRequest(detail.Code, detail.Message, &detail.Field)
	}
	if !uncertified {
		return nil
	}
	field := "model"
	if p.mode == "streaming" {
		field = "stream"
	}
	return fault.InvalidRequest("capability_not_certified", "Choose a model certified for "+p.surface+" "+p.operation+" in "+p.mode+" mode.", &field)
}

func (route *RoutePlan) noEligibleTargets(plan routing.Plan, slug string) *fault.Error {
	route.noteCostExceeded(plan)
	if route.Leg.costExcluded {
		return costLimitExceeded()
	}
	for _, decision := range plan.Decisions {
		if !decision.Shadow && decision.Reason != nil && *decision.Reason == "route_budget_exhausted" {
			return (&AttemptFailure{class: classBudget, quota: quota.Route, retryAfter: decision.RetryAfter}).Fault()
		}
	}
	return selectionError(&routing.SelectionError{Code: routing.NoEligibleTargets}, slug)
}

// noteCostExceeded remembers that a leg this request planned excluded a
// non-shadow target for its maximum cost; when nothing serves, the refusal is
// 400 cost_limit_exceeded rather than route-unavailable.
func (x *RoutePlan) noteCostExceeded(plan routing.Plan) {
	for index := range plan.Decisions {
		if plan.Decisions[index].Reason != nil && *plan.Decisions[index].Reason == "cost_limit_exceeded" && !plan.Decisions[index].Shadow {
			x.Leg.costExcluded = true
			return
		}
	}
}

// costLimitExceeded is the refusal a request ends on when a leg it planned
// excluded a non-shadow target for its maximum cost.
func costLimitExceeded() *fault.Error {
	return fault.InvalidRequest("cost_limit_exceeded", "Every candidate exceeds the request's maximum cost.", new("max_cost"))
}

func selectionError(err error, model string) *fault.Error {
	if se, ok := errors.AsType[*routing.SelectionError](err); ok {
		switch se.Code {
		case routing.RouteNotFound:
			return fault.ModelNotFound(model)
		case routing.OperationNotSupported:
			return fault.InvalidRequest("invalid_request", "The model `"+model+"` does not allow this operation.", nil)
		}
	}
	return fault.ServerError(http.StatusServiceUnavailable, "upstream_unavailable", "No provider is currently eligible to serve `"+model+"`.")
}

func (s *Planner) CheckRouteFidelity(ctx context.Context, route *routing.Route) *fault.Error {
	if route.Fidelity.Strict() {
		if err := s.Runtime.CheckRouteFidelity(ctx, *route); err != nil {
			return fault.ServerError(http.StatusServiceUnavailable, "route_fidelity_unavailable", "The current strict route contract could not be confirmed. Retry after the gateway refreshes its configuration.")
		}
	}
	return nil
}
