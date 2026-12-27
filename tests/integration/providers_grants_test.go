//go:build integration

package integration_test

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"
	"github.com/tyk-swe/olp/internal/access"
	"github.com/tyk-swe/olp/internal/access/httpkit"
	"github.com/tyk-swe/olp/internal/grants/personal"
	"github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/platform/database"
	"github.com/tyk-swe/olp/internal/platform/egress"
	"github.com/tyk-swe/olp/internal/platform/secrets"
	"github.com/tyk-swe/olp/internal/platform/secrets/store"
	"github.com/tyk-swe/olp/internal/platform/worker"
	"github.com/tyk-swe/olp/internal/plugins"
	pluginsadmin "github.com/tyk-swe/olp/internal/plugins/admin"
	"github.com/tyk-swe/olp/internal/providers"
	"github.com/tyk-swe/olp/internal/providers/codeimport"
	"github.com/tyk-swe/olp/internal/providers/grants"
	"github.com/tyk-swe/olp/internal/routing"
	"github.com/tyk-swe/olp/plugin/abi"
	"github.com/tyk-swe/olp/tests/harness"
)

type stubExternalSecrets struct {
	mu      sync.Mutex
	resolve func(context.Context, store.Reference) ([]byte, error)
}

func (s *stubExternalSecrets) Resolve(ctx context.Context, ref store.Reference) ([]byte, error) {
	s.mu.Lock()
	fn := s.resolve
	s.mu.Unlock()
	return fn(ctx, ref)
}

type providerAPITestEnv struct {
	pool    *pgxpool.Pool
	client  *managementClient
	server  *providers.Server
	ownerID string
}

