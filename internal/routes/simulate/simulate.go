package simulate

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/access/httpkit"
	"github.com/tyk-swe/olp/internal/connectors"
	"github.com/tyk-swe/olp/internal/domain/ids"
	"github.com/tyk-swe/olp/internal/domain/operations/registry"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/platform/database"
	"github.com/tyk-swe/olp/internal/platform/httpwire"
	"github.com/tyk-swe/olp/internal/release"
	"github.com/tyk-swe/olp/internal/routes"
	"github.com/tyk-swe/olp/internal/routing"
	"github.com/tyk-swe/olp/internal/usage/signals"
)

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
	SemanticHeaders      map[string]string    `json:"semantic_headers" httpwire:"nonnull"`
	QuerySettings        map[string]string    `json:"query_settings" httpwire:"nonnull"`
	APIKeyID             *string              `json:"api_key_id"`
	Attribution          map[string]string    `json:"attribution"`
	ClassifierLabels     map[string]string    `json:"classifier_labels"`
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
	if registry.Catalog().Supports(operation, surface, mode) || operation == "generation" && surface == "native" && (mode == "unary" || mode == "streaming") {
		return nil
	}
	if !routes.SupportsOperation(operation) {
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
	d, err := routes.ReadDraftPlan(r.Context(), s.access.Pool, id)
	if err != nil {
		return httpkit.Reply{}, err
	}
	if err := p.Project(d.ProjectID, authz.View); err != nil {
		return httpkit.Reply{}, err
	}
	if err := d.ValidateFidelity(); err != nil {
		return httpkit.Reply{}, err
	}
	names, err := routes.TargetProviderNames(r.Context(), s.access.Pool, d.Targets)
	if err != nil {
		return httpkit.Reply{}, err
	}
	routingID := d.ID
	if err = s.access.Pool.QueryRow(r.Context(), "SELECT id::text FROM olp.routes WHERE slug=$1", d.Slug).Scan(&routingID); err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return httpkit.Reply{}, err
	}
	tx, err := s.access.Pool.BeginTx(r.Context(), pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return httpkit.Reply{}, err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(r.Context())) }()
	snapshot, err := release.ReadSnapshot(r.Context(), tx)
	if err != nil {
		return httpkit.Reply{}, err
	}
	route, err := d.PlanningRoute(r.Context(), tx, routingID)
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
	targets := make([]simulatedDraftTarget, 0, len(decisions))
	for _, decision := range decisions {
		var name string
		for _, t := range d.Targets {
			if t.ID == decision.TargetID {
				name = t.ProviderName
				if current, ok := names[t.ProviderModelID]; ok {
					name = current
				}
				break
			}
		}
		targets = append(targets, simulatedDraftTarget{
			ProviderName: name,
			Decision:     decision,
		})
	}
	return httpkit.OK(simulatedDraftReply{
		Seed: input.Seed, Operation: input.Operation, Surface: input.Surface, Mode: input.Mode,
		Targets: targets, GatewayExecution: named.GatewayExecution, Selectors: named.Selectors,
		Affinity: named.Affinity, Legs: explained.Legs[1:], Fallbacks: explained.Fallbacks,
	}), nil
}

type simulatedDraftTarget struct {
	ProviderName string            `json:"provider_name"`
	Decision     inspectedDecision `json:"decision"`
}

type simulatedDraftReply struct {
	Seed             string                      `json:"deterministic_seed"`
	Operation        string                      `json:"operation"`
	Surface          string                      `json:"surface"`
	Mode             string                      `json:"mode"`
	Targets          []simulatedDraftTarget      `json:"targets"`
	GatewayExecution *routing.WorkflowCapability `json:"gateway_execution,omitempty"`
	Selectors        []routing.SelectorOutcome   `json:"selectors"`
	Affinity         *simulatedAffinity          `json:"affinity"`
	Legs             []simulatedLeg              `json:"legs"`
	Fallbacks        []routing.FallbackStep      `json:"fallbacks"`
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
	SemanticHeaders      map[string]string          `json:"semantic_headers" httpwire:"nonnull"`
	QuerySettings        map[string]string          `json:"query_settings" httpwire:"nonnull"`
	Attribution          map[string]string          `json:"attribution"`
	ClassifierLabels     map[string]string          `json:"classifier_labels"`
}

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
	if !ids.ValidRouteSlug(slug) {
		return httpkit.Reply{}, problem.Invalid("operation.request.route", "Name the route to simulate.")
	}
	tx, err := s.access.Pool.BeginTx(r.Context(), pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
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

func (s *Server) routingInputs(r *http.Request, q database.Queryer) (*signals.Inputs, error) {
	if s.config.Inputs != nil {
		return s.config.Inputs(), nil
	}
	return signals.Load(r.Context(), q, time.Now())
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
