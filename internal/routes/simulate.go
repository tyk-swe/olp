package routes

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"time"

	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/access/httpkit"
	"github.com/tyk-swe/olp/internal/catalog"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/platform/database"
	"github.com/tyk-swe/olp/internal/platform/httpwire"
	"github.com/tyk-swe/olp/internal/routing"
	"github.com/tyk-swe/olp/internal/usage/routinginputs"

	"github.com/jackc/pgx/v5"

	"github.com/tyk-swe/olp/internal/access"
	"github.com/tyk-swe/olp/internal/connectors"
	"github.com/tyk-swe/olp/internal/domain/operationregistry"
	"github.com/tyk-swe/olp/internal/domain/operations/tokenization/estimate"
	"github.com/tyk-swe/olp/internal/domain/routeidentity"
	"github.com/tyk-swe/olp/internal/release"
)

// simulationInput is the draft request and the normalized input used by both
// simulation endpoints after their own decoding and authorization.
type simulationInput struct {
	Operation            string               `json:"operation"`
	Surface              string               `json:"surface"`
	Mode                 string               `json:"mode"`
	Seed                 string               `json:"seed"`
	Preferences          *routing.Preferences `json:"preferences"`
	EstimatedInputTokens *int64               `json:"estimated_input_tokens"`
	MaxOutputTokens      *int64               `json:"max_output_tokens"`
	Request              json.RawMessage      `json:"request"`
	Dialect              string               `json:"dialect"`
	ClientContract       string               `json:"client_contract"`
	SemanticHeaders      map[string]string    `json:"semantic_headers"`
	QuerySettings        map[string]string    `json:"query_settings"`
	APIKeyID             *string              `json:"api_key_id"`
	Attribution          map[string]string    `json:"attribution"`
	ClassifierLabels     map[string]string    `json:"classifier_labels"`
}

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

// simulatedDemand is the token demand a simulation weighs each target's context
// window against. The caller's own estimate is one number for every target.
// Without one, and with a request to read, each target is weighed by the count
// of its own model, the input estimate the gateway's planning uses for that
// target; it is recorded by target, so the decision can say how it was made. A
// reply bound the caller names replaces the one the request names, whatever
// supplies the input.
type simulatedDemand struct {
	fixed                  *routing.TokenDemand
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
	d := &simulatedDemand{fixed: fixed, output: input.MaxOutputTokens, sampleGeneration: parsed != nil && input.Operation == "generation"}
	if d.sampleGeneration {
		d.retainedContextUnknown = hasUnmeasuredContext(parsed)
	}
	if parsed != nil && input.EstimatedInputTokens == nil {
		d.prompt, d.estimates = d.walk(parsed), map[string]simulatedEstimate{}
	}
	return d
}

func (d *simulatedDemand) walk(request *wire.Request) *estimate.Prompt {
	if d.sampleGeneration {
		return estimate.WalkWithBreakdown(request)
	}
	return estimate.Walk(request)
}

// outputBound is the reply bound a target's own request is weighed by: the one
// the caller named for the simulation, or else the one the request carries.
func (d *simulatedDemand) outputBound(request *wire.Request) *int64 {
	if d.output != nil {
		return d.output
	}
	return routing.EffectiveOutputLimit(request)
}

// request is the demand selectors weigh: the caller's number, or else the
// request counted without a model of its own, as the gateway counts it.
func (d *simulatedDemand) request() *routing.TokenDemand {
	if d.prompt == nil {
		return d.fixed
	}
	e := d.prompt.Estimate(catalog.TokenCounter(""), nil)
	demand := &routing.TokenDemand{EstimatedInputTokens: e.ContextInput, MaxOutputTokens: e.Output, CostInputTokens: new(e.InputExposure())}
	if d.output != nil {
		demand.MaxOutputTokens = d.output
	}
	return demand
}

// sourceDemand is the planner's per-target demand, or nil when the caller's
// number stands for every target.
func (d *simulatedDemand) sourceDemand() func(routing.Provider, routing.Target) *routing.TokenDemand {
	if d.prompt == nil {
		return nil
	}
	return func(_ routing.Provider, target routing.Target) *routing.TokenDemand { return d.source(target) }
}

// source is the demand of the caller's request on a target's model.
func (d *simulatedDemand) source(target routing.Target) *routing.TokenDemand {
	if d.prompt == nil {
		return d.fixed
	}
	return d.measure(target, d.prompt)
}

