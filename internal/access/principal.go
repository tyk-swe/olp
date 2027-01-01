package access

import (
	"context"
	"crypto/hmac"
	"encoding/base64"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/domain/ids"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/platform/database"
	"github.com/tyk-swe/olp/internal/platform/secrets"
)

const UserColumns = "u.id::text,u.email,u.display_name,u.role,u.active,u.access_scope,u.etag::text,u.created_at,u.updated_at"

func ScanUser(row pgx.Row) (authz.User, error) {
	var u authz.User
	err := row.Scan(&u.ID, &u.Email, &u.DisplayName, &u.Role, &u.Active, &u.AccessScope, &u.ETag, &u.CreatedAt, &u.UpdatedAt)
	return u, err
}

// Authenticate resolves the caller from a management token or the session
// cookie and, for a browser session, requires the CSRF proof on unsafe
// methods. It authorizes no operation.
func (s *Server) Authenticate(r *http.Request, q database.Queryer) (authz.Principal, error) {
	if secret, ok := managementBearer(r); ok {
		return s.machinePrincipal(r, q, secret)
	}
	var p authz.Principal
	p.Kind = "user"
	p.Token = CookieValue(r, SessionCookie)
	var projectData, orgData []byte
	err := q.QueryRow(r.Context(), "SELECT "+UserColumns+",s.id::text,u.role_management,COALESCE((SELECT jsonb_object_agg(m.project_id,m.role) FROM olp.effective_project_members m WHERE m.user_id=u.id),'{}'::jsonb),COALESCE((SELECT jsonb_object_agg(o.organization_id,o.role) FROM olp.organization_members o WHERE o.user_id=u.id),'{}'::jsonb) FROM olp.sessions s JOIN olp.users u ON u.id=s.user_id WHERE s.digest=$1 AND s.expires_at>now() AND u.active AND u.oidc_authorized AND (s.auth_method<>'local' OR s.mfa_verified OR (NOT EXISTS(SELECT 1 FROM olp.mfa_factors f WHERE f.user_id=u.id) AND NOT COALESCE((SELECT value<>'false' FROM olp.settings WHERE key='auth.mfa_required'),false)))", s.auth.Digest(secrets.SessionDigest, p.Token)).Scan(&p.ID, &p.Email, &p.DisplayName, &p.Role, &p.Active, &p.AccessScope, &p.ETag, &p.CreatedAt, &p.UpdatedAt, &p.SessionID, &p.RoleSource, &projectData, &orgData)
	if errors.Is(err, pgx.ErrNoRows) {
		return p, problem.Fail(401, "authentication_required", "Sign in to continue.")
	}
	if err != nil {
		return p, err
	}
	p.AllProjects = p.AccessScope == "global"
	var projects map[string]string
	if err = json.Unmarshal(projectData, &projects); err != nil {
		return p, err
	}
	if len(projects) > 0 {
		p.Projects = projects
	}
	if err = decodeOrganizations(orgData, &p); err != nil {
		return p, err
	}
	if r.Method != "GET" && r.Method != "HEAD" && !hmac.Equal([]byte(r.Header.Get(csrfHeader)), []byte(s.CSRF(p.Token))) {
		return p, problem.Fail(403, "csrf_invalid", "Reload the console before trying again.")
	}
	return p, nil
}
func managementBearer(r *http.Request) (string, bool) {
	const prefix = "Bearer olpm_"
	header := r.Header.Get("Authorization")
	if !strings.HasPrefix(header, prefix) {
		return "", false
	}
	return strings.TrimPrefix(header, "Bearer "), true
}

// machinePrincipal authenticates a management token. A token acts within its
// creator's current authority: an inactive or deauthorized creator retires it,
// Authorize bounds its scopes by the creator's role, and an assigned creator
// narrows it to the creator's projects and project roles. The stored token is
// never changed.
func (s *Server) machinePrincipal(r *http.Request, q database.Queryer, secret string) (authz.Principal, error) {
	parts := strings.Split(secret, "_")
	if len(parts) != 3 {
		return authz.Principal{}, problem.Fail(401, "authentication_required", "Sign in to continue.")
	}
	return loadMachinePrincipal(r.Context(), q, "", parts[1], func(digest []byte) bool {
		return hmac.Equal(digest, s.auth.Digest(secrets.ManagementTokenDigest, secret))
	})
}

// StoredMachinePrincipalByID resolves a persisted management token for trusted
// internal execution such as an asynchronous export worker. It applies the
// same liveness, creator, role, scope, and project-boundary checks as a request
// token without accepting or bypassing request digests.
func StoredMachinePrincipalByID(ctx context.Context, q database.Queryer, tokenID string) (authz.Principal, error) {
	if strings.TrimSpace(tokenID) == "" {
		return authz.Principal{}, problem.Fail(401, "authentication_required", "Sign in to continue.")
	}
	return loadMachinePrincipal(ctx, q, tokenID, "", nil)
}

