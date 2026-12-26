package resources

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/tyk-swe/olp/internal/domain/ids"
	"github.com/tyk-swe/olp/internal/platform/database"
	"github.com/tyk-swe/olp/internal/providers/invoke"
	"github.com/tyk-swe/olp/internal/release"
	"github.com/tyk-swe/olp/internal/routing"
)

var (
	ErrUnavailable = errors.New("provider resource credential unavailable")
	ErrNoRows      = errors.New("provider resource revision unavailable")
)

type ResolvedPin struct {
	Invocation  invoke.Target
	Route       routing.Route
	Target      routing.Target
	PublicModel string
}

type ResolveRequest struct {
	Resource  *Resource
	Operation string
}

type ResolveResult struct {
	Pin ResolvedPin
	Err error
}

type Resolver struct {
	pool *pgxpool.Pool
}

func NewResolver(pool *pgxpool.Pool) *Resolver {
	return &Resolver{pool: pool}
}

func (r *Resolver) ResolveCurrent(ctx context.Context, res *Resource, operation string) (ResolvedPin, error) {
	conn, err := r.pool.Acquire(ctx)
	if err != nil {
		return ResolvedPin{}, err
	}
	defer conn.Release()
	return resolvePin(ctx, conn, res, operation)
}

func (r *Resolver) ResolveBatch(ctx context.Context, items []ResolveRequest) ([]ResolveResult, error) {
	if len(items) == 0 {
		return nil, nil
	}
	conn, err := r.pool.Acquire(ctx)
	if err != nil {
		return nil, err
	}
	defer conn.Release()
	return resolvePinsBatch(ctx, conn, items)
}

func resolvePinsBatch(ctx context.Context, query database.Queryer, items []ResolveRequest) ([]ResolveResult, error) {
	providerIDs := make([]string, 0, len(items))
	seenProviders := make(map[string]struct{}, len(items))
	routeIDs := make([]string, 0, len(items))
	seenRoutes := make(map[string]struct{}, len(items))
	credIDs := make([]string, 0, len(items))
	seenCreds := make(map[string]struct{}, len(items))

	for _, item := range items {
		res := item.Resource
		if res == nil {
			continue
		}
		if res.ProviderRevisionID != "" {
			if _, ok := seenProviders[res.ProviderRevisionID]; !ok {
				seenProviders[res.ProviderRevisionID] = struct{}{}
				providerIDs = append(providerIDs, res.ProviderRevisionID)
			}
		}
		if res.RouteRevisionID != "" {
			if _, ok := seenRoutes[res.RouteRevisionID]; !ok {
				seenRoutes[res.RouteRevisionID] = struct{}{}
				routeIDs = append(routeIDs, res.RouteRevisionID)
			}
		}
		if res.CredentialID != nil && *res.CredentialID != "" {
			if _, ok := seenCreds[*res.CredentialID]; !ok {
				seenCreds[*res.CredentialID] = struct{}{}
				credIDs = append(credIDs, *res.CredentialID)
			}
		}
	}

	providerRevs, err := loadPinnedProvidersBatch(ctx, query, providerIDs)
	if err != nil {
		return nil, err
	}
	routeRevs, err := loadPinnedRoutesBatch(ctx, query, routeIDs)
	if err != nil {
		return nil, err
	}
	credRevoked, err := loadCredentialsRevokedBatch(ctx, query, credIDs)
	if err != nil {
		return nil, err
	}

	type decodedProvider struct {
		provider routing.Provider
		err      error
	}
	type decodedRoute struct {
		route routing.Route
		err   error
	}
	decodedProviders := make(map[string]decodedProvider, len(providerRevs))
	decodedRoutes := make(map[string]decodedRoute, len(routeRevs))

	results := make([]ResolveResult, len(items))
	for i, item := range items {
		res := item.Resource
		if res == nil {
			results[i].Err = ErrNoRows
			continue
		}
		provRev, ok := providerRevs[res.ProviderRevisionID]
		if !ok {
			results[i].Err = fmt.Errorf("provider revision %s: %w", res.ProviderRevisionID, ErrNoRows)
			continue
		}
		if provRev.ID != res.ProviderID {
			results[i].Err = fmt.Errorf("provider revision %s belongs to %s, not %s: %w",
				res.ProviderRevisionID, provRev.ID, res.ProviderID, ErrNoRows)
			continue
		}
		dp, cached := decodedProviders[res.ProviderRevisionID]
		if !cached {
			dp.provider, dp.err = routing.DecodeProviderRevision(provRev)
			decodedProviders[res.ProviderRevisionID] = dp
		}
		if dp.err != nil {
			results[i].Err = dp.err
			continue
		}
		selected, ok := routing.PinnedSlot(&dp.provider, res.SlotID, res.CredentialID)
		if !ok {
			results[i].Err = fmt.Errorf("slot %s or credential absent from provider revision %s: %w", res.SlotID, res.ProviderRevisionID, ErrNoRows)
			continue
		}

		routeRev, ok := routeRevs[res.RouteRevisionID]
		if !ok {
			results[i].Err = fmt.Errorf("route revision %s: %w", res.RouteRevisionID, ErrNoRows)
			continue
		}
		if routeRev.Slug != res.RouteSlug {
			results[i].Err = fmt.Errorf("route revision %s is slug %s, not %s: %w",
				res.RouteRevisionID, routeRev.Slug, res.RouteSlug, ErrNoRows)
			continue
		}
		dr, cached := decodedRoutes[res.RouteRevisionID]
		if !cached {
			dr.route, dr.err = routing.DecodeRouteRevision(routeRev)
			decodedRoutes[res.RouteRevisionID] = dr
		}
		if dr.err != nil {
			results[i].Err = dr.err
			continue
		}
		pin, err := resolvePinnedTarget(dr.route, dp.provider, selected, res, item.Operation)
		if err != nil {
			results[i].Err = err
			continue
		}

		if res.CredentialID != nil {
			revoked, found := credRevoked[*res.CredentialID]
			if !found || revoked {
				results[i].Err = fmt.Errorf("credential %s: %w", *res.CredentialID, ErrUnavailable)
				continue
			}
		}

		results[i].Pin = pin
	}
	return results, nil
}

