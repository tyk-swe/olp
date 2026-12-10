package routes

import (
	"context"

	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/platform/database"
	"github.com/tyk-swe/olp/internal/routing"
)

type DraftPlan struct {
	ID               string
	Slug             string
	ETag             string
	ProjectID        *string
	operations       []string
	overallTimeoutMS int
	maxAttempts      int
	Targets          []routing.PublishedTarget
	fidelity         []byte
	behavior         []byte
}

func ReadDraftPlan(ctx context.Context, q database.Queryer, id string) (DraftPlan, error) {
	d, err := loadDraft(ctx, q, id, false)
	if err != nil {
		return DraftPlan{}, err
	}
	return d.DraftPlan, nil
}

func (d DraftPlan) ValidateFidelity() error {
	if _, err := routing.DecodeFidelity(d.fidelity); err != nil {
		return problem.Invalid("fidelity", err.Error())
	}
	return nil
}

func (d DraftPlan) routingRoute(id string) (routing.Route, error) {
	fidelity, err := routing.DecodeFidelity(d.fidelity)
	if err != nil {
		return routing.Route{}, problem.Invalid("fidelity", err.Error())
	}
	behavior, err := routing.DecodeBehavior(d.behavior)
	if err != nil {
		return routing.Route{}, err
	}
	var targets []routing.Target
	for _, t := range d.Targets {
		targets = append(targets, routing.Target{ID: t.ID, ProviderID: t.ProviderID, ProviderModel: t.ProviderModel, Priority: t.Priority, Weight: t.Weight, Timeout: t.TimeoutMS, RoutingID: t.ProviderModelID, Tags: t.Tags, Shadow: t.Shadow})
	}
	return routing.Route{
		ID: id, RoutingID: id, Slug: d.Slug, ProjectID: d.ProjectID, Fidelity: fidelity, Operations: d.operations,
		OverallTimeout: int64(d.overallTimeoutMS), MaxAttempts: d.maxAttempts, Targets: targets, Behavior: behavior,
	}, nil
}

func (d DraftPlan) PlanningRoute(ctx context.Context, q database.Queryer, id string) (routing.Route, error) {
	route, err := d.routingRoute(id)
	if err != nil {
		return routing.Route{}, err
	}
	policy, _, err := loadPolicy(ctx, q, "route-draft", d.ID, false)
	if err != nil {
		return routing.Route{}, err
	}
	route.Policy = policy
	return route, nil
}

func TargetProviderNames(ctx context.Context, q database.Queryer, targets []routing.PublishedTarget) (map[string]string, error) {
	live, err := resolveTargets(ctx, q, targets, nil)
	if err != nil {
		return nil, err
	}
	names := make(map[string]string, len(live))
	for id, target := range live {
		names[id] = target.ProviderName
	}
	return names, nil
}
