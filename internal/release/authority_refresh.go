package release

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/identity/workload"
	"github.com/tyk-swe/olp/internal/limits/ledger"
	"github.com/tyk-swe/olp/internal/routing"
	"golang.org/x/sync/singleflight"
)

type authorityCache struct {
	authority            atomic.Pointer[authorityState]
	authorityMu          sync.Mutex
	authorityRefresh     sync.Mutex
	workloadKeys         *workload.Cache
	workloadRegistration singleflight.Group
	registerWorkloadTx   func(context.Context, *authorityState, workloadIssuer, workload.Mapping, string) (authority.Authority, error)
}

type keyRecord struct {
	expiresAt *time.Time
	authority authority.Authority
	digest    []byte
}

type authorityState struct {
	mcpTools                  map[string]mcpToolAuthority
	agentPrincipals           map[string]authority.Authority
	agentResources            map[string]agentResourceAuthority
	workloadIssuers           map[string]workloadIssuer
	workloadPrincipals        map[string]authority.Authority
	budgetIncreases           map[string]string
	installationBudget        *authority.BudgetPolicy
	projectOrganizations      map[string]string
	organizationBudgets       map[string]*authority.BudgetPolicy
	projectBudgets            map[string]*authority.BudgetPolicy
	projectAttributionBudgets map[string]authority.AttributionBudgets
	projectEndUsers           map[string]*authority.ProjectEndUsers
	loaded                    bool
	readAt                    time.Time
	id                        string
	sequence                  int64
	keys                      map[string]*keyRecord
	// ineligible holds the credential versions and network credentials that
	// may not serve, with why.
	ineligible map[string]routing.Eligibility
}

func (c *authorityCache) currentAuthority() *authorityState {
	if a := c.authority.Load(); a != nil {
		return a
	}
	return &authorityState{}
}