func newProviderAPITestEnv(t *testing.T, external *stubExternalSecrets) providerAPITestEnv {
	t.Helper()
	ctx := t.Context()
	pool, _ := harness.Database(t)
	ownerID := uuid.NewString()
	if _, err := pool.Exec(ctx, `INSERT INTO olp.users(id,email,display_name,role,etag) VALUES($1::uuid,$1::text||'@example.com','Owner','owner',$1::uuid)`, ownerID); err != nil {
		t.Fatal(err)
	}
	policy := egress.Policy{AllowedNetworks: []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")}, PlainHTTPHosts: []string{"127.0.0.1"}}
	var server *providers.Server
	client := managementHTTPAs(t, pool, ownerID, func(mux *http.ServeMux, accessServer *access.Server, security managementSecurity) {
		deps := providers.Deps{
			Access:  accessServer,
			Secrets: security.store,
			Egress:  &policy,
			Getenv:  func(string) string { return "" },
			Log:     slog.New(slog.DiscardHandler),
		}
		if external != nil {
			deps.ExternalSecrets = external
		}
		server = providers.New(deps)
		server.Register(mux)
		codeimport.NewAPI(accessServer, server, deps.Plugins).Register(mux)
	})
	return providerAPITestEnv{pool: pool, client: client, server: server, ownerID: ownerID}
}

func (e providerAPITestEnv) call(t *testing.T, method, path, body, ifMatch, idempotencyKey string) apiResult {
	t.Helper()
	quoted := ""
	if ifMatch != "" {
		quoted = `"` + ifMatch + `"`
	}
	if idempotencyKey != "" {
		return e.client.call(t, method, path, quoted, body, idempotencyKey)
	}
	return e.client.call(t, method, path, quoted, body)
}

func TestExpiredEnrollmentPollRequiresLiveSession(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	env := newProviderAPITestEnv(t, nil)
	providerID, slotID := uuid.NewString(), uuid.NewString()
	etag := uuid.NewString()
	if _, err := env.pool.Exec(ctx, `INSERT INTO olp.providers(id,name,kind,state,configuration,etag,slots_etag,created_by) VALUES($1,'enrollment-fixture','openai_compatible','draft',$2,$3,$3,$4)`,
		providerID, providerEndpoint, etag, env.ownerID); err != nil {
		t.Fatal(err)
	}
	if _, err := env.pool.Exec(ctx, `INSERT INTO olp.provider_slots(id,provider_id,is_default,position,name,enabled,priority,weight,restrictions,limits) VALUES($1,$2,true,0,'default',true,0,1,'{}','{}')`,
		slotID, providerID); err != nil {
		t.Fatal(err)
	}
	insertExpired := func() string {
		t.Helper()
		id := uuid.NewString()
		if _, err := env.pool.Exec(ctx, `INSERT INTO olp.secrets(id,purpose,key_version,ciphertext,expires_at) VALUES($1,'grant_enrollment',1,'\x00',now()+interval '1 hour')`, id); err != nil {
			t.Fatal(err)
		}
		if _, err := env.pool.Exec(ctx, `INSERT INTO olp.grant_enrollments(id,provider_id,slot_id,plugin_digest,profile_id,started_by,expires_at,poll_interval,poll_at)
			VALUES($1,$2,$3,repeat('0',64),'fixture-profile',$4,now()-interval '1 minute',5,now()-interval '1 minute')`, id, providerID, slotID, env.ownerID); err != nil {
			t.Fatal(err)
		}
		return id
	}
	expiredID := insertExpired()
	untouchedID := insertExpired()

	res := env.call(t, http.MethodPost, "/api/v1/providers/"+providerID+"/grant-enrollments/"+expiredID+"/poll", "", "", "")
	if res.status != http.StatusOK {
		t.Fatalf("expired poll HTTP %d: %s", res.status, res.body)
	}
	var status struct {
		Status string `json:"status"`
	}
	if err := json.Unmarshal(res.body, &status); err != nil || status.Status != "expired" {
		t.Fatalf("expired poll body = %s, want status expired", res.body)
	}
	var outcome *string
	var continued bool
	var secretCount, auditCount int
	if err := env.pool.QueryRow(ctx, `SELECT outcome,continued_at IS NOT NULL,(SELECT count(*) FROM olp.secrets WHERE id=$1 AND purpose='grant_enrollment'),
		(SELECT count(*) FROM olp.audit WHERE action='provider.grant.enroll' AND resource_type='provider' AND resource_id=$2 AND outcome='failure')
		FROM olp.grant_enrollments WHERE id=$1`, expiredID, providerID).Scan(&outcome, &continued, &secretCount, &auditCount); err != nil {
		t.Fatal(err)
	}
	if outcome == nil || *outcome != "expired" || !continued || secretCount != 0 || auditCount != 1 {
		t.Fatalf("settled state outcome=%v continued=%v secrets=%d audits=%d, want expired/true/0/1", outcome, continued, secretCount, auditCount)
	}

	if _, err := env.pool.Exec(ctx, `DELETE FROM olp.sessions WHERE id=$1`, env.client.sessionID); err != nil {
		t.Fatal(err)
	}
	revokedRes := env.call(t, http.MethodPost, "/api/v1/providers/"+providerID+"/grant-enrollments/"+untouchedID+"/poll", "", "", "")
	if revokedRes.status != http.StatusUnauthorized {
		t.Fatalf("revoked session poll HTTP %d: %s, want 401", revokedRes.status, revokedRes.body)
	}
	if err := env.pool.QueryRow(ctx, `SELECT outcome,continued_at IS NOT NULL,(SELECT count(*) FROM olp.secrets WHERE id=$1 AND purpose='grant_enrollment'),
		(SELECT count(*) FROM olp.audit WHERE action='provider.grant.enroll' AND resource_type='provider' AND resource_id=$2 AND outcome='failure')
		FROM olp.grant_enrollments WHERE id=$1`, untouchedID, providerID).Scan(&outcome, &continued, &secretCount, &auditCount); err != nil {
		t.Fatal(err)
	}
	if outcome != nil || continued || secretCount != 1 || auditCount != 1 {
		t.Fatalf("revoked session mutated enrollment outcome=%v continued=%v secrets=%d audits=%d, want nil/false/1/1", outcome, continued, secretCount, auditCount)
	}
}

func TestPersonalDeviceEnrollmentRetriesClientSetup(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool, _ := harness.Database(t)
	fixture := newUsageFixture(t, pool)
	var exchanges atomic.Int32
	mux := http.NewServeMux()
	provider := httptest.NewServer(mux)
	t.Cleanup(provider.Close)
	mux.HandleFunc("POST /device", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"device_code":"test-device","user_code":"test-user","verification_uri":%q,"expires_in":600,"interval":5}`, provider.URL+"/verify")
	})
	mux.HandleFunc("POST /token", func(w http.ResponseWriter, r *http.Request) {
		issued := exchanges.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"access_token":"test-access-token-%[1]d","refresh_token":"test-refresh-token-%[1]d","token_type":"Bearer","expires_in":600}`, issued)
	})
	binding := personal.Binding{
		ServerID: uuid.NewString(), ProjectID: fixture.projectID, Endpoint: provider.URL + "/mcp",
		Identity: personal.Identity{Kind: personal.KeyIdentity, ID: fixture.keyID},
		OAuth: routing.MCPOAuth{
			ClientID: "test-client", Audience: provider.URL + "/mcp", Scopes: []string{"tools"},
			AuthorizationEndpoint: provider.URL + "/authorize", TokenEndpoint: provider.URL + "/token", DeviceAuthorizationEndpoint: provider.URL + "/device",
		},
	}
	revision := uuid.NewString()
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `INSERT INTO olp.mcp_servers(id,project_id,name,transport,endpoint,enabled,latest_revision_id,etag,created_by) VALUES($1,$2,'device-enrollment','streamable_http',$3,true,$4,$4,$5)`, binding.ServerID, binding.ProjectID, binding.Endpoint, revision, fixture.ownerID); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `INSERT INTO olp.mcp_server_revisions(id,server_id,revision,endpoint,protocol_version,tools,digest,oauth,created_by) VALUES($1,$2,1,$3,'2025-03-26','[]',repeat('0',64),$4,$5)`, revision, binding.ServerID, binding.Endpoint, binding.OAuth, fixture.ownerID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	keys, installation := notificationKeys(t, pool)
	auth := secrets.NewAuthKey(make([]byte, 32), installation)
	if err := access.PrepareInstallation(ctx, pool, installation, auth, keys); err != nil {
		t.Fatal(err)
	}
	policy := &egress.Policy{AllowedNetworks: []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")}, PlainHTTPHosts: []string{"127.0.0.1"}}
	store := personal.NewStore(pool, installation, auth, keys, policy)
	handoff, err := store.Start(ctx, binding, &fixture.ownerID)
	if err != nil {
		t.Fatal(err)
	}
	_, token, _ := strings.Cut(handoff.EnrollmentURL, ".")
	if _, err := store.Claim(ctx, handoff.EnrollmentID, token, fixture.ownerID); err != nil {
		t.Fatal(err)
	}
	if result, err := store.Authorize(ctx, handoff.EnrollmentID, fixture.ownerID, personal.DeviceCode, ""); err != nil || result.Device == nil {
		t.Fatalf("device authorization = %+v, error = %v", result, err)
	}
	blocked := personal.NewStore(pool, installation, auth, keys, &egress.Policy{Strict: true})
	_, setupErr := blocked.Poll(ctx, handoff.EnrollmentID, fixture.ownerID)
	problem, known := httpkit.ProblemFor(setupErr)
	if !known || problem.Status != http.StatusServiceUnavailable || problem.Code != "grant_authorization_unavailable" || exchanges.Load() != 0 {
		t.Fatalf("failed setup error = %v, token exchanges = %d", setupErr, exchanges.Load())
	}
	if result, err := store.Poll(ctx, handoff.EnrollmentID, fixture.ownerID); err != nil || result.State != personal.Active || exchanges.Load() != 1 {
		t.Fatalf("retry = %+v, error = %v, token exchanges = %d, want an active grant after one exchange", result, err, exchanges.Load())
	}
	var sessions int
	var accessID, refreshID string
	if err := pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM olp.secrets WHERE purpose=$1),access_secret_id::text,refresh_secret_id::text FROM olp.mcp_user_grants`,
		secrets.MCPGrantEnrollment).Scan(&sessions, &accessID, &refreshID); err != nil {
		t.Fatal(err)
	}
	if sessions != 0 {
		t.Fatalf("the completed enrollment kept %d session secrets", sessions)
	}
	mustExec(t, pool, "UPDATE olp.mcp_user_grants SET expires_at=now()-interval '1 second'")
	refreshed, err := store.Resolve(ctx, authority.Authority{ID: fixture.keyID, ProjectID: &fixture.projectID},
		routing.MCPToolsetTool{ServerID: binding.ServerID, Endpoint: binding.Endpoint, OAuth: &binding.OAuth})
	if err != nil || string(refreshed) != "test-access-token-2" {
		t.Fatalf("refresh = %q, error = %v, want the second access token", refreshed, err)
	}
	if secretStored(t, pool, accessID) || secretStored(t, pool, refreshID) {
		t.Fatal("the refresh kept a token secret it replaced")
	}

	t.Run("expired enrollment allows secret cleanup", func(t *testing.T) {
		ctx := t.Context()
		handoff, err := store.Start(ctx, binding, &fixture.ownerID)
		if err != nil {
			t.Fatal(err)
		}
		secretID := placeholderSecret(t, pool, secrets.MCPGrantEnrollment)
		mustExec(t, pool, `UPDATE olp.mcp_grant_enrollments SET session_secret_id=$2, expires_at=now() WHERE id=$1`, handoff.EnrollmentID, secretID)
		mustExec(t, pool, `UPDATE olp.secrets SET expires_at=now() WHERE id=$1`, secretID)

		if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
			return secrets.DeleteExpired(ctx, tx, 100)
		}); err != nil {
			t.Fatalf("clean up expired secrets: %v", err)
		}
		if secretStored(t, pool, secretID) {
			t.Error("expired enrollment kept its session secret")
		}
		var sessionCleared bool
		if err := pool.QueryRow(ctx, `SELECT session_secret_id IS NULL FROM olp.mcp_grant_enrollments WHERE id=$1`, handoff.EnrollmentID).Scan(&sessionCleared); err != nil || !sessionCleared {
			t.Errorf("enrollment session cleared = %t, want true (error: %v)", sessionCleared, err)
		}
	})
}

func TestProviderDraftCannotPinAnUninstallingPlugin(t *testing.T) {
	t.Parallel()
	env := newProviderAPITestEnv(t, nil)
	digest, etag := strings.Repeat("b", 64), uuid.NewString()
	manifest := `{"name":"fixture","version":"1.0.0","origins":["https://api.example.com"],"profiles":[{"id":"fixture-chat","label":"Chat","dialect":"openai-chat","hosting":{"address":"https://api.example.com/v1","headers":{"Authorization":"Bearer {credential}"}}}]}`
	mustExec(t, env.pool, `INSERT INTO olp.plugins(digest,abi_version,manifest,module,size_bytes,etag,installed_by,approved_by,approved_at)
		VALUES($1,2,$2,'\x00',1,$3,$4,$4,now())`, digest, manifest, etag, env.ownerID)
	manager := managementHTTPAs(t, env.pool, env.ownerID, func(mux *http.ServeMux, server *access.Server, _ managementSecurity) {
		pluginsadmin.NewAPI(server, nil, plugins.NewHost(nil, env.pool), nil, grants.RetireByPlugin).Register(mux)
	})
	held := blockedRow(t, env.pool, "SELECT digest FROM olp.plugins WHERE digest=$1 FOR UPDATE", digest)
	removed := asyncWrite(t.Context(), manager, "DELETE", "/api/v1/plugins/"+digest, `"`+etag+`"`, "")
	waitForWriters(t, env.pool, held, 1)
	body := fmt.Sprintf(`{"name":"draft","configuration":{"kind":"plugin","auth_mode":"static_credential","profile_id":"fixture-chat","profile_revision":%q},"credential":"fixture"}`, digest)
	created := asyncWrite(t.Context(), env.client, "POST", "/api/v1/providers", "", body)
	waitForWriters(t, env.pool, held, 2)
	if err := held.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	expectStatus(t, "uninstall", <-removed, http.StatusNoContent)
	rejected := expectStatus(t, "create provider", <-created, http.StatusUnprocessableEntity)
	if !strings.Contains(string(rejected.body), "/plugin_not_installed") {
		t.Fatalf("unexpected provider error: %s", rejected.body)
	}
}

type fakeRefreshPlugin struct {
	refresh func(context.Context, string, abi.GrantRefresh, *http.Client, []string) (abi.Grant, error)
}

func (f fakeRefreshPlugin) RefreshGrant(ctx context.Context, digest string, refresh abi.GrantRefresh, client *http.Client, secretValues []string) (abi.Grant, error) {
	return f.refresh(ctx, digest, refresh, client, secretValues)
}

type grantRefreshFixture struct {
	pool         *pgxpool.Pool
	keys         *secrets.KeyRing
	installation string
	digest       string
	profileID    string
	credentials  []string
	providers    []string
}

func seedDueProviderGrants(tb testing.TB, pool *pgxpool.Pool, count int) grantRefreshFixture {
	tb.Helper()
	ctx := tb.Context()

	ownerID := uuid.NewString()
	if _, err := pool.Exec(ctx, `INSERT INTO olp.users(id,email,display_name,role,etag) VALUES($1::uuid,$1::text||'@example.com','Owner','owner',$1::uuid)`, ownerID); err != nil {
		tb.Fatal(err)
	}
	var installation string
	if err := pool.QueryRow(ctx, `SELECT id::text FROM olp.installation WHERE singleton`).Scan(&installation); err != nil {
		tb.Fatal(err)
	}
	keys, err := secrets.ParseRingWithUnwrapper(ctx, []byte(`{"active_version":1,"keys":[{"version":1,"key":"`+strings.Repeat("01", 32)+`"}]}`), nil)
	if err != nil {
		tb.Fatal(err)
	}
	auth := secrets.NewAuthKey(make([]byte, 32), installation)
	if err := access.PrepareInstallation(ctx, pool, installation, auth, keys); err != nil {
		tb.Fatal(err)
	}

	digest := strings.Repeat("a", 64)
	profileID := "fixture-oauth"
	pluginEtag := uuid.NewString()
	manifest := `{"name":"fixture-oauth","version":"1.0.0","origins":["https://oauth.example.com"],"profiles":[{"id":"fixture-oauth","label":"OAuth","dialect":"openai-chat","hosting":{"address":"https://api.example.com/v1","headers":{"Authorization":"Bearer {credential}"}}}]}`
	if _, err := pool.Exec(ctx, `INSERT INTO olp.plugins(digest,abi_version,manifest,module,size_bytes,etag,installed_by,approved_by,approved_at)
		VALUES($1,2,$2,'\x00',1,$3,$4,$4,now())`, digest, manifest, pluginEtag, ownerID); err != nil {
		tb.Fatal(err)
	}

	config := fmt.Sprintf(`{"kind":"plugin","auth_mode":"grant","profile_id":%q,"profile_revision":%q,"options":{}}`, profileID, digest)
	credentials := make([]string, count)
	providerIDs := make([]string, count)
	for i := range count {
		providerID := uuid.NewString()
		credID := uuid.NewString()
		slotID := uuid.NewString()
		etag := uuid.NewString()
		principal := fmt.Sprintf("principal-%d@example.com", i)
		if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `INSERT INTO olp.providers(id,name,kind,state,configuration,etag,slots_etag,created_by)
				VALUES($1,$2,'plugin','draft',$3,$4,$4,$5)`,
				providerID, fmt.Sprintf("grant-provider-%d", i), config, etag, ownerID); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `INSERT INTO olp.provider_credentials(id,provider_id,version,principal,plugin_digest,grant_facts,profile_id)
				VALUES($1,$2,1,$3,$4,'{}',$5)`,
				credID, providerID, principal, digest, profileID); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `INSERT INTO olp.provider_slots(id,provider_id,is_default,position,name,enabled,priority,weight,credential_id,restrictions,limits)
				VALUES($1,$2,true,0,'default',true,0,1,$3,'{}','{}')`,
				slotID, providerID, credID); err != nil {
				return err
			}
			if err := grants.Store(ctx, tx, secrets.SecretStore{Keys: keys, Installation: installation}, credID, digest, profileID, abi.Grant{
				AccessToken:  fmt.Sprintf("access-initial-%d", i),
				RefreshToken: fmt.Sprintf("refresh-token-%d", i),
				Principal:    principal,
				ExpiresIn:    3600,
			}); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, `UPDATE olp.provider_grants SET refresh_at=now()-interval '1 minute'+($2*interval '1 millisecond') WHERE credential_id=$1`, credID, i)
			return err
		}); err != nil {
			tb.Fatal(err)
		}
		credentials[i] = credID
		providerIDs[i] = providerID
	}

	return grantRefreshFixture{
		pool:         pool,
		keys:         keys,
		installation: installation,
		digest:       digest,
		profileID:    profileID,
		credentials:  credentials,
		providers:    providerIDs,
	}
}

func (f grantRefreshFixture) newRefresher(plugin grants.RefreshPlugin) *grants.Refresher {
	return &grants.Refresher{
		Pool:         f.pool,
		Keys:         f.keys,
		Installation: f.installation,
		Plugins:      plugin,
		Egress:       &egress.Policy{},
		Log:          slog.New(slog.DiscardHandler),
	}
}

func detachedGrantRefreshSessions(tb testing.TB) float64 {
	tb.Helper()
	ch := make(chan prometheus.Metric, 32)
	database.SessionMetrics().Collect(ch)
	close(ch)
	for metric := range ch {
		var m dto.Metric
		if err := metric.Write(&m); err != nil {
			tb.Fatal(err)
		}
		var kind, purpose string
		for _, label := range m.GetLabel() {
			switch label.GetName() {
			case "kind":
				kind = label.GetValue()
			case "purpose":
				purpose = label.GetValue()
			}
		}
		if kind == "detached" && purpose == "grant_refresh" {
			return m.GetGauge().GetValue()
		}
	}
	return 0
}

func TestGrantRefresherConcurrentPoolAndSlowGrantIsolation(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool, _ := harness.Database(t)
	fixture := seedDueProviderGrants(t, pool, 10)

	slowStarted := make(chan struct{})
	releaseSlow := make(chan struct{})
	var (
		advisoryLocksDuringHTTP atomic.Int64
		detachedDuringHTTP      atomic.Int64
		inFlight                atomic.Int32
		maxInFlight             atomic.Int32
	)

	plugin := fakeRefreshPlugin{
		refresh: func(callCtx context.Context, _ string, req abi.GrantRefresh, _ *http.Client, _ []string) (abi.Grant, error) {
			cur := inFlight.Add(1)
			for {
				prev := maxInFlight.Load()
				if cur <= prev || maxInFlight.CompareAndSwap(prev, cur) {
					break
				}
			}
			defer inFlight.Add(-1)

			if detachedGrantRefreshSessions(t) != 0 {
				detachedDuringHTTP.Add(1)
			}
			var sessionAdvisory int64
			if err := pool.QueryRow(callCtx, `SELECT count(*) FROM pg_locks l
				JOIN pg_stat_activity a ON a.pid = l.pid
				WHERE l.locktype='advisory'
					AND l.database=(SELECT oid FROM pg_database WHERE datname=current_database())
					AND a.state='idle'`).Scan(&sessionAdvisory); err == nil && sessionAdvisory > 0 {
				advisoryLocksDuringHTTP.Add(sessionAdvisory)
			}

			if req.RefreshToken == "refresh-token-0" {
				close(slowStarted)
				select {
				case <-releaseSlow:
				case <-callCtx.Done():
					return abi.Grant{}, callCtx.Err()
				}
				return abi.Grant{}, &abi.Error{Code: "upstream_timeout", Message: "timed out"}
			}
			return abi.Grant{
				AccessToken:  "access-refreshed-" + req.RefreshToken,
				RefreshToken: "rotated-" + req.RefreshToken,
				ExpiresIn:    3600,
			}, nil
		},
	}

	refresher := fixture.newRefresher(plugin)
	done := make(chan struct {
		outcome  worker.Outcome
		progress bool
	}, 1)
	go func() {
		outcome, progress := refresher.Pass(ctx)
		done <- struct {
			outcome  worker.Outcome
			progress bool
		}{outcome: outcome, progress: progress}
	}()

	select {
	case <-slowStarted:
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for slow grant to enter RefreshGrant")
	}

	// All 9 healthy grants must finish and persist while grant 0 is still blocked.
	deadline := time.Now().Add(10 * time.Second)
	for {
		var refreshedHealthy int
		if err := pool.QueryRow(ctx, `SELECT count(*) FROM olp.provider_grants
			WHERE credential_id = ANY($1::uuid[]) AND generation=2 AND refresh_attempt_id IS NULL`,
			fixture.credentials[1:]).Scan(&refreshedHealthy); err != nil {
			t.Fatal(err)
		}
		if refreshedHealthy == 9 {
			break
		}
		if time.Now().After(deadline) {
			close(releaseSlow)
			t.Fatalf("healthy grants refreshed while slow grant blocked = %d, want 9", refreshedHealthy)
		}
		time.Sleep(20 * time.Millisecond)
	}

	close(releaseSlow)
	res := <-done
	if res.outcome != worker.OutcomeSuccess || !res.progress {
		t.Fatalf("Pass() = (%v, %t), want (OutcomeSuccess, true)", res.outcome, res.progress)
	}
	if detachedDuringHTTP.Load() != 0 || detachedGrantRefreshSessions(t) != 0 {
		t.Fatalf("detached grant_refresh sessions observed during HTTP = %d, after = %v, want 0", detachedDuringHTTP.Load(), detachedGrantRefreshSessions(t))
	}
	if advisoryLocksDuringHTTP.Load() != 0 {
		t.Fatalf("advisory locks observed during HTTP = %d, want 0", advisoryLocksDuringHTTP.Load())
	}
	if maxInFlight.Load() < 2 {
		t.Fatalf("max concurrent RefreshGrant calls = %d, want >= 2", maxInFlight.Load())
	}

	// Verify the slow grant's ambiguous error stayed fenced with refresh_attempt_id intact.
	var gen, failures int
	var attemptID *string
	if err := pool.QueryRow(ctx, `SELECT generation, refresh_failures, refresh_attempt_id::text FROM olp.provider_grants WHERE credential_id=$1`,
		fixture.credentials[0]).Scan(&gen, &failures, &attemptID); err != nil {
		t.Fatal(err)
	}
	if gen != 1 || failures != 1 || attemptID == nil {
		t.Fatalf("slow grant state gen=%d failures=%d attemptID=%v, want gen=1 failures=1 non-nil attemptID", gen, failures, attemptID)
	}
}

func TestGrantRefresherFirstErrorDoesNotAbortBatch(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool, _ := harness.Database(t)
	fixture := seedDueProviderGrants(t, pool, 10)

	// Make grant 0 fail in loadDue (invalid JSON shape for options) so r.refresh returns a non-nil error.
	badConfig := fmt.Sprintf(`{"kind":"plugin","auth_mode":"grant","profile_id":%q,"profile_revision":%q,"options":"not-an-object"}`, fixture.profileID, fixture.digest)
	if _, err := pool.Exec(ctx, `UPDATE olp.providers SET configuration=$2 WHERE id=$1`, fixture.providers[0], badConfig); err != nil {
		t.Fatal(err)
	}

	plugin := fakeRefreshPlugin{
		refresh: func(_ context.Context, _ string, req abi.GrantRefresh, _ *http.Client, _ []string) (abi.Grant, error) {
			return abi.Grant{
				AccessToken:  "access-refreshed-" + req.RefreshToken,
				RefreshToken: "rotated-" + req.RefreshToken,
				ExpiresIn:    3600,
			}, nil
		},
	}

	refresher := fixture.newRefresher(plugin)
	outcome, progress := refresher.Pass(ctx)
	if outcome != worker.OutcomeFailure || !progress {
		t.Fatalf("Pass() = (%v, %t), want (OutcomeFailure, true)", outcome, progress)
	}

	var refreshedHealthy int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM olp.provider_grants
		WHERE credential_id = ANY($1::uuid[]) AND generation=2 AND refresh_attempt_id IS NULL`,
		fixture.credentials[1:]).Scan(&refreshedHealthy); err != nil {
		t.Fatal(err)
	}
	if refreshedHealthy != 9 {
		t.Fatalf("healthy grants refreshed despite first-grant error = %d, want 9", refreshedHealthy)
	}
}

