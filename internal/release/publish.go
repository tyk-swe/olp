package release

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/tyk-swe/olp/internal/domain/ids"
	"github.com/tyk-swe/olp/internal/guardrails/publication"
	"github.com/tyk-swe/olp/internal/limits/ledger"
	"github.com/tyk-swe/olp/internal/routing"
)

type Published struct {
	ID       string `json:"id"`
	Sequence int64  `json:"sequence"`
}

func Publish(ctx context.Context, tx pgx.Tx, actor string) (Published, error) {
	if _, err := tx.Exec(ctx, "SELECT olp.publish_commitments(clock_timestamp())"); err != nil {
		return Published{}, err
	}
	snapshot, err := ReadSnapshot(ctx, tx)
	if err != nil {
		return Published{}, err
	}
	sequence, err := nextReleaseSequence(ctx, tx)
	if err != nil {
		return Published{}, err
	}
	now := time.Now().UTC()
	snapshot.Generation = routing.Generation{ID: ids.New(), Ordinal: sequence, ActivatedAt: now}
	if err = snapshot.Compile(); err != nil {
		return Published{}, fmt.Errorf("release rejected: %w", &publication.Incompatibility{Cause: err})
	}
	if err = ledger.ReplaceSupplyBudgets(ctx, tx, supplyBudgets(snapshot)); err != nil {
		return Published{}, err
	}
	digest, err := snapshot.Digest()
	if err != nil {
		return Published{}, err
	}
	encoded, err := json.Marshal(snapshot)
	if err != nil {
		return Published{}, err
	}
	p := Published{ID: snapshot.Generation.ID, Sequence: sequence}
	_, err = tx.Exec(ctx, "INSERT INTO olp.runtime_releases(id,sequence,sha256,snapshot,created_by,created_at,published_at) VALUES($1,$2,$3,$4,$5,$6,$6)", p.ID, sequence, digest, encoded, actor, now)
	if err != nil {
		return Published{}, err
	}
	return p, writeMediaEntries(ctx, tx, snapshot)
}

// writeMediaEntries indexes historical video pins in the publication
// transaction. A provider shared by multiple routes is stored once.
func writeMediaEntries(ctx context.Context, tx pgx.Tx, s *routing.Snapshot) error {
	var rows [][]any
	seen := map[string]bool{}
	for slug, route := range s.Routes {
		if !slices.Contains(route.Operations, "video_create") {
			continue
		}
		rows = append(rows, []any{s.Generation.ID, "route", slug, route})
		for _, target := range route.Targets {
			id := target.ProviderID
			if !seen[id] {
				seen[id] = true
				rows = append(rows, []any{s.Generation.ID, "provider", id, s.Providers[id]})
			}
		}
	}
	if len(rows) == 0 {
		return nil
	}
	_, err := tx.CopyFrom(ctx, pgx.Identifier{"olp", "runtime_media_entries"}, []string{"release_id", "kind", "entry_id", "document"}, pgx.CopyFromRows(rows))
	return err
}

