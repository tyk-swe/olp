//go:build integration

package integration_test

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pquerna/otp/totp"
	"github.com/tyk-swe/olp/internal/access"
	delegationadmin "github.com/tyk-swe/olp/internal/agents/delegation/admin"
	"github.com/tyk-swe/olp/internal/identity"
	"github.com/tyk-swe/olp/internal/identity/mfa"
	"github.com/tyk-swe/olp/internal/platform/database"
	"github.com/tyk-swe/olp/internal/platform/secrets"
	"github.com/tyk-swe/olp/internal/release"
	"github.com/tyk-swe/olp/tests/harness"
)

func TestDelegationConsentSpendsRecentAuthentication(t *testing.T) {
	t.Parallel()
	pool, _ := harness.Database(t)
	seed := seedDelegationConsent(t, pool)
	client := managementHTTPAs(t, pool, seed.ownerID, func(mux *http.ServeMux, server *access.Server, security managementSecurity) {
		delegationadmin.NewAPI(server, seed.manager, security.auth).Register(mux)
	})
	consent := func(want int) {
		t.Helper()
		expectStatus(t, "consent", client.call(t, http.MethodPost, "/api/v1/delegation-consents", "", seed.body), want)
	}
	prove := func(resource string) {
		t.Helper()
		proof := uuid.NewString()
		mustExec(t, pool, "DELETE FROM olp.recent_auth WHERE session_id=$1", client.sessionID)
		mustExec(t, pool, "INSERT INTO olp.recent_auth(digest,session_id,purpose,resource_id,expires_at) VALUES($1,$2,'agent_delegation',$3,now()+interval '5 minutes')",
			client.auth.Digest(secrets.RecentAuthDigest, proof), client.sessionID, resource)
		client.cookies = []*http.Cookie{{Name: access.RecentCookie, Value: proof}}
	}
	consent(http.StatusPreconditionRequired)
	prove(seed.agentID)
	consent(http.StatusPreconditionRequired)
	prove(seed.keyID)
	consent(http.StatusCreated)
	consent(http.StatusPreconditionRequired)
}