func loadPinnedProvidersBatch(ctx context.Context, query database.Queryer, ids []string) (map[string]routing.ProviderRevision, error) {
	out := make(map[string]routing.ProviderRevision, len(ids))
	if len(ids) == 0 {
		return out, nil
	}
	rows, err := query.Query(ctx,
		"SELECT r.id::text,r.provider_id::text,r.configuration,r.models,r.slots,r.name,p.state,p.project_id::text,"+release.PluginColumn("r")+" FROM olp.provider_revisions r JOIN olp.providers p ON p.id=r.provider_id WHERE r.id=ANY($1::uuid[])",
		ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var rev routing.ProviderRevision
		if err := rows.Scan(&rev.RevisionID, &rev.ID, &rev.Configuration, &rev.Models, &rev.Slots, &rev.Name, &rev.State, &rev.ProjectID, &rev.InstalledPlugin); err != nil {
			return nil, err
		}
		out[rev.RevisionID] = rev
	}
	return out, rows.Err()
}

func loadPinnedRoutesBatch(ctx context.Context, query database.Queryer, ids []string) (map[string]routing.RouteRevision, error) {
	out := make(map[string]routing.RouteRevision, len(ids))
	if len(ids) == 0 {
		return out, nil
	}
	rows, err := query.Query(ctx,
		`SELECT v.id::text,v.route_id::text,v.slug,v.revision,v.operations,v.overall_timeout_ms,v.max_attempts,v.targets,v.activated_at,v.routing_policy,r.project_id::text,v.fidelity,v.behavior
         FROM olp.route_revisions v JOIN olp.routes r ON r.id=v.route_id WHERE v.id=ANY($1::uuid[])`,
		ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var rev routing.RouteRevision
		if err := rows.Scan(&rev.RevisionID, &rev.ID, &rev.Slug, &rev.Revision, &rev.Operations,
			&rev.OverallTimeout, &rev.MaxAttempts, &rev.Targets, &rev.PublishedAt, &rev.Policy, &rev.ProjectID, &rev.Fidelity, &rev.Behavior); err != nil {
			return nil, err
		}
		out[rev.RevisionID] = rev
	}
	return out, rows.Err()
}

