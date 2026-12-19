//go:build integration

package integration_test

import (
	"net/http"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/tyk-swe/olp/internal/access"
	"github.com/tyk-swe/olp/internal/identity"
	"github.com/tyk-swe/olp/internal/identity/mfa"
	"github.com/tyk-swe/olp/internal/identity/oidc"
	samlidentity "github.com/tyk-swe/olp/internal/identity/saml"
	"github.com/tyk-swe/olp/internal/identity/scim"
	"github.com/tyk-swe/olp/internal/platform/secrets"
)

func identityOwner(t *testing.T, pool *pgxpool.Pool) (string, string) {
	t.Helper()
	userID := uuid.NewString()
	address := userID + "@example.com"
	mustExec(t, pool, `INSERT INTO olp.users(id,email,display_name,role,etag,password_hash) VALUES($1,$2,'Identity owner','owner',$3,$4)`,
		userID, address, uuid.NewString(), secrets.HashPassword("an original owner password"))
	return userID, address
}

func identityHTTP(t *testing.T, pool *pgxpool.Pool, userID string, configure ...func(access.Config) access.Config) *managementClient {
	t.Helper()
	return managementHTTPAs(t, pool, userID, func(mux *http.ServeMux, server *access.Server, security managementSecurity) {
		checks := identity.SignInChecks{
			SAML: identity.FederatedSignInChecks{UsableOwner: samlidentity.UsableOwner, HasUsableIdentity: samlidentity.HasUsableIdentity},
			OIDC: identity.FederatedSignInChecks{UsableOwner: oidc.UsableOwner, HasUsableIdentity: oidc.HasUsableIdentity},
		}
		sessions := identity.NewSessions(server, security.store, security.auth)
		localMFA := mfa.NewAPI(server, security.store, security.auth, sessions)
		scim.NewAPI(server, checks.EnsureUsableOwner).Register(mux)
		samlidentity.NewAPI(server, security.store, security.auth, sessions, checks).Register(mux)
		oidc.NewAPI(server, security.store, security.auth, sessions, checks).Register(mux)
		localMFA.Register(mux)
		identity.New(sessions, identity.Config{MFA: localMFA, OwnerCheck: checks.EnsureUsableOwner}).Register(mux)
	}, configure...)
}
