package release

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/tyk-swe/olp/internal/domain/attribution"
	"github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/identity/keys"
	"github.com/tyk-swe/olp/internal/identity/workload"
	"github.com/tyk-swe/olp/internal/platform/database"
	"github.com/tyk-swe/olp/internal/platform/secrets"
)

type workloadIssuer struct {
	ID, Creator, Revision string
	Config                workload.Config
	bindings              map[string]authority.Authority
}

type workloadProjectPolicy struct {
	templates   authority.LimitTemplates
	groups      authority.RouteGroups
	users       *authority.EndUserPolicy
	attribution attribution.Policy
}

func (m *Manager) loadWorkloadAuthority(ctx context.Context, tx pgx.Tx, state *authorityState) error {
	issuers, err := queryWorkloadIssuers(ctx, tx)
	if err != nil {
		return err
	}
	projects, err := queryWorkloadProjectPolicies(ctx, tx, issuers)
	if err != nil {
		return err
	}
	state.workloadIssuers = map[string]workloadIssuer{}
	for _, issuer := range issuers {
		if !issuer.Config.Enabled {
			state.workloadIssuers[issuer.Config.Issuer] = issuer
			continue
		}
		bindings, err := m.compileWorkloadBindings(issuer, state, projects)
		if err != nil {
			return err
		}
		issuer.bindings = bindings
		state.workloadIssuers[issuer.Config.Issuer] = issuer
	}
	return nil
}

func queryWorkloadIssuers(ctx context.Context, tx pgx.Tx) ([]workloadIssuer, error) {
	rows, err := tx.Query(ctx, "SELECT id::text,created_by::text,document,etag::text FROM olp.workload_issuers")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var issuers []workloadIssuer
	for rows.Next() {
		var issuer workloadIssuer
		var doc []byte
		if err = rows.Scan(&issuer.ID, &issuer.Creator, &doc, &issuer.Revision); err != nil {
			return nil, err
		}
		if err = json.Unmarshal(doc, &issuer.Config); err != nil {
			return nil, err
		}
		if err = issuer.Config.Validate(); err != nil {
			return nil, err
		}
		issuers = append(issuers, issuer)
	}
	return issuers, rows.Err()
}

func queryWorkloadProjectPolicies(ctx context.Context, tx pgx.Tx, issuers []workloadIssuer) (map[string]workloadProjectPolicy, error) {
	needed := map[string]bool{}
	var projectIDs []string
	for _, issuer := range issuers {
		if !issuer.Config.Enabled {
			continue
		}
		for _, mapping := range issuer.Config.Mappings {
			if !needed[mapping.ProjectID] {
				needed[mapping.ProjectID] = true
				projectIDs = append(projectIDs, mapping.ProjectID)
			}
		}
	}
	projects := make(map[string]workloadProjectPolicy, len(projectIDs))
	if len(projectIDs) == 0 {
		return projects, nil
	}
	rows, err := tx.Query(ctx, "SELECT id::text,limit_templates,route_groups,end_user_policy,COALESCE(attribution_policy,'{}'::jsonb) FROM olp.projects WHERE id=ANY($1::uuid[])", projectIDs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var p workloadProjectPolicy
		if err = rows.Scan(&id, &p.templates, &p.groups, &p.users, &p.attribution); err != nil {
			return nil, err
		}
		projects[id] = p
	}
	return projects, rows.Err()
}

func (m *Manager) compileWorkloadBindings(issuer workloadIssuer, state *authorityState, projects map[string]workloadProjectPolicy) (map[string]authority.Authority, error) {
	bindings := make(map[string]authority.Authority, len(issuer.Config.Mappings))
	for _, mapping := range issuer.Config.Mappings {
		project := mapping.ProjectID
		a := authority.Authority{
			Issuer:                    issuer.Creator,
			ProjectID:                 &project,
			InstallationID:            m.installation,
			InstallationBudget:        state.installationBudget,
			ProjectBudget:             state.projectBudgets[project],
			ProjectAttributionBudgets: state.projectAttributionBudgets[project],
			BudgetIncreases:           state.budgetIncreases,
			Policy:                    authority.WorkloadPolicy(mapping).InRegion(m.region),
		}
		if org, ok := state.projectOrganizations[project]; ok {
			a.OrganizationID = &org
			a.OrganizationBudget = state.organizationBudgets[org]
		}
		p, exists := projects[project]
		if !exists {
			return nil, fmt.Errorf("workload mapping project is unavailable")
		}
		a.ProjectEndUserPolicy = p.users
		a.ProjectEndUsers = state.projectEndUsers[project]
		a.ProjectAttributionPolicy = p.attribution
		if err := a.BindRouteGroups(p.groups); err != nil {
			return nil, err
		}
		if err := a.BindLimitTemplates(p.templates); err != nil {
			return nil, err
		}
		bindings[mapping.Name] = a
	}
	return bindings, nil
}

