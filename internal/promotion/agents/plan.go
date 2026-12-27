package agents

import (
	"context"
	"errors"
	"maps"
	"slices"

	"github.com/tyk-swe/olp/internal/access/contract"
	"github.com/tyk-swe/olp/internal/agents/publications"
	"github.com/tyk-swe/olp/internal/domain/agent"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/platform/database"
	"github.com/tyk-swe/olp/internal/promotion"
)

const planDetail = "Promote reviewed immutable configuration only; execution metadata and secrets remain local."

type slot struct {
	ref            *promotion.Ref
	desired, prior *agent.Draft
}

func Planner(desired []Publication, names promotion.Names, bindings promotion.Bindings) promotion.Planner {
	if len(desired) == 0 {
		return promotion.Planner{}
	}
	var refs []promotion.Ref
	for _, publication := range desired {
		refs = append(refs, publication.refs()...)
	}
	return promotion.Planner{
		Claims: promotion.BearerClaims(refs),
		Plan: func(ctx context.Context, q database.Queryer, directory promotion.Directory) ([]promotion.Item, error) {
			labels, err := currentLabels(ctx, q, desired)
			if err != nil {
				return nil, err
			}
			var items []promotion.Item
			for _, publication := range desired {
				batch, err := planPublication(ctx, q, names, directory, bindings, publication, labels)
				if err != nil {
					return nil, err
				}
				items = append(items, batch...)
			}
			return items, nil
		},
	}
}

func planPublication(ctx context.Context, q database.Queryer, names promotion.Names, directory promotion.Directory, bindings promotion.Bindings, publication Publication, labels []publications.PromptLabel) ([]promotion.Item, error) {
	key := publication.key()
	projectID, present := directory.ID(publication.Project)
	if !present && !names.Project(publication.Project) {
		return []promotion.Item{promotion.Conflict(kind, key, "The owning project is not declared or present.")}, nil
	}
	current, err := findPresent(ctx, q, projectID, present, publication)
	if err != nil {
		return nil, err
	}
	previous, err := publishedDefinition(ctx, q, current)
	if err != nil {
		return nil, err
	}
	credentials := publication.Kind.bearers()
	var items []promotion.Item
	for index, s := range []slot{{credentials.Credential, &publication.Draft, draftOf(current)}, {credentials.PublishedCredential, publication.Published, previous}} {
		required := index != 1 || !credentials.shared()
		if required && s.ref != nil && bindings[*s.ref] == nil && !reusableCredential(s.prior, s.desired) {
			items = append(items, promotion.Blocker(kind, key, "Supply the destination agent bearer credential binding for the declared definition."))
		}
	}
	blocked, err := referencesBlocked(ctx, q, publication, current, referenceProject(projectID, present))
	if err != nil {
		return nil, err
	}
	if blocked {
		items = append(items, promotion.Blocker(kind, key, "Rebind missing immutable destination references explicitly."))
	}
	return append(items, promotion.Item{Kind: kind, Key: key, Action: actionOf(current, previous, publication, bindings, labels), Detail: planDetail}), nil
}

func referencesBlocked(ctx context.Context, q database.Queryer, publication Publication, current *agent.Publication, projectID string) (bool, error) {
	retained, err := retainedDigests(ctx, q, current)
	if err != nil {
		return false, err
	}
	for index, definition := range publication.definitions() {
		digest := exportedDigest(definition)
		if (index == 0 && current != nil && digest == exportedDigest(current.Draft)) || (index > 0 && slices.Contains(retained, digest)) {
			continue
		}
		err := publications.ValidateReferences(ctx, q, publication.Kind.name(), placed(definition, projectID))
		if _, expected := errors.AsType[*problem.Problem](err); expected {
			return true, nil
		}
		if err != nil {
			return false, err
		}
	}
	return false, nil
}

func actionOf(current *agent.Publication, previous *agent.Draft, publication Publication, bindings promotion.Bindings, labels []publications.PromptLabel) contract.ConfigurationPlanItemAction {
	if current == nil {
		return contract.ConfigurationPlanItemActionCreate
	}
	rebinds := slices.ContainsFunc(publication.refs(), func(ref promotion.Ref) bool { return bindings[ref] != nil })
	if rebinds || !sameDefinition(exportOptional(previous), publication.Published) || !sameLabels(labels, current, publication) || exportedDigest(current.Draft) != exportedDigest(publication.Draft) {
		return contract.ConfigurationPlanItemActionReplace
	}
	return contract.ConfigurationPlanItemActionReuse
}

func sameDefinition(a, b *agent.Draft) bool {
	if a == nil || b == nil {
		return a == b
	}
	return agent.DraftDigest(agent.NormalizeDraft(*a)) == agent.DraftDigest(agent.NormalizeDraft(*b))
}

func currentLabels(ctx context.Context, q database.Queryer, desired []Publication) ([]publications.PromptLabel, error) {
	if !slices.ContainsFunc(desired, func(p Publication) bool { _, ok := p.Kind.(Prompt); return ok }) {
		return nil, nil
	}
	return publications.ReadActivePromptLabels(ctx, q)
}

func sameLabels(labels []publications.PromptLabel, current *agent.Publication, desired Publication) bool {
	if current == nil {
		return len(desired.labels()) == 0
	}
	active, err := labelsOf(labels, current.ID)
	return err == nil && maps.EqualFunc(active, desired.labels(), func(a, b agent.Draft) bool { return exportedDigest(a) == exportedDigest(b) })
}

func reusableCredential(prior, next *agent.Draft) bool {
	if prior == nil || next == nil || prior.Agent == nil || next.Agent == nil || prior.Agent.Endpoint != next.Agent.Endpoint || prior.Agent.CredentialID == nil {
		return false
	}
	before, after := prior.Agent.OAuth, next.Agent.OAuth
	priorEntra := before != nil && before.EntraOBO != nil
	if priorEntra != (after != nil && after.EntraOBO != nil) {
		return false
	}
	return !priorEntra || (before.ClientID == after.ClientID && before.TokenEndpoint == after.TokenEndpoint && before.EntraOBO.Issuer == after.EntraOBO.Issuer)
}

func findPresent(ctx context.Context, q database.Queryer, projectID string, present bool, publication Publication) (*agent.Publication, error) {
	if !present {
		return nil, nil
	}
	return find(ctx, q, projectID, publication, false)
}

func find(ctx context.Context, q database.Queryer, projectID string, publication Publication, lock bool) (*agent.Publication, error) {
	id, found, err := publications.ActiveID(ctx, q, projectID, publication.Kind.name(), publication.Draft.Name)
	if err != nil || !found {
		return nil, err
	}
	return publications.Load(ctx, q, id, publication.Kind.name(), lock)
}

func publishedDefinition(ctx context.Context, q database.Queryer, current *agent.Publication) (*agent.Draft, error) {
	if current == nil || current.RevisionID == nil {
		return nil, nil
	}
	revision, err := publications.LoadRevision(ctx, q, current.ID, *current.RevisionID)
	if err != nil {
		return nil, err
	}
	return &revision.Definition, nil
}

func retainedDigests(ctx context.Context, q database.Queryer, current *agent.Publication) ([]string, error) {
	if current == nil {
		return nil, nil
	}
	definitions, err := publications.RevisionDefinitions(ctx, q, current.ID)
	if err != nil {
		return nil, err
	}
	return promotion.Map(definitions, exportedDigest), nil
}

func draftOf(current *agent.Publication) *agent.Draft {
	if current == nil {
		return nil
	}
	return &current.Draft
}

func referenceProject(projectID string, present bool) string {
	if !present {
		return placeholderProject
	}
	return projectID
}
