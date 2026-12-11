package oidc

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/tyk-swe/olp/internal/access"
	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/access/httpkit"
	"github.com/tyk-swe/olp/internal/domain/ids"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/identity"
	"github.com/tyk-swe/olp/internal/identity/saml"
	"github.com/tyk-swe/olp/internal/platform/database"
)

type oidcIdentityItem struct {
	ID          string     `json:"id"`
	Issuer      string     `json:"issuer"`
	EmailAtLink *string    `json:"email_at_link"`
	CreatedAt   time.Time  `json:"created_at"`
	LastLoginAt *time.Time `json:"last_login_at"`
	CanUnlink   bool       `json:"can_unlink"`
}

type oidcIdentitiesResponse struct {
	Items                         []oidcIdentityItem `json:"items"`
	LinkingAvailable              bool               `json:"linking_available"`
	HasLocalPassword              bool               `json:"has_local_password"`
	OIDCReauthenticationAvailable bool               `json:"oidc_reauthentication_available"`
}

func mappedRole(c oidcConfiguration, address string, groups []string) string {
	return identity.ResolveMappedRole(identity.RoleMappingPolicy{DefaultRole: c.DefaultRole, EmailMappings: c.EmailMappings, GroupMappings: c.GroupMappings}, address, groups)
}

// Callers restrict identities to the enabled issuer.
func oidcSignInRole(c oidcConfiguration, locallyManaged bool, role string, data []byte) (string, error) {
	// Both supported token authentication methods require the client secret.
	if !c.HasClientSecret || data == nil {
		return "", nil
	}
	var claims oidcRoleClaims
	if err := json.Unmarshal(data, &claims); err != nil {
		return "", err
	}
	// Pairwise subjects can change between clients. Only a verified identity
	// for this client and these claim names proves a usable sign-in path.
	if claims.ClientID != c.ClientID || claims.EmailClaim != c.EmailClaim || claims.GroupsClaim != c.GroupsClaim {
		return "", nil
	}
	// Reducing requested scopes can remove verified email or role claims.
	// Evidence without scopes must be refreshed by a successful sign-in.
	if len(claims.Scopes) == 0 {
		return "", nil
	}
	for _, scope := range claims.Scopes {
		if !slices.Contains(c.Scopes, scope) {
			return "", nil
		}
	}
	if locallyManaged {
		return role, nil
	}
	return mappedRole(c, claims.Email, claims.Groups), nil
}

