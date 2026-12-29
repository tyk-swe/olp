package mcp

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/domain/ids"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/mcp/registration"
	"github.com/tyk-swe/olp/internal/platform/database"
	"github.com/tyk-swe/olp/internal/platform/secrets"
	"github.com/tyk-swe/olp/internal/promotion"
	"github.com/tyk-swe/olp/internal/release"
	"github.com/tyk-swe/olp/internal/routing"
)

type credential struct {
	id       *string
	replaced bool
}

func Applier(servers []Server, bindings promotion.Bindings, prepared Prepared, vault promotion.Vault, directory promotion.Directory) promotion.Applier {
	return func(ctx context.Context, tx pgx.Tx, p authz.Principal) (release.Changes, error) {
		if len(servers) == 0 {
			return release.Changes{}, nil
		}
		changed, err := promotion.ApplyEach(servers, func(server Server) (bool, error) {
			return apply(ctx, tx, p, directory, bindings, prepared, vault, server)
		})
		return release.Changes{Authority: changed, Snapshot: changed}, err
	}
}

func apply(ctx context.Context, tx pgx.Tx, p authz.Principal, directory promotion.Directory, bindings promotion.Bindings, prepared Prepared, vault promotion.Vault, server Server) (bool, error) {
	projectID, ok := directory.ID(server.Project)
	if !ok {
		return false, fmt.Errorf("mcp server project %q is missing", server.Project)
	}
	if err := p.Project(&projectID, authz.Change); err != nil {
		return false, err
	}
	existing, err := find(ctx, tx, projectID, server)
	if err != nil {
		return false, err
	}
	next, ok := prepared[server.key()]
	if !ok {
		return false, problem.Invalid("mcp_servers", "Prepare registrations before applying.")
	}
	if etagOf(existing) != next.observed {
		return false, problem.Fail(412, "mcp_registration_changed", "The destination MCP registration changed during preparation.")
	}
	switch next.action {
	case updateLimits:
		return true, registration.UpdateLimits(ctx, tx, existing.ID, server.Limits, ids.New())
	case saveRevision:
		return true, save(ctx, tx, p, bindings, vault, projectID, existing, server)
	}
	return false, nil
}

func save(ctx context.Context, tx pgx.Tx, p authz.Principal, bindings promotion.Bindings, vault promotion.Vault, projectID string, existing *registration.Definition, server Server) error {
	flat := flatten(server.Transport)
	bearer, err := credentialOf(ctx, tx, bindings, vault, flat, existing)
	if err != nil {
		return err
	}
	retainEntra := registration.CanRetainEntraClientSecret(existing, flat.oauth)
	retainDelegation := registration.CanRetainDelegationKey(existing, flat.endpoint, flat.delegation)
	next := registration.Definition{
		EntraClientSecretID: retained(existing, retainEntra, func(d registration.Definition) *string { return d.EntraClientSecretID }),
		DelegationKeyID:     retained(existing, retainDelegation, func(d registration.Definition) *string { return d.DelegationKeyID }),
		Delegation:          flat.delegation, OAuth: flat.oauth, Stdio: flat.stdio,
		ProjectID: projectID, Name: server.Name, Transport: string(flat.transport), Endpoint: flat.endpoint, Enabled: server.Enabled,
		Catalog: registration.SavedCatalog(existing), UnitPrice: server.UnitPrice, ToolPrices: server.ToolPrices, CredentialID: bearer.id,
		CallsPerMinute: server.Limits.CallsPerMinute, MaxConcurrency: server.Limits.MaxConcurrency,
		PerKeyCallsPerMinute: server.Limits.PerKeyCallsPerMinute, PerKeyMaxConcurrency: server.Limits.PerKeyMaxConcurrency,
	}
	if missingOpenAPIBinding(flat, server, existing) {
		return problem.Invalid("mcp_servers", importOpenAPILocally)
	}
	if flat.transport == routing.MCPOpenAPI {
		next.OpenAPI = existing.OpenAPI.Clone()
	}
	if _, err := registration.Save(ctx, tx, p.UserID(), existing, next); err != nil {
		return err
	}
	return registration.DeleteReplacedCredentials(ctx, tx, existing, registration.Replaced{Credential: bearer.replaced, Delegation: !retainDelegation, EntraClient: !retainEntra})
}

