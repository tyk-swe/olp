package mcp

import (
	"context"
	"crypto/subtle"
	"reflect"
	"slices"

	"github.com/tyk-swe/olp/internal/access/contract"
	"github.com/tyk-swe/olp/internal/mcp/registration"
	"github.com/tyk-swe/olp/internal/platform/database"
	"github.com/tyk-swe/olp/internal/platform/secrets"
	"github.com/tyk-swe/olp/internal/promotion"
)

const (
	entraDetail = "Install this Entra issuer, client, and token endpoint with its replacement secret locally before applying the metadata."
	planDetail  = "Apply registration changes and keep the local tool catalog until explicit certification."
)

func readCredential(ctx context.Context, q database.Queryer, vault promotion.Vault, id string) ([]byte, error) {
	return vault.Keys.Read(ctx, q, vault.Installation, id, secrets.MCPCredential)
}

type planned struct {
	items   []promotion.Item
	creates bool
}

func Planner(servers []Server, names promotion.Names, bindings promotion.Bindings, vault promotion.Vault) promotion.Planner {
	if len(servers) == 0 {
		return promotion.Planner{}
	}
	return promotion.Planner{
		Claims: promotion.BearerClaims(promotion.Compact(promotion.Map(servers, func(server Server) *promotion.Ref { return flatten(server.Transport).bearer }))),
		Plan: func(ctx context.Context, q database.Queryer, directory promotion.Directory) ([]promotion.Item, error) {
			return plan(ctx, q, directory, servers, names, bindings, vault)
		},
	}
}

func plan(ctx context.Context, q database.Queryer, directory promotion.Directory, servers []Server, names promotion.Names, bindings promotion.Bindings, vault promotion.Vault) ([]promotion.Item, error) {
	active, err := registration.ListActive(ctx, q)
	if err != nil {
		return nil, err
	}
	plans, err := promotion.TryMap(servers, func(server Server) (planned, error) {
		return planServer(ctx, q, names, directory, bindings, vault, current(active, directory, server), server)
	})
	if err != nil {
		return nil, err
	}
	creating := promotion.ConcatMapIndex(servers, func(index int, server Server) []string {
		return promotion.When(plans[index].creates, server.Name)
	})
	overflow := promotion.ConcatMapIndex(creating, func(index int, name string) []promotion.Item {
		return promotion.When(len(active)+index+1 > maxServers, promotion.Blocker(kind, name, "The destination would exceed 1024 active MCP servers."))
	})
	return slices.Concat(promotion.ConcatMap(plans, func(plan planned) []promotion.Item { return plan.items }), overflow), nil
}

func planServer(ctx context.Context, q database.Queryer, names promotion.Names, directory promotion.Directory, bindings promotion.Bindings, vault promotion.Vault, existing *registration.Definition, server Server) (planned, error) {
	if absent(names, directory, server.Project) {
		return planned{items: []promotion.Item{promotion.Conflict(kind, server.Name, "The owning project is not declared or present.")}}, nil
	}
	flat := flatten(server.Transport)
	entra := promotion.When(unretainedEntra(flat, existing), promotion.Conflict(kind, server.Name, entraDetail))
	if flat.delegation != nil && !registration.CanRetainDelegationKey(existing, flat.endpoint, flat.delegation) {
		return planned{items: slices.Concat(entra, []promotion.Item{promotion.Conflict(kind, server.Name, "Install this server's delegation signing key locally before applying its metadata.")})}, nil
	}
	unbound := flat.bearer != nil && bindings[*flat.bearer] == nil && !registration.CanRetainCredential(existing, flat.endpoint)
	action, err := actionOf(ctx, q, bindings, vault, existing, server)
	if err != nil {
		return planned{}, err
	}
	return planned{
		items: slices.Concat(entra, promotion.When(unbound, promotion.Blocker(kind, server.Name, "Supply the destination MCP bearer binding.")), []promotion.Item{
			{Kind: kind, Key: server.Name, Action: action, Detail: planDetail},
		}),
		creates: existing == nil,
	}, nil
}

func absent(names promotion.Names, directory promotion.Directory, name string) bool {
	_, present := directory.ID(name)
	return !present && !names.Project(name)
}

func unretainedEntra(flat wire, existing *registration.Definition) bool {
	return flat.oauth != nil && flat.oauth.EntraOBO != nil && !registration.CanRetainEntraClientSecret(existing, flat.oauth)
}

func actionOf(ctx context.Context, q database.Queryer, bindings promotion.Bindings, vault promotion.Vault, existing *registration.Definition, server Server) (contract.ConfigurationPlanItemAction, error) {
	if existing == nil {
		return contract.ConfigurationPlanItemActionCreate, nil
	}
	equal, err := matches(ctx, q, bindings, vault, *existing, server)
	if err != nil || !equal {
		return contract.ConfigurationPlanItemActionReplace, err
	}
	return contract.ConfigurationPlanItemActionReuse, nil
}

func matches(ctx context.Context, q database.Queryer, bindings promotion.Bindings, vault promotion.Vault, existing registration.Definition, server Server) (bool, error) {
	local := fromDefinition(existing, server.Project)
	local.CatalogDigest = server.CatalogDigest
	if !reflect.DeepEqual(local, server) {
		return false, nil
	}
	bearer := flatten(server.Transport).bearer
	if bearer == nil {
		return true, nil
	}
	sealed, bound := bindings[*bearer].(promotion.Sealed)
	if !bound {
		return true, nil
	}
	secret, err := readCredential(ctx, q, vault, *existing.CredentialID)
	if err != nil {
		return false, err
	}
	defer clear(secret)
	return subtle.ConstantTimeCompare(secret, []byte(sealed.Secret)) == 1, nil
}
