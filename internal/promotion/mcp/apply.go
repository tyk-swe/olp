package mcp

import (
	"context"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"
	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/domain/ids"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/mcp/registration"
	"github.com/tyk-swe/olp/internal/mcp/upstream"
	"github.com/tyk-swe/olp/internal/platform/database"
	"github.com/tyk-swe/olp/internal/platform/secrets"
	"github.com/tyk-swe/olp/internal/promotion"
)

type credential struct {
	id       *string
	replaced bool
}

func Applier(servers []Server, bindings promotion.Bindings, prepared Prepared, vault promotion.Vault, directory promotion.Directory) promotion.Applier {
	return func(ctx context.Context, tx pgx.Tx, p authz.Principal) error {
		if len(servers) == 0 {
			return nil
		}
		changed, err := promotion.TryMap(servers, func(server Server) (bool, error) {
			return apply(ctx, tx, p, directory, bindings, prepared, vault, server)
		})
		if err != nil || !slices.Contains(changed, true) {
			return err
		}
		_, err = database.AdvanceAuthority(ctx, tx)
		return err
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
	certified, ok := prepared.certifications[server.key()]
	if !ok {
		return false, problem.Invalid("mcp_servers", "Prepare certified registrations before applying.")
	}
	if etagOf(existing) != certified.observed {
		return false, problem.Fail(412, "mcp_registration_changed", "The destination MCP registration changed during certification.")
	}
	switch outcome := certified.outcome.(type) {
	case limited:
		return true, registration.UpdateLimits(ctx, tx, existing.ID, server.Limits, ids.New())
	case recertified:
		return true, save(ctx, tx, p, bindings, vault, projectID, existing, server, outcome.catalog)
	}
	return false, nil
}

func save(ctx context.Context, tx pgx.Tx, p authz.Principal, bindings promotion.Bindings, vault promotion.Vault, projectID string, existing *registration.Definition, server Server, catalog *upstream.Catalog) error {
	flat := flatten(server.Transport)
	bearer, err := credentialOf(ctx, tx, bindings, vault, flat, existing)
	if err != nil {
		return err
	}
	retainEntra := registration.CanRetainEntraClientSecret(existing, flat.oauth)
	next := registration.Definition{
		EntraClientSecretID: retained(existing, retainEntra, func(d registration.Definition) *string { return d.EntraClientSecretID }),
		DelegationKeyID:     retained(existing, flat.delegation != nil, func(d registration.Definition) *string { return d.DelegationKeyID }),
		Delegation:          flat.delegation, OAuth: flat.oauth, Stdio: flat.stdio,
		ProjectID: projectID, Name: server.Name, Transport: string(flat.transport), Endpoint: flat.endpoint, Enabled: server.Enabled,
		Catalog: catalog, UnitPrice: server.UnitPrice, ToolPrices: server.ToolPrices, CredentialID: bearer.id,
		CallsPerMinute: server.Limits.CallsPerMinute, MaxConcurrency: server.Limits.MaxConcurrency,
		PerKeyCallsPerMinute: server.Limits.PerKeyCallsPerMinute, PerKeyMaxConcurrency: server.Limits.PerKeyMaxConcurrency,
	}
	if _, err := registration.Save(ctx, tx, p.UserID(), existing, next); err != nil {
		return err
	}
	return registration.DeleteReplacedCredentials(ctx, tx, existing, registration.Replaced{Credential: bearer.replaced, Delegation: flat.delegation == nil, EntraClient: !retainEntra})
}

func credentialOf(ctx context.Context, tx pgx.Tx, bindings promotion.Bindings, vault promotion.Vault, flat wire, existing *registration.Definition) (credential, error) {
	if flat.bearer == nil {
		return credential{replaced: true}, nil
	}
	sealed, bound := bindings[*flat.bearer].(promotion.Sealed)
	if !bound {
		return credential{id: retained(existing, true, func(d registration.Definition) *string { return d.CredentialID })}, nil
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