func TestGrantRefresherLeaseFencingAcrossConcurrentWorkers(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool, _ := harness.Database(t)
	fixture := seedDueProviderGrants(t, pool, 1)

	var calls atomic.Int32
	entered := make(chan struct{}, 2)
	release := make(chan struct{})
	plugin := fakeRefreshPlugin{
		refresh: func(_ context.Context, _ string, req abi.GrantRefresh, _ *http.Client, _ []string) (abi.Grant, error) {
			calls.Add(1)
			entered <- struct{}{}
			<-release
			return abi.Grant{
				AccessToken:  "access-once",
				RefreshToken: "rotated-once",
				ExpiresIn:    3600,
			}, nil
		},
	}

	refresherA := fixture.newRefresher(plugin)
	refresherB := fixture.newRefresher(plugin)

	start := make(chan struct{})
	var (
		wg        sync.WaitGroup
		outcomeA  worker.Outcome
		outcomeB  worker.Outcome
		progressA bool
		progressB bool
	)
	wg.Go(func() {
		<-start
		outcomeA, progressA = refresherA.Pass(ctx)
	})
	wg.Go(func() {
		<-start
		outcomeB, progressB = refresherB.Pass(ctx)
	})
	close(start)

	select {
	case <-entered:
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for winner to enter RefreshGrant")
	}
	// Give the competing worker time to attempt claiming the same grant while RefreshGrant is in flight.
	time.Sleep(100 * time.Millisecond)
	close(release)
	wg.Wait()

	if calls.Load() != 1 {
		t.Fatalf("RefreshGrant calls across two concurrent workers = %d, want 1", calls.Load())
	}
	if outcomeA != worker.OutcomeSuccess || outcomeB != worker.OutcomeSuccess {
		t.Fatalf("outcomes = (%v, %v), want both OutcomeSuccess", outcomeA, outcomeB)
	}
	if progressA == progressB {
		t.Fatalf("progress = (%t, %t), want exactly one worker to make progress", progressA, progressB)
	}

	var gen int
	var attemptID *string
	if err := pool.QueryRow(ctx, `SELECT generation, refresh_attempt_id::text FROM olp.provider_grants WHERE credential_id=$1`,
		fixture.credentials[0]).Scan(&gen, &attemptID); err != nil {
		t.Fatal(err)
	}
	if gen != 2 || attemptID != nil {
		t.Fatalf("post-refresh state gen=%d attemptID=%v, want gen=2 attemptID=nil", gen, attemptID)
	}

	// Verify retryable errors (plugins.ErrNotSent) clear refresh_attempt_id so the token stays retryable.
	if _, err := pool.Exec(ctx, `UPDATE olp.provider_grants SET refresh_at=now()-interval '1 minute' WHERE credential_id=$1`, fixture.credentials[0]); err != nil {
		t.Fatal(err)
	}
	retryablePlugin := fakeRefreshPlugin{
		refresh: func(_ context.Context, _ string, _ abi.GrantRefresh, _ *http.Client, _ []string) (abi.Grant, error) {
			return abi.Grant{}, fmt.Errorf("dial failed: %w", plugins.ErrNotSent)
		},
	}
	outcome, progress := fixture.newRefresher(retryablePlugin).Pass(ctx)
	if outcome != worker.OutcomeSuccess || !progress {
		t.Fatalf("retryable error Pass() = (%v, %t), want (OutcomeSuccess, true)", outcome, progress)
	}
	var failures int
	if err := pool.QueryRow(ctx, `SELECT refresh_failures, refresh_attempt_id::text FROM olp.provider_grants WHERE credential_id=$1`,
		fixture.credentials[0]).Scan(&failures, &attemptID); err != nil {
		t.Fatal(err)
	}
	if failures != 1 || attemptID != nil {
		t.Fatalf("retryable error state failures=%d attemptID=%v, want failures=1 attemptID=nil", failures, attemptID)
	}
}

