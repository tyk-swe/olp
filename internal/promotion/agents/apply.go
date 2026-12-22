package agents

import (
	"context"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/agents/publications"
	agentcontract "github.com/tyk-swe/olp/internal/domain/agent"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/platform/database"
	"github.com/tyk-swe/olp/internal/platform/egress"
	"github.com/tyk-swe/olp/internal/promotion"
	"github.com/tyk-swe/olp/internal/release"
)

type Deps struct {
	promotion.Vault
	Egress *egress.Policy
}

type binder struct {
	query    database.Queryer
	deps     Deps
	project  string
	bindings promotion.Bindings
}

func Applier(desired []Publication, bindings promotion.Bindings, prepared Prepared, deps Deps, directory promotion.Directory) promotion.Applier {
	return func(ctx context.Context, tx pgx.Tx, p authz.Principal) (release.Changes, error) {
		labels, err := currentLabels(ctx, tx, desired)
		if err != nil {
			return release.Changes{}, err
		}
		changed, err := promotion.ApplyEach(slices.SortedStableFunc(slices.Values(desired), toolsetsFirst), func(publication Publication) (bool, error) {
			return apply(ctx, tx, p, directory, bindings, prepared, deps, publication, labels)
		})
		return release.Changes{Authority: changed, Snapshot: changed}, err
	}
}

func toolsetsFirst(a, b Publication) int {
	_, before := a.Kind.(Toolset)
	_, after := b.Kind.(Toolset)
	switch {
	case before != after && before:
		return -1
	case before != after:
		return 1
	case a.Kind.name() != b.Kind.name():
		return strings.Compare(a.Kind.name(), b.Kind.name())
	}
	return byKey(a, b)
}

func apply(ctx context.Context, tx pgx.Tx, p authz.Principal, directory promotion.Directory, bindings promotion.Bindings, prepared Prepared, deps Deps, publication Publication, labels []publications.PromptLabel) (bool, error) {
	projectID, ok := directory.ID(publication.Project)
	if !ok {
		return false, promotion.UnknownProject(publication.Project)
	}
	if err := p.Project(&projectID, authz.Change); err != nil {
		return false, err
	}
	current, err := find(ctx, tx, projectID, publication, true)
	if err != nil {
		return false, err
	}
	stamp, verified := prepared[publication.key()]
	if publication.publishesAgent() && (!verified || stamp != agentETag(current)) {
		return false, promotion.ConflictError{Item: promotion.Conflict(kind, publication.key(), "agent_publication_changed")}
	}
	previous, err := publishedDefinition(ctx, tx, current)
	if err != nil {
		return false, err
	}
	b := binder{query: tx, deps: deps, project: projectID, bindings: bindings}
	draft, err := b.bind(ctx, tx, publication.Draft, publication.Kind.bearers().Credential, draftOf(current))
	if err != nil {
		return false, err
	}
	if err := publications.AuthorizeTrustChange(p, current, draft); err != nil {
		return false, err
	}
	selected, err := b.selection(ctx, tx, p, publication, current, previous, draft)
	if err != nil {
		return false, err
	}
	changed := !sameDefinition(previous, selected) || !sameLabels(labels, current, publication)
	if !changed && sameDefinition(draftOf(current), &draft) {
		return false, nil
	}
	next, err := publications.SaveDraft(ctx, tx, p.UserID(), current, publication.Kind.name(), draft, deps.Egress)
	if err != nil || !changed {
		return false, err
	}
	published, err := selectRevision(ctx, tx, p.UserID(), next, selected)
	if err != nil {
		return false, err
	}
	if err := applyLabels(ctx, tx, p, next, publication, projectID); err != nil {
		return false, err
	}
	return true, publications.SetLatestRevision(ctx, tx, next.ID, published)
}

func (b binder) selection(ctx context.Context, tx pgx.Tx, p authz.Principal, publication Publication, current *agentcontract.Publication, previous *agentcontract.Draft, draft agentcontract.Draft) (*agentcontract.Draft, error) {
	if publication.Published == nil {
		return nil, nil
	}
	definition, err := b.bindPublished(ctx, tx, *publication.Published, publication.Kind.bearers(), draft, previous)
	if err != nil {
		return nil, err
	}
	if err := publications.AuthorizeTrustChange(p, priorOf(current, previous), definition); err != nil {
		return nil, err
	}
	return &definition, nil
}

func selectRevision(ctx context.Context, tx pgx.Tx, actor string, next agentcontract.Publication, selected *agentcontract.Draft) (*string, error) {
	if selected == nil {
		return nil, nil
	}
	revision, err := publishDefinition(ctx, tx, actor, next, *selected)
	return revision.RevisionID, err
}

func applyLabels(ctx context.Context, tx pgx.Tx, p authz.Principal, next agentcontract.Publication, publication Publication, projectID string) error {
	prompt, ok := publication.Kind.(Prompt)
	if !ok {
		return nil
	}
	declared := promotion.Filter(labelNames, func(label string) bool { _, ok := prompt.Labels[label]; return ok })
	labels, err := promotion.TryMap(declared, func(label string) (publications.LabelSelection, error) {
		labeled, err := publishDefinition(ctx, tx, p.UserID(), next, placed(prompt.Labels[label], projectID))
		if err != nil {
			return publications.LabelSelection{}, err
		}
		return publications.LabelSelection{Label: label, RevisionID: *labeled.RevisionID}, nil
	})
	if err != nil {
		return err
	}
	return publications.ReplaceLabels(ctx, tx, next, labels)
}

