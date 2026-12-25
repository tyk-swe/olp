package routes

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strconv"

	"github.com/jackc/pgx/v5"

	"github.com/tyk-swe/olp/internal/connectors"
	"github.com/tyk-swe/olp/internal/domain/ids"
	"github.com/tyk-swe/olp/internal/domain/operations/registry"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/domain/retained"
	"github.com/tyk-swe/olp/internal/platform/database"
	"github.com/tyk-swe/olp/internal/routing"
)

type TargetInput struct {
	ProviderID      *string         `json:"provider_id"`
	ProviderModel   *string         `json:"provider_model"`
	ProviderModelID *string         `json:"provider_model_id"`
	Priority        int             `json:"priority"`
	Weight          int64           `json:"weight"`
	TimeoutMS       int             `json:"timeout_ms"`
	Tags            []string        `json:"tags,omitempty"`
	Shadow          *routing.Shadow `json:"shadow,omitempty"`
}

type DraftInput struct {
	routing.Behavior
	Slug             string          `json:"slug"`
	Operations       []string        `json:"operations"`
	OverallTimeoutMS int             `json:"overall_timeout_ms"`
	MaxAttempts      int             `json:"max_attempts"`
	Targets          []TargetInput   `json:"targets"`
	Fidelity         json.RawMessage `json:"fidelity,omitempty"`
	ProjectID        *string         `json:"project_id"`
}

func SameProject(a, b *string) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}

func positiveOr[T int | int64](value, fallback T) T {
	if value > 0 {
		return value
	}
	return fallback
}

func NormalizeOperations(operations []string) []string {
	if len(operations) == 0 {
		return []string{"generation"}
	}
	return slices.Compact(slices.Sorted(slices.Values(operations)))
}

func (in DraftInput) attemptBudget() int {
	if in.MaxAttempts > 0 {
		return in.MaxAttempts
	}
	if in.Passthrough != nil || slices.Contains(in.Operations, routing.PassthroughOperation) {
		return 1
	}
	return 2
}

func PrepareDraft(ctx context.Context, q database.Queryer, in DraftInput, projectID *string, existing []routing.PublishedTarget, exposure *bool) (DraftContent, error) {
	if !ids.ValidRouteSlug(in.Slug) {
		return DraftContent{}, problem.Invalid("slug", "Use 1–256 letters, digits, slashes, dots, underscores, colons, @, or hyphens, starting with a letter or digit, optionally ending with /*.")
	}
	for _, op := range in.Operations {
		if !SupportsOperation(op) {
			return DraftContent{}, problem.Fail(422, "operation_unavailable", "The "+op+" operation is not available in this release.")
		}
	}
	timeout := positiveOr(in.OverallTimeoutMS, 60000)
	if timeout > maxTimeoutMS {
		return DraftContent{}, problem.Invalid("overall_timeout_ms", "Use a timeout from 1 to 3600000 milliseconds.")
	}
	attempts := in.attemptBudget()
	if attempts > maxAttempts {
		return DraftContent{}, problem.Invalid("max_attempts", "Use an attempt budget from 1 to 32767.")
	}
	fidelity, err := routing.DeclaredFidelity(in.Fidelity, in.Operations, in.Passthrough != nil)
	if err != nil {
		return DraftContent{}, problem.Invalid("fidelity", err.Error())
	}
	encoded, err := json.Marshal(fidelity)
	if err != nil {
		return DraftContent{}, err
	}
	targets, err := validateDraftTargets(ctx, q, in.Slug, in.Targets, timeout, projectID, existing)
	if err != nil {
		return DraftContent{}, err
	}
	content := DraftContent{
		Slug: in.Slug, Operations: NormalizeOperations(in.Operations), OverallTimeoutMS: timeout, MaxAttempts: attempts,
		Targets: targets, Fidelity: encoded, Behavior: in.Behavior, ExposeUpstreamModels: exposure,
	}
	if err := validateDraftBehavior(content.routingRoute("", "", projectID, fidelity)); err != nil {
		return DraftContent{}, err
	}
	if err := reserveOrdinarySlug(ctx, q, in.Slug); err != nil {
		return DraftContent{}, err
	}
	return content, nil
}

func targetDedupKey(providerModelID, providerID, providerModel string) string {
	if providerModelID != "" {
		return providerModelID
	}
	return providerID + "\x00" + providerModel
}

