package identity

import (
	"context"
	"net/http"

	"github.com/jackc/pgx/v5"
	"github.com/tyk-swe/olp/internal/access"
	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/domain/problem"
)

type OwnerCheck func(context.Context, pgx.Tx, bool) error

type FederatedSignInChecks struct {
	UsableOwner       func(context.Context, pgx.Tx) (bool, error)
	HasUsableIdentity func(*http.Request, pgx.Tx, authz.Principal, string) (bool, error)
}

type SignInChecks struct {
	SAML FederatedSignInChecks
	OIDC FederatedSignInChecks
}

func (c SignInChecks) EnsureRemainingSignIn(r *http.Request, tx pgx.Tx, s *access.Server, p authz.Principal) error {
	var local bool
	var management string
	err := tx.QueryRow(r.Context(), "SELECT password_hash IS NOT NULL AND $2 AND COALESCE((SELECT value='true' FROM olp.settings WHERE key='auth.local_login_enabled'),true), role_management FROM olp.users WHERE id=$1", p.ID, !s.LocalLoginDisabled()).Scan(&local, &management)
	if err != nil {
		return err
	}
	if local && management != "oidc" && management != "saml" {
		return nil
	}
	if management != "saml" {
		usableOIDC, err := c.OIDC.HasUsableIdentity(r, tx, p, management)
		if err != nil {
			return err
		}
		if usableOIDC {
			return nil
		}
	}
	if management != "oidc" {
		usableSAML, err := c.SAML.HasUsableIdentity(r, tx, p, management)
		if err != nil {
			return err
		}
		if usableSAML {
			return nil
		}
	}
	return problem.Fail(409, "last_sign_in_method", "Keep at least one usable sign-in method.")
}
