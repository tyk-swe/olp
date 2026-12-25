package release

import (
	"context"
	"encoding/hex"
	"errors"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/tyk-swe/olp/internal/domain/attribution"
	"github.com/tyk-swe/olp/internal/domain/ids"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/limits/ledger"
	"github.com/tyk-swe/olp/internal/platform/database"
	"github.com/tyk-swe/olp/internal/platform/secrets"
)

var ErrDelegationBounds = errors.New("invalid delegation bounds")

type DelegationBounds struct {
	Scopes          []string `json:"scopes"`
	AllowedRoutes   []string `json:"allowed_routes"`
	AllowedToolsets []string `json:"allowed_toolsets,omitempty"`
	AllowedAgents   []string `json:"allowed_agents,omitempty"`
	TTLSeconds      int64    `json:"ttl_seconds,omitempty"`
}

type DelegationGrant struct {
	Token                string    `json:"token"`
	ExpiresAt            time.Time `json:"expires_at"`
	DelegationPairDigest string    `json:"delegation_pair_digest"`
}

func (m *Manager) CreateDelegation(ctx context.Context, agent, key authority.Authority, bounds DelegationBounds) (DelegationGrant, error) {
	if !agent.AgentPrincipal || agent.WorkloadIssuerID == nil || key.WorkloadIssuerID != nil || agent.ProjectID == nil || key.ProjectID == nil || *agent.ProjectID != *key.ProjectID || !slices.Contains(key.Policy.Scopes, "delegate") {
		return DelegationGrant{}, problem.Forbidden()
	}
	if agent.SnapshotID == "" || agent.SnapshotID != key.SnapshotID {
		return DelegationGrant{}, ErrStaleAuthority
	}
	if !bounds.Valid() {
		return DelegationGrant{}, ErrDelegationBounds
	}
	now := time.Now()
	if !bounds.Allowed(agent, key, now) {
		return DelegationGrant{}, problem.Forbidden()
	}
	expiry := boundDelegationExpiry(bounds.Expiry(now, agent.ExpiresAt), key.ExpiresAt)
	token := "olpd_" + secrets.Token()
	tx, err := m.delegationTransaction(ctx, agent.SnapshotID)
	if err != nil {
		return DelegationGrant{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `INSERT INTO olp.agent_delegations(token_digest,project_id,api_key_id,agent_id,issuer_revision,allowed_routes,expires_at,scopes,allowed_toolsets,allowed_agents) VALUES($1,$2,$3,$4,$5,COALESCE($6,'{}'::text[]),$7,$8,COALESCE($9,'{}'::text[]),COALESCE($10,'{}'::text[]))`, m.auth.Digest(secrets.DelegationTokenDigest, token), *key.ProjectID, key.ID, agent.ID, agent.WorkloadRevision, bounds.AllowedRoutes, expiry, bounds.Scopes, bounds.AllowedToolsets, bounds.AllowedAgents); err != nil {
		return DelegationGrant{}, ErrStaleAuthority
	}
	if err := tx.Commit(ctx); err != nil {
		return DelegationGrant{}, ErrStaleAuthority
	}
	pair, _ := m.delegationPair(*key.ProjectID, key.ID, agent.ID, nil)
	return DelegationGrant{Token: token, ExpiresAt: expiry, DelegationPairDigest: pair}, nil
}

func (bounds DelegationBounds) Valid() bool {
	if len(bounds.Scopes) == 0 || len(bounds.Scopes) > 3 || len(bounds.AllowedRoutes) > 100 || len(bounds.AllowedToolsets) > 100 || len(bounds.AllowedAgents) > 100 || bounds.TTLSeconds < 0 || bounds.TTLSeconds > 900 {
		return false
	}
	for index, scope := range bounds.Scopes {
		if !slices.Contains([]string{"inference", "tools", "agents"}, scope) || slices.Contains(bounds.Scopes[:index], scope) {
			return false
		}
	}
	if slices.Contains(bounds.Scopes, "inference") != (len(bounds.AllowedRoutes) > 0) || slices.Contains(bounds.Scopes, "tools") != (len(bounds.AllowedToolsets) > 0) || slices.Contains(bounds.Scopes, "agents") != (len(bounds.AllowedAgents) > 0) {
		return false
	}
	for index, route := range bounds.AllowedRoutes {
		if !ids.ValidRouteSlug(route) || slices.Contains(bounds.AllowedRoutes[:index], route) {
			return false
		}
	}
	for index, raw := range bounds.AllowedToolsets {
		if !ids.Valid(raw) || slices.Contains(bounds.AllowedToolsets[:index], raw) {
			return false
		}
	}
	for index, raw := range bounds.AllowedAgents {
		if !ids.Valid(raw) || slices.Contains(bounds.AllowedAgents[:index], raw) {
			return false
		}
	}
	return true
}

func (m *Manager) AuthenticateDelegation(ctx context.Context, token, assertion string) (*authority.Authority, error) {
	return m.authenticateDelegation(ctx, token, assertion, false)
}

type delegationRow struct {
	keyID, project, agentID, revision string
	memberID                          *string
	routes, scopes, toolsets, agents  []string
	expires                           time.Time
}

func loadDelegationRow(ctx context.Context, tx pgx.Tx, whereSQL string, args ...any) (delegationRow, error) {
	var row delegationRow
	err := tx.QueryRow(ctx, `SELECT api_key_id::text,project_id::text,agent_id::text,issuer_revision::text,allowed_routes,expires_at,consenting_user_id::text,scopes,allowed_toolsets,allowed_agents FROM olp.agent_delegations WHERE `+whereSQL, args...).
		Scan(&row.keyID, &row.project, &row.agentID, &row.revision, &row.routes, &row.expires, &row.memberID, &row.scopes, &row.toolsets, &row.agents)
	if errors.Is(err, pgx.ErrNoRows) {
		return delegationRow{}, ErrInvalidKey
	}
	if err != nil {
		return delegationRow{}, ErrStaleAuthority
	}
	return row, nil
}

func isDelegatingKey(key authority.Authority, exists bool, project string) bool {
	return exists && key.WorkloadIssuerID == nil && key.ProjectID != nil && *key.ProjectID == project && slices.Contains(key.Policy.Scopes, "delegate")
}

func isSubset(items, allowed []string) bool {
	for _, item := range items {
		if !slices.Contains(allowed, item) {
			return false
		}
	}
	return true
}

func (m *Manager) ExchangeMemberConsent(ctx context.Context, agent authority.Authority, consent string, bounds DelegationBounds) (DelegationGrant, error) {
	if !bounds.Valid() {
		return DelegationGrant{}, ErrDelegationBounds
	}
	if !agent.AgentPrincipal || agent.WorkloadIssuerID == nil || agent.ProjectID == nil || agent.RevokedAt != nil || agent.ExpiresAt == nil || !agent.ExpiresAt.After(time.Now()) {
		return DelegationGrant{}, ErrInvalidKey
	}
	tx, err := m.delegationTransaction(ctx, agent.SnapshotID)
	if err != nil {
		return DelegationGrant{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	consentDigest := m.auth.Digest(secrets.DelegationConsentDigest, consent)
	row, err := loadDelegationRow(ctx, tx, `consent_digest=$1 AND consumed_at IS NULL AND revoked_at IS NULL AND expires_at>now() FOR UPDATE`, consentDigest)
	if err != nil {
		return DelegationGrant{}, err
	}
	if agent.ID != row.agentID || *agent.ProjectID != row.project || agent.WorkloadRevision != row.revision {
		return DelegationGrant{}, ErrInvalidKey
	}
	if err := memberDelegationAllowed(ctx, tx, row.memberID, row.project); err != nil {
		return DelegationGrant{}, err
	}
	if !isSubset(bounds.AllowedRoutes, row.routes) || !isSubset(bounds.Scopes, row.scopes) || !isSubset(bounds.AllowedToolsets, row.toolsets) || !isSubset(bounds.AllowedAgents, row.agents) {
		return DelegationGrant{}, problem.Forbidden()
	}
	key, exists := m.currentAuthority().agentPrincipal(row.keyID)
	if !isDelegatingKey(key, exists, row.project) || !bounds.Allowed(agent, key, time.Now()) {
		return DelegationGrant{}, ErrInvalidKey
	}
	token := "olpd_" + secrets.Token()
	expires := boundDelegationExpiry(bounds.Expiry(time.Now(), &row.expires), agent.ExpiresAt)
	if _, err := tx.Exec(ctx, `UPDATE olp.agent_delegations SET token_digest=$1,consent_digest=NULL,allowed_routes=COALESCE($2,'{}'::text[]),expires_at=$3,scopes=$5,allowed_toolsets=COALESCE($6,'{}'::text[]),allowed_agents=COALESCE($7,'{}'::text[]) WHERE consent_digest=$4`, m.auth.Digest(secrets.DelegationTokenDigest, token), bounds.AllowedRoutes, expires, consentDigest, bounds.Scopes, bounds.AllowedToolsets, bounds.AllowedAgents); err != nil {
		return DelegationGrant{}, ErrStaleAuthority
	}
	if err := tx.Commit(ctx); err != nil {
		return DelegationGrant{}, ErrStaleAuthority
	}
	pair, _ := m.delegationPair(row.project, row.keyID, row.agentID, row.memberID)
	return DelegationGrant{Token: token, ExpiresAt: expires, DelegationPairDigest: pair}, nil
}

func (m *Manager) ReauthenticateDelegation(ctx context.Context, token, assertion string) (*authority.Authority, error) {
	return m.authenticateDelegation(ctx, token, assertion, true)
}

func delegatingAgentRefusal(agent *authority.Authority, now time.Time) error {
	if agent == nil || !agent.AgentPrincipal || agent.WorkloadIssuerID == nil || agent.ProjectID == nil || agent.RevokedAt != nil || agent.ExpiresAt == nil || !agent.ExpiresAt.After(now) {
		return ErrInvalidKey
	}
	if agent.PausedAt != nil {
		return ErrPausedKey
	}
	return nil
}

func (m *Manager) authenticateDelegation(ctx context.Context, token, assertion string, consumed bool) (*authority.Authority, error) {
	agent, err := m.AuthenticateContext(ctx, assertion)
	if err != nil {
		return nil, err
	}
	if refusal := delegatingAgentRefusal(agent, time.Now()); refusal != nil {
		return nil, refusal
	}
	tx, err := m.delegationTransaction(ctx, agent.SnapshotID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	tokenDigest := m.auth.Digest(secrets.DelegationTokenDigest, token)
	row, err := loadDelegationRow(ctx, tx, `token_digest=$1 AND (consumed_at IS NOT NULL)=$2 AND revoked_at IS NULL AND expires_at>now() FOR UPDATE`, tokenDigest, consumed)
	if err != nil {
		return nil, err
	}
	if agent.ID != row.agentID || *agent.ProjectID != row.project || agent.WorkloadRevision != row.revision {
		return nil, ErrInvalidKey
	}
	if err := memberDelegationAllowed(ctx, tx, row.memberID, row.project); err != nil {
		return nil, err
	}
	key, exists := m.currentAuthority().agentPrincipal(row.keyID)
	if !isDelegatingKey(key, exists, row.project) {
		return nil, ErrInvalidKey
	}
	now := time.Now()
	if !delegationResourcesAllowed(*agent, key, row.routes, row.toolsets, row.agents, now) {
		return nil, ErrInvalidKey
	}
	if !consumed {
		if _, err := tx.Exec(ctx, `UPDATE olp.agent_delegations SET consumed_at=now() WHERE token_digest=$1`, tokenDigest); err != nil {
			return nil, ErrStaleAuthority
		}
	}
	pairDigest, member := m.delegationPair(row.project, key.ID, agent.ID, row.memberID)
	if err := ledger.EnsureAttributionBudget(ctx, tx, row.project, attribution.DelegationPairKey, pairDigest); err != nil {
		return nil, ErrStaleAuthority
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, ErrStaleAuthority
	}
	return key.Delegated(authority.DelegationDerivation{
		Scopes:      row.scopes,
		Routes:      row.routes,
		Toolsets:    row.toolsets,
		Agents:      row.agents,
		Agent:       *agent,
		MemberID:    member,
		PairDigest:  pairDigest,
		TokenDigest: hex.EncodeToString(tokenDigest),
		ExpiresAt:   boundDelegationExpiry(row.expires, agent.ExpiresAt),
	}), nil
}

func (m *Manager) authorizeDelegatedTask(ctx context.Context, digest []byte, expectedKey, expectedProject, publication, expectedPair, expectedRevision string, admission agentWorkAdmission) (*authority.Authority, error) {
	if m == nil || m.pool == nil {
		return nil, ErrInvalidKey
	}
	snapshot := m.currentAuthority().id
	tx, err := m.delegationTransaction(ctx, snapshot)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	row, err := loadDelegationRow(ctx, tx, `token_digest=$1 AND consumed_at IS NOT NULL AND revoked_at IS NULL AND expires_at>now() FOR SHARE`, digest)
	if err != nil {
		return nil, err
	}
	if row.project != expectedProject || expectedPair == "" && row.keyID != expectedKey || expectedRevision != "" && row.revision != expectedRevision || !slices.Contains(row.scopes, "agents") || !slices.Contains(row.agents, publication) {
		return nil, ErrInvalidKey
	}
	pair, member := m.delegationPair(row.project, row.keyID, row.agentID, row.memberID)
	if expectedPair != "" && pair != expectedPair {
		return nil, ErrInvalidKey
	}
	if err := memberDelegationAllowed(ctx, tx, row.memberID, row.project); err != nil {
		return nil, err
	}
	auth := m.currentAuthority()
	key, keyExists := auth.agentPrincipal(row.keyID)
	owner, ownerExists := auth.agentPrincipal(expectedKey)
	policy, principal, currentSnapshot, _, agentExists := auth.taskCapabilityPrincipal(row.agentID, row.revision, &row.expires)
	agent := policy.TaskAuthority(authority.TaskDerivation{
		Identity:         principal,
		SnapshotID:       currentSnapshot,
		WorkloadRevision: row.revision,
		ExpiresAt:        &row.expires,
	})
	now := time.Now()
	current := agentExists && auth.currentAgentPrincipal(agent, "agents", publication, row.project, now, admission)
	if !isDelegatingKey(key, keyExists, row.project) || !isDelegatingKey(owner, ownerExists, row.project) || !current {
		return nil, ErrInvalidKey
	}
	agentPolicy := admission.authority(agent)
	if !delegationResourcesAllowed(agentPolicy, admission.authority(key), row.routes, row.toolsets, row.agents, now) || !delegationResourcesAllowed(agentPolicy, admission.authority(owner), row.routes, row.toolsets, row.agents, now) {
		return nil, ErrInvalidKey
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, ErrStaleAuthority
	}
	return owner.Delegated(authority.DelegationDerivation{
		Scopes:      row.scopes,
		Routes:      row.routes,
		Toolsets:    row.toolsets,
		Agents:      row.agents,
		Agent:       agent,
		MemberID:    member,
		PairDigest:  pair,
		TokenDigest: hex.EncodeToString(digest),
		ExpiresAt:   row.expires,
	}), nil
}

func (m *Manager) AuthorizeDelegatedAgentTask(ctx context.Context, digest, keyID, project, publication string) error {
	raw, err := hex.DecodeString(digest)
	if err != nil {
		return ErrInvalidKey
	}
	_, authorizationErr := m.authorizeDelegatedTask(ctx, raw, keyID, project, publication, "", "", admittedAgentWork)
	return authorizationErr
}

func (m *Manager) delegationPair(project, key, agent string, member *string) (string, string) {
	pair := secrets.DelegationPair(m.auth, project, key, agent, member)
	if member != nil {
		return pair, *member
	}
	return pair, ""
}

func memberDelegationAllowed(ctx context.Context, tx pgx.Tx, memberID *string, project string) error {
	if memberID == nil {
		return nil
	}
	var role, scope, projectRole string
	err := tx.QueryRow(ctx, `SELECT u.role,u.access_scope,COALESCE(m.role,'') FROM olp.users u LEFT JOIN olp.effective_project_members m ON m.user_id=u.id AND m.project_id=$2 WHERE u.id=$1 AND u.active AND u.oidc_authorized`, *memberID, project).Scan(&role, &scope, &projectRole)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrInvalidKey
	}
	if err != nil {
		return ErrStaleAuthority
	}
	if !authority.CanConsentToDelegation(role, scope, projectRole) {
		return ErrInvalidKey
	}
	return nil
}

func (m *Manager) delegationTransaction(ctx context.Context, expected string) (pgx.Tx, error) {
	status := m.currentAuthority()
	if !status.loaded || status.id != expected || time.Since(status.readAt) > AuthorityStaleAfter {
		return nil, ErrStaleAuthority
	}
	tx, err := m.pool.Begin(ctx)
	if err != nil {
		return nil, ErrStaleAuthority
	}
	if err := database.Acquire(ctx, tx, database.Directory(database.Shared), database.Authority(database.Shared)); err != nil {
		_ = tx.Rollback(ctx)
		return nil, ErrStaleAuthority
	}
	var current string
	if err := tx.QueryRow(ctx, "SELECT id::text FROM olp.runtime_authority WHERE singleton FOR SHARE").Scan(&current); err != nil || current != status.id {
		_ = tx.Rollback(ctx)
		return nil, ErrStaleAuthority
	}
	return tx, nil
}

func delegationResourcesAllowed(agent, key authority.Authority, routes, toolsets, agents []string, now time.Time) bool {
	for _, route := range routes {
		if !agent.Allows("inference", route, agent.ProjectID, now) || !key.Allows("inference", route, key.ProjectID, now) {
			return false
		}
	}
	for _, toolset := range toolsets {
		if !agent.AllowsResource("tools", toolset, *agent.ProjectID, now) || !key.AllowsResource("tools", toolset, *key.ProjectID, now) {
			return false
		}
	}
	for _, allowed := range agents {
		if !agent.AllowsResource("agents", allowed, *agent.ProjectID, now) || !key.AllowsResource("agents", allowed, *key.ProjectID, now) {
			return false
		}
	}
	return true
}

func (bounds DelegationBounds) Allowed(agent, key authority.Authority, now time.Time) bool {
	return delegationResourcesAllowed(agent, key, bounds.AllowedRoutes, bounds.AllowedToolsets, bounds.AllowedAgents, now)
}

func (bounds DelegationBounds) Expiry(now time.Time, bound *time.Time) time.Time {
	if bounds.TTLSeconds == 0 {
		return boundDelegationExpiry(now.Add(5*time.Minute), bound)
	}
	return boundDelegationExpiry(now.Add(time.Duration(bounds.TTLSeconds)*time.Second), bound)
}

func boundDelegationExpiry(expiry time.Time, bound *time.Time) time.Time {
	if bound != nil && bound.Before(expiry) {
		return *bound
	}
	return expiry
}