func usableOIDCIdentities(r *http.Request, q database.Queryer, p authz.Principal, local bool) (map[string]bool, error) {
	c, err := loadOIDC(r.Context(), q)
	if errors.Is(err, pgx.ErrNoRows) || err == nil && !c.Enabled {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	rows, err := q.Query(r.Context(), "SELECT id::text,role_claims FROM olp.oidc_identities WHERE user_id=$1 AND issuer=$2", p.ID, c.Issuer)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	usable := map[string]bool{}
	for rows.Next() {
		var id string
		var data []byte
		if err := rows.Scan(&id, &data); err != nil {
			return nil, err
		}
		role, err := oidcSignInRole(c, local, p.Role, data)
		if err != nil {
			return nil, err
		}
		if role != "" {
			usable[id] = true
		}
	}
	return usable, rows.Err()
}

func (s *API) oidcIdentities(r *http.Request, p authz.Principal) (httpkit.Reply, error) {
	var local, localEnabled, enabled, locallyManaged bool
	if err := s.access.Pool.QueryRow(r.Context(), "SELECT password_hash IS NOT NULL,COALESCE((SELECT value='true' FROM olp.settings WHERE key='auth.local_login_enabled'),true),COALESCE((SELECT (document->>'enabled')::boolean FROM olp.oidc_configuration WHERE singleton),false),role_management<>'oidc' FROM olp.users WHERE id=$1", p.ID).Scan(&local, &localEnabled, &enabled, &locallyManaged); err != nil {
		return httpkit.Reply{}, err
	}
	usable, err := usableOIDCIdentities(r, s.access.Pool, p, locallyManaged)
	if err != nil {
		return httpkit.Reply{}, err
	}
	samlUsable, err := saml.HasUsableIdentityForUser(r, s.access.Pool, p)
	if err != nil {
		return httpkit.Reply{}, err
	}
	hasFallback := locallyManaged && (local && localEnabled && !s.access.LocalLoginDisabled() || samlUsable)
	rows, err := s.access.Pool.Query(r.Context(), "SELECT id::text,issuer,email_at_link,created_at,last_login_at FROM olp.oidc_identities WHERE user_id=$1 ORDER BY created_at,id LIMIT 100", p.ID)
	if err != nil {
		return httpkit.Reply{}, err
	}
	defer rows.Close()
	items := []oidcIdentityItem{}
	for rows.Next() {
		var item oidcIdentityItem
		if err := rows.Scan(&item.ID, &item.Issuer, &item.EmailAtLink, &item.CreatedAt, &item.LastLoginAt); err != nil {
			return httpkit.Reply{}, err
		}
		remaining := len(usable)
		if usable[item.ID] {
			remaining--
		}
		item.CanUnlink = remaining > 0 || hasFallback
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		return httpkit.Reply{}, err
	}
	return httpkit.OK(oidcIdentitiesResponse{
		Items:                         items,
		LinkingAvailable:              enabled,
		HasLocalPassword:              local,
		OIDCReauthenticationAvailable: len(usable) > 0,
	}), nil
}

func (s *API) unlinkOIDCIdentity(r *http.Request, _ authz.Principal) (httpkit.Reply, error) {
	id, err := httpkit.IDParam(r, "identity_id")
	if err != nil {
		return httpkit.Reply{}, err
	}
	return access.Transact(s.access, r, access.Self(r).Owners(), func(tx pgx.Tx, p authz.Principal) (struct{}, error) {
		var owner string
		if err := tx.QueryRow(r.Context(), "SELECT user_id::text FROM olp.oidc_identities WHERE id=$1 FOR UPDATE", id).Scan(&owner); err != nil {
			return struct{}{}, err
		}
		if owner != p.ID {
			return struct{}{}, problem.Forbidden()
		}
		return struct{}{}, nil
	}, func(tx pgx.Tx, p authz.Principal, _ struct{}) (httpkit.Reply, access.Event, error) {
		if err := s.access.ConsumeRecent(r, tx, p, "oidc_unlink", id); err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		if _, err := tx.Exec(r.Context(), "DELETE FROM olp.oidc_identities WHERE id=$1", id); err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		if err := s.checks.EnsureRemainingSignIn(r, tx, s.access, p); err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		if err := s.checks.EnsureUsableOwner(r.Context(), tx, s.access.LocalLoginDisabled()); err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		strength, err := identity.SessionStrength(r.Context(), tx, p.SessionID)
		if err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		rotated, err := s.sessions.ChangeSignInMethod(r, tx, p.ID, strength)
		if err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		rotated.Status, rotated.Body = 204, nil
		return rotated, access.Event{Action: "oidc.unlink", Resource: "oidc_identity", ID: id}, nil
	})
}

// Only called after signature, claims, flow and configuration verification.
// Administrative active status remains independent of external authorization.
func syncOIDCAuthority(r *http.Request, tx pgx.Tx, userID, mapped string) (changed, allowed bool, err error) {
	return identity.SyncFederatedAuthority(r, tx, userID, mapped, "oidc")
}

func oidcFailureRedirect(flow oidcFlow, err error) httpkit.Reply {
	reason := "provider"
	var problem *problem.Problem
	if errors.As(err, &problem) {
		switch problem.Code {
		case "oidc_authorization_denied":
			reason = "cancelled"
		case "oidc_flow_invalid", "oidc_session_changed", "oidc_recent_auth_required":
			reason = "expired"
		case "oidc_provisioning_denied", "account_disabled":
			reason = "denied"
		case "oidc_identity_linked", "oidc_link_required", "oidc_identity_mismatch":
			reason = "link"
		}
	}
	destination := "/login"
	query := url.Values{"oidc_error": {reason}}
	if flow.Kind == "link" || flow.Kind == "reauthenticate" {
		destination = "/settings/profile"
	} else if flow.ReturnTo != "" && identity.SafeReturn(flow.ReturnTo) {
		query.Set("return_to", flow.ReturnTo)
	}
	reply := httpkit.Reply{Status: 303, Location: destination + "?" + query.Encode()}
	if flow.ID != "" {
		reply.Cookies = []*http.Cookie{access.ClearCookie("__Host-olp_oidc_login_" + flow.ID)}
	}
	return reply
}

func (s *API) dispatchOIDCOutcome(r *http.Request, tx pgx.Tx, flow oidcFlow, c oidcConfiguration, p authz.Principal, linkedUserID, linkedIdentityID string, verified verifiedOIDCIdentity) (oidcOutcome, error) {
	switch flow.Kind {
	case "link":
		return s.completeOIDCLink(r, tx, flow, c, p, linkedUserID, verified)
	case "reauthenticate":
		return s.completeOIDCReauth(r, tx, flow, p, linkedUserID, linkedIdentityID)
	default:
		return s.completeOIDCLogin(r, tx, flow, c, linkedUserID, linkedIdentityID, verified)
	}
}

func (s *API) completeOIDCLink(r *http.Request, tx pgx.Tx, flow oidcFlow, c oidcConfiguration, p authz.Principal, existingUserID string, verified verifiedOIDCIdentity) (oidcOutcome, error) {
	if existingUserID != "" {
		return oidcOutcome{}, problem.Fail(409, "oidc_identity_linked", "This identity is already linked.")
	}
	identityID := ids.New()
	if _, err := tx.Exec(r.Context(), "INSERT INTO olp.oidc_identities(id,user_id,issuer,subject,email_at_link,role_claims,last_login_at) VALUES($1,$2,$3,$4,$5,$6,now())", identityID, p.ID, c.Issuer, verified.subject, verified.email, verified.roleClaims); err != nil {
		return oidcOutcome{}, err
	}
	rotated, err := s.sessions.ChangeSignInMethod(r, tx, p.ID, identity.SessionAuth{Method: "oidc"})
	if err != nil {
		return oidcOutcome{}, err
	}
	return oidcOutcome{
		userID:     p.ID,
		identityID: identityID,
		reply:      httpkit.Reply{Status: 303, Location: flow.ReturnTo, Cookies: rotated.Cookies, CSRF: rotated.CSRF},
	}, nil
}

func (s *API) completeOIDCReauth(r *http.Request, tx pgx.Tx, flow oidcFlow, p authz.Principal, userID, identityID string) (oidcOutcome, error) {
	if userID != p.ID {
		return oidcOutcome{}, problem.Fail(403, "oidc_identity_mismatch", "Use an identity already linked to this account.")
	}
	grant, err := s.sessions.GrantRecent(r, tx, p, flow.Purpose, flow.ResourceID, false)
	if err != nil {
		return oidcOutcome{}, err
	}
	return oidcOutcome{
		userID:     userID,
		identityID: identityID,
		reply:      httpkit.Reply{Status: 303, Location: identity.ReauthenticatedLocation(flow.Purpose, flow.ResourceID), Cookies: grant.Cookies},
	}, nil
}

func provisionOIDCUser(ctx context.Context, tx pgx.Tx, c oidcConfiguration, verified verifiedOIDCIdentity) (string, string, error) {
	var existing bool
	if err := tx.QueryRow(ctx, "SELECT EXISTS(SELECT 1 FROM olp.users WHERE email=$1)", verified.email).Scan(&existing); err != nil {
		return "", "", err
	}
	if existing {
		return "", "", problem.Fail(409, "oidc_link_required", "Sign in to your existing account and link this identity from your profile.")
	}
	role := mappedRole(c, verified.email, verified.groups)
	if role == "" {
		return "", "", problem.Fail(403, "oidc_provisioning_denied", "No role mapping authorizes this identity.")
	}
	var complete bool
	if err := tx.QueryRow(ctx, "SELECT setup_complete FROM olp.installation WHERE singleton").Scan(&complete); err != nil {
		return "", "", err
	}
	if !complete {
		return "", "", problem.Fail(403, "setup_required", "Complete owner setup before OIDC sign-in.")
	}
	userID := ids.New()
	identityID := ids.New()
	var name string
	if raw := verified.claims["name"]; len(raw) == 0 || json.Unmarshal(raw, &name) != nil || problem.ValidateText("display_name", name, 100) != nil {
		name = verified.email
	}
	if _, err := tx.Exec(ctx, "INSERT INTO olp.users(id,email,display_name,role,etag,role_management) VALUES($1,$2,$3,$4,$5,'oidc')", userID, verified.email, name, role, ids.New()); err != nil {
		return "", "", err
	}
	if _, err := tx.Exec(ctx, "INSERT INTO olp.oidc_identities(id,user_id,issuer,subject,email_at_link,role_claims,last_login_at) VALUES($1,$2,$3,$4,$5,$6,now())", identityID, userID, c.Issuer, verified.subject, verified.email, verified.roleClaims); err != nil {
		return "", "", err
	}
	return userID, identityID, nil
}

func (s *API) completeOIDCLogin(r *http.Request, tx pgx.Tx, flow oidcFlow, c oidcConfiguration, existingUserID, existingIdentityID string, verified verifiedOIDCIdentity) (oidcOutcome, error) {
	userID, identityID := existingUserID, existingIdentityID
	if userID == "" {
		var err error
		userID, identityID, err = provisionOIDCUser(r.Context(), tx, c, verified)
		if err != nil {
			return oidcOutcome{}, err
		}
	}
	var active bool
	if err := tx.QueryRow(r.Context(), "SELECT active FROM olp.users WHERE id=$1", userID).Scan(&active); err != nil {
		return oidcOutcome{}, err
	}
	if !active {
		return oidcOutcome{}, problem.Fail(403, "account_disabled", "This account is disabled.")
	}
	session, err := s.sessions.NewSession(r, tx, userID, identity.SessionAuth{Method: "oidc"})
	if err != nil {
		return oidcOutcome{}, err
	}
	return oidcOutcome{
		userID:     userID,
		identityID: identityID,
		reply:      httpkit.Reply{Status: 303, Location: flow.ReturnTo, Cookies: session.Cookies, CSRF: session.CSRF},
	}, nil
}

func UsableOwner(ctx context.Context, tx pgx.Tx) (bool, error) {
	c, err := loadOIDC(ctx, tx)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && !c.Enabled) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	rows, err := tx.Query(ctx, `SELECT u.role_management<>'oidc',i.role_claims
        FROM olp.users u JOIN olp.oidc_identities i ON i.user_id=u.id
        WHERE u.active AND u.oidc_authorized AND u.role='owner' AND u.access_scope='global' AND i.issuer=$1`, c.Issuer)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	for rows.Next() {
		var local bool
		var data []byte
		if err := rows.Scan(&local, &data); err != nil {
			return false, err
		}
		role, err := oidcSignInRole(c, local, "owner", data)
		if err != nil {
			return false, err
		}
		if role == "owner" {
			return true, nil
		}
	}
	return false, rows.Err()
}

func HasUsableIdentity(r *http.Request, tx pgx.Tx, p authz.Principal, management string) (bool, error) {
	usable, err := usableOIDCIdentities(r, tx, p, management != "oidc")
	return len(usable) > 0, err
}
