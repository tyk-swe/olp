package release

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/tyk-swe/olp/internal/apikeys"
	"github.com/tyk-swe/olp/internal/domain/attribution"
	"github.com/tyk-swe/olp/internal/keyauthority"
	"github.com/tyk-swe/olp/internal/platform/secrets"
	"github.com/tyk-swe/olp/internal/workload"
)

type workloadIssuer struct {
	ID, Creator, Revision string
	Config                workload.Config
	bindings              map[string]keyauthority.Authority
}

func (m *Manager) loadWorkloadAuthority(ctx context.Context, tx pgx.Tx, state *authorityState) error {
	rows, e := tx.Query(ctx, "SELECT id::text,created_by::text,document,etag::text FROM olp.workload_issuers")
	if e != nil {
		return e
	}
	var issuers []workloadIssuer
	for rows.Next() {
		var issuer workloadIssuer
		var doc []byte
		if e = rows.Scan(&issuer.ID, &issuer.Creator, &doc, &issuer.Revision); e != nil {
			rows.Close()
			return e
		}
		if e = json.Unmarshal(doc, &issuer.Config); e != nil {
			rows.Close()
			return e
		}
		if e = issuer.Config.Validate(); e != nil {
			rows.Close()
			return e
		}
		issuers = append(issuers, issuer)
	}
	rows.Close()
	if e = rows.Err(); e != nil {
		return e
	}
	state.workloadIssuers = map[string]workloadIssuer{}
	type projectPolicy struct {
		templates   keyauthority.LimitTemplates
		groups      keyauthority.RouteGroups
		users       *keyauthority.EndUserPolicy
		attribution attribution.Policy
	}
	projects := map[string]projectPolicy{}
	needed := map[string]bool{}
	ids := []string{}
	for _, issuer := range issuers {
		if !issuer.Config.Enabled {
			continue
		}
		for _, mapping := range issuer.Config.Mappings {
			if !needed[mapping.ProjectID] {
				needed[mapping.ProjectID] = true
				ids = append(ids, mapping.ProjectID)
			}
		}
	}
	if len(ids) > 0 {
		rows, err := tx.Query(ctx, "SELECT id::text,limit_templates,route_groups,end_user_policy,COALESCE(attribution_policy,'{}'::jsonb) FROM olp.projects WHERE id=ANY($1::uuid[])", ids)
		if err != nil {
			return err
		}
		for rows.Next() {
			var id string
			var p projectPolicy
			if err = rows.Scan(&id, &p.templates, &p.groups, &p.users, &p.attribution); err != nil {
				rows.Close()
				return err
			}
			projects[id] = p
		}
		rows.Close()
		if err = rows.Err(); err != nil {
			return err
		}
	}

	for _, issuer := range issuers {
		// Disabled trust must remain revocable even when its serving references
		// are unavailable. Only enabled issuers need compiled mapping authority.
		if !issuer.Config.Enabled {
			state.workloadIssuers[issuer.Config.Issuer] = issuer
			continue
		}
		issuer.bindings = map[string]keyauthority.Authority{}
		for _, mapping := range issuer.Config.Mappings {
			project := mapping.ProjectID
			a := keyauthority.Authority{Issuer: issuer.Creator, ProjectID: &project, InstallationID: m.installation, InstallationBudget: state.installationBudget, ProjectBudget: state.projectBudgets[project], ProjectAttributionBudgets: state.projectAttributionBudgets[project], BudgetIncreases: state.budgetIncreases, Policy: keyauthority.WorkloadPolicy(mapping)}
			a.Policy = a.Policy.InRegion(m.region)
			if org, ok := state.projectOrganizations[project]; ok {
				a.OrganizationID = &org
				a.OrganizationBudget = state.organizationBudgets[org]
			}
			p, exists := projects[project]
			if !exists {
				return fmt.Errorf("workload mapping project is unavailable")
			}
			a.ProjectEndUserPolicy = p.users
			a.ProjectAttributionPolicy = p.attribution
			if e = a.BindRouteGroups(p.groups); e != nil {
				return e
			}
			if e = a.BindLimitTemplates(p.templates); e != nil {
				return e
			}

			issuer.bindings[mapping.Name] = a
		}
		state.workloadIssuers[issuer.Config.Issuer] = issuer
	}
	return nil
}

func (m *Manager) authenticateWorkload(raw string) (*keyauthority.Authority, error) {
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
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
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
		if !keyauthority.ValidEndUserIdentifier(identity.EndUser) {
			return nil, ErrInvalidKey
		}
		base.EndUserDigest = m.EndUserDigest(base.ProjectID, identity.EndUser)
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

// First sight of a verified subject registers only its digest and stable owner.
// The installation lock serializes enrollment with issuer/policy revocation.
func (m *Manager) registerWorkload(ctx context.Context, state *authorityState, issuer workloadIssuer, mapping workload.Mapping, digest string) (keyauthority.Authority, error) {
	m.workloadRegistration.Lock()
	defer m.workloadRegistration.Unlock()
	tx, e := m.pool.Begin(ctx)
	if e != nil {
		return keyauthority.Authority{}, ErrStaleAuthority
	}
	defer tx.Rollback(ctx)
	var current string
	if e = tx.QueryRow(ctx, "SELECT authority_id::text FROM olp.installation WHERE singleton FOR SHARE").Scan(&current); e != nil || current != state.id {
		return keyauthority.Authority{}, ErrStaleAuthority
	}
	if e = apikeys.EnrollWorkloadKey(ctx, tx, apikeys.WorkloadSubject{IssuerID: issuer.ID, CreatedBy: issuer.Creator, Digest: digest, Mapping: mapping}); e != nil {
		return keyauthority.Authority{}, ErrStaleAuthority
	}
	var a keyauthority.Authority
	e = tx.QueryRow(ctx, "SELECT id::text,lookup_id,project_id::text,workload_issuer_id::text,workload_digest,workload_mapping,revoked_at,paused_at FROM olp.api_keys WHERE workload_digest=$1", digest).Scan(&a.ID, &a.LookupID, &a.ProjectID, &a.WorkloadIssuerID, &a.WorkloadDigest, &a.WorkloadMapping, &a.RevokedAt, &a.PausedAt)
	if e != nil {
		return keyauthority.Authority{}, ErrStaleAuthority
	}
	if e = tx.Commit(ctx); e != nil {
		return keyauthority.Authority{}, ErrStaleAuthority
	}
	// This cache entry carries revocation metadata only; permissions always come
	// from the current issuer mapping. It is discarded at authority refresh.
	m.mu.Lock()
	if cur := m.currentAuthority(); cur.id == state.id {
		updated := *cur
		updated.workloadPrincipals = maps.Clone(cur.workloadPrincipals)
		if updated.workloadPrincipals == nil {
			updated.workloadPrincipals = map[string]keyauthority.Authority{}
		}
		updated.workloadPrincipals[digest] = a
		m.authority.Store(&updated)
	}
	m.mu.Unlock()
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
