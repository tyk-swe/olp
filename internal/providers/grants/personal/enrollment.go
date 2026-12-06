package personal

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	agentcontract "github.com/tyk-swe/olp/internal/domain/agent"
	"github.com/tyk-swe/olp/internal/domain/ids"
	"github.com/tyk-swe/olp/internal/domain/problem"
	keyauthority "github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/platform/database"
	"github.com/tyk-swe/olp/internal/platform/egress"
	"github.com/tyk-swe/olp/internal/platform/secrets"
	"github.com/tyk-swe/olp/internal/routing"
)

type Store struct {
	egress       *egress.Policy
	pool         *pgxpool.Pool
	keys         *secrets.KeyRing
	auth         *secrets.AuthKey
	installation string
}

func NewStore(pool *pgxpool.Pool, installation string, auth *secrets.AuthKey, keys *secrets.KeyRing, policy *egress.Policy) *Store {
	return &Store{egress: policy, pool: pool, keys: keys, auth: auth, installation: installation}
}

type Enrollment struct {
	ID        string     `json:"id"`
	Binding   Binding    `json:"binding"`
	ExpiresAt time.Time  `json:"expires_at"`
	ClaimedAt *time.Time `json:"claimed_at"`
	ClaimedBy *string    `json:"-"`
	StartedBy *string    `json:"-"`
}

type Handoff struct {
	EnrollmentID  string    `json:"enrollment_id"`
	EnrollmentURL string    `json:"enrollment_url"`
	ExpiresAt     time.Time `json:"expires_at"`
}

func liveBinding(ctx context.Context, q database.Queryer, expected Binding) (Binding, error) {
	if expected.AgentID != "" {
		return liveAgentBinding(ctx, q, expected)
	}
	var project, endpoint string
	var config *routing.MCPOAuth
	err := q.QueryRow(ctx, `SELECT s.project_id::text,v.endpoint,v.oauth FROM olp.mcp_servers s JOIN olp.mcp_server_revisions v ON v.id=s.latest_revision_id WHERE s.id=$1 AND s.enabled AND s.retired_at IS NULL`, expected.ServerID).Scan(&project, &endpoint, &config)
	if err != nil || config == nil || !config.Valid() {
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return Binding{}, err
		}
		return Binding{}, ErrRequired
	}
	current := binding(expected.ServerID, project, endpoint, *config, expected.Identity)
	if current.Digest() != expected.Digest() {
		return Binding{}, ErrRequired
	}
	return current, nil
}

func liveAgentBinding(ctx context.Context, q database.Queryer, expected Binding) (Binding, error) {
	row := q.QueryRow(ctx, `SELECT p.project_id::text,v.definition FROM olp.agent_publications p JOIN olp.agent_publication_revisions v ON v.id=p.latest_revision_id WHERE p.id=$1 AND p.kind='agent' AND NOT p.retired`, expected.AgentID)
	return scanAgentBinding(row, expected)
}

func revisionAgentBinding(ctx context.Context, q database.Queryer, expected Binding, revisionID string) (Binding, error) {
	row := q.QueryRow(ctx, `SELECT p.project_id::text,v.definition FROM olp.agent_publications p JOIN olp.agent_publication_revisions v ON v.publication_id=p.id WHERE p.id=$1 AND p.kind='agent' AND v.id=$2`, expected.AgentID, revisionID)
	return scanAgentBinding(row, expected)
}

func scanAgentBinding(row pgx.Row, expected Binding) (Binding, error) {
	var project string
	var draft agentcontract.Draft
	if err := row.Scan(&project, &draft); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return Binding{}, ErrRequired
		}
		return Binding{}, err
	}
	if draft.Agent == nil || draft.Agent.OAuth == nil || !draft.Agent.OAuth.Valid() {
		return Binding{}, ErrRequired
	}
	current := agentBinding(expected.AgentID, project, *draft.Agent, expected.Identity)
	if current.Digest() != expected.Digest() {
		return Binding{}, ErrRequired
	}
	return current, nil
}

func (s *Store) Resolve(ctx context.Context, authority keyauthority.Authority, tool routing.MCPToolsetTool) ([]byte, error) {
	expected, bindErr := Bind(authority, tool)
	if bindErr != nil {
		return nil, bindErr
	}
	if _, err := liveBinding(ctx, s.pool, expected); err != nil {
		return nil, err
	}
	return s.resolveGrant(ctx, expected, "")

}

func (s *Store) AgentBinding(authority keyauthority.Authority, publicationID string, agent agentcontract.Definition) (string, error) {
	expected, err := BindAgent(authority, publicationID, agent)
	if err != nil {
		return "", err
	}
	return expected.Digest(), nil
}

func (s *Store) StartAgent(ctx context.Context, authority keyauthority.Authority, publicationID string, agent agentcontract.Definition) (Handoff, error) {
	expected, err := BindAgent(authority, publicationID, agent)
	if err != nil {
		return Handoff{}, err
	}
	return s.Start(ctx, expected, nil)
}