// prepared is the demand once the target has its own request, as a strict
// contract prepares it: that request's input, counted for the target's model.
func (d *simulatedDemand) prepared(target routing.Target, request *wire.Request) *routing.TokenDemand {
	if d.prompt == nil {
		return d.fixed
	}
	prompt := d.walk(request)
	prompt.Follow(d.prompt)
	return d.measure(target, prompt)
}

func (d *simulatedDemand) measure(target routing.Target, prompt *estimate.Prompt) *routing.TokenDemand {
	e := prompt.Estimate(catalog.TokenCounter(target.ProviderModel), nil)
	d.estimates[target.ID] = simulatedEstimate{Estimate: e, retainedContextUnknown: d.sampleGeneration && hasUnmeasuredContext(prompt.Request())}
	demand := &routing.TokenDemand{EstimatedInputTokens: e.ContextInput, MaxOutputTokens: e.Output, CostInputTokens: new(e.InputExposure())}
	if d.output != nil {
		demand.MaxOutputTokens = d.output
	}
	return demand
}

func validTuple(operation, surface, mode string) error {
	if operation == routing.PassthroughOperation && surface == "native" && mode == "unary" {
		return nil
	}
	if operation == "agent_resource" && surface == "gemini" && mode == "unary" {
		return nil
	}
	if operation == "realtime" && surface == "native" && mode == "realtime" {
		return nil
	}
	if operationregistry.Catalog().Supports(operation, surface, mode) || operation == "generation" && surface == "native" && (mode == "unary" || mode == "streaming") {
		return nil
	}
	if !slices.Contains(supportedOperations, operation) && !registeredOperation(operation) {
		return problem.Fail(422, "operation_unavailable", "The "+operation+" operation is not available in this release.")
	}
	if !slices.Contains([]string{"openai", "anthropic", "gemini"}, surface) {
		return problem.Fail(422, "surface_unavailable", "Use the openai, anthropic, or gemini surface.")
	}
	if !connectors.Supports("openai", "openai", operation, surface, mode) {
		return problem.Fail(422, "mode_unavailable", "This operation does not support the requested surface and mode.")
	}
	return nil
}

func (s *Server) simulateDraft(r *http.Request, p authz.Principal) (httpkit.Reply, error) {
	id, err := httpkit.IDParam(r, "draft_id")
	if err != nil {
		return httpkit.Reply{}, err
	}
	var input simulationInput
	if err = httpwire.DecodeUnique(r, &input, 1<<20); err != nil {
		return httpkit.Reply{}, err
	}
	if err = validTuple(input.Operation, input.Surface, input.Mode); err != nil {
		return httpkit.Reply{}, err
	}
	if err = input.Preferences.Validate("preferences"); err != nil {
		return httpkit.Reply{}, err
	}
	if len(input.Seed) > 256 {
		return httpkit.Reply{}, problem.Invalid("seed", "Use at most 256 characters.")
	}
	if err = validSimulationLabels(input); err != nil {
		return httpkit.Reply{}, err
	}
	d, err := loadDraft(r.Context(), s.Access.Pool, id, false)
	if err != nil {
		return httpkit.Reply{}, err
	}
	if err := p.Project(d.ProjectID, authz.View); err != nil {
		return httpkit.Reply{}, err
	}
	if err := ValidateFidelity(d.Fidelity); err != nil {
		return httpkit.Reply{}, err
	}
	live, err := s.resolve(r.Context(), s.Access.Pool, d.Targets)
	if err != nil {
		return httpkit.Reply{}, err
	}
	routingID := d.ID
	if err = s.Access.Pool.QueryRow(r.Context(), "SELECT id::text FROM olp.routes WHERE slug=$1", d.Slug).Scan(&routingID); err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return httpkit.Reply{}, err
	}
	tx, err := s.Access.Pool.BeginTx(r.Context(), pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return httpkit.Reply{}, err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(r.Context())) }()
	snapshot, err := release.ReadSnapshot(r.Context(), tx)
	if err != nil {
		return httpkit.Reply{}, err
	}
	route, err := draftSimulationRoute(r.Context(), tx, d, routingID)
	if err != nil {
		return httpkit.Reply{}, err
	}
	snapshot.Routes[d.Slug] = route
	inputs, err := s.routingInputs(r, tx)
	if err != nil {
		return httpkit.Reply{}, err
	}
	demand, err := tokenDemand(input.EstimatedInputTokens, input.MaxOutputTokens)
	if err != nil {
		return httpkit.Reply{}, err
	}
	m := s.newSimulation(r.Context(), snapshot, input, inputs, demand)
	m.key = func(route routing.Route) (inspectionKeyContext, error) {
		return s.inspectionKey(r, tx, p, input.APIKeyID, route)
	}
	m.eligibility = func(route routing.Route) (func(string) routing.Eligibility, error) {
		return routeCredentialEligibility(r.Context(), tx, snapshot, route)
	}
	explained, err := s.explain(m, d.Slug)
	if err != nil {
		return httpkit.Reply{}, err
	}
	named := explained.Legs[0]
	decisions := named.Decisions
	targets := []map[string]any{}
	for _, decision := range decisions {
		var name string
		for _, t := range d.Targets {
			if t.ID == decision.TargetID {
				name = t.ProviderName
				if l := live[t.ProviderModelID]; l != nil {
					name = l.ProviderName
				}
				break
			}
		}
		targets = append(targets, map[string]any{"target_id": decision.TargetID, "provider_id": decision.ProviderID, "provider_name": name, "provider_model": decision.UpstreamModel, "priority": decision.Priority, "eligible": decision.Eligible, "attempt": decision.Attempt, "reason": decision.Reason, "decision": decision})
	}
	return httpkit.OK(struct {
		Seed             string                      `json:"deterministic_seed"`
		Operation        string                      `json:"operation"`
		Surface          string                      `json:"surface"`
		Mode             string                      `json:"mode"`
		Targets          []map[string]any            `json:"targets"`
		GatewayExecution *routing.WorkflowCapability `json:"gateway_execution,omitempty"`
		Selectors        []routing.SelectorOutcome   `json:"selectors"`
		Affinity         *simulatedAffinity          `json:"affinity"`
		Legs             []simulatedLeg              `json:"legs"`
		Fallbacks        []routing.FallbackStep      `json:"fallbacks"`
	}{input.Seed, input.Operation, input.Surface, input.Mode, targets, named.GatewayExecution, named.Selectors, named.Affinity, explained.Legs[1:], explained.Fallbacks}), nil
}

