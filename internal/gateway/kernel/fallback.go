package kernel

import (
	"context"
	"slices"
	"time"

	"github.com/tyk-swe/olp/internal/domain/ids"
	"github.com/tyk-swe/olp/internal/domain/ptr"
	"github.com/tyk-swe/olp/internal/gateway/fault"
	keyauthority "github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/routing"
	"github.com/tyk-swe/olp/internal/usage"
)

func (x *Run) bindPrimaryRoute(planLeg func(context.Context, *Run) *fault.Error, authorize func(*routing.Route) *fault.Error, fixed bool) {
	x.Plan.primary = x.Plan.Leg.Route
	x.Plan.planLeg = planLeg
	x.Plan.authorize = authorize
	x.Plan.Budget.fixed = fixed
	x.Plan.Budget.walk = routing.NewRouteWalkAt(x.Plan.Leg.Route, concreteSlug(x.Plan.Leg.Route, x.Plan.Leg.modelSuffix))
	x.Plan.Budget.seed = x.Plan.Leg.affinity
	x.Plan.Leg.affinity = x.routeSeed(x.Plan.Leg.Route)
}

// named is the route the caller named.
func (x *RoutePlan) named() *routing.Route {
	if x.primary != nil {
		return x.primary
	}
	return x.Leg.Route
}

// planNamed plans the primary route. A route that cannot plan any attempt for
// a reason one of its fallbacks names moves the request on before dispatch.
func (s *Planner) planNamed(ctx context.Context, x *Run) *fault.Error {
	ctx, cancel := x.RouteContext(ctx)
	defer cancel()
	e := x.planCurrentRoute(ctx)
	if e != nil && len(x.Plan.Leg.planConditions) > 0 && s.fallBack(ctx, x, fallbackTrigger{conditions: x.Plan.Leg.planConditions}) {
		return nil
	}
	return e
}

// routeContext starts the named route's deadline once, before classifiers and
// other dynamic planning. Admission, dispatch and fallback share what remains.
func (x *Run) RouteContext(ctx context.Context) (context.Context, context.CancelFunc) {
	if x.Plan.deadline.IsZero() {
		timeout := time.Duration(x.Plan.named().OverallTimeout) * time.Millisecond
		if x.Plan.named().ToolExecution == "gateway" {
			timeout = x.model.generation.controls.CapTimeout(timeout)
		}
		x.Plan.deadline = time.Now().Add(timeout)
	}
	return context.WithDeadline(ctx, x.Plan.deadline)
}

func (x *Run) planCurrentRoute(ctx context.Context) *fault.Error {
	x.Plan.Leg.planConditions = nil
	if failure := x.CheckBody(x.Plan.Leg.Route); failure != nil {
		return failure
	}
	return x.Plan.planLeg(ctx, x)
}

func (s *Planner) PlanSurfaceRoute(ctx context.Context, x *Run, authority keyauthority.Authority, slug string, fixed bool, plan func(context.Context, *Run) *fault.Error) *fault.Error {
	route, suffix, ok := x.Snapshot().ResolveBoundRoute(slug)
	if !ok {
		return fault.ModelNotFound(slug)
	}
	x.Plan.Leg.BindRoute(&route, suffix)
	authorize := s.keyAuthorizer(authority)
	if e := authorize(&route); e != nil {
		return e
	}
	x.bindPrimaryRoute(plan, authorize, fixed)
	return s.planNamed(ctx, x)
}

func (x *RoutePlan) initAllowance(budget int) {
	if x.Budget.allowance == 0 {
		x.Budget.allowance = x.Budget.spent + budget
	}
}

func (x *Run) adoptPlan(plan routing.Plan) {
	x.Plan.initAllowance(plan.Budget)
	x.Plan.Leg.decisions, x.Plan.Leg.policy, x.Plan.Leg.attempts, x.Plan.Leg.shadows = plan.Decisions, plan.Policy, plan.Attempts, plan.Shadows
	x.preparation().finishPlanning(plan.Attempts)
	x.Plan.Leg.budget = x.Plan.Budget.spent + min(plan.Budget, x.Plan.Budget.allowance-x.Plan.Budget.spent)
	x.Plan.Leg.selector, x.Plan.Leg.baseline = plan.Selected(), nil
	if b := plan.Baseline; b != nil {
		x.Plan.Leg.baseline = &usage.Baseline{ProviderID: b.ProviderID, UpstreamModel: b.UpstreamModel, VendorID: ptr.NonZero(b.VendorID)}
	}
	if len(plan.Attempts) == 0 {
		x.Plan.Leg.planConditions = plan.Conditions()
	}
}

// delegate moves the request to the route its matched selector names. The
// planner has already checked that the route exists and the key may use it.
func (s *Planner) delegate(ctx context.Context, x *Run, plan routing.Plan) *fault.Error {
	x.Plan.initAllowance(plan.Budget)
	selector := plan.Selected()
	outcome, e := s.adopt(ctx, x, plan.Delegate, usage.ViaSelector)
	if e != nil {
		return e
	}
	if outcome != routing.FallbackPlanned {
		if x.Plan.Leg.costExcluded {
			return costLimitExceeded()
		}
		return selectionError(&routing.SelectionError{Code: routing.NoEligibleTargets}, x.Plan.Leg.Route.Slug)
	}
	if x.Plan.Leg.selector == "" {
		x.Plan.Leg.selector = selector
	}
	return nil
}

