package routes

import (
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/routing"
)

func (d *draft) routingRoute() (routing.Route, error) {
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
		ID: d.ID, RoutingID: d.ID, Slug: d.Slug, ProjectID: d.ProjectID, Fidelity: fidelity, Operations: d.operations,
		OverallTimeout: int64(d.overallTimeoutMS), MaxAttempts: d.maxAttempts, Targets: targets, Behavior: behavior,
	}, nil
}