func loadCredentialsRevokedBatch(ctx context.Context, query database.Queryer, ids []string) (map[string]bool, error) {
	out := make(map[string]bool, len(ids))
	if len(ids) == 0 {
		return out, nil
	}
	rows, err := query.Query(ctx,
		"SELECT id::text, revoked_at IS NOT NULL FROM olp.provider_credentials WHERE id=ANY($1::uuid[])",
		ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var revoked bool
		if err := rows.Scan(&id, &revoked); err != nil {
			return nil, err
		}
		out[id] = revoked
	}
	return out, rows.Err()
}

func resolvePinnedTarget(route routing.Route, provider routing.Provider, slot routing.Slot, res *Resource, operation string) (ResolvedPin, error) {
	if !slices.Contains(route.Operations, operation) {
		return ResolvedPin{}, fmt.Errorf("route %s revision does not allow %s: %w", route.Slug, operation, ErrNoRows)
	}
	target, ok := matchPinnedTarget(route.Targets, res.TargetID, provider.ID)
	if !ok {
		return ResolvedPin{}, fmt.Errorf("target %s is not proved by route revision %s: %w", res.TargetID, res.RouteRevisionID, ErrNoRows)
	}
	var publicModel string
	batch := operation == "batch" && (res.Kind == KindStrictFile || res.Kind == KindStrictBatch || res.Kind == KindFile || res.Kind == KindBatch)
	generation := operation == "generation" && (res.Kind == KindStrictResponse || res.Kind == KindResponse || res.Kind == KindContinuation)
	prefix, wildcard := ids.WildcardRoutePrefix(route.Slug)
	if batch && routing.IsWildcardTargetPattern(target.ProviderModel) || generation && wildcard {
		var meta struct {
			Model       string `json:"upstream_model"`
			PublicModel string `json:"public_model"`
		}
		if json.Unmarshal(res.Metadata, &meta) != nil {
			return ResolvedPin{}, ErrNoRows
		}
		suffix, ok := routing.BindPinnedTarget(route.Slug, target.ProviderModel, meta.Model)
		if !ok || batch && !provider.Supports(meta.Model, operation, "openai", "unary") {
			return ResolvedPin{}, ErrNoRows
		}
		if generation && meta.PublicModel != "" {
			requested, matches := strings.CutPrefix(meta.PublicModel, prefix)
			if !matches || !ids.ValidWildcardModelSuffix(requested) || suffix != "" && suffix != requested {
				return ResolvedPin{}, ErrNoRows
			}
			suffix = requested
		}
		// A batch of resources can share a revision but pin different models.
		// Bind a private copy so the cached revision keeps its original pattern.
		if suffix != "" {
			route = routing.BindRouteTargets(route, suffix)
			target.ProviderModel = meta.Model
			publicModel = prefix + suffix
		}
	}
	return ResolvedPin{
		Invocation:  invoke.Target{Provider: provider, Slot: slot, Model: target.ProviderModel},
		Route:       route,
		Target:      target,
		PublicModel: publicModel,
	}, nil
}

func resolvePin(ctx context.Context, query database.Queryer, res *Resource, operation string) (ResolvedPin, error) {
	provider, selected, err := loadPinnedProvider(ctx, query, res)
	if err != nil {
		return ResolvedPin{}, err
	}
	route, err := loadPinnedRoute(ctx, query, res)
	if err != nil {
		return ResolvedPin{}, err
	}
	pin, err := resolvePinnedTarget(route, provider, selected, res, operation)
	if err != nil {
		return ResolvedPin{}, err
	}
	if err := verifyCredentialActive(ctx, query, res.CredentialID); err != nil {
		return ResolvedPin{}, err
	}
	return pin, nil
}