func (m *Manager) refreshAuthority(ctx context.Context) error {
	m.authorityRefresh.Lock()
	defer m.authorityRefresh.Unlock()
	start, err := m.authorityReadTime(ctx)
	if err != nil {
		return fmt.Errorf("authority replica freshness: %w", err)
	}
	tx, err := m.runtimeReadPool().BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return fmt.Errorf("authority: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var id, installation string
	var sequence int64
	var changed []string
	if err = tx.QueryRow(ctx, "SELECT i.id::text,a.id::text,a.sequence,CASE WHEN a.sequence>$1 THEN a.changed_keys END FROM olp.installation i JOIN olp.runtime_authority a USING(singleton) WHERE i.singleton", m.currentAuthority().sequence).Scan(&installation, &id, &sequence, &changed); err != nil {
		return fmt.Errorf("authority: %w", err)
	}
	if installation != m.installation {
		return errors.New("runtime read database belongs to another installation")
	}
	m.authorityMu.Lock()
	prev := m.currentAuthority()
	if prev.loaded && sequence < prev.sequence {
		m.authorityMu.Unlock()
		return ErrStaleAuthority
	}
	unchanged := prev.loaded && prev.id == id && prev.sequence == sequence
	if unchanged {
		updated := *prev
		updated.readAt = start
		m.authority.Store(&updated)
	}
	m.authorityMu.Unlock()
	if unchanged {
		return nil
	}
	defer signal(m.statusChanged)
	// Only reuse immutable state if every intervening generation was a key
	// mutation. A cold start, broad edit or missed suffix needs a full rebuild.
	var keyIDs []string
	var state authorityState
	if n := sequence - prev.sequence; prev.loaded && n > 0 && n <= int64(len(changed)) {
		keyIDs = changed[int64(len(changed))-n:]
		state = *prev
	} else {
		if err = loadAuthorityBudgets(ctx, tx, &state); err != nil {
			return err
		}
		if err = loadAuthorityProjectEndUsers(ctx, tx, &state); err != nil {
			return err
		}
		if err = m.loadWorkloadAuthority(ctx, tx, &state); err != nil {
			return err
		}
		if state.ineligible, err = ReadIneligible(ctx, tx, nil); err != nil {
			return fmt.Errorf("authority: %w", err)
		}
		if state.agentResources, err = loadAgentResourceAuthority(ctx, tx); err != nil {
			return err
		}
		if state.mcpTools, err = loadMCPToolAuthority(ctx, tx); err != nil {
			return err
		}
	}
	state.loaded, state.readAt, state.id, state.sequence = true, start, id, sequence
	if err = m.refreshKeys(ctx, tx, &state, keyIDs); err != nil {
		return err
	}
	m.authorityMu.Lock()
	m.authority.Store(&state)
	m.authorityMu.Unlock()
	m.log.Info("authority refreshed", "sequence", sequence, "keys", len(state.keys), "changed_keys", len(keyIDs), "elapsed", time.Since(start), "ineligible_credentials", len(state.ineligible))
	return nil
}

func loadAuthorityBudgets(ctx context.Context, tx pgx.Tx, state *authorityState) error {
	var err error
	if err = tx.QueryRow(ctx, "SELECT budget_policy FROM olp.installation WHERE singleton").Scan(&state.installationBudget); err != nil {
		return err
	}
	state.budgetIncreases, err = ledger.LoadBudgetIncreases(ctx, tx)
	if err != nil {
		return err
	}
	budgetRows, err := tx.Query(ctx, "SELECT p.id::text,p.budget_policy,p.attribution_budgets,p.organization_id::text,o.budget_policy FROM olp.projects p LEFT JOIN olp.organizations o ON o.id=p.organization_id WHERE p.organization_id IS NOT NULL OR p.budget_policy IS NOT NULL OR p.attribution_budgets<>'{}'::jsonb")
	if err != nil {
		return err
	}
	state.projectOrganizations = map[string]string{}
	state.organizationBudgets = map[string]*authority.BudgetPolicy{}
	state.projectBudgets = map[string]*authority.BudgetPolicy{}
	state.projectAttributionBudgets = map[string]authority.AttributionBudgets{}
	for budgetRows.Next() {
		var project string
		var policy *authority.BudgetPolicy
		var labels authority.AttributionBudgets
		var organization *string
		var organizationPolicy *authority.BudgetPolicy
		if err = budgetRows.Scan(&project, &policy, &labels, &organization, &organizationPolicy); err != nil {
			budgetRows.Close()
			return err
		}
		if organization != nil {
			state.projectOrganizations[project] = *organization
			state.organizationBudgets[*organization] = organizationPolicy
		}
		state.projectBudgets[project] = policy
		state.projectAttributionBudgets[project] = labels
	}
	budgetRows.Close()
	if err = budgetRows.Err(); err != nil {
		return err
	}
	return nil
}

func loadAuthorityProjectEndUsers(ctx context.Context, tx pgx.Tx, state *authorityState) error {
	rows, err := tx.Query(ctx, `SELECT u.project_id::text, u.end_user_digest, u.limit_template, u.limits, u.blocked, COALESCE(p.limit_templates, '{}'::jsonb)
		FROM olp.project_end_users u
		JOIN olp.projects p ON p.id = u.project_id`)
	if err != nil {
		return fmt.Errorf("authority project end users: %w", err)
	}
	defer rows.Close()
	byProject := map[string]map[string]authority.ProjectEndUserEntry{}
	templatesByProject := map[string]authority.LimitTemplates{}
	for rows.Next() {
		var projectID, digest string
		var template *string
		var rawLimits []byte
		var blocked bool
		var rawTemplates []byte
		if err = rows.Scan(&projectID, &digest, &template, &rawLimits, &blocked, &rawTemplates); err != nil {
			return fmt.Errorf("authority project end users: %w", err)
		}
		templates, loaded := templatesByProject[projectID]
		if !loaded {
			if len(rawTemplates) > 0 {
				if err = json.Unmarshal(rawTemplates, &templates); err != nil {
					return fmt.Errorf("authority project %s limit templates: %w", projectID, err)
				}
			}
			templatesByProject[projectID] = templates
		}
		var custom authority.AdmissionLimits
		if len(rawLimits) > 0 {
			if err = json.Unmarshal(rawLimits, &custom); err != nil {
				return fmt.Errorf("authority project %s end user limits: %w", projectID, err)
			}
		}
		compiled, err := authority.CompileProjectEndUserEntry(templates, template, custom, blocked)
		if err != nil {
			return fmt.Errorf("authority project %s end user: %w", projectID, err)
		}
		entries := byProject[projectID]
		if entries == nil {
			entries = map[string]authority.ProjectEndUserEntry{}
			byProject[projectID] = entries
		}
		entries[digest] = compiled
	}
	if err = rows.Err(); err != nil {
		return fmt.Errorf("authority project end users: %w", err)
	}
	state.projectEndUsers = make(map[string]*authority.ProjectEndUsers, len(byProject))
	for projectID, entries := range byProject {
		state.projectEndUsers[projectID] = authority.NewProjectEndUsers(entries)
	}
	return nil
}

// The index can share unchanged entries with older generations. Stamp
// credentials with the generation that authorized this lookup.
func (state *authorityState) agentPrincipal(id string) (authority.Authority, bool) {
	a, ok := state.agentPrincipals[id]
	if ok {
		a.SnapshotID = state.id
	}
	return a, ok
}

func (m *Manager) refreshKeys(ctx context.Context, tx pgx.Tx, state *authorityState, keyIDs []string) error {
	// Bind policy only on freshly decoded keys. Old snapshots may still be
	// in use by in-flight requests.
	previous := state.keys
	state.keys = map[string]*keyRecord{}
	if err := m.loadAuthorityKeys(ctx, tx, state, keyIDs); err != nil {
		return err
	}
	if err := bindAuthorityRouteGroups(ctx, tx, state); err != nil {
		return err
	}
	if keyIDs == nil {
		state.workloadPrincipals = map[string]authority.Authority{}
		state.agentPrincipals = map[string]authority.Authority{}
	} else {
		state.workloadPrincipals = maps.Clone(state.workloadPrincipals)
		state.agentPrincipals = maps.Clone(state.agentPrincipals)
		for _, id := range keyIDs {
			if old, ok := state.agentPrincipals[id]; ok {
				delete(state.workloadPrincipals, old.WorkloadDigest)
				delete(state.agentPrincipals, id)
			}
		}
	}
	for _, record := range state.keys {
		a := record.authority
		if a.WorkloadIssuerID != nil {
			state.workloadPrincipals[a.WorkloadDigest] = a
		}
		state.agentPrincipals[a.ID] = a
	}
	if err := m.loadKeyOverlaps(ctx, tx, state, keyIDs); err != nil {
		return fmt.Errorf("authority overlaps: %w", err)
	}
	if keyIDs != nil {
		now := time.Now()
		changed := make(map[string]bool, len(keyIDs))
		for _, id := range keyIDs {
			changed[id] = true
		}
		for lookup, record := range previous {
			if !changed[record.authority.ID] && (record.expiresAt == nil || record.expiresAt.After(now)) {
				state.keys[lookup] = record
			}
		}
	}
	return nil
}

func (m *Manager) loadAuthorityKeys(ctx context.Context, tx pgx.Tx, state *authorityState, keyIDs []string) error {
	rows, err := tx.Query(ctx, "SELECT k.id::text,k.lookup_id,k.created_by::text,k.project_id::text,k.digest,k.policy,k.expires_at,k.revoked_at,k.budget_group_id::text,g.daily_cost_limit::text,g.monthly_cost_limit::text,g.weekly_cost_limit::text,g.total_cost_limit::text,g.budget_duration,p.end_user_policy,COALESCE(p.attribution_policy,'{}'::jsonb),COALESCE(k.limit_lookup_id,k.lookup_id),g.limit_template,g.requests_per_minute,g.tokens_per_minute,g.max_concurrency,COALESCE(g.cost_basis,'cost'),COALESCE(g.enforcement_mode,'hard'),g.throttle_percent,g.throttle_requests_per_minute,g.throttle_tokens_per_minute,COALESCE(g.rollover_overspend,false),g.rollover_unused_cap::text,k.workload_issuer_id::text,COALESCE(k.workload_digest,''),COALESCE(k.workload_mapping,''),k.paused_at FROM olp.api_keys k LEFT JOIN olp.budget_groups g ON g.id=k.budget_group_id LEFT JOIN olp.projects p ON p.id=k.project_id WHERE ($1::uuid[] IS NULL OR k.id=ANY($1))", keyIDs)
	if err != nil {
		return fmt.Errorf("authority: %w", err)
	}
	for rows.Next() {
		var policy []byte
		record := keyRecord{}
		if err = rows.Scan(&record.authority.ID, &record.authority.LookupID, &record.authority.Issuer, &record.authority.ProjectID, &record.digest, &policy, &record.authority.ExpiresAt, &record.authority.RevokedAt, &record.authority.BudgetGroup.ID, &record.authority.BudgetGroup.Limits.DailyCostLimit, &record.authority.BudgetGroup.Limits.MonthlyCostLimit, &record.authority.BudgetGroup.Limits.WeeklyCostLimit, &record.authority.BudgetGroup.Limits.TotalCostLimit, &record.authority.BudgetGroup.Limits.BudgetDuration, &record.authority.ProjectEndUserPolicy, &record.authority.ProjectAttributionPolicy, &record.authority.LimitLookupID, &record.authority.BudgetGroup.LimitTemplate, &record.authority.BudgetGroup.Limits.RequestsPerMinute, &record.authority.BudgetGroup.Limits.TokensPerMinute, &record.authority.BudgetGroup.Limits.MaxConcurrency, &record.authority.BudgetGroup.Limits.CostBasis, &record.authority.BudgetGroup.Limits.EnforcementMode, &record.authority.BudgetGroup.Limits.ThrottlePercent, &record.authority.BudgetGroup.Limits.ThrottleRequestsPerMinute, &record.authority.BudgetGroup.Limits.ThrottleTokensPerMinute, &record.authority.BudgetGroup.Limits.RolloverOverspend, &record.authority.BudgetGroup.Limits.RolloverUnusedCap, &record.authority.WorkloadIssuerID, &record.authority.WorkloadDigest, &record.authority.WorkloadMapping, &record.authority.PausedAt); err != nil {
			rows.Close()
			return fmt.Errorf("authority: %w", err)
		}
		if err = json.Unmarshal(policy, &record.authority.Policy); err != nil {
			rows.Close()
			return fmt.Errorf("authority: key %s policy: %w", record.authority.ID, err)
		}
		record.authority.SnapshotID = state.id
		record.authority.Policy = record.authority.Policy.InRegion(m.region)
		record.authority.BudgetIncreases = state.budgetIncreases
		record.authority.InstallationID = m.installation
		record.authority.InstallationBudget = state.installationBudget
		if record.authority.ProjectID != nil {
			if org, ok := state.projectOrganizations[*record.authority.ProjectID]; ok {
				record.authority.OrganizationID = &org
				record.authority.OrganizationBudget = state.organizationBudgets[org]
			}
			record.authority.ProjectBudget = state.projectBudgets[*record.authority.ProjectID]
			record.authority.ProjectAttributionBudgets = state.projectAttributionBudgets[*record.authority.ProjectID]
			record.authority.ProjectEndUsers = state.projectEndUsers[*record.authority.ProjectID]
		}
		state.keys[record.authority.LookupID] = &record
	}
	rows.Close()
	if err = rows.Err(); err != nil {
		return fmt.Errorf("authority: %w", err)
	}
	return nil
}

func bindAuthorityRouteGroups(ctx context.Context, tx pgx.Tx, state *authorityState) error {
	// Fetch each needed project's group document once, rather than copying all
	// groups into every key row (including keys which never reference a group).
	var projectIDs []string
	var needed map[string]bool
	for _, record := range state.keys {
		a := record.authority
		if a.WorkloadIssuerID != nil {
			continue
		} // Workload bindings are compiled from current issuer policy.
		if (len(a.Policy.AllowedRouteGroups) == 0 && !a.UsesLimitTemplates()) || a.ProjectID == nil {
			continue
		}
		if needed == nil {
			needed = map[string]bool{}
		}
		if !needed[*a.ProjectID] {
			needed[*a.ProjectID] = true
			projectIDs = append(projectIDs, *a.ProjectID)
		}
	}
	if len(projectIDs) > 0 {
		groupRows, e := tx.Query(ctx, `SELECT id::text,route_groups,limit_templates FROM olp.projects WHERE id=ANY($1::uuid[])`, projectIDs)
		if e != nil {
			return fmt.Errorf("authority route groups: %w", e)
		}
		byProject := map[string]authority.RouteGroups{}
		templatesByProject := map[string]authority.LimitTemplates{}
		for groupRows.Next() {
			var id string
			var groups authority.RouteGroups
			var templates authority.LimitTemplates
			if e = groupRows.Scan(&id, &groups, &templates); e != nil {
				groupRows.Close()
				return e
			}
			byProject[id] = groups
			templatesByProject[id] = templates
		}
		groupRows.Close()
		if e = groupRows.Err(); e != nil {
			return e
		}
		for _, record := range state.keys {
			if record.authority.ProjectID == nil || record.authority.WorkloadIssuerID != nil {
				continue
			}
			if e = record.authority.BindRouteGroups(byProject[*record.authority.ProjectID]); e != nil {
				return fmt.Errorf("authority route groups: %w", e)
			}
			// A revoked key never admits, and its template may since have gone.
			if record.authority.RevokedAt != nil {
				continue
			}
			if e = record.authority.BindLimitTemplates(templatesByProject[*record.authority.ProjectID]); e != nil {
				return e
			}
		}
	}
	return nil
}

func (m *Manager) loadKeyOverlaps(ctx context.Context, tx pgx.Tx, state *authorityState, keyIDs []string) error {
	rows, err := tx.Query(ctx, "SELECT api_key_id::text,lookup_id,digest,expires_at FROM olp.api_key_overlaps WHERE expires_at>now() AND ($1::uuid[] IS NULL OR api_key_id=ANY($1))", keyIDs)
	if err != nil {
		return err
	}
	defer rows.Close()
	var byID map[string]*keyRecord
	for rows.Next() {
		var id, lookup string
		var digest []byte
		var until time.Time
		if err = rows.Scan(&id, &lookup, &digest, &until); err != nil {
			return err
		}
		if byID == nil {
			byID = make(map[string]*keyRecord, len(state.keys))
			for _, r := range state.keys {
				byID[r.authority.ID] = r
			}
		}
		if record, ok := byID[id]; ok {
			overlap := *record
			overlap.digest = digest
			overlap.expiresAt = &until
			overlap.authority.SecretOverlap = &authority.SecretOverlap{LookupID: lookup, ExpiresAt: until}
			state.keys[lookup] = &overlap
		}
	}
	return rows.Err()
}