func draftSimulationRoute(ctx context.Context, q database.Queryer, d *draft, routingID string) (routing.Route, error) {
	fidelity, err := routing.DecodeFidelity(d.Fidelity)
	if err != nil {
		return routing.Route{}, err
	}
	behavior, err := routing.DecodeBehavior(d.Behavior)
	if err != nil {
		return routing.Route{}, err
	}
	policy, _, err := loadPolicy(ctx, q, "route-draft", d.ID, false)
	if err != nil {
		return routing.Route{}, err
	}
	route := simulationRoute(routingID, d.Slug, fidelity, d.Operations, d.OverallTimeoutMS, d.MaxAttempts, d.Targets)
	route.ProjectID, route.Behavior, route.Policy = d.ProjectID, behavior, policy
	return route, nil
}

type simulationRequest struct {
	Operation            map[string]json.RawMessage `json:"operation"`
	Surface              string                     `json:"surface"`
	Mode                 string                     `json:"mode"`
	Preferences          *routing.Preferences       `json:"preferences"`
	APIKeyID             *string                    `json:"api_key_id"`
	ClientContract       string                     `json:"client_contract"`
	Seed                 string                     `json:"seed"`
	EstimatedInputTokens *int64                     `json:"estimated_input_tokens"`
	MaxOutputTokens      *int64                     `json:"max_output_tokens"`
	Dialect              string                     `json:"dialect"`
	SemanticHeaders      map[string]string          `json:"semantic_headers"`
	QuerySettings        map[string]string          `json:"query_settings"`
	Attribution          map[string]string          `json:"attribution"`
	ClassifierLabels     map[string]string          `json:"classifier_labels"`
}