func validateDraftTargets(ctx context.Context, q database.Queryer, slug string, inputs []TargetInput, timeout int, projectID *string, existing []routing.PublishedTarget) ([]routing.PublishedTarget, error) {
	if len(inputs) == 0 || len(inputs) > maxTargets {
		return nil, problem.Invalid("targets", "Use 1–64 targets.")
	}
	previous := map[string]string{}
	for _, t := range existing {
		previous[targetDedupKey(t.ProviderModelID, t.ProviderID, t.ProviderModel)] = t.ID
	}
	targets := make([]routing.PublishedTarget, 0, len(inputs))
	seen := map[string]bool{}
	for i, t := range inputs {
		if t.Priority < 0 || t.Priority > maxPriority {
			return nil, problem.Invalid("targets.priority", "Use a priority from 0 to 32767.")
		}
		weight := positiveOr(t.Weight, 100)
		if weight > maxTargetWeight {
			return nil, problem.Invalid("targets.weight", "Use a weight from 1 to 1000000.")
		}
		targetTimeout := positiveOr(t.TimeoutMS, timeout)
		if targetTimeout > timeout {
			return nil, problem.Invalid("targets.timeout_ms", "Use a target timeout from 1 millisecond up to the overall timeout.")
		}
		if !routing.ValidTargetTags(t.Tags) {
			return nil, problem.Invalid("targets.tags", "Use up to 8 distinct tags of lowercase letters, digits, underscores or hyphens.")
		}
		if t.Shadow != nil {
			if err := t.Shadow.Validate(); err != nil {
				return nil, err
			}
		}
		model, err := lookupDraftTarget(ctx, q, slug, t, projectID, i)
		if err != nil {
			return nil, err
		}
		key := targetDedupKey(model.id, model.providerID, model.upstream)
		if seen[key] {
			return nil, problem.Invalid("targets", "Each provider model may appear once per route.")
		}
		seen[key] = true
		id, known := previous[key]
		if !known {
			id = ids.New()
		}
		targets = append(targets, routing.PublishedTarget{
			ID: id, ProviderModelID: model.id, ProviderID: model.providerID,
			ProviderName: model.providerName, ProviderModel: model.upstream,
			Priority: t.Priority, Weight: weight, TimeoutMS: int64(targetTimeout),
			Position: i, Tags: sortedTags(t.Tags), Shadow: t.Shadow,
		})
	}
	if slices.IndexFunc(targets, func(t routing.PublishedTarget) bool { return t.Shadow == nil }) < 0 {
		return nil, problem.Invalid("targets", "Declare at least one target that serves callers rather than shadowing them.")
	}
	return targets, nil
}

type draftModel struct {
	id, providerID, providerName, upstream string
	projectID                              *string
}