func loadMachinePrincipal(ctx context.Context, q database.Queryer, tokenID, lookupID string, verifyDigest func([]byte) bool) (authz.Principal, error) {
	var p authz.Principal
	p.Kind = "machine"
	selector, key := "t.lookup_id=$1", lookupID
	if tokenID != "" {
		selector, key = "t.id=$1::uuid", tokenID
	}
	var digest, data, projectData, memberData, orgData []byte
	var live, allProjects bool
	var creatorScope, creatorRole string
	err := q.QueryRow(ctx, `SELECT t.id::text,t.name,t.scopes,t.digest,t.created_by::text,
		t.expires_at>now() AND t.revoked_at IS NULL AND u.active AND u.oidc_authorized,
		t.all_projects,t.project_ids,u.role,u.access_scope,u.role_management,
		COALESCE((SELECT jsonb_object_agg(m.project_id,m.role) FROM olp.effective_project_members m WHERE m.user_id=u.id),'{}'::jsonb),
		CASE WHEN t.all_projects THEN COALESCE((SELECT jsonb_object_agg(o.organization_id,o.role) FROM olp.organization_members o WHERE o.user_id=u.id),'{}'::jsonb) ELSE '{}'::jsonb END
		FROM olp.management_tokens t JOIN olp.users u ON u.id=t.created_by WHERE `+selector, key).Scan(&p.ID, &p.DisplayName, &data, &digest, &p.Creator, &live, &allProjects, &projectData, &creatorRole, &creatorScope, &p.RoleSource, &memberData, &orgData)
	if errors.Is(err, pgx.ErrNoRows) || err == nil && (!live || verifyDigest != nil && !verifyDigest(digest)) {
		return p, problem.Fail(401, "authentication_required", "Sign in to continue.")
	}
	if err != nil {
		return p, err
	}
	var names []string
	if err = json.Unmarshal(data, &names); err != nil {
		return p, err
	}
	var scopes []authz.Operation
	for _, name := range names {
		if op, ok := authz.ParseOperation(name); ok {
			scopes = append(scopes, op)
		}
	}
	p = p.Delegated(scopes, creatorRole)
	if allProjects {
		if err = decodeOrganizations(orgData, &p); err != nil {
			return p, err
		}
	}
	creatorGlobal := creatorScope == "global"
	p.AllProjects = allProjects && creatorGlobal
	if p.AllProjects {
		p.AccessScope = "global"
		return p, nil
	}
	p.AccessScope = "assigned"
	var memberships map[string]string
	if err = json.Unmarshal(memberData, &memberships); err != nil {
		return p, err
	}
	projectIDs := slices.Collect(maps.Keys(memberships))
	if !allProjects {
		if err = json.Unmarshal(projectData, &projectIDs); err != nil {
			return p, err
		}
	}
	p.Projects = map[string]string{}
	for _, id := range projectIDs {
		if creatorGlobal {
			p.Projects[id] = "manager"
		} else if role, ok := memberships[id]; ok {
			p.Projects[id] = role
		}
	}
	return p, nil
}
func (s *Server) CSRF(token string) string {
	return base64.RawURLEncoding.EncodeToString(s.auth.Digest(secrets.CSRFDigest, token))
}

func decodeOrganizations(data []byte, p *authz.Principal) error {
	orgs := map[string]string{}
	if len(data) > 0 {
		if err := json.Unmarshal(data, &orgs); err != nil {
			return err
		}
	}
	p.Organizations = orgs
	return nil
}

// RequireProject checks that p may place a new resource in projectID. A
// project that does not exist answers like one outside p's scope, and the
// unassigned boundary takes an installation-wide principal.
func (s *Server) RequireProject(ctx context.Context, q database.Queryer, p authz.Principal, projectID *string) error {
	if projectID == nil {
		if p.AllProjects {
			return nil
		}
		return problem.Forbidden()
	}
	if err := p.Project(projectID, authz.View); err != nil {
		return err
	}
	if !ids.ValidOrNil(*projectID) {
		return problem.Invalid("project_id", "Use a valid UUID.")
	}
	var exists bool
	if err := q.QueryRow(ctx, "SELECT EXISTS(SELECT 1 FROM olp.projects WHERE id=$1)", *projectID).Scan(&exists); err != nil {
		return err
	}
	if !exists {
		return problem.NotFound
	}
	return p.Project(projectID, authz.Change)
}