// simulateRouting answers the console's routing simulator against the routes
// as currently published.
func (s *Server) simulateRouting(r *http.Request, p authz.Principal) (httpkit.Reply, error) {
	var input simulationRequest
	if err := httpwire.DecodeUnique(r, &input, 1<<20); err != nil {
		return httpkit.Reply{}, err
	}
	operation := "generation"
	if raw, ok := input.Operation["operation"]; ok {
		if err := json.Unmarshal(raw, &operation); err != nil {
			return httpkit.Reply{}, problem.Invalid("operation.operation", "Use an operation name.")
		}
	}
	if err := validTuple(operation, input.Surface, input.Mode); err != nil {
		return httpkit.Reply{}, err
	}
	if err := input.Preferences.Validate("preferences"); err != nil {
		return httpkit.Reply{}, err
	}
	if len(input.Seed) > 256 {
		return httpkit.Reply{}, problem.Invalid("seed", "Use at most 256 characters.")
	}
	var request struct {
		Route string `json:"route"`
		Model string `json:"model"`
	}
	if raw, ok := input.Operation["request"]; ok {
		if err := json.Unmarshal(raw, &request); err != nil {
			return httpkit.Reply{}, problem.Invalid("operation.request", "Use a request object.")
		}
	}
	var slug string
	if raw, present := input.Operation["route"]; present {
		if json.Unmarshal(raw, &slug) != nil {
			return httpkit.Reply{}, problem.Invalid("operation.route", "Name the route to simulate.")
		}
	}
	if slug == "" {
		slug = request.Route
	}
	if slug == "" {
		slug = request.Model
	}
	if !routeidentity.ValidSlug(slug) {
		return httpkit.Reply{}, problem.Invalid("operation.request.route", "Name the route to simulate.")
	}
	tx, err := s.Access.Pool.BeginTx(r.Context(), pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return httpkit.Reply{}, err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(r.Context())) }()
	snapshot, err := release.ReadSnapshot(r.Context(), tx)
	if err != nil {
		return httpkit.Reply{}, err
	}
	route := snapshot.Routes[slug]
	if _, ok := snapshot.Routes[slug]; ok {
		if err := p.Project(route.ProjectID, authz.View); err != nil {
			return httpkit.Reply{}, err
		}
	}
	if _, err = s.inspectionKey(r, tx, p, input.APIKeyID, route); err != nil {
		return httpkit.Reply{}, err
	}
	inputs, err := s.routingInputs(r, tx)
	if err != nil {
		return httpkit.Reply{}, err
	}
	demand, err := tokenDemand(input.EstimatedInputTokens, input.MaxOutputTokens)
	if err != nil {
		return httpkit.Reply{}, err
	}
	inspection := simulationInput{
		Operation: operation, Surface: input.Surface, Mode: input.Mode, Seed: input.Seed,
		Preferences: input.Preferences, Request: input.Operation["request"],
		EstimatedInputTokens: input.EstimatedInputTokens, MaxOutputTokens: input.MaxOutputTokens,
		Dialect: input.Dialect, ClientContract: input.ClientContract,
		SemanticHeaders: input.SemanticHeaders, QuerySettings: input.QuerySettings,
		Attribution: input.Attribution, ClassifierLabels: input.ClassifierLabels,
	}
	if err = validSimulationLabels(inspection); err != nil {
		return httpkit.Reply{}, err
	}
	m := s.newSimulation(r.Context(), snapshot, inspection, inputs, demand)
	m.key = func(route routing.Route) (inspectionKeyContext, error) {
		return s.inspectionKey(r, tx, p, input.APIKeyID, route)
	}
	m.eligibility = func(route routing.Route) (func(string) routing.Eligibility, error) {
		return routeCredentialEligibility(r.Context(), tx, snapshot, route)
	}
	leg, _, _, err := s.leg(m, slug, "")
	if err != nil {
		return httpkit.Reply{}, err
	}
	return httpkit.OK(leg.Decisions), nil
}