// ReadSnapshot reads the serving configuration without recording a release. Draft
// state never appears here: providers serve their active revision and routes
// their latest published revision.
func ReadSnapshot(ctx context.Context, tx pgx.Tx) (*routing.Snapshot, error) {
	snapshot := &routing.Snapshot{Commitments: map[string][]routing.Commitment{}, Providers: map[string]routing.Provider{}, Routes: map[string]routing.Route{}}
	if err := readSnapshotProviders(ctx, tx, snapshot, nil); err != nil {
		return nil, err
	}
	rows, err := tx.Query(ctx, "SELECT r.id::text,r.slug,v.id::text,v.revision,v.operations,v.overall_timeout_ms,v.max_attempts,v.targets,v.activated_at,v.routing_policy,r.project_id::text,v.fidelity,v.behavior,COALESCE(c.expose_upstream_models,false) FROM olp.routes r JOIN olp.route_revisions v ON v.id=r.latest_revision_id LEFT JOIN olp.model_catalog_route_settings c ON c.route_id=r.id WHERE r.state='active'")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var revision routing.RouteRevision
		if err = rows.Scan(&revision.ID, &revision.Slug, &revision.RevisionID, &revision.Revision, &revision.Operations, &revision.OverallTimeout, &revision.MaxAttempts, &revision.Targets, &revision.PublishedAt, &revision.Policy, &revision.ProjectID, &revision.Fidelity, &revision.Behavior, &revision.ExposeUpstreamModels); err != nil {
			return nil, err
		}
		route, err := routing.DecodeRouteRevision(revision)
		if err != nil {
			return nil, err
		}
		snapshot.Routes[route.Slug] = route
	}
	rows.Close()
	if err = rows.Err(); err != nil {
		return nil, err
	}
	rows, err = tx.Query(ctx, "SELECT scope,scope_id::text,policy FROM olp.routing_policies WHERE scope IN ('installation','api-key')")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var scope, id string
		var raw []byte
		if err = rows.Scan(&scope, &id, &raw); err != nil {
			return nil, err
		}
		var p routing.Policy
		if err = json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		if scope == "installation" {
			snapshot.InstallationPolicy = &p
		} else {
			if snapshot.KeyPolicies == nil {
				snapshot.KeyPolicies = map[string]*routing.Policy{}
			}
			snapshot.KeyPolicies[id] = &p
		}
	}
	rows.Close()
	if err = rows.Err(); err != nil {
		return snapshot, err
	}
	if snapshot.AgentPublications, err = readAgentPublications(ctx, tx); err != nil {
		return nil, err
	}
	if snapshot.MCPServers, err = readMCPServers(ctx, tx); err != nil {
		return nil, err
	}
	snapshot.Guardrails, err = publication.ReadRegistry(ctx, tx)
	if err != nil {
		return nil, err
	}
	healthPolicy, err := readInstallationHealthPolicy(ctx, tx)
	if err != nil {
		return nil, err
	}
	snapshot.InstallationHealthPolicy = &healthPolicy
	return snapshot, compileCodeMode(ctx, tx, snapshot)
}

func readInstallationHealthPolicy(ctx context.Context, tx pgx.Tx) (routing.HealthPolicy, error) {
	policy := routing.DefaultHealthPolicy()
	rows, err := tx.Query(ctx, "SELECT key, value FROM olp.settings WHERE key LIKE 'health.%'")
	if err != nil {
		return routing.HealthPolicy{}, err
	}
	defer rows.Close()
	for rows.Next() {
		var key, value string
		if err = rows.Scan(&key, &value); err != nil {
			return routing.HealthPolicy{}, err
		}
		switch key {
		case "health.failure_threshold":
			n, parseErr := strconv.Atoi(value)
			if parseErr != nil {
				return routing.HealthPolicy{}, fmt.Errorf("invalid setting %s: %w", key, parseErr)
			}
			policy.FailureThreshold = n
		case "health.failure_window_seconds":
			n, parseErr := strconv.ParseInt(value, 10, 64)
			if parseErr != nil {
				return routing.HealthPolicy{}, fmt.Errorf("invalid setting %s: %w", key, parseErr)
			}
			policy.FailureWindowSeconds = n
		case "health.circuit_open_seconds":
			n, parseErr := strconv.ParseInt(value, 10, 64)
			if parseErr != nil {
				return routing.HealthPolicy{}, fmt.Errorf("invalid setting %s: %w", key, parseErr)
			}
			policy.CircuitOpenSeconds = n
		case "health.rate_limit_cooldown_seconds":
			n, parseErr := strconv.ParseInt(value, 10, 64)
			if parseErr != nil {
				return routing.HealthPolicy{}, fmt.Errorf("invalid setting %s: %w", key, parseErr)
			}
			policy.RateLimitCooldownSeconds = n
		case "health.max_cooldown_seconds":
			n, parseErr := strconv.ParseInt(value, 10, 64)
			if parseErr != nil {
				return routing.HealthPolicy{}, fmt.Errorf("invalid setting %s: %w", key, parseErr)
			}
			policy.MaxCooldownSeconds = n
		case "health.credential_cooldown_seconds":
			n, parseErr := strconv.ParseInt(value, 10, 64)
			if parseErr != nil {
				return routing.HealthPolicy{}, fmt.Errorf("invalid setting %s: %w", key, parseErr)
			}
			policy.CredentialCooldownSeconds = n
		}
	}
	if err = rows.Err(); err != nil {
		return routing.HealthPolicy{}, err
	}
	return policy, nil
}

