package agents

import (
	"context"
	"slices"

	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/agents/publications"
	agentcontract "github.com/tyk-swe/olp/internal/domain/agent"
	"github.com/tyk-swe/olp/internal/platform/database"
	"github.com/tyk-swe/olp/internal/promotion"
)

type Prepared map[string]string

func NeedsPrepare(desired []Publication) bool {
	return slices.ContainsFunc(desired, Publication.publishesAgent)
}

func Prepare(ctx context.Context, q database.Queryer, p authz.Principal, directory promotion.Directory, desired []Publication, bindings promotion.Bindings, deps Deps) (Prepared, error) {
	if !NeedsPrepare(desired) {
		return nil, nil
	}
	agents := promotion.Filter(desired, Publication.publishesAgent)
	stamps, err := promotion.TryMap(agents, func(publication Publication) (string, error) {
		id, exists := directory.ID(publication.Project)
		if err := p.Project(&id, authz.Change); err != nil {
			return "", err
		}
		current, err := findPresent(ctx, q, id, exists, publication)
		if err != nil {
			return "", err
		}
		b := binder{query: q, deps: deps, project: id, bindings: bindings}
		return agentETag(current), b.authorizePublication(ctx, p, publication, current)
	})
	if err != nil {
		return nil, err
	}
	return promotion.AssociateIndex(stamps, func(i int, stamp string) (string, string) {
		return agents[i].key(), stamp
	}), nil
}

func (b binder) authorizePublication(ctx context.Context, p authz.Principal, publication Publication, current *agentcontract.Publication) error {
	prior, err := publishedDefinition(ctx, b.query, current)
	if err != nil {
		return err
	}
	credentials := publication.Kind.bearers()
	candidate := func() slot {
		if credentials.shared() {
			return slot{ref: credentials.Credential, desired: &publication.Draft, prior: draftOf(current)}
		}
		return slot{ref: credentials.PublishedCredential, desired: publication.Published, prior: prior}
	}()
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