// Register mounts the route surface.
func (s *Server) Register(mux *http.ServeMux) {
	s.registerCodeMode(mux)
	s.Access.Route(mux, "GET /api/v1/route-drafts", s.drafts)
	s.Access.Route(mux, "POST /api/v1/route-drafts", s.createDraft)
	s.Access.Route(mux, "GET /api/v1/route-drafts/{draft_id}", s.draft)
	s.Access.Route(mux, "PUT /api/v1/route-drafts/{draft_id}", s.replaceDraft)
	s.Access.Route(mux, "DELETE /api/v1/route-drafts/{draft_id}", s.deleteDraft)
	s.Access.Route(mux, "POST /api/v1/route-drafts/{draft_id}/validate", s.validateDraft)
	s.Access.Route(mux, "POST /api/v1/route-drafts/{draft_id}/activate", s.activateDraft)
	s.Access.Route(mux, "POST /api/v1/route-drafts/{draft_id}/simulate", s.simulateDraft, access.MaxBody(1<<20))
	s.Access.Route(mux, "POST /api/v1/route-drafts/{draft_id}/check-fixtures", s.checkFixtures, access.MaxBody(maxFixtureFileBytes))
	s.Access.Route(mux, "GET /api/v1/routes", s.routes)
	s.Access.Route(mux, "POST /api/v1/routes", s.createRoute)
	s.Access.Route(mux, "PUT /api/v1/routes/{route_id}", s.updateRoute)
	s.Access.Route(mux, "GET /api/v1/routes/{route_id}", s.route)
	s.Access.Route(mux, "POST /api/v1/routes/{route_id}/retire", s.retireRoute)
	s.Access.Route(mux, "GET /api/v1/routes/{route_id}/revisions", s.revisions)
	s.Access.Route(mux, "GET /api/v1/routes/{route_id}/revisions/diff", s.revisionDiff)
	s.Access.Route(mux, "GET /api/v1/routes/{route_id}/revisions/{revision_id}", s.revision)
	s.Access.Route(mux, "POST /api/v1/routes/{route_id}/revisions/{revision_id}/restore-as-draft", s.restoreRevision)
	s.Access.Route(mux, "GET /api/v1/route-templates", s.templates)
	s.Access.Route(mux, "POST /api/v1/route-templates", s.createTemplate)
	s.Access.Route(mux, "GET /api/v1/route-templates/{template_id}", s.template)
	s.Access.Route(mux, "PUT /api/v1/route-templates/{template_id}", s.replaceTemplate)
	s.Access.Route(mux, "DELETE /api/v1/route-templates/{template_id}", s.deleteTemplate)
	s.Access.Route(mux, "POST /api/v1/route-templates/{template_id}/apply", s.applyTemplate)
	s.Access.Route(mux, "GET /api/v1/routing-policies/{scope}/{id}", s.policy)
	s.Access.Route(mux, "PUT /api/v1/routing-policies/{scope}/{id}", s.putPolicy)
	s.Access.Route(mux, "DELETE /api/v1/routing-policies/{scope}/{id}", s.deletePolicy)
	s.Access.Route(mux, "POST /api/v1/routing/simulate", s.simulateRouting, access.MaxBody(1<<20))
}

// validSimulationLabels bounds the attribution and classifier labels a
// simulation stands in with.
func validSimulationLabels(input simulationInput) error {
	for field, labels := range map[string]map[string]string{"attribution": input.Attribution, "classifier_labels": input.ClassifierLabels} {
		if len(labels) > 16 {
			return problem.Invalid(field, "Use at most 16 labels.")
		}
		for name, value := range labels {
			if name == "" || len(name) > 64 || len(value) > 256 {
				return problem.Invalid(field, "Use names of 1 to 64 characters and values of at most 256.")
			}
		}
	}
	return nil
}

func simulationRoute(id, slug string, fidelity routing.RouteFidelity, operations []string, timeout, budget int, targets []routing.PublishedTarget) routing.Route {
	r := routing.Route{ID: id, RoutingID: id, Slug: slug, Fidelity: fidelity, Operations: operations, OverallTimeout: int64(timeout), MaxAttempts: budget}
	for _, t := range targets {
		r.Targets = append(r.Targets, routing.Target{ID: t.ID, ProviderID: t.ProviderID, ProviderModel: t.ProviderModel, Priority: t.Priority, Weight: t.Weight, Timeout: t.TimeoutMS, RoutingID: t.ProviderModelID, Tags: t.Tags, Shadow: t.Shadow})
	}
	return r
}
func (s *Server) routingInputs(r *http.Request, q database.Queryer) (*routinginputs.Inputs, error) {
	if s.Inputs != nil {
		return s.Inputs(), nil
	}
	return routinginputs.Load(r.Context(), q, time.Now())
}

// Credential revocation and grant lapse are authoritative without publishing a
// new route or provider revision. Apply them to previews just as the executor
// does at dispatch.
func routeCredentialEligibility(ctx context.Context, q database.Queryer, snapshot *routing.Snapshot, route routing.Route) (func(string) routing.Eligibility, error) {
	ids := []string{}
	for _, target := range route.Targets {
		provider := snapshot.Providers[target.ProviderID]
		if provider.Network != nil && provider.Network.CredentialID != "" {
			ids = append(ids, provider.Network.CredentialID)
		}
		for _, slot := range provider.Slots {
			if slot.CredentialID != nil {
				ids = append(ids, *slot.CredentialID)
			}
		}
	}
	ineligible, err := release.ReadIneligible(ctx, q, ids)
	if err != nil {
		return nil, err
	}
	return func(id string) routing.Eligibility { return ineligible[id] }, nil
}
