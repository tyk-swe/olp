package kernel

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"slices"

	"github.com/tyk-swe/olp/internal/connectors"
	"github.com/tyk-swe/olp/internal/domain/guardrail"
	"github.com/tyk-swe/olp/internal/domain/priority"
	"github.com/tyk-swe/olp/internal/domain/protocols"
	"github.com/tyk-swe/olp/internal/gateway/events"
	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/gateway/quota"
	"github.com/tyk-swe/olp/internal/gateway/workflow"
	keyauthority "github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/platform/concurrency"
	"github.com/tyk-swe/olp/internal/routing"
)

// routingHeader carries per-request routing preferences and the admission
// priority. Preferences can only lower the published attempt budget, and the
// priority can only stay within the key's ceiling.
const routingHeader = "X-OLP-Routing"

// routingControls reads the routing header and resolves the request's
// admission class: the key's own priority unless the header asks for another
// within the key's ceiling. Asking above it is refused like any other budget
// increase.
func routingControls(r *http.Request, policy keyauthority.KeyPolicy) (*routing.Preferences, string, *fault.Error) {
	preferences, e := routingPreferences(r)
	if e != nil {
		return nil, "", e
	}
	if preferences == nil || preferences.Priority == nil {
		return preferences, policy.DefaultPriority(), nil
	}
	requestedPriority, ceiling := *preferences.Priority, policy.PriorityCeiling()
	if priority.Rank(requestedPriority) < priority.Rank(ceiling) {
		param := routingHeader
		return nil, "", fault.InvalidRequest("priority_increase_forbidden", "This API key may request priority "+ceiling+" at most.", &param)
	}
	return preferences, requestedPriority, nil
}

