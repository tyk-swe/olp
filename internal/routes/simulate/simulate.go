package simulate

import (
	"cmp"
	"context"
	"encoding/json"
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
	"github.com/tyk-swe/olp/internal/release"
	"github.com/tyk-swe/olp/internal/routes"
	"github.com/tyk-swe/olp/internal/routing"
	"github.com/tyk-swe/olp/internal/usage/measurements"
	"github.com/tyk-swe/olp/internal/usage/signals"
)

type simulationOptions struct {
	Surface              string               `json:"surface"`
	Mode                 string               `json:"mode"`
	Seed                 string               `json:"seed"`
	Preferences          *routing.Preferences `json:"preferences"`
	EstimatedInputTokens *int64               `json:"estimated_input_tokens"`
	MaxOutputTokens      *int64               `json:"max_output_tokens"`
	Dialect              string               `json:"dialect"`
	ClientContract       string               `json:"client_contract"`
	SemanticHeaders      map[string]string    `json:"semantic_headers" httpwire:"nonnull"`
	QuerySettings        map[string]string    `json:"query_settings" httpwire:"nonnull"`
	APIKeyID             *string              `json:"api_key_id"`
	Attribution          map[string]string    `json:"attribution"`
	ClassifierLabels     map[string]string    `json:"classifier_labels"`
}

type simulationInput struct {
	simulationOptions
	Operation     string          `json:"operation"`
	Request       json.RawMessage `json:"request"`
	modelSuffix   string
	requestedSlug string
}

func (input simulationInput) validate() error {
	if err := validTuple(input.Operation, input.Surface, input.Mode); err != nil {
		return err
	}
	if err := input.Preferences.Validate("preferences"); err != nil {
		return err
	}
	if len(input.Seed) > 256 {
		return problem.Invalid("seed", "Use at most 256 characters.")
	}
	return validSimulationLabels(input)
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

type simulationRequest struct {
	simulationOptions
	Operation map[string]json.RawMessage `json:"operation"`
}

func (req simulationRequest) unpack() (string, simulationInput, error) {
	operation := "generation"
	if raw, ok := req.Operation["operation"]; ok {
		if err := json.Unmarshal(raw, &operation); err != nil {
			return "", simulationInput{}, problem.Invalid("operation.operation", "Use an operation name.")
		}
	}
	input := simulationInput{simulationOptions: req.simulationOptions, Operation: operation, Request: req.Operation["request"]}
	if err := input.validate(); err != nil {
		return "", simulationInput{}, err
	}
	var request struct {
		Route string `json:"route"`
		Model string `json:"model"`
	}
	if len(input.Request) != 0 && json.Unmarshal(input.Request, &request) != nil {
		return "", simulationInput{}, problem.Invalid("operation.request", "Use a request object.")
	}
	var route string
	if raw, present := req.Operation["route"]; present && json.Unmarshal(raw, &route) != nil {
		return "", simulationInput{}, problem.Invalid("operation.route", "Name the route to simulate.")
	}
	slug := cmp.Or(route, request.Route, request.Model)
	if !ids.ValidRouteSlug(slug) {
		return "", simulationInput{}, problem.Invalid("operation.request.route", "Name the route to simulate.")
	}
	return slug, input, nil
}

func (s *Server) simulateRouting(r *http.Request, p authz.Principal) (httpkit.Reply, error) {
	var request simulationRequest
	if err := httpkit.DecodeUnique(r, &request); err != nil {
		return httpkit.Reply{}, err
	}
	slug, input, err := request.unpack()
	if err != nil {
		return httpkit.Reply{}, err
	}
	ctx := r.Context()
	tx, err := s.access.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return httpkit.Reply{}, err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	snapshot, err := release.ReadPublished(ctx, tx)
	if err != nil {
		return httpkit.Reply{}, database.NotFoundOr(err)
	}
	route, suffix, ok := snapshot.ResolveRoute(slug)
	if !ok || (ids.IsWildcardRouteSlug(route.Slug) && suffix == "") {
		return httpkit.Reply{}, problem.NotFound
	}
	input.modelSuffix = suffix
	input.requestedSlug = slug
	if err := p.Project(route.ProjectID, authz.View); err != nil {
		return httpkit.Reply{}, err
	}
	decisions, err := s.preview(r, tx, p, snapshot, route, input)
	if err != nil {
		return httpkit.Reply{}, err
	}
	return httpkit.OK(decisions), nil
}

func (s *Server) preview(r *http.Request, tx pgx.Tx, p authz.Principal, snapshot *routing.Snapshot, named routing.Route, input simulationInput) ([]inspectedDecision, error) {
	authority, err := s.inspectionKey(r, tx, p, input.APIKeyID, named)
	if err != nil {
		return nil, err
	}
	inputs, err := s.routingInputs(r, tx)
	if err != nil {
		return nil, err
	}
	ctx := r.Context()
	now := time.Now()
	state := simulationState{
		ctx: ctx, inputs: inputs, now: now, authority: authority,
		supply: s.config.Supply, unhealthy: s.unhealthyProviders(ctx, now),
		loadEligibility: func(route routing.Route) (func(string) routing.Eligibility, error) {
			return routeCredentialEligibility(ctx, tx, snapshot, route)
		},
	}
	return s.explain(&state, snapshot, named, input)
}

func (s *Server) unhealthyProviders(ctx context.Context, now time.Time) func(string) bool {
	if s.config.Fleet == nil {
		return nil
	}
	circuits, err := s.config.Fleet.Circuits(ctx, now)
	if err != nil || len(circuits) == 0 {
		return nil
	}
	return func(providerID string) bool { _, open := circuits[providerID]; return open }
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
	return measurements.Load(r.Context(), q, time.Now())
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