func credentialOf(ctx context.Context, tx pgx.Tx, bindings promotion.Bindings, vault promotion.Vault, flat wire, existing *registration.Definition) (credential, error) {
	if flat.bearer == nil {
		return credential{replaced: true}, nil
	}
	sealed, bound := bindings[*flat.bearer].(promotion.Sealed)
	if !bound {
		if !registration.CanRetainCredential(existing, flat.endpoint) {
			return credential{}, problem.Invalid("bindings", "Supply the destination MCP bearer binding when changing the endpoint.")
		}
		return credential{id: existing.CredentialID}, nil
	}
	id := ids.New()
	if err := vault.Keys.Store(ctx, tx, vault.Installation, id, secrets.MCPCredential, []byte(sealed.Secret), nil); err != nil {
		return credential{}, err
	}
	return credential{id: &id, replaced: true}, nil
}

func retained(existing *registration.Definition, keep bool, id func(registration.Definition) *string) *string {
	if existing == nil || !keep {
		return nil
	}
	return id(*existing)
}

func etagOf(existing *registration.Definition) string {
	if existing == nil {
		return ""
	}
	return existing.ETag
}

type Prepared map[key]change

type change struct {
	observed string
	action   action
}

type action uint8

const (
	reuse action = iota
	updateLimits
	saveRevision
)

func Prepare(ctx context.Context, pool database.Queryer, p authz.Principal, directory promotion.Directory, servers []Server, bindings promotion.Bindings, vault promotion.Vault) (Prepared, error) {
	if len(servers) == 0 {
		return Prepared{}, nil
	}
	active, err := registration.ListActive(ctx, pool)
	if err != nil {
		return Prepared{}, err
	}
	prepared := make(Prepared, len(servers))
	for _, server := range servers {
		item, err := prepare(ctx, pool, p, bindings, vault, current(active, directory, server), server)
		if err != nil {
			return Prepared{}, err
		}
		prepared[server.key()] = item
	}
	return prepared, nil
}

func prepare(ctx context.Context, pool database.Queryer, p authz.Principal, bindings promotion.Bindings, vault promotion.Vault, existing *registration.Definition, server Server) (change, error) {
	if existing != nil {
		projectID := existing.ProjectID
		if err := p.Project(&projectID, authz.Change); err != nil {
			return change{}, err
		}
	}
	if missingOpenAPIBinding(flatten(server.Transport), server, existing) {
		return change{}, problem.Invalid("mcp_servers", importOpenAPILocally)
	}
	if unretainedEntra(flatten(server.Transport), existing) {
		return change{}, problem.Invalid("mcp_servers", entraDetail)
	}
	if existing == nil {
		return change{action: saveRevision}, nil
	}
	same, err := matches(ctx, pool, bindings, vault, *existing, server)
	if err != nil || same {
		return change{observed: existing.ETag, action: reuse}, err
	}
	limitsOnly, err := matches(ctx, pool, bindings, vault, *existing, withLimits(server, routing.ToolLimits{
		CallsPerMinute: existing.CallsPerMinute, MaxConcurrency: existing.MaxConcurrency,
		PerKeyCallsPerMinute: existing.PerKeyCallsPerMinute, PerKeyMaxConcurrency: existing.PerKeyMaxConcurrency,
	}))
	if err != nil || limitsOnly {
		return change{observed: existing.ETag, action: updateLimits}, err
	}
	return change{observed: existing.ETag, action: saveRevision}, nil
}

func withLimits(server Server, limits routing.ToolLimits) Server {
	return Server{
		Project: server.Project, Name: server.Name, Transport: server.Transport, Enabled: server.Enabled,
		CatalogDigest: server.CatalogDigest, UnitPrice: server.UnitPrice, ToolPrices: server.ToolPrices, Limits: limits,
	}
}