// adopt moves the request to the named route and plans it, returning the
// outcome a fallback step records and the route's planning refusal.
func (s *Planner) adopt(ctx context.Context, x *Run, slug string, via usage.LegVia) (string, *fault.Error) {
	if x.Plan.Budget.walk.Visited(slug) {
		return routing.FallbackRepeated, nil
	}
	route, suffix, ok := x.Snapshot().ResolveBoundRoute(slug)
	if !ok {
		return routing.FallbackUnavailable, nil
	}
	if x.Plan.authorize(&route) != nil {
		return routing.FallbackForbidden, nil
	}
	if required := x.Plan.Budget.requiredGuards; required != nil && !required.SamePolicy(x.Snapshot().GuardrailEngine(route.Slug, x.Caller.keyID)) {
		return routing.FallbackForbidden, nil
	}
	x.useRoute(&route, suffix, via)
	if e := x.planCurrentRoute(ctx); e != nil {
		return e.Code, e
	}
	return routing.FallbackPlanned, nil
}

func (s *Planner) fallBack(ctx context.Context, x *Run, trigger fallbackTrigger) bool {
	if x.Plan.primary == nil || x.Plan.Budget.fixed {
		return false
	}
	x.Plan.Budget.walk = x.Plan.Budget.walk.FailedWith(trigger.conditions, keyBudgetFallbacks(x, trigger))
	for x.Plan.Budget.spent < x.Plan.Budget.allowance && ctx.Err() == nil {
		next, step, ok := x.Plan.Budget.walk.Next()
		x.Plan.Budget.walk = next
		if !ok {
			return false
		}
		if slices.Contains(trigger.conditions, routing.FallbackGuardrailBlocked) && !slices.Contains(step.Conditions, routing.FallbackGuardrailBlocked) {
			// Discard pending failovers from earlier legs. They did not opt in
			// to recovering from a blocked result.
			continue
		}
		step.Outcome, _ = s.adopt(ctx, x, step.Route, usage.ViaFallback)
		x.Plan.Budget.fallbacks = append(x.Plan.Budget.fallbacks, step)
		if step.Outcome == routing.FallbackPlanned {
			return true
		}
		if len(x.Plan.Leg.planConditions) > 0 {
			x.Plan.Budget.walk = x.Plan.Budget.walk.Failed(x.Plan.Leg.planConditions)
		}
	}
	return false
}

func keyBudgetFallbacks(x *Run, trigger fallbackTrigger) []routing.Fallback {
	if !slices.Contains(trigger.conditions, routing.FallbackBudget) || len(trigger.budgetModels) == 0 || len(x.Caller.authority.Policy.BudgetFallbacks) == 0 {
		return nil
	}
	var out []routing.Fallback
	seen := make(map[string]bool)
	for _, model := range trigger.budgetModels {
		for _, slug := range x.Caller.authority.Policy.BudgetFallbacks[model] {
			if seen[slug] {
				continue
			}
			seen[slug] = true
			out = append(out, routing.Fallback{Route: slug, On: []string{routing.FallbackBudget}})
		}
	}
	return out
}

func concreteSlug(route *routing.Route, suffix string) string {
	if route == nil {
		return ""
	}
	if suffix != "" {
		if prefix, ok := ids.WildcardRoutePrefix(route.Slug); ok {
			return prefix + suffix
		}
	}
	return route.Slug
}

// useRoute moves the request to route. Provider preparation depends on the
// route's fidelity, and the session seed on its affinity, so both start over.
func (x *Run) useRoute(route *routing.Route, suffix string, via usage.LegVia) {
	x.Plan.Budget.walk = x.Plan.Budget.walk.MoveTo(route, concreteSlug(route, suffix), via == usage.ViaSelector)
	x.Plan.Leg = RouteLeg{Route: route, modelSuffix: suffix, affinity: x.routeSeed(route),
		leg: &usage.RouteLeg{Route: route.Slug, RevisionID: route.RevisionID, Via: via},
	}
}

// routeSeed is the rendezvous seed for route. A route with session affinity
// seeds selection with the request's session key, so requests of one session
// keep reaching the target and slot that hold their prompt cache; any other
// route keeps the seed the request's surface chose.
func (x *Run) routeSeed(route *routing.Route) []byte {
	return route.Affinity.Seed(x.Caller.attribution, x.model.generation.parsed, x.Plan.Budget.seed)
}

// legPreferences are the caller's preferences for planning x.route. A caller's
// attempt budget is judged against the primary route only; later routes
// share what remains of it.
func (x *RoutePlan) legPreferences() *routing.Preferences {
	if x.preferences == nil || x.preferences.MaxAttempts == nil || x.Leg.Route == x.primary {
		return x.preferences
	}
	preferences := *x.preferences
	preferences.MaxAttempts = nil
	return &preferences
}

// mayLeaveRoute reports whether the request can move on to another route
// after its own attempts fail, so admission reserves its whole budget.
func (x *Run) mayLeaveRoute() bool {
	return x.Plan.primary != nil && !x.Plan.Budget.fixed && (x.Plan.Budget.walk.MayLeave() || len(x.Caller.authority.Policy.BudgetFallbacks) > 0)
}

// keyAuthorizer allows the routes an API key may use for inference.
func (s *Planner) keyAuthorizer(authority keyauthority.Authority) func(*routing.Route) *fault.Error {
	return func(route *routing.Route) *fault.Error {
		if authority.TaskCapability != nil && !slices.Contains(authority.TaskCapability.RouteRevisions, route.RevisionID) {
			return fault.PermissionError("route_forbidden", "This task is not allowed to use the model `"+route.Slug+"`.")
		}
		if !authority.Allows("inference", route.Slug, route.ProjectID, s.Now()) {
			return fault.PermissionError("route_forbidden", "This API key is not allowed to use the model `"+route.Slug+"`.")
		}
		return nil
	}
}

// fallbackCondition names the fallback condition a failure class meets.
func fallbackCondition(class string) string {
	switch class {
	case classRateLimit, classContextWindow, classContentFilter, classBudget, classGuardrailBlocked:
		return class
	}
	return ""
}