func loadPinnedProvider(ctx context.Context, query database.Queryer, res *Resource) (routing.Provider, routing.Slot, error) {
	providerRevision := routing.ProviderRevision{RevisionID: res.ProviderRevisionID}
	err := query.QueryRow(ctx,
		"SELECT r.provider_id::text,r.configuration,r.models,r.slots,r.name,p.state,p.project_id::text,"+release.PluginColumn("r")+" FROM olp.provider_revisions r JOIN olp.providers p ON p.id=r.provider_id WHERE r.id=$1",
		res.ProviderRevisionID).Scan(&providerRevision.ID, &providerRevision.Configuration, &providerRevision.Models, &providerRevision.Slots, &providerRevision.Name, &providerRevision.State, &providerRevision.ProjectID, &providerRevision.InstalledPlugin)
	if errors.Is(err, pgx.ErrNoRows) {
		return routing.Provider{}, routing.Slot{}, fmt.Errorf("provider revision %s: %w", res.ProviderRevisionID, ErrNoRows)
	}
	if err != nil {
		return routing.Provider{}, routing.Slot{}, err
	}
	if providerRevision.ID != res.ProviderID {
		return routing.Provider{}, routing.Slot{}, fmt.Errorf("provider revision %s belongs to %s, not %s: %w",
			res.ProviderRevisionID, providerRevision.ID, res.ProviderID, ErrNoRows)
	}
	provider, err := routing.DecodeProviderRevision(providerRevision)
	if err != nil {
		return routing.Provider{}, routing.Slot{}, err
	}
	selected, ok := routing.PinnedSlot(&provider, res.SlotID, res.CredentialID)
	if !ok {
		return routing.Provider{}, routing.Slot{}, fmt.Errorf("slot %s or credential absent from provider revision %s: %w", res.SlotID, res.ProviderRevisionID, ErrNoRows)
	}
	return provider, selected, nil
}

func loadPinnedRoute(ctx context.Context, query database.Queryer, res *Resource) (routing.Route, error) {
	routeRevision := routing.RouteRevision{RevisionID: res.RouteRevisionID}
	err := query.QueryRow(ctx,
		`SELECT v.route_id::text,v.slug,v.revision,v.operations,v.overall_timeout_ms,v.max_attempts,v.targets,v.activated_at,v.routing_policy,r.project_id::text,v.fidelity,v.behavior
         FROM olp.route_revisions v JOIN olp.routes r ON r.id=v.route_id WHERE v.id=$1`,
		res.RouteRevisionID).Scan(&routeRevision.ID, &routeRevision.Slug, &routeRevision.Revision, &routeRevision.Operations,
		&routeRevision.OverallTimeout, &routeRevision.MaxAttempts, &routeRevision.Targets, &routeRevision.PublishedAt, &routeRevision.Policy, &routeRevision.ProjectID, &routeRevision.Fidelity, &routeRevision.Behavior)
	if errors.Is(err, pgx.ErrNoRows) {
		return routing.Route{}, fmt.Errorf("route revision %s: %w", res.RouteRevisionID, ErrNoRows)
	}
	if err != nil {
		return routing.Route{}, err
	}
	if routeRevision.Slug != res.RouteSlug {
		return routing.Route{}, fmt.Errorf("route revision %s is slug %s, not %s: %w",
			res.RouteRevisionID, routeRevision.Slug, res.RouteSlug, ErrNoRows)
	}
	return routing.DecodeRouteRevision(routeRevision)
}

func matchPinnedTarget(targets []routing.Target, targetID, providerID string) (routing.Target, bool) {
	if targetID == "" {
		return routing.Target{}, false
	}
	matched := 0
	var found routing.Target
	for _, target := range targets {
		if target.ID == targetID && target.ProviderID == providerID && target.ProviderModel != "" {
			matched++
			found = target
		}
	}
	return found, matched == 1
}

func verifyCredentialActive(ctx context.Context, query database.Queryer, credentialID *string) error {
	if credentialID == nil {
		return nil
	}
	var revoked bool
	err := query.QueryRow(ctx,
		"SELECT revoked_at IS NOT NULL FROM olp.provider_credentials WHERE id=$1",
		*credentialID).Scan(&revoked)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && revoked) {
		return fmt.Errorf("credential %s: %w", *credentialID, ErrUnavailable)
	}
	return err
}