func publishDefinition(ctx context.Context, tx pgx.Tx, actor string, p agentcontract.Publication, definition agentcontract.Draft) (agentcontract.Publication, error) {
	return publications.EnsureRetainedRevision(ctx, tx, actor, agentcontract.Publication{ID: p.ID, Kind: p.Kind, ProjectID: p.ProjectID, Name: p.Name, ETag: p.ETag, Draft: definition, RevisionID: p.RevisionID, Retired: p.Retired})
}

func priorOf(current *agentcontract.Publication, previous *agentcontract.Draft) *agentcontract.Publication {
	if previous == nil {
		return current
	}
	return &agentcontract.Publication{Draft: *previous}
}

func (b binder) bindPublished(ctx context.Context, tx pgx.Tx, definition agentcontract.Draft, agent bearers, draft agentcontract.Draft, prior *agentcontract.Draft) (agentcontract.Draft, error) {
	if agent.shared() {
		return publications.WithCredential(placed(definition, b.project), credentialID(&draft)), nil
	}
	return b.bind(ctx, tx, definition, agent.PublishedCredential, prior)
}

func (b binder) bind(ctx context.Context, tx pgx.Tx, definition agentcontract.Draft, ref *promotion.Ref, prior *agentcontract.Draft) (agentcontract.Draft, error) {
	base := placed(publications.WithCredential(definition, nil), b.project)
	choice, err := b.choose(ctx, slot{ref: ref, desired: &base, prior: prior})
	if err != nil {
		return base, err
	}
	if choice.replacement == "" {
		return publications.WithCredential(base, choice.id), nil
	}
	material := []byte(choice.replacement)
	defer clear(material)
	id, err := b.store(ctx, tx, base, material)
	return publications.WithCredential(base, &id), err
}

type credentialChoice struct {
	id          *string
	replacement string
}

func (b binder) choose(ctx context.Context, candidate slot) (credentialChoice, error) {
	if candidate.desired.Agent == nil || candidate.ref == nil {
		return credentialChoice{}, nil
	}
	reusable := reusableCredential(candidate.prior, candidate.desired)
	sealed, bound := b.bindings[*candidate.ref].(promotion.Sealed)
	if !bound {
		if !reusable {
			return credentialChoice{}, problem.Invalid("agent_publications.credential_ref", "Supply the required destination credential; endpoint changes cannot inherit it.")
		}
		return credentialChoice{id: candidate.prior.Agent.CredentialID}, nil
	}
	if reusable {
		material := []byte(sealed.Secret)
		defer clear(material)
		id := candidate.prior.Agent.CredentialID
		matched, err := publications.CredentialMatches(ctx, b.query, b.deps.Keys, b.deps.Installation, b.project, *id, material)
		if err != nil || matched {
			return credentialChoice{id: id}, err
		}
	}
	return credentialChoice{replacement: sealed.Secret}, nil
}

func (b binder) store(ctx context.Context, tx pgx.Tx, draft agentcontract.Draft, material []byte) (string, error) {
	if draft.Agent.OAuth != nil && draft.Agent.OAuth.EntraOBO != nil {
		return publications.StoreEntraCredential(ctx, tx, b.deps.Keys, b.deps.Installation, b.project, material)
	}
	return publications.StoreCredential(ctx, tx, b.deps.Keys, b.deps.Installation, b.project, material)
}

type Prepared map[string]string

func NeedsPrepare(desired []Publication) bool {
	return slices.ContainsFunc(desired, Publication.publishesAgent)
}

func Prepare(ctx context.Context, q database.Queryer, p authz.Principal, directory promotion.Directory, desired []Publication, bindings promotion.Bindings, deps Deps) (Prepared, error) {
	if !NeedsPrepare(desired) {
		return nil, nil
	}
	prepared := make(Prepared)
	for _, publication := range desired {
		if !publication.publishesAgent() {
			continue
		}
		id, exists := directory.ID(publication.Project)
		if err := p.Project(&id, authz.Change); err != nil {
			return nil, err
		}
		current, err := findPresent(ctx, q, id, exists, publication)
		if err != nil {
			return nil, err
		}
		b := binder{query: q, deps: deps, project: id, bindings: bindings}
		if err := b.authorizePublication(ctx, p, publication, current); err != nil {
			return nil, err
		}
		prepared[publication.key()] = agentETag(current)
	}
	return prepared, nil
}

func (b binder) authorizePublication(ctx context.Context, p authz.Principal, publication Publication, current *agentcontract.Publication) error {
	prior, err := publishedDefinition(ctx, b.query, current)
	if err != nil {
		return err
	}
	credentials := publication.Kind.bearers()
	candidate := slot{ref: credentials.PublishedCredential, desired: publication.Published, prior: prior}
	if credentials.shared() {
		candidate = slot{ref: credentials.Credential, desired: &publication.Draft, prior: draftOf(current)}
	}
	choice, err := b.choose(ctx, candidate)
	if err != nil {
		return err
	}
	next := publications.WithCredential(placed(*publication.Published, b.project), choice.id)
	if choice.replacement != "" {
		if err := p.Authorize(authz.Access); err != nil {
			return err
		}
	}
	return publications.AuthorizeTrustChange(p, priorOf(current, prior), next)
}

func agentETag(current *agentcontract.Publication) string {
	if current == nil {
		return ""
	}
	return current.ETag
}
