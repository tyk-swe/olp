package kernel

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/gateway/health"
	"github.com/tyk-swe/olp/internal/gateway/quota"
	"github.com/tyk-swe/olp/internal/gateway/workflow"
	"github.com/tyk-swe/olp/internal/routing"
	"github.com/tyk-swe/olp/internal/usage"
	"github.com/tyk-swe/olp/internal/usage/rates"
)

type RoutePlan struct {
	Leg                RouteLeg
	Budget             attemptBudget
	preferences        *routing.Preferences
	primary            *routing.Route
	deadline           time.Time
	authorize          func(*routing.Route) *fault.Error
	historicalSnapshot *routing.View
}

type RouteLeg struct {
	grantGeneration int64
	prepared        *requestPreparation
	affinity        []byte
	Route           *routing.Route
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

type attemptBudget struct {
	planner       planner
	customPlanner func(context.Context, *Run) *fault.Error
	fixed         bool
	spent         int
	allowance     int
	seed          []byte
	walk          routing.RouteWalk
	fallbacks     []routing.FallbackStep
	classified    map[string]classification
	mirrors       bool
}

type Planner struct {
	Admission      *quota.Admission
	Config         Config
	Now            func() time.Time
	Runtime        Runtime
	flow           *workflow.Engine
	health         *health.Coordinator
	bindGuardrails func(context.Context, *Run) *fault.Error
	pinAttempts    func(context.Context, *Run) *fault.Error
	evaluator      func(context.Context, *Run, *routing.Features) func(routing.Selector) routing.PredicateResult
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
	}
	x.Pricing.commitmentsAt = options.Now
	if s.Admission.Ready() {
		options.Supply = s.Admission
	}
	options.Unhealthy = s.health.Unhealthy()
	options.Mirror = x.mirrorSeed()
	options.WorstCost = func(provider routing.Provider, target routing.Target, price *rates.RoutingPrice, discount *rates.RoutingDiscount) (routing.CostBound, bool) {
		return x.pricing(provider.ID).Target(provider, target, price, discount)
	}
	// Only a route with selectors pays to describe the request to them.
	if x.Plan.Leg.Route != nil && len(x.Plan.Leg.Route.Selectors) > 0 {
		options.Features = x.features()
		options.Evaluate = s.evaluator(ctx, x, options.Features)
		if x.Plan.authorize != nil || x.Plan.Budget.fixed {
			options.Permitted = func(route routing.Route) bool {
				return !x.Plan.Budget.fixed && (x.Plan.authorize == nil || x.Plan.authorize(&route) == nil)
			}
		}
	}
	return options
}

// features describe the caller's request to route selectors, from what
// admission already computed: its estimated size, whether it streams, and the
// tools, modalities, structured output and reasoning effort it asks for.
// Attribution labels never take part.
func (x *Run) features() *routing.Features {
	if x.model.generation.parsed == nil {
		return routing.DescribeRequest(x.OperationName(), x.Input.Mode(), nil, nil)
	}
	return routing.DescribeRequest(x.OperationName(), x.Input.Mode(), x.model.generation.parsed, x.preparation().sourceDemand(""))
}

type planningKind uint8

const (
	inferencePlanning planningKind = iota
	unaryPlanning
	surfacePlanning
	pinnedPlanning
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
	session := s.planning(x, surfacePlanning, x.Plan.Leg.Route, req.Operation, req.Surface, req.Mode)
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
				session.semantic = err
				return nil, err
			}
			return prep, nil
		}
	}
	_, _, failure := session.selectPlan(ctx, options)
	return failure
}

type planningSession struct {
	server    *Planner
	call      *Run
	route     *routing.Route
	kind      planningKind
	operation string
	surface   string
	mode      string
	semantic  error
	unbounded bool
}

func (s *Planner) planning(x *Run, kind planningKind, route *routing.Route, operation, surface, mode string) *planningSession {
	return &planningSession{server: s, call: x, kind: kind, route: route, operation: operation, surface: surface, mode: mode}
}

func (p *planningSession) selectPlan(ctx context.Context, options routing.Options) (routing.Plan, bool, *fault.Error) {
	x := p.call
	plan, err := routing.Select(x.Snapshot(), p.route.Slug, p.operation, p.surface, p.mode, x.Plan.Leg.affinity, options)
	if err != nil {
		if p.kind == inferencePlanning || p.kind == surfacePlanning {
			var selection *routing.SelectionError
			if errors.As(err, &selection) && selection.Code != routing.NoEligibleTargets && selection.Code != "attempt_budget_increase_forbidden" {
				return plan, false, selectionError(err, p.route.Slug)
			}
		}
		return plan, false, fault.Request(err)
	}
	if plan.Delegate != "" && p.kind != pinnedPlanning {
		return plan, true, p.server.delegate(ctx, x, plan)
	}
	if p.kind != pinnedPlanning {
		x.adoptPlan(plan)
	}
	if len(plan.Attempts) != 0 {
		if p.kind == inferencePlanning && x.Bindings.pin != nil {
			x.Plan.Leg.budget, x.Plan.Budget.allowance = x.Plan.Budget.spent+1, x.Plan.Budget.spent+1
		}
		return plan, false, nil
	}
	if p.semantic != nil {
		problem := fault.Request(p.semantic)
		if p.unbounded && problem.Code == "target_capability" {
			problem.Status = http.StatusUnprocessableEntity
		}
		return plan, false, problem
	}
	if p.kind == inferencePlanning && x.Plan.Strict() {
		for _, decision := range plan.Decisions {
			if decision.Reason != nil && (*decision.Reason == "max_output_tokens_exceeded" || *decision.Reason == "context_length_exceeded") {
				return plan, false, fault.InvalidRequest(*decision.Reason, "The effective invocation exceeds a declared model limit; its controls were not reduced.", nil)
			}
		}
	}
	x.Plan.noteCostExceeded(plan)
	if x.Plan.Leg.costExcluded {
		return plan, false, costLimitExceeded()
	}
	for _, decision := range plan.Decisions {
		if !decision.Shadow && decision.Reason != nil && *decision.Reason == "route_budget_exhausted" {
			return plan, false, (&AttemptFailure{class: classBudget, quota: quota.Route}).Fault()
		}
	}
	return plan, false, selectionError(&routing.SelectionError{Code: routing.NoEligibleTargets}, p.route.Slug)
}

func (p *planningSession) adoptPin(plan routing.Plan) {
	p.call.Plan.Leg.decisions, p.call.Plan.Leg.policy = plan.Decisions, plan.Policy
	p.call.Plan.Leg.budget = 1
	p.call.Plan.Leg.attempts = plan.Attempts[:1]
}
