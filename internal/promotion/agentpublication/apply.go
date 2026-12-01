package agentpublication

import (
	"context"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/tyk-swe/olp/internal/access"
	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/agents/publications"
	"github.com/tyk-swe/olp/internal/domain/agentcontract"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/platform/database"
	"github.com/tyk-swe/olp/internal/platform/egress"
	"github.com/tyk-swe/olp/internal/platform/secrets"
	"github.com/tyk-swe/olp/internal/promotion"
	"github.com/tyk-swe/olp/internal/promotion/project"
)

type Deps struct {
	Keys             *secrets.KeyRing
	Installation     string
	Egress           *egress.Policy
	RuntimePublisher func(context.Context, pgx.Tx, string) error
}

type binder struct {
	query    database.Queryer
	deps     Deps
	project  string
	bindings promotion.Bindings
}

func Applier(desired []Publication, bindings promotion.Bindings, prepared Prepared, deps Deps) promotion.Applier {
	return func(ctx context.Context, tx pgx.Tx, p authz.Principal) error {
		if len(desired) == 0 {
			return nil
		}
		directory, err := project.ReadDirectory(ctx, tx)
		if err != nil {
			return err
		}
		for _, publication := range slices.SortedStableFunc(slices.Values(desired), toolsetsFirst) {
			if err := apply(ctx, tx, p, directory, bindings, prepared, deps, publication); err != nil {
				return err
			}
		}
		if deps.RuntimePublisher == nil {
			return nil
		}
		return deps.RuntimePublisher(ctx, tx, p.UserID())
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

func apply(ctx context.Context, tx pgx.Tx, p authz.Principal, directory promotion.Directory, bindings promotion.Bindings, prepared Prepared, deps Deps, publication Publication) error {
	projectID, ok := directory.ID(publication.Project)
	if !ok {
		return promotion.UnknownProject(publication.Project)
	}
	if err := p.Project(&projectID, authz.Change); err != nil {
		return err
	}
	current, err := find(ctx, tx, projectID, publication, true)
	if err != nil {
		return err
	}
	stamp, verified := prepared[publication.key()]
	if publication.publishesAgent() && (!verified || stamp != agentETag(current)) {
		return promotion.ConflictError{Item: promotion.Conflict(kind, publication.key(), "agent_publication_changed")}
	}
	previous, err := publishedDefinition(ctx, tx, current)
	if err != nil {
		return err
	}
	b := binder{query: tx, deps: deps, project: projectID, bindings: bindings}
	draft, err := b.bind(ctx, tx, publication.Draft, publication.Kind.bearers().Credential, draftOf(current))
	if err != nil {
		return err
	}
	if err := publications.AuthorizeTrustChange(p, current, draft); err != nil {
		return err
	}
	next, err := publications.SaveDraft(ctx, tx, p.UserID(), current, publication.Kind.name(), draft, deps.Egress)
	if err != nil {
		return err
	}
	published, err := publishDeclared(ctx, tx, p, b, publication, next, current, previous, draft)
	if err != nil {
		return err
	}
	if err := applyLabels(ctx, tx, p, next, publication, projectID); err != nil {
		return err
	}
	if err := publications.SetLatestRevision(ctx, tx, next.ID, published); err != nil {
		return err
	}
	_, err = access.AdvanceAuthority(ctx, tx)
	return err
}

func publishDeclared(ctx context.Context, tx pgx.Tx, p authz.Principal, b binder, publication Publication, next agentcontract.Publication, current *agentcontract.Publication, previous *agentcontract.Draft, draft agentcontract.Draft) (*string, error) {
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
	revision, err := publishDefinition(ctx, tx, p.UserID(), next, definition)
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
