package saml

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/tyk-swe/olp/internal/access"
	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/access/httpkit"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/identity"
	"github.com/tyk-swe/olp/internal/platform/database"
)

type samlIdentityItem struct {
	ID          string     `json:"id"`
	Issuer      string     `json:"issuer"`
	Subject     string     `json:"subject"`
	EmailAtLink string     `json:"email_at_link"`
	CreatedAt   time.Time  `json:"created_at"`
	LastLoginAt *time.Time `json:"last_login_at"`
}

type samlIdentitiesResponse struct {
	Items                     []samlIdentityItem `json:"items"`
	LinkingAvailable          bool               `json:"linking_available"`
	ReauthenticationAvailable bool               `json:"reauthentication_available"`
}

func samlSignInRole(c samlConfiguration, managed, assigned string, data []byte) string {
	var f samlFacts
	if !c.Enabled || len(data) == 0 || json.Unmarshal(data, &f) != nil || f.EmailAttribute != c.EmailAttribute || f.GroupsAttribute != c.GroupsAttribute {
		return ""
	}
	if managed != "saml" {
		return assigned
	}
	return samlMappedRole(c, f.Email, f.Groups)
}

func UsableOwner(ctx context.Context, q pgx.Tx) (bool, error) {
	c, err := loadSAML(ctx, q)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if !c.Enabled {
		return false, nil
	}
	if _, err = validateSAML(c); err != nil {
		return false, nil
	}
	rows, err := q.Query(ctx, "SELECT u.role_management,i.role_claims FROM olp.users u JOIN olp.saml_identities i ON i.user_id=u.id WHERE u.active AND u.oidc_authorized AND u.role='owner' AND u.access_scope='global' AND i.issuer=$1", c.EntityID)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	for rows.Next() {
		var managed string
		var raw []byte
		if err = rows.Scan(&managed, &raw); err != nil {
			return false, err
		}
		if samlSignInRole(c, managed, "owner", raw) == "owner" {
			return true, nil
		}
	}
	return false, rows.Err()
}

func (s *API) samlIdentities(r *http.Request, p authz.Principal) (httpkit.Reply, error) {
	rows, err := s.access.Pool.Query(r.Context(), "SELECT id::text,issuer,subject,email_at_link,created_at,last_login_at FROM olp.saml_identities WHERE user_id=$1 ORDER BY created_at,id", p.ID)
	if err != nil {
		return httpkit.Reply{}, err
	}
	items, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (samlIdentityItem, error) {
		var item samlIdentityItem
		err := row.Scan(&item.ID, &item.Issuer, &item.Subject, &item.EmailAtLink, &item.CreatedAt, &item.LastLoginAt)
		return item, err
	})
	if err != nil {
		return httpkit.Reply{}, err
	}
	usable, err := usableSAMLIdentities(r, s.access.Pool, p)
	if err != nil {
		return httpkit.Reply{}, err
	}
	c, err := loadSAML(r.Context(), s.access.Pool)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return httpkit.Reply{}, err
	}
	return httpkit.OK(samlIdentitiesResponse{
		Items:                     items,
		LinkingAvailable:          err == nil && c.Enabled,
		ReauthenticationAvailable: len(usable) > 0,
	}), nil
}

func (s *API) unlinkSAML(r *http.Request, _ authz.Principal) (httpkit.Reply, error) {
	id, err := httpkit.IDParam(r, "identity_id")
	if err != nil {
		return httpkit.Reply{}, err
	}
	return access.Transact(s.access, r, access.Self(r).Owners(), func(tx pgx.Tx, p authz.Principal) (struct{}, error) {
		var owner string
		err := tx.QueryRow(r.Context(), "SELECT user_id::text FROM olp.saml_identities WHERE id=$1 AND user_id=$2 FOR UPDATE", id, p.ID).Scan(&owner)
		if errors.Is(err, pgx.ErrNoRows) {
			return struct{}{}, problem.Fail(404, "not_found", "The linked identity was not found.")
		}
		return struct{}{}, err
	}, func(tx pgx.Tx, p authz.Principal, _ struct{}) (httpkit.Reply, access.Event, error) {
		if err := s.access.ConsumeRecent(r, tx, p, "saml_unlink", id); err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		if _, err := tx.Exec(r.Context(), "DELETE FROM olp.saml_identities WHERE id=$1 AND user_id=$2", id, p.ID); err != nil {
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
		session, err := s.sessions.ChangeSignInMethod(r, tx, p.ID, strength)
		if err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		session.Status = 204
		session.Body = nil
		return session, access.Event{Action: "saml.unlink", Resource: "saml_identity", ID: id}, nil
	})
}

func usableSAMLIdentities(r *http.Request, q database.Queryer, p authz.Principal) ([]string, error) {
	var management string
	if err := q.QueryRow(r.Context(), "SELECT role_management FROM olp.users WHERE id=$1", p.ID).Scan(&management); err != nil {
		return nil, err
	}
	return usableSAMLIdentitiesFor(r.Context(), q, p.ID, p.Role, management)
}

func HasUsableIdentityForUser(r *http.Request, q database.Queryer, p authz.Principal) (bool, error) {
	usable, err := usableSAMLIdentities(r, q, p)
	return len(usable) > 0, err
}

func usableSAMLIdentitiesFor(ctx context.Context, q database.Queryer, userID, role, management string) ([]string, error) {
	c, err := loadSAML(ctx, q)
	if errors.Is(err, pgx.ErrNoRows) || err == nil && !c.Enabled {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if _, err = validateSAML(c); err != nil {
		return nil, nil
	}
	rows, err := q.Query(ctx, "SELECT id::text,role_claims FROM olp.saml_identities WHERE user_id=$1 AND issuer=$2", userID, c.EntityID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := []string{}
	for rows.Next() {
		var id string
		var raw []byte
		if err = rows.Scan(&id, &raw); err != nil {
			return nil, err
		}
		if samlSignInRole(c, management, role, raw) != "" {
			result = append(result, id)
		}
	}
	return result, rows.Err()
}

func HasUsableIdentity(r *http.Request, tx pgx.Tx, p authz.Principal, management string) (bool, error) {
	usable, err := usableSAMLIdentitiesFor(r.Context(), tx, p.ID, p.Role, management)
	return len(usable) > 0, err
}