func (s *Store) ResolveAgent(ctx context.Context, authority keyauthority.Authority, publicationID string, agent agentcontract.Definition) ([]byte, string, error) {
	expected, err := BindAgent(authority, publicationID, agent)
	if err != nil {
		return nil, "", err
	}
	if _, err := liveBinding(ctx, s.pool, expected); err != nil {
		return nil, "", err
	}
	token, err := s.resolveGrant(ctx, expected, "")
	return token, expected.Digest(), err
}

func (s *Store) ResolveAgentTask(ctx context.Context, digest, publicationID, projectID, revisionID string, agent agentcontract.Definition) ([]byte, error) {
	if digest == "" || revisionID == "" || agent.OAuth == nil || !agent.OAuth.Valid() {
		return nil, ErrRequired
	}
	var stored Binding
	if err := s.pool.QueryRow(ctx, `SELECT binding FROM olp.mcp_user_grants WHERE binding_digest=$1 AND agent_id=$2 AND project_id=$3`, digest, publicationID, projectID).Scan(&stored); err != nil {
		return nil, ErrRequired
	}
	expected := agentBinding(publicationID, projectID, agent, stored.Identity)
	if expected.Digest() != digest || stored.Digest() != digest {
		return nil, ErrRequired
	}
	if _, err := revisionAgentBinding(ctx, s.pool, expected, revisionID); err != nil {
		return nil, err
	}
	return s.resolveGrant(ctx, expected, revisionID)
}

func (s *Store) Start(ctx context.Context, expected Binding, startedBy *string) (Handoff, error) {
	var handoff Handoff
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		var startErr error
		handoff, startErr = s.startTx(ctx, tx, expected, startedBy)
		return startErr
	})
	return handoff, err
}

func (s *Store) startTx(ctx context.Context, tx pgx.Tx, expected Binding, startedBy *string) (Handoff, error) {
	if expected.OAuth.EntraOBO != nil {
		return Handoff{}, problem.Invalid("oauth", "Entra on-behalf-of grants require a verified user request, not browser enrollment.")
	}
	if _, err := liveBinding(ctx, tx, expected); err != nil {
		return Handoff{}, err
	}
	id, token := ids.New(), rand.Text()
	expires := time.Now().UTC().Add(10 * time.Minute)
	_, err := tx.Exec(ctx, `INSERT INTO olp.mcp_grant_enrollments(id,server_id,agent_id,project_id,binding,binding_digest,handoff_digest,started_by,expires_at) VALUES($1,NULLIF($2,'')::uuid,NULLIF($3,'')::uuid,$4,$5,$6,$7,$8,$9)`, id, expected.ServerID, expected.AgentID, expected.ProjectID, expected, expected.Digest(), s.auth.Digest(secrets.MCPEnrollmentDigest, token), startedBy, expires)
	if err != nil {
		return Handoff{}, err
	}
	return Handoff{EnrollmentID: id, EnrollmentURL: "/agents/grants#" + id + "." + token, ExpiresAt: expires}, nil
}

func (s *Store) Claim(ctx context.Context, id, token, memberID string) (Enrollment, error) {
	var enrollment Enrollment
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		var claimErr error
		enrollment, claimErr = s.claimTx(ctx, tx, id, token, memberID)
		return claimErr
	})
	return enrollment, err
}

func (s *Store) claimTx(ctx context.Context, tx pgx.Tx, id, token, memberID string) (Enrollment, error) {
	var e Enrollment
	var digest []byte
	if err := tx.QueryRow(ctx, `SELECT id::text,binding,expires_at,claimed_at,claimed_by::text,started_by::text,handoff_digest FROM olp.mcp_grant_enrollments WHERE id=$1 FOR UPDATE`, id).Scan(&e.ID, &e.Binding, &e.ExpiresAt, &e.ClaimedAt, &e.ClaimedBy, &e.StartedBy, &digest); err != nil {
		return Enrollment{}, err
	}
	provided := s.auth.Digest(secrets.MCPEnrollmentDigest, token)
	if subtle.ConstantTimeCompare(provided, digest) != 1 || (e.StartedBy != nil && *e.StartedBy != memberID) {
		return Enrollment{}, problem.Fail(404, "not_found", "The enrollment was not found.")
	}
	if e.ClaimedAt != nil {
		return Enrollment{}, problem.Fail(409, "enrollment_used", "Start a new enrollment. This link has already been used.")
	}
	if !time.Now().Before(e.ExpiresAt) {
		return Enrollment{}, problem.Fail(410, "enrollment_expired", "Start a new enrollment. This link has expired.")
	}
	if _, err := liveBinding(ctx, tx, e.Binding); err != nil {
		return Enrollment{}, err
	}
	claimed := time.Now().UTC()
	if _, err := tx.Exec(ctx, `UPDATE olp.mcp_grant_enrollments SET claimed_at=$2,claimed_by=$3 WHERE id=$1`, id, claimed, memberID); err != nil {
		return Enrollment{}, err
	}
	return Enrollment{ID: e.ID, Binding: e.Binding, ExpiresAt: e.ExpiresAt, ClaimedAt: &claimed, ClaimedBy: &memberID, StartedBy: e.StartedBy}, nil
}