func BenchmarkGrantRefresherPass(b *testing.B) {
	const (
		grantCount   = 16
		oauthLatency = 20 * time.Millisecond
	)
	for _, tc := range []struct {
		name        string
		concurrency int
	}{
		{name: "serial", concurrency: 1},
		{name: "concurrent_8", concurrency: 8},
	} {
		b.Run(tc.name, func(b *testing.B) {
			ctx := b.Context()
			pool, _ := harness.Database(b)
			fixture := seedDueProviderGrants(b, pool, grantCount)

			var calls atomic.Int32
			plugin := fakeRefreshPlugin{
				refresh: func(_ context.Context, _ string, req abi.GrantRefresh, _ *http.Client, _ []string) (abi.Grant, error) {
					calls.Add(1)
					time.Sleep(oauthLatency)
					return abi.Grant{
						AccessToken:  "access-" + req.RefreshToken,
						RefreshToken: req.RefreshToken,
						ExpiresIn:    3600,
					}, nil
				},
			}
			refresher := fixture.newRefresher(plugin)
			refresher.Concurrency = tc.concurrency

			b.ResetTimer()
			for b.Loop() {
				b.StopTimer()
				calls.Store(0)
				if _, err := pool.Exec(ctx, `UPDATE olp.provider_grants SET refresh_at=now()-interval '1 minute', refresh_attempt_id=NULL WHERE credential_id = ANY($1::uuid[])`,
					fixture.credentials); err != nil {
					b.Fatal(err)
				}
				b.StartTimer()

				outcome, progress := refresher.Pass(ctx)
				if outcome != worker.OutcomeSuccess || !progress {
					b.Fatalf("Pass() = (%v, %t), want (OutcomeSuccess, true)", outcome, progress)
				}
				if got := calls.Load(); got != grantCount {
					b.Fatalf("RefreshGrant calls = %d, want %d (no duplicates)", got, grantCount)
				}
			}
		})
	}
}
