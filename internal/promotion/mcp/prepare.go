package mcp

import (
	"context"

	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/mcp/registration"
	"github.com/tyk-swe/olp/internal/platform/database"
	"github.com/tyk-swe/olp/internal/promotion"
	"github.com/tyk-swe/olp/internal/routing"
)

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
	changes, err := promotion.TryMap(servers, func(server Server) (change, error) {
		return prepare(ctx, pool, p, bindings, vault, current(active, directory, server), server)
	})
	if err != nil {
		return Prepared{}, err
	}
	return promotion.AssociateIndex(changes, func(index int, item change) (key, change) {
		return servers[index].key(), item
	}), nil
}

func prepare(ctx context.Context, pool database.Queryer, p authz.Principal, bindings promotion.Bindings, vault promotion.Vault, existing *registration.Definition, server Server) (change, error) {
	if existing != nil {
		projectID := existing.ProjectID
		if err := p.Project(&projectID, authz.Change); err != nil {
			return change{}, err
		}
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
