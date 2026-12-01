package agentpublication

import (
	"context"
	"maps"
	"slices"

	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/agents/a2a"
	"github.com/tyk-swe/olp/internal/agents/publications"
	"github.com/tyk-swe/olp/internal/domain/agentcontract"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/platform/database"
	"github.com/tyk-swe/olp/internal/platform/secrets"
	"github.com/tyk-swe/olp/internal/promotion"
	"github.com/tyk-swe/olp/internal/promotion/project"
)

type Prepared map[string]string

func NeedsPrepare(desired []Publication) bool {
	return slices.ContainsFunc(desired, Publication.publishesAgent)
}

func Prepare(ctx context.Context, q database.Queryer, p authz.Principal, desired []Publication, bindings promotion.Bindings, deps Deps) (Prepared, error) {
	if !NeedsPrepare(desired) {
		return nil, nil
	}
	directory, err := project.ReadDirectory(ctx, q)
	if err != nil {
		return nil, err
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
		return agentETag(current), b.verifyCard(ctx, p, publication, current)
	})
	if err != nil {
		return nil, err
	}
	return maps.Collect(func(yield func(string, string) bool) {
		for i, agent := range agents {
			if !yield(agent.key(), stamps[i]) {
				return
			}
		}
	}), nil
}

func (b binder) verifyCard(ctx context.Context, p authz.Principal, publication Publication, current *agentcontract.Publication) error {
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
	if err := publications.AuthorizeTrustChange(p, priorOf(current, prior), next); err != nil {
		return err
	}
	if choice.replacement == "" && prior != nil &&
		agentcontract.DraftDigest(agentcontract.NormalizeDraft(next)) == agentcontract.DraftDigest(*prior) {
		return nil
	}
	bearer, err := b.cardBearer(ctx, next.Agent, choice)
	defer clear(bearer)
	if err != nil || a2a.ValidateCard(ctx, b.deps.Egress, *next.Agent, bearer) != nil {
		return problem.Invalid("agent", "The pinned agent card must declare the configured protocol and JSON-RPC endpoint.")
	}
	return nil
}

func (b binder) cardBearer(ctx context.Context, agent *agentcontract.Definition, choice credentialChoice) ([]byte, error) {
	if agent.OAuth != nil {
		return nil, nil
	}
	if choice.replacement != "" {
		return []byte(choice.replacement), nil
	}
	if choice.id == nil {
		return nil, nil
	}
	var id string
	if err := b.query.QueryRow(ctx, `SELECT id::text FROM olp.agent_credentials WHERE id=$1 AND project_id=$2 AND NOT entra_client`, *choice.id, b.project).Scan(&id); err != nil {
		return nil, err
	}
	return b.deps.Keys.Read(ctx, b.query, b.deps.Installation, id, secrets.AgentCredential)
}

func agentETag(current *agentcontract.Publication) string {
	if current == nil {
		return ""
	}
	return current.ETag
}