func lookupDraftTarget(ctx context.Context, q database.Queryer, slug string, t TargetInput, projectID *string, i int) (draftModel, error) {
	var model draftModel
	var err error
	wildcardRoute := ids.IsWildcardRouteSlug(slug)
	if t.ProviderModelID != nil && (t.ProviderID != nil || t.ProviderModel != nil) {
		return draftModel{}, problem.Invalid("targets."+strconv.Itoa(i), "Specify either provider_model_id or provider_id with provider_model, not both.")
	}
	if t.ProviderModelID == nil && t.ProviderID != nil && wildcardRoute && (t.ProviderModel == nil || *t.ProviderModel == "" || routing.IsWildcardTargetPattern(*t.ProviderModel)) {
		pattern := "*"
		if t.ProviderModel != nil && *t.ProviderModel != "" {
			pattern = *t.ProviderModel
		}
		if !routing.ValidWildcardTargetPattern(pattern) {
			return draftModel{}, problem.Invalid("targets."+strconv.Itoa(i)+".provider_model", "Use * or a valid upstream model prefix ending in *.")
		}
		if model.providerID, err = ids.Parse(*t.ProviderID); err != nil {
			return draftModel{}, problem.Invalid("targets.provider_id", "Use a provider identifier.")
		}
		err = q.QueryRow(ctx, "SELECT name,project_id::text FROM olp.providers WHERE id=$1 FOR KEY SHARE", model.providerID).Scan(&model.providerName, &model.projectID)
		if errors.Is(err, pgx.ErrNoRows) {
			return draftModel{}, problem.Invalid("targets."+strconv.Itoa(i)+".provider_id", "Target "+strconv.Itoa(i)+" names a provider this installation does not know.")
		}
		if err != nil {
			return draftModel{}, err
		}
		if model.projectID != nil && !SameProject(model.projectID, projectID) {
			return draftModel{}, problem.Fail(422, "target_project_mismatch", "Target "+strconv.Itoa(i)+" belongs to a different project than the draft.")
		}
		model.upstream = pattern
		return model, nil
	}
	switch {
	case t.ProviderModelID != nil:
		if model.id, err = ids.Parse(*t.ProviderModelID); err != nil {
			return draftModel{}, problem.Invalid("targets.provider_model_id", "Use a provider model identifier.")
		}
		err = q.QueryRow(ctx, "SELECT p.id::text,p.name,m.upstream_model,p.project_id::text FROM olp.provider_models m JOIN olp.providers p ON p.id=m.provider_id WHERE m.id=$1 FOR KEY SHARE OF p, m", model.id).Scan(&model.providerID, &model.providerName, &model.upstream, &model.projectID)
	case t.ProviderID != nil && t.ProviderModel != nil:
		if routing.IsWildcardTargetPattern(*t.ProviderModel) {
			return draftModel{}, problem.Invalid("targets."+strconv.Itoa(i)+".provider_model", "Wildcard target patterns require a wildcard prefix route.")
		}
		if model.providerID, err = ids.Parse(*t.ProviderID); err != nil {
			return draftModel{}, problem.Invalid("targets.provider_id", "Use a provider identifier.")
		}
		err = q.QueryRow(ctx, "SELECT m.id::text,p.name,m.upstream_model,p.project_id::text FROM olp.provider_models m JOIN olp.providers p ON p.id=m.provider_id WHERE p.id=$1 AND m.upstream_model=$2 FOR KEY SHARE OF p, m", model.providerID, *t.ProviderModel).Scan(&model.id, &model.providerName, &model.upstream, &model.projectID)
	default:
		return draftModel{}, problem.Invalid("targets", "Name each target by provider_model_id or by provider_id and provider_model.")
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return draftModel{}, problem.Invalid("targets."+strconv.Itoa(i)+".provider_model", "Target "+strconv.Itoa(i)+" names a model this installation does not know.")
	}
	if err != nil {
		return draftModel{}, err
	}
	if model.projectID != nil && !SameProject(model.projectID, projectID) {
		return draftModel{}, problem.Fail(422, "target_project_mismatch", "Target "+strconv.Itoa(i)+" belongs to a different project than the draft.")
	}
	return model, nil
}

func (d DraftContent) routingRoute(id, routingID string, project *string, fidelity routing.RouteFidelity) routing.Route {
	return routing.Route{
		ID: id, RoutingID: routingID, Slug: d.Slug, ProjectID: project, Fidelity: fidelity, Operations: d.Operations,
		OverallTimeout: int64(d.OverallTimeoutMS), MaxAttempts: d.MaxAttempts, Targets: routing.TargetsFromPublished(d.Targets), Behavior: d.Behavior,
	}
}

func validateDraftBehavior(route routing.Route) error {
	if err := route.ValidateCaching(); err != nil {
		return problem.Invalid("cache", err.Error())
	}
	tagged := func(tag string) bool {
		return slices.ContainsFunc(route.Targets, func(t routing.Target) bool { return t.Shadow == nil && slices.Contains(t.Tags, tag) })
	}
	if err := route.Behavior.Validate(route.Slug, tagged); err != nil {
		return err
	}
	if route.ResponsesMCPItems && route.Fidelity.Strict() {
		return problem.Invalid("responses_mcp_items", "Responses MCP items require transformed fidelity.")
	}
	if err := route.ValidatePassthrough(); err != nil {
		return PassthroughAccessError(err)
	}
	return nil
}

func sortedTags(tags []string) []string {
	if len(tags) == 0 {
		return nil
	}
	return slices.Sorted(slices.Values(tags))
}

func reserveOrdinarySlug(ctx context.Context, q database.Queryer, slug string) error {
	var conflict bool
	if err := q.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM olp.code_routes WHERE slug=$1)`, slug).Scan(&conflict); err != nil {
		return err
	}
	if conflict {
		return problem.Invalid("slug", "This slug belongs to a code route.")
	}
	return nil
}

var supportedOperations = connectors.SupportedOperations()

func SupportsOperation(operation string) bool {
	if slices.Contains(supportedOperations, operation) || retained.Operation(operation) {
		return true
	}
	for _, d := range registry.Catalog().Dialects() {
		if d.Operation.ID == operation {
			return true
		}
	}
	return false
}