func routingPreferences(r *http.Request) (*routing.Preferences, *fault.Error) {
	values := r.Header.Values("X-OLP-Routing")
	if len(values) == 0 {
		return nil, nil
	}
	param := "X-OLP-Routing"
	if len(values) != 1 {
		return nil, fault.InvalidRequest("invalid_request", "Provide exactly one X-OLP-Routing header.", &param)
	}
	p, err := routing.ParsePreferences([]byte(values[0]))
	if err != nil {
		return nil, fault.InvalidRequest("invalid_request", err.Error(), &param)
	}
	return p, nil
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
	return fault.InvalidRequest("cost_limit_exceeded", "Every candidate exceeds the request's maximum cost.", func() *string { p := "max_cost"; return &p }())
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

// prepare resolves the route, lets authorize refuse the caller's use of it in
// the caller's own terms, and ranks the eligible attempts against the pinned
// snapshot.
func (s *Planner) prepare(ctx context.Context, x *Run, authorize func(*routing.Route) *fault.Error) *fault.Error {
	x.Input.mode = "unary"
	if x.model.generation.parsed.Stream {
		x.Input.mode = "streaming"
	}
	route, ok := x.Snapshot().FindRoute(x.model.generation.parsed.Route)
	if !ok {
		return fault.ModelNotFound(x.model.generation.parsed.Route)
	}
	x.Plan.Leg.Route = &route
	if e := authorize(&route); e != nil {
		return e
	}
	if route.ToolExecution != "gateway" && len(x.model.generation.approval) > 0 {
		return fault.PermissionError("tool_approval_invalid", "The workflow approval is invalid or expired.")
	}
	if route.ToolExecution == "gateway" && x.Plan.Strict() {
		return fault.InvalidRequest("tool_execution_strict_route", "Gateway tool execution requires a transformed route.", nil)
	}
	if route.ToolExecution == "gateway" && !x.model.generation.toolsetsSelected {
		x.Plan.Budget.mirrors = false
		bounds, callerBounds, bounded, boundErr := workflow.Bounds(route.RunLimits, x.Caller.authority.Policy.RunLimits, x.model.generation.parsed)
		if boundErr != nil {
			return boundErr
		}
		x.model.generation.runLimits = bounds
		x.model.generation.callerRunLimits = callerBounds
		x.model.generation.parsed = bounded
		selected, parsed, e := workflow.SelectToolsets(route.Toolsets, x.model.generation.parsed)
		if e != nil {
			return e
		}
		x.model.generation.toolsets = selected
		x.model.generation.parsed = parsed
		x.model.generation.toolsetsSelected = true
	}
	if route.ToolExecution == "gateway" && !s.flow.Ready() {
		return fault.ServerError(http.StatusServiceUnavailable, "tool_execution_unavailable", "Gateway tool execution requires durable accounting and tool services.")
	}
	if x.Bindings.pin != nil {
		if e := s.pinAttempts(ctx, x); e != nil {
			return e
		}
	}
	// A pinned resource, a continuation and provider state belong to the
	// route that holds them, so those requests never leave it.
	x.bind(inferencePlanner, authorize, x.Bindings.pin != nil || x.model.generation.continuation != nil || x.Bindings.providerState)
	return s.planNamed(ctx, x)
}

// planInference plans x.route for an inference request. A selector that
// delegates moves the request on to its route, which is planned in turn.
func (s *Planner) planInference(ctx context.Context, x *Run) *fault.Error {
	if x.Plan.named().ToolExecution == "gateway" && x.Plan.Leg.Route.Fidelity.Strict() {
		return fault.InvalidRequest("tool_execution_strict_route", "Gateway tool execution requires a transformed route.", nil)
	}
	if e := s.bindGuardrails(ctx, x); e != nil {
		return e
	}
	if x.model.prompt != nil && x.Plan.Leg.Route.Fidelity.Strict() {
		param := "olp_prompt"
		return fault.InvalidRequest("invalid_prompt", "Published prompts require a transformed route.", &param)
	}
	if e := s.CheckRouteFidelity(ctx, x.Plan.Leg.Route); e != nil {
		return e
	}
	if x.Plan.Strict() {
		if x.Caller.actor == "playground" {
			param := "client_contract"
			return fault.InvalidRequest("state_carrier", "This playground projection does not yet preserve the strict native interaction; use the admitted native API client.", &param)
		}
		if x.Input.semantics.semanticQueryInvalid {
			param := "query"
			return fault.InvalidRequest("invalid_request", "The query must be unambiguous URL-encoded parameters.", &param)
		}
		if e := x.dropIngressQuery(); e != nil {
			return e
		}
	}
	if e := checkTransformedCallerHeaders(x); e != nil {
		return e
	}
	session := s.planning(x, inferencePlanning, x.Plan.Leg.Route, x.Identity.family.Operation(), x.Identity.family.Surface(), x.Input.mode)
	options := s.selectionOptions(ctx, x)
	options.Live = x.Caller.actor == "api_key" && x.lineage.origin == ""
	options.LazyPrepare = options.Live && !x.costBudgeted(x.Caller.authority) && !quota.NeedsCallerTokenEstimate(&x.Caller.authority, x.limitRoute())
	options.Parameters = x.preparation().parametersFor(x.model.generation.parsed)
	options.Demand = func(_ routing.Provider, t routing.Target) *routing.TokenDemand {
		if x.Accounting.guard.Engine.HasAction(guardrail.Input, guardrail.Redact) || x.Accounting.guard.Engine.HasAction(guardrail.Input, guardrail.Mask) {
			return nil
		}
		return x.preparation().sourceDemand(t.ProviderModel)
	}
	prepareCandidate := func(p routing.Provider, t routing.Target) (*routing.CandidatePreparation, error) {
		cfg := p.Connector()
		if x.Plan.named().ToolExecution == "gateway" && !p.SupportsToolCalls(t.ProviderModel, x.Identity.family.Surface(), x.Input.mode) {
			return nil, errors.New("model tool-call capability unavailable")
		}
		if p.Network != nil && p.Network.CredentialID != "" && s.Runtime.Eligibility(p.Network.CredentialID) != routing.Eligible {
			return nil, errors.New("provider network credential unavailable")
		}
		if !cfg.Supports(x.Identity.family.Operation(), x.Identity.family.Surface(), x.Input.mode) {
			return nil, errors.New("connector capability unavailable")
		}
		if x.Bindings.providerState && !stateQualified(&p, t.ProviderModel, x.Identity.family.Operation(), x.Input.mode) {
			session.semantic = errors.New("provider-state capability unavailable")
			return nil, session.semantic
		}
		if !x.Plan.Strict() && protocols.StructuredOutputRequested(x.model.generation.parsed) {
			metadata, _ := p.Metadata(t.ProviderModel)
			if metadata.SupportedParameters == nil || !slices.Contains(*metadata.SupportedParameters, "response_format") {
				session.semantic = errors.New("model does not declare structured-output support")
				return nil, session.semantic
			}
		}
		prepared, err := x.preparation().prepareCandidate(&p, t.ID, t.ProviderModel)
		if err != nil {
			session.semantic = err
			return nil, err
		}
		return prepared, nil
	}
	options.Prepare = prepareCandidate
	options.Preferences = x.Plan.legPreferences()
	_, _, failure := session.selectPlan(ctx, options)
	if failure == nil && options.LazyPrepare {
		x.Plan.Leg.lazyPrepare = prepareCandidate
	}
	return failure
}

func checkTransformedCallerHeaders(x *Run) *fault.Error {
	if x.Plan.Strict() || !connectors.HasTransformedCallerHeaders(x.model.generation.parsed.Family, x.Input.semantics.semanticHeaders) {
		return nil
	}
	snapshot := x.Snapshot()
	targets := make([]connectors.Config, 0, len(x.Plan.Leg.Route.Targets))
	for _, target := range x.Plan.Leg.Route.Targets {
		provider, _ := snapshot.FindProvider(target.ProviderID)
		targets = append(targets, provider.Connector())
	}
	param, message := connectors.CheckTransformedCallerHeaders(x.model.generation.parsed.Family, x.Input.semantics.semanticHeaders, targets)
	if param != "" {
		return fault.InvalidRequest("invalid_request", message, &param)
	}
	return nil
}

// BindAuthority attaches the authenticated caller's authority to x and pins
// its consumer rate card when the routing inputs are fresh. Stale inputs leave
// the request unpinned so accounting resolves the card at fact time.
func (s *Admission) BindAuthority(x *Run, authority keyauthority.Authority) {
	x.Caller.authority = authority
	x.Caller.authority.SecretOverlap = nil
	x.Caller.keyID, x.Plan.Leg.affinity = authority.ID, []byte(authority.ID)
	x.Caller.endUserDigest = authority.EndUserDigest
	x.Caller.budgetGroupID = authority.BudgetGroup.ID
	x.Accounting.responseMetadata = authority.Policy.ResponseMetadata
	if s.Runtime == nil {
		return
	}
	inputs := s.Runtime.RoutingInputs()
	x.Pricing.routingInputs = inputs
	if authority.ProjectID != nil && inputs != nil {
		if revision, known := inputs.RateCardRevision(authority.ProjectID, s.Now()); known {
			x.Pricing.cardPinned = true
			if revision != nil {
				x.Pricing.cardRev = revision
			}
		}
	}
}

func (s *Admission) observeAdmittedGeneration(x *Run, authority keyauthority.Authority) {
	if s.observeOverlap != nil && authority.SecretOverlap != nil {
		s.observeOverlap(authority.ID, *authority.SecretOverlap, x.Identity.startedAt)
	}
}

func (s *Inference) WorkflowResolver() workflow.ToolRunner {
	if s == nil || !s.flow.Ready() {
		return nil
	}
	return s.flow.Tools
}

func (s *Inference) InlineMediaLimits() protocols.InlineMediaLimits {
	if s == nil {
		return normalizedInlineMedia(protocols.InlineMediaLimits{})
	}
	return s.Config.InlineMedia
}

func normalizedConfig(cfg Config) Config {
	return Config{
		Region: cfg.Region, MaxInFlight: cfg.MaxInFlight, MaxBodyBytes: cfg.MaxBodyBytes,
		MaxMediaBodyBytes: positiveOrDefault(cfg.MaxMediaBodyBytes, 64<<20), MaxResponseBytes: cfg.MaxResponseBytes, MaxEventBytes: cfg.MaxEventBytes,
		TrustedProxies: slices.Clone(cfg.TrustedProxies), CORSAllowedOrigins: slices.Clone(cfg.CORSAllowedOrigins),
		InlineMedia: normalizedInlineMedia(cfg.InlineMedia), AdmissionPool: cfg.AdmissionPool, Predicates: cfg.Predicates, Signer: cfg.Signer,
		MaxShadowInFlight: cfg.MaxShadowInFlight,
	}
}

func positiveOrDefault[T ~int64](value, fallback T) T {
	if value > 0 {
		return value
	}
	return fallback
}

func normalizedInlineMedia(value protocols.InlineMediaLimits) protocols.InlineMediaLimits {
	if value.Items != 0 {
		return value
	}
	return protocols.InlineMediaLimits{Items: 4, ItemBytes: 1 << 20, TotalBytes: 2 << 20}
}

func inferencePool(cfg Config) *concurrency.Pool {
	if cfg.AdmissionPool != nil {
		return cfg.AdmissionPool
	}
	return concurrency.NewPool(max(cfg.MaxInFlight, 1))
}

func configuredSink(sink events.Sink, log *slog.Logger) events.Sink {
	if sink != nil {
		return sink
	}
	return events.LogSink{Log: log}
}

func (s *Planner) CheckRouteFidelity(ctx context.Context, route *routing.Route) *fault.Error {
	if route.Fidelity.Strict() {
		if err := s.Runtime.CheckRouteFidelity(ctx, *route); err != nil {
			return fault.ServerError(http.StatusServiceUnavailable, "route_fidelity_unavailable", "The current strict route contract could not be confirmed. Retry after the gateway refreshes its configuration.")
		}
	}
	return nil
}