// ReadRouteDependencies builds just the inputs ValidateRouteContracts reads.
// The complete release is compiled once, after the new revision is staged.
func ReadRouteDependencies(ctx context.Context, tx pgx.Tx, route routing.Route) (*routing.Snapshot, error) {
	s := &routing.Snapshot{Providers: map[string]routing.Provider{}}
	ids := make([]string, 0, len(route.Targets))
	for _, t := range route.Targets {
		ids = append(ids, t.ProviderID)
	}
	if err := readSnapshotProviders(ctx, tx, s, ids); err != nil {
		return nil, err
	}
	if route.Cache != nil && route.Cache.Mode == "semantic" {
		slug := route.Cache.EmbeddingRoute
		var embedding routing.Route
		err := tx.QueryRow(ctx, `SELECT v.operations FROM olp.routes r JOIN olp.route_revisions v ON v.id=r.latest_revision_id WHERE r.state='active' AND r.slug=$1`, slug).Scan(&embedding.Operations)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return nil, err
		}
		s.Routes = map[string]routing.Route{slug: embedding}
	}
	var err error
	s.Guardrails, err = publication.ReadRegistry(ctx, tx)
	return s, err
}

func readSnapshotProviders(ctx context.Context, tx pgx.Tx, snapshot *routing.Snapshot, ids []string) error {
	rows, err := tx.Query(ctx, "SELECT p.id::text,p.state,r.id::text,r.name,r.configuration,r.models,r.slots,p.project_id::text,"+PluginColumn("r")+" FROM olp.providers p JOIN olp.provider_revisions r ON r.id=p.active_revision_id WHERE p.state IN ('active','disabled') AND ($1::uuid[] IS NULL OR p.id=ANY($1))", ids)
	if err != nil {
		return err
	}
	for rows.Next() {
		var revision routing.ProviderRevision
		if err = rows.Scan(&revision.ID, &revision.State, &revision.RevisionID, &revision.Name, &revision.Configuration, &revision.Models, &revision.Slots, &revision.ProjectID, &revision.InstalledPlugin); err != nil {
			rows.Close()
			return err
		}
		provider, err := routing.DecodeProviderRevision(revision)
		if err != nil {
			rows.Close()
			return err
		}
		provider.Limits = provider.Limits.Configured()
		snapshot.Providers[provider.ID] = provider
	}
	rows.Close()
	if err = rows.Err(); err != nil {
		return err
	}
	if ids != nil {
		return nil
	}
	rows, err = tx.Query(ctx, `SELECT provider_id::text,id::text,amount::text,period,effective_at,ends_at
 FROM olp.commitment_schedules WHERE ends_at IS NULL OR ends_at>clock_timestamp() ORDER BY effective_at`)
	if err != nil {
		return err
	}
	for id, p := range snapshot.Providers {
		p.Commitment = nil
		snapshot.Providers[id] = p
	}
	for rows.Next() {
		var id string
		var c routing.Commitment
		if err = rows.Scan(&id, &c.ID, &c.Amount, &c.Period, &c.EffectiveAt, &c.EndsAt); err != nil {
			rows.Close()
			return err
		}
		snapshot.Commitments[id] = append(snapshot.Commitments[id], c)
		p, ok := snapshot.Providers[id]
		if !ok {
			continue
		}
		if c.EffectiveAt.After(time.Now()) {
			p.PendingCommitment = &c
		} else {
			p.Commitment = &c
		}
		snapshot.Providers[id] = p
	}
	rows.Close()
	return rows.Err()
}

// supplyBudgets lists every spend cap the snapshot declares, for
// reconciliation to keep current: capped connections, capped credential slots
// and routes with a budget.
func supplyBudgets(s *routing.Snapshot) []ledger.SupplyBudget {
	var budgets []ledger.SupplyBudget
	add := func(ownerID, kind string, costs *routing.CostLimits) {
		if costs != nil {
			budgets = append(budgets, ledger.SupplyBudget{OwnerID: ownerID, Kind: kind, Daily: costs.DailyCostLimit, Monthly: costs.MonthlyCostLimit})
		}
	}
	for _, id := range slices.Sorted(maps.Keys(s.Providers)) {
		provider := s.Providers[id]
		if provider.Limits != nil {
			add(provider.ID, "connection", provider.Limits.Costs())
		}
		for _, slot := range provider.Slots {
			add(slot.ID, "slot", slot.Supply.Costs())
		}
	}
	for _, slug := range slices.Sorted(maps.Keys(s.Routes)) {
		route := s.Routes[slug]
		add(route.ID, "route", route.Budget)
	}
	return budgets
}