func TestDelegationConsentAfterMFAStepUp(t *testing.T) {
	t.Parallel()
	pool, _ := harness.Database(t)
	seed := seedDelegationConsent(t, pool)
	client := managementHTTPAs(t, pool, seed.ownerID, func(mux *http.ServeMux, server *access.Server, security managementSecurity) {
		sessions := identity.NewSessions(server, security.store, security.auth)
		localMFA := mfa.NewAPI(server, security.store, security.auth, sessions)
		localMFA.Register(mux)
		identity.New(sessions, identity.Config{MFA: localMFA}).Register(mux)
		delegationadmin.NewAPI(server, seed.manager, security.auth).Register(mux)
	})
	const password = "an original owner password"
	mustExec(t, pool, `UPDATE olp.users SET password_hash=$2 WHERE id=$1`, seed.ownerID, secrets.HashPassword(password))
	factor, secret := uuid.NewString(), "JBSWY3DPEHPK3PXPJBSWY3DPEHPK3PXP"
	if err := database.WithTx(t.Context(), pool, func(tx pgx.Tx) error {
		if err := client.security.store.Keys.Store(t.Context(), tx, client.security.store.Installation, factor, secrets.MFATOTP, []byte(secret), nil); err != nil {
			return err
		}
		_, err := tx.Exec(t.Context(), `INSERT INTO olp.mfa_factors(id,user_id,kind,name) VALUES($1,$2,'totp','Authenticator')`, factor, seed.ownerID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	// A user with a factor holds a session only after verifying it at sign-in.
	mustExec(t, pool, `UPDATE olp.sessions SET mfa_verified=true WHERE id=$1`, client.sessionID)

	started := expectStatus(t, "reauthenticate", client.call(t, http.MethodPost, "/api/v1/profile/reauthenticate", "",
		fmt.Sprintf(`{"current_password":%q,"purpose":"agent_delegation","resource_id":%q}`, password, seed.keyID)), http.StatusAccepted)
	var step struct {
		Challenge string `json:"challenge"`
	}
	if err := json.Unmarshal(started.body, &step); err != nil {
		t.Fatal(err)
	}
	expectStatus(t, "consent before the factor", client.call(t, http.MethodPost, "/api/v1/delegation-consents", "", seed.body), http.StatusPreconditionRequired)
	code, err := totp.GenerateCode(secret, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	verified := expectStatus(t, "verify factor", client.call(t, http.MethodPost, "/api/v1/auth/mfa/verify", "",
		fmt.Sprintf(`{"challenge":%q,"method":"totp","code":%q}`, step.Challenge, code)), http.StatusNoContent)
	client.cookies = verified.cookies
	expectStatus(t, "consent after the factor", client.call(t, http.MethodPost, "/api/v1/delegation-consents", "", seed.body), http.StatusCreated)
}

type delegationConsentSeed struct {
	ownerID, agentID, keyID, body string
	manager                       *release.Manager
}

// seedDelegationConsent publishes a workload agent and a delegating key that an
// owner can consent between.
func seedDelegationConsent(t *testing.T, pool *pgxpool.Pool) delegationConsentSeed {
	t.Helper()
	ownerID, projectID := keyOwner(t, pool)
	issuerID, agentID, keyID := uuid.NewString(), uuid.NewString(), uuid.NewString()
	mustExec(t, pool, `UPDATE olp.projects SET route_groups='{"default":["chat-route"]}' WHERE id=$1`, projectID)
	mustExec(t, pool, `INSERT INTO olp.workload_issuers(id,issuer,document,created_by,etag) VALUES($1::uuid,'https://issuer.test',
		jsonb_build_object('name','local','issuer','https://issuer.test','jwks_url','https://issuer.test/keys','enabled',true,
		'audiences',jsonb_build_array('agent'),'algorithms',jsonb_build_array('EdDSA'),'max_lifetime_seconds',600,
		'mappings',jsonb_build_array(jsonb_build_object('agent_principal',true,'name','agent','project_id',$2::text,
		'match',jsonb_build_object('/sub','agent-sub','/client_id','agent-client'),'route_groups',jsonb_build_array('default'),'scopes',jsonb_build_array('inference')))),
		$3,$1::uuid)`, issuerID, projectID, ownerID)
	mustExec(t, pool, `INSERT INTO olp.api_keys(id,lookup_id,digest,name,created_by,policy,etag,project_id,workload_issuer_id,workload_digest,workload_mapping)
		VALUES($1::uuid,'wi_'||left(replace($1::text,'-',''),20),decode(repeat('00',32),'hex'),'Workload agent',$2,'{"scopes":["inference"]}',$1::uuid,$3,$4,repeat('ab',32),'agent')`,
		agentID, ownerID, projectID, issuerID)
	mustExec(t, pool, `INSERT INTO olp.api_keys(id,lookup_id,digest,name,created_by,policy,etag,project_id)
		VALUES($1::uuid,'k_'||replace($1::text,'-',''),decode(repeat('00',32),'hex'),'Delegating key',$2,'{"scopes":["delegate","inference"]}',$1::uuid,$3)`,
		keyID, ownerID, projectID)

	installation, err := database.Installation(t.Context(), pool)
	if err != nil {
		t.Fatal(err)
	}
	manager := release.NewManager(release.ManagerConfig{Pool: pool, Installation: installation, Auth: secrets.NewAuthKey(make([]byte, 32), installation), Log: slog.New(slog.DiscardHandler), Hostname: "delegation-consent"})
	if err := manager.Refresh(t.Context()); err != nil {
		t.Fatal(err)
	}
	body := fmt.Sprintf(`{"agent_id":%q,"api_key_id":%q,"scopes":["inference"],"allowed_routes":["chat-route"],"ttl_seconds":60}`, agentID, keyID)
	return delegationConsentSeed{ownerID: ownerID, agentID: agentID, keyID: keyID, body: body, manager: manager}
}
