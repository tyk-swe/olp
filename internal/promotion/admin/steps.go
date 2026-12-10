package admin

import (
	"context"
	"errors"
	"net/http"
	"slices"

	"github.com/jackc/pgx/v5"
	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/access/contract"
	"github.com/tyk-swe/olp/internal/platform/database"
	"github.com/tyk-swe/olp/internal/promotion"
	"github.com/tyk-swe/olp/internal/promotion/agents"
	"github.com/tyk-swe/olp/internal/promotion/code"
	"github.com/tyk-swe/olp/internal/promotion/guardrail"
	"github.com/tyk-swe/olp/internal/promotion/identity"
	"github.com/tyk-swe/olp/internal/promotion/install"
	"github.com/tyk-swe/olp/internal/promotion/mcp"
	"github.com/tyk-swe/olp/internal/promotion/org"
	"github.com/tyk-swe/olp/internal/promotion/pricing"
	"github.com/tyk-swe/olp/internal/promotion/project"
	"github.com/tyk-swe/olp/internal/promotion/provider"
	"github.com/tyk-swe/olp/internal/promotion/retrieval"
	"github.com/tyk-swe/olp/internal/promotion/route"
	"github.com/tyk-swe/olp/internal/promotion/sink"
)

type prepared struct {
	workload     identity.Prepared
	servers      mcp.Prepared
	publications agents.Prepared
}

func (s server) planners(d sections, names promotion.Names, bindings promotion.Bindings) []promotion.Planner {
	return []promotion.Planner{
		install.Planner(d.installation),
		org.Planner(d.organizations),
		project.Planner(d.projects, names),
		identity.Planner(d.identity),
		provider.Planner(d.providers, bindings, s.providers),
		route.Planner(d.routes, names),
		pricing.Planner(d.pricing, names),
		sink.Planner(d.sinks, names, bindings, s.vault),
		guardrail.Planner(d.guardrails, names),
		mcp.Planner(d.servers, names, bindings, s.vault),
		retrieval.Planner(d.retrieval),
		agents.Planner(d.publications, names, bindings),
		code.SectionPlanner(d.code, s.providers),
	}
}

func (s server) applySections(r *http.Request, tx pgx.Tx, p authz.Principal, d desired, ready prepared) error {
	ctx := r.Context()
	for _, step := range []promotion.Applier{
		install.MFAApplier(d.installation),
		org.Applier(d.organizations),
		install.TimeZoneApplier(d.installation),
		install.BudgetApplier(d.installation),
		project.PlacementApplier(d.projects),
	} {
		if err := step(ctx, tx, p); err != nil {
			return err
		}
	}
	directory, err := project.ReadDirectory(ctx, tx)
	if err != nil {
		return err
	}
	for _, step := range s.appliers(d, ready, r, directory) {
		if err := step(ctx, tx, p); err != nil {
			return err
		}
	}
	return nil
}

func (s server) appliers(d desired, ready prepared, r *http.Request, directory promotion.Directory) []promotion.Applier {
	return []promotion.Applier{
		project.PolicyApplier(d.projects, directory),
		identity.SCIMApplier(d.identity, s.identity, directory),
		provider.Applier(d.providers, d.bindings, s.providers, directory),
		route.Applier(d.routes, directory),
		route.TemplateApplier(d.routes, directory),
		pricing.Applier(d.pricing, s.normalizer, directory),
		route.GroupApplier(d.routes, directory),
		sink.Applier(d.sinks, d.bindings, s.vault, directory),
		guardrail.CredentialApplier(d.guardrails, d.bindings, s.vault, directory),
		guardrail.GuardrailApplier(d.guardrails, directory),
		guardrail.PolicyApplier(d.guardrails, directory),
		project.CatalogApplier(d.projects),
		code.ApplierWithDirectory(d.code, s.providers, directory),
		mcp.Applier(d.servers, d.bindings, ready.servers, s.vault, directory),
		retrieval.Applier(d.retrieval, directory),
		agents.Applier(d.publications, d.bindings, ready.publications, s.publications, directory),
		guardrail.ToolsetApplier(d.guardrails, directory),
		identity.WorkloadApplier(d.identity, ready.workload, s.identity, directory),
		project.TemplateApplier(d.projects),
		identity.SAMLApplier(d.identity, s.identity, r),
	}
}

func evaluate(ctx context.Context, q database.Queryer, directory promotion.Directory, d desired) (contract.ConfigurationPlanResponse, error) {
	items, err := planned(ctx, q, directory, d.planners)
	if err != nil {
		return contract.ConfigurationPlanResponse{}, err
	}
	drift, err := drifted(ctx, q, directory, d.expected)
	if err != nil {
		return contract.ConfigurationPlanResponse{}, err
	}
	return promotion.Result(d.digest, slices.Concat(items, drift)), nil
}

func applicable(ctx context.Context, q database.Queryer, directory promotion.Directory, d desired) (contract.ConfigurationPlanResponse, error) {
	result, err := evaluate(ctx, q, directory, d)
	if err != nil {
		return contract.ConfigurationPlanResponse{}, err
	}
	if len(result.Conflicts) == 0 && len(result.Blockers) == 0 {
		return result, nil
	}
	return contract.ConfigurationPlanResponse{}, refusedPlan(result)
}

func applyConflict(plan contract.ConfigurationPlanResponse, err error) error {
	conflict, ok := errors.AsType[promotion.ConflictError](err)
	if !ok {
		return err
	}
	return refusedPlan(contract.ConfigurationPlanResponse{
		Digest:    plan.Digest,
		Actions:   plan.Actions,
		Blockers:  plan.Blockers,
		Conflicts: promotion.Result(plan.Digest, []promotion.Item{conflict.Item}).Conflicts,
	})
}

func refusedPlan(plan contract.ConfigurationPlanResponse) notApplicable {
	return notApplicable{
		Type:                      "https://openllmproxy.dev/problems/configuration_not_applicable",
		Title:                     http.StatusText(http.StatusConflict),
		Status:                    http.StatusConflict,
		Detail:                    "The artifact cannot be applied while conflicts or blockers remain.",
		ConfigurationPlanResponse: plan,
	}
}

func planned(ctx context.Context, q database.Queryer, directory promotion.Directory, planners []promotion.Planner) ([]promotion.Item, error) {
	batches, err := promotion.TryMap(planners, func(planner promotion.Planner) ([]promotion.Item, error) {
		if planner.Plan == nil {
			return nil, nil
		}
		return planner.Plan(ctx, q, directory)
	})
	if err != nil {
		return nil, err
	}
	return slices.Concat(batches...), nil
}

func drifted(ctx context.Context, q database.Queryer, directory promotion.Directory, expected *string) ([]promotion.Item, error) {
	if expected == nil {
		return nil, nil
	}
	current, err := readSections(ctx, q, directory)
	if err != nil {
		return nil, err
	}
	document, err := current.render(nil)
	if err != nil {
		return nil, err
	}
	digest, err := promotion.Digest(document, current.draftVersions)
	if err != nil {
		return nil, err
	}
	if digest == *expected {
		return nil, nil
	}
	return []promotion.Item{promotion.Conflict(contract.ConfigurationPlanItemKindConfiguration, "expected_digest", "configuration_changed")}, nil
}