func (m *Manager) authenticateWorkload(ctx context.Context, raw string) (*authority.Authority, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	token, e := workload.Parse(raw)
	if e != nil {
		return nil, ErrInvalidKey
	}
	state := m.currentAuthority()
	issuer, ok := state.workloadIssuers[token.Issuer()]
	if !ok || !issuer.Config.Enabled {
		return nil, ErrInvalidKey
	}
	// Reject disabled algorithms/key IDs before any refresh request.
	if !token.Allowed(issuer.Config, time.Now()) {
		return nil, ErrInvalidKey
	}
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	keys, e := m.workloadKeys.Keys(ctx, issuer.ID, issuer.Config.JWKSURL, token.KeyID(), time.Now())
	if e != nil {
		return nil, ErrStaleAuthority
	}
	identity, e := token.Verify(issuer.Config, keys, time.Now())
	if e != nil {
		return nil, ErrInvalidKey
	}
	digest := workloadIdentityDigest(m.auth, issuer.Config.Issuer, identity)
	base, ok := issuer.bindings[identity.Mapping.Name]
	if !ok {
		return nil, ErrInvalidKey
	}
	principal, known := state.workloadPrincipals[digest]
	if !known {
		principal, e = m.registerWorkload(ctx, state, issuer, identity.Mapping, digest)
		if e != nil {
			return nil, e
		}
	}
	if principal.ProjectID == nil || *principal.ProjectID != identity.Mapping.ProjectID || principal.WorkloadMapping != identity.Mapping.Name || principal.WorkloadIssuerID == nil || *principal.WorkloadIssuerID != issuer.ID {
		return nil, ErrInvalidKey
	}
	base.ID = principal.ID
	base.LookupID = principal.LookupID
	base.LimitLookupID = principal.LimitLookupID
	base.RevokedAt = principal.RevokedAt
	base.PausedAt = principal.PausedAt
	base.WorkloadIssuerID = principal.WorkloadIssuerID
	base.WorkloadDigest = digest
	base.WorkloadMapping = identity.Mapping.Name
	base.WorkloadRevision = issuer.Revision
	base.SnapshotID = state.id
	base.AgentPrincipal = identity.Mapping.AgentPrincipal
	base.ExpiresAt = &identity.ExpiresAt
	if identity.Mapping.EndUserClaim != nil {
		if !authority.ValidEndUserIdentifier(identity.EndUser) {
			return nil, ErrInvalidKey
		}
		base = base.WithRequestContext(base.Attribution, m.EndUserDigest(base.ProjectID, identity.EndUser))
	}
	if !base.AllowsEndUser(base.EndUserDigest) {
		return nil, ErrInvalidKey
	}
	latest := m.currentAuthority()
	current := latest.id == state.id && time.Since(latest.readAt) <= AuthorityStaleAfter
	if !current {
		return nil, ErrStaleAuthority
	}
	return &base, nil
}

const workloadRegistrationTimeout = 8 * time.Second

func (m *Manager) cachedWorkloadPrincipal(authorityID, digest string) (authority.Authority, bool) {
	cur := m.currentAuthority()
	if cur.id != authorityID {
		return authority.Authority{}, false
	}
	principal, known := cur.workloadPrincipals[digest]
	return principal, known
}

// First sight of a verified subject registers only its digest and stable owner.
func (m *Manager) registerWorkload(ctx context.Context, state *authorityState, issuer workloadIssuer, mapping workload.Mapping, digest string) (authority.Authority, error) {
	if principal, known := m.cachedWorkloadPrincipal(state.id, digest); known {
		return principal, nil
	}
	if ctx.Err() != nil {
		return authority.Authority{}, ErrStaleAuthority
	}
	key := state.id + "\x00" + digest
	ch := m.workloadRegistration.DoChan(key, func() (any, error) {
		if principal, known := m.cachedWorkloadPrincipal(state.id, digest); known {
			return principal, nil
		}
		regCtx, cancel := context.WithTimeout(context.Background(), workloadRegistrationTimeout)
		defer cancel()
		persist := m.registerWorkloadTx
		if persist == nil {
			persist = m.persistWorkloadRegistration
		}
		a, err := persist(regCtx, state, issuer, mapping, digest)
		if err != nil {
			return nil, ErrStaleAuthority
		}
		// This cache entry carries revocation metadata only; permissions always come
		// from the current issuer mapping. It is discarded at authority refresh.
		m.authorityMu.Lock()
		if cur := m.currentAuthority(); cur.id == state.id {
			updated := *cur
			updated.workloadPrincipals = maps.Clone(cur.workloadPrincipals)
			if updated.workloadPrincipals == nil {
				updated.workloadPrincipals = map[string]authority.Authority{}
			}
			updated.workloadPrincipals[digest] = a
			m.authority.Store(&updated)
		}
		m.authorityMu.Unlock()
		return a, nil
	})
	select {
	case <-ctx.Done():
		return authority.Authority{}, ErrStaleAuthority
	case res := <-ch:
		if res.Err != nil {
			return authority.Authority{}, res.Err
		}
		principal, ok := res.Val.(authority.Authority)
		if !ok {
			return authority.Authority{}, ErrStaleAuthority
		}
		return principal, nil
	}
}

func (m *Manager) persistWorkloadRegistration(ctx context.Context, state *authorityState, issuer workloadIssuer, mapping workload.Mapping, digest string) (authority.Authority, error) {
	tx, e := m.pool.Begin(ctx)
	if e != nil {
		return authority.Authority{}, ErrStaleAuthority
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := database.Acquire(ctx, tx, database.Creation("workload_subject", issuer.ID, digest), database.Authority(database.Shared)); err != nil {
		return authority.Authority{}, ErrStaleAuthority
	}
	var current string
	if e = tx.QueryRow(ctx, "SELECT id::text FROM olp.runtime_authority WHERE singleton FOR SHARE").Scan(&current); e != nil || current != state.id {
		return authority.Authority{}, ErrStaleAuthority
	}
	if e = keys.EnrollWorkloadKey(ctx, tx, keys.WorkloadSubject{IssuerID: issuer.ID, CreatedBy: issuer.Creator, Digest: digest, Mapping: mapping}); e != nil {
		return authority.Authority{}, ErrStaleAuthority
	}
	var a authority.Authority
	e = tx.QueryRow(ctx, "SELECT id::text,lookup_id,project_id::text,workload_issuer_id::text,workload_digest,workload_mapping,revoked_at,paused_at FROM olp.api_keys WHERE workload_digest=$1", digest).Scan(&a.ID, &a.LookupID, &a.ProjectID, &a.WorkloadIssuerID, &a.WorkloadDigest, &a.WorkloadMapping, &a.RevokedAt, &a.PausedAt)
	if e != nil {
		return authority.Authority{}, ErrStaleAuthority
	}
	if e = tx.Commit(ctx); e != nil {
		return authority.Authority{}, ErrStaleAuthority
	}
	return a, nil
}

func workloadIdentityDigest(auth *secrets.AuthKey, issuer string, identity workload.Identity) string {
	if identity.Mapping.AgentPrincipal {
		claims, _ := json.Marshal([5]string{issuer, identity.Subject, identity.Mapping.Match["/client_id"], identity.Mapping.Match["/azp"], identity.Mapping.Match["/appid"]})
		return hex.EncodeToString(auth.Digest(secrets.WorkloadAgentDigest, string(claims)))
	}
	claims, _ := json.Marshal([2]string{issuer, identity.Subject})
	return hex.EncodeToString(auth.Digest(secrets.WorkloadDigest, string(claims)))
}

func (m *Manager) VerifyEntraUser(ctx context.Context, raw string, expected authority.Authority, issuer, audience string) (workload.UserAssertion, error) {
	if ctx.Err() != nil || expected.WorkloadIssuerID == nil || expected.EndUserDigest == "" {
		return workload.UserAssertion{}, ErrInvalidKey
	}
	current, err := m.AuthenticateContext(ctx, raw)
	if err != nil || current.WorkloadIssuerID == nil || *current.WorkloadIssuerID != *expected.WorkloadIssuerID || current.ID != expected.ID || current.EndUserDigest != expected.EndUserDigest || current.WorkloadRevision != expected.WorkloadRevision {
		return workload.UserAssertion{}, ErrInvalidKey
	}
	token, parseErr := workload.Parse(raw)
	if parseErr != nil {
		return workload.UserAssertion{}, ErrInvalidKey
	}
	return token.EntraUser(issuer, audience)
}
