//go:build integration

package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/tyk-swe/olp/internal/access"
	"github.com/tyk-swe/olp/internal/access/httpkit"
	"github.com/tyk-swe/olp/internal/domain/problem"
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
	"github.com/tyk-swe/olp/tests/harness/vendor"
)

type stubExternalSecrets struct {
	mu      sync.Mutex
	resolve func(context.Context, store.Reference) ([]byte, error)
}

func (s *stubExternalSecrets) set(fn func(context.Context, store.Reference) ([]byte, error)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.resolve = fn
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
			Access:    accessServer,
			Secrets:   security.store,
			Egress:    &policy,
			Getenv:    func(string) string { return "" },
			Activated: func(context.Context, pgx.Tx, string, string) error { return nil },
			Log:       slog.New(slog.DiscardHandler),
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

func assertInstallationLockFree(ctx context.Context, pool *pgxpool.Pool) error {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin lock check: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	probe, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	if err := database.Acquire(probe, tx, database.InstallationScope(database.Exclusive)); err != nil {
		return fmt.Errorf("installation lock was held during external resolution: %w", err)
	}
	return nil
}

func TestProviderExternalSecretActivationRunsWithoutInstallationLock(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	upstream := httptest.NewServer(vendor.Handler())
	t.Cleanup(upstream.Close)

	external := &stubExternalSecrets{}
	env := newProviderAPITestEnv(t, external)
	providerID, slotID, modelID := uuid.NewString(), uuid.NewString(), uuid.NewString()
	initialETag := uuid.NewString()
	cfgJSON := `{"kind":"openai_compatible","auth_mode":"api_key","profile_id":"compatible-chat","profile_revision":"1","endpoint":` + strconv.Quote(upstream.URL+"/v1") + `}`
	if _, err := env.pool.Exec(ctx, `INSERT INTO olp.providers(id,name,kind,state,configuration,etag,slots_etag,created_by) VALUES($1,'external-fixture','openai_compatible','draft',$2,$3,$3,$4)`,
		providerID, cfgJSON, initialETag, env.ownerID); err != nil {
		t.Fatal(err)
	}
	ref := store.Reference{Store: "gcp", SecretID: "projects/test-project/secrets/provider-key", Version: "1"}
	tx, err := env.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	credID, _, err := env.server.StoreExternalCredential(ctx, tx, providerID, ref)
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := env.pool.Exec(ctx, `INSERT INTO olp.provider_slots(id,provider_id,is_default,position,name,enabled,priority,weight,credential_id,restrictions,limits) VALUES($1,$2,true,0,'default',true,0,1,$3,'{}','{}')`,
		slotID, providerID, credID); err != nil {
		t.Fatal(err)
	}
	if _, err := env.pool.Exec(ctx, `INSERT INTO olp.provider_models(id,provider_id,upstream_model,display_name,enabled,capabilities) VALUES($1,$2,$3,'Fixture Model',true,'[{"operation":"generation","surface":"openai","mode":"unary","source":"declared"}]')`,
		modelID, providerID, vendor.Model); err != nil {
		t.Fatal(err)
	}

	var probeCalls atomic.Int32
	external.set(func(resolveCtx context.Context, got store.Reference) ([]byte, error) {
		probeCalls.Add(1)
		if got != ref {
			return nil, fmt.Errorf("unexpected reference %+v", got)
		}
		if err := assertInstallationLockFree(resolveCtx, env.pool); err != nil {
			return nil, err
		}
		return []byte(vendor.Secret), nil
	})
	probeRes := env.call(t, http.MethodPost, "/api/v1/providers/"+providerID+"/probe", "", initialETag, "")
	if probeRes.status != http.StatusOK {
		t.Fatalf("probe HTTP %d: %s", probeRes.status, probeRes.body)
	}
	if probeCalls.Load() != 1 {
		t.Fatalf("probe external resolve calls = %d, want 1", probeCalls.Load())
	}

	certRes := env.call(t, http.MethodPost, "/api/v1/providers/"+providerID+"/models/"+modelID+"/certify", "", initialETag, "")
	if certRes.status != http.StatusOK {
		t.Fatalf("certify HTTP %d: %s", certRes.status, certRes.body)
	}
	var certified struct {
		Status string `json:"status"`
	}
	if err := json.Unmarshal(certRes.body, &certified); err != nil || certified.Status != "certified" {
		t.Fatalf("certify body = %s, want status certified", certRes.body)
	}
	currentETag := func() string {
		t.Helper()
		var etag string
		if err := env.pool.QueryRow(ctx, `SELECT etag::text FROM olp.providers WHERE id=$1`, providerID).Scan(&etag); err != nil {
			t.Fatal(err)
		}
		return etag
	}

	before := probeCalls.Load()
	match := `"` + currentETag() + `"`
	edit := blockedRow(t, env.pool, "UPDATE olp.providers SET etag=uuidv7() WHERE id=$1", providerID)
	pending := asyncWrite(ctx, env.client, http.MethodPost, "/api/v1/providers/"+providerID+"/probe", match, "")
	waitForWriters(t, env.pool, edit, 1)
	if err := edit.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	expectStatus(t, "stale probe", <-pending, http.StatusPreconditionFailed)
	if probeCalls.Load() != before {
		t.Fatal("a probe queued behind an edit contacted the external store with the old configuration")
	}

	conflictRes := env.call(t, http.MethodPost, "/api/v1/providers/"+providerID+"/activate", "", uuid.NewString(), uuid.NewString())
	if conflictRes.status != http.StatusPreconditionFailed || !strings.Contains(string(conflictRes.body), "/etag_mismatch") {
		t.Fatalf("stale ETag during activate returned HTTP %d: %s, want 412 etag_mismatch", conflictRes.status, conflictRes.body)
	}
	var state string
	if err := env.pool.QueryRow(ctx, `SELECT state FROM olp.providers WHERE id=$1`, providerID).Scan(&state); err != nil {
		t.Fatal(err)
	}
	if state != "draft" {
		t.Fatalf("provider state after conflicted activate = %q, want draft", state)
	}

	var activateCalls atomic.Int32
	external.set(func(resolveCtx context.Context, got store.Reference) ([]byte, error) {
		activateCalls.Add(1)
		return []byte(vendor.Secret), nil
	})
	activateKey := uuid.NewString()
	etagBeforeActivate := currentETag()
	first := env.call(t, http.MethodPost, "/api/v1/providers/"+providerID+"/activate", "", etagBeforeActivate, activateKey)
	if first.status != http.StatusOK {
		t.Fatalf("activate HTTP %d: %s", first.status, first.body)
	}
	if activateCalls.Load() != 0 {
		t.Fatalf("offline activate invoked external resolve %d times, want 0", activateCalls.Load())
	}
	var activated struct {
		State string `json:"state"`
	}
	if err := json.Unmarshal(first.body, &activated); err != nil || activated.State != "active" {
		t.Fatalf("activate body = %s, want active", first.body)
	}
	replay := env.call(t, http.MethodPost, "/api/v1/providers/"+providerID+"/activate", "", etagBeforeActivate, activateKey)
	if replay.status != http.StatusOK || string(replay.body) != string(first.body) {
		t.Fatalf("activate replay HTTP %d %s, want 200 %s", replay.status, replay.body, first.body)
	}
	if activateCalls.Load() != 0 {
		t.Fatalf("activate replay invoked external Resolve: calls = %d, want 0", activateCalls.Load())
	}
}

func TestProviderExpiredEnrollmentPollSettlesAtomicallyAndRejectsRevokedSession(t *testing.T) {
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

func TestGrantEnrollmentSettlePersistsStandingAndSecretState(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	env := newProviderAPITestEnv(t, nil)
	providerID, slotID := uuid.NewString(), uuid.NewString()
	etag := uuid.NewString()
	if _, err := env.pool.Exec(ctx, `INSERT INTO olp.providers(id,name,kind,state,configuration,etag,slots_etag,created_by) VALUES($1,'settle-fixture','openai_compatible','draft',$2,$3,$3,$4)`,
		providerID, providerEndpoint, etag, env.ownerID); err != nil {
		t.Fatal(err)
	}
	if _, err := env.pool.Exec(ctx, `INSERT INTO olp.provider_slots(id,provider_id,is_default,position,name,enabled,priority,weight,restrictions,limits) VALUES($1,$2,true,0,'default',true,0,1,'{}','{}')`,
		slotID, providerID); err != nil {
		t.Fatal(err)
	}

	claimDevice := func(t *testing.T, intervalSeconds int64) grants.Enrollment {
		t.Helper()
		id := uuid.NewString()
		expires := time.Now().Add(10 * time.Minute)
		tx, err := env.pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		if err := env.client.security.store.Keys.Store(ctx, tx, env.client.security.store.Installation, id, secrets.GrantEnrollment, []byte("device-session"), &expires); err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(ctx, `INSERT INTO olp.grant_enrollments(id,provider_id,slot_id,plugin_digest,profile_id,started_by,expires_at,poll_interval,poll_at)
			VALUES($1,$2,$3,repeat('0',64),'fixture-profile',$4,$5,$6,now()-interval '1 second')`,
			id, providerID, slotID, env.ownerID, expires, intervalSeconds); err != nil {
			t.Fatal(err)
		}
		claimed, standing, err := grants.Watch(ctx, tx, env.client.security.store, providerID, id, env.ownerID)
		if err != nil || claimed == nil {
			t.Fatalf("Watch claimed=%v standing=%+v err=%v", claimed, standing, err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		return *claimed
	}

	settle := func(t *testing.T, enrollment grants.Enrollment, failed error, interrupted bool) (grants.Standing, error) {
		t.Helper()
		tx, err := env.pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		standing, err := enrollment.Settle(ctx, tx, failed, interrupted)
		if err != nil {
			return standing, err
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		return standing, nil
	}

	type persistedState struct {
		pollInterval int64
		continued    bool
		outcome      *string
		secretCount  int
	}
	readState := func(t *testing.T, id string) persistedState {
		t.Helper()
		var s persistedState
		if err := env.pool.QueryRow(ctx, `SELECT poll_interval,continued_at IS NOT NULL,outcome,
			(SELECT count(*) FROM olp.secrets WHERE id=$1 AND purpose=$2)
			FROM olp.grant_enrollments WHERE id=$1`, id, secrets.GrantEnrollment).Scan(&s.pollInterval, &s.continued, &s.outcome, &s.secretCount); err != nil {
			t.Fatal(err)
		}
		return s
	}

	t.Run("authorization_pending keeps enrollment and secret", func(t *testing.T) {
		enrollment := claimDevice(t, 10)
		standing, err := settle(t, enrollment, &abi.Error{Code: abi.CodeAuthorizationPending, Message: "wait"}, false)
		if err != nil {
			t.Fatalf("Settle error: %v", err)
		}
		if standing.Status != grants.Pending || standing.Interval != 10*time.Second || standing.Ended || standing.Failure != nil {
			t.Fatalf("standing = %+v, want pending 10s", standing)
		}
		state := readState(t, enrollment.ID)
		if state.continued || state.outcome != nil || state.pollInterval != 10 || state.secretCount != 1 {
			t.Fatalf("persisted state = %+v, want pending with interval 10 and secret kept", state)
		}
	})

	t.Run("slow_down increases persisted interval and keeps secret", func(t *testing.T) {
		enrollment := claimDevice(t, 10)
		standing, err := settle(t, enrollment, &abi.Error{Code: abi.CodeSlowDown, Message: "slower"}, false)
		if err != nil {
			t.Fatalf("Settle error: %v", err)
		}
		if standing.Status != grants.Pending || standing.Interval != 15*time.Second || standing.Ended || standing.Failure != nil {
			t.Fatalf("standing = %+v, want pending 15s", standing)
		}
		state := readState(t, enrollment.ID)
		if state.continued || state.outcome != nil || state.pollInterval != 15 || state.secretCount != 1 {
			t.Fatalf("persisted state = %+v, want pending with interval 15 and secret kept", state)
		}
	})

	t.Run("interrupted poll leaves terminal failure pending and keeps secret", func(t *testing.T) {
		enrollment := claimDevice(t, 10)
		standing, err := settle(t, enrollment, &abi.Error{Code: "server_error", Message: "aborted"}, true)
		if err != nil {
			t.Fatalf("Settle error: %v", err)
		}
		if standing.Status != grants.Pending || standing.Interval != 10*time.Second || standing.Ended || standing.Failure != nil {
			t.Fatalf("standing = %+v, want pending 10s", standing)
		}
		state := readState(t, enrollment.ID)
		if state.continued || state.outcome != nil || state.pollInterval != 10 || state.secretCount != 1 {
			t.Fatalf("persisted state = %+v, want pending with secret kept", state)
		}
	})

	t.Run("access_denied ends enrollment and deletes secret", func(t *testing.T) {
		enrollment := claimDevice(t, 5)
		standing, err := settle(t, enrollment, &abi.Error{Code: abi.CodeAccessDenied, Message: "denied"}, false)
		if err != nil {
			t.Fatalf("Settle error: %v", err)
		}
		if standing.Status != grants.Denied || !standing.Ended || standing.Failure != nil {
			t.Fatalf("standing = %+v, want denied ended", standing)
		}
		state := readState(t, enrollment.ID)
		if !state.continued || state.outcome == nil || *state.outcome != "denied" || state.secretCount != 0 {
			t.Fatalf("persisted state = %+v, want denied with secret deleted", state)
		}
	})

	t.Run("expired_token ends enrollment and deletes secret", func(t *testing.T) {
		enrollment := claimDevice(t, 5)
		standing, err := settle(t, enrollment, &abi.Error{Code: abi.CodeExpiredToken, Message: "expired"}, false)
		if err != nil {
			t.Fatalf("Settle error: %v", err)
		}
		if standing.Status != grants.Expired || !standing.Ended || standing.Failure != nil {
			t.Fatalf("standing = %+v, want expired ended", standing)
		}
		state := readState(t, enrollment.ID)
		if !state.continued || state.outcome == nil || *state.outcome != "expired" || state.secretCount != 0 {
			t.Fatalf("persisted state = %+v, want expired with secret deleted", state)
		}
	})

	t.Run("terminal abi error commits settlement and returns problem on Standing.Failure", func(t *testing.T) {
		enrollment := claimDevice(t, 5)
		standing, err := settle(t, enrollment, &abi.Error{Code: "server_error", Message: "upstream refused"}, false)
		if err != nil {
			t.Fatalf("expected nil tx error so caller commits, got: %v", err)
		}
		if !standing.Ended || standing.Status != "" {
			t.Fatalf("standing = %+v, want ended terminal failure", standing)
		}
		problem, ok := errors.AsType[*problem.Problem](standing.Failure)
		if !ok || problem.Status != 422 || problem.Code != "grant_enrollment_failed" {
			t.Fatalf("Standing.Failure = %#v, want 422 grant_enrollment_failed", standing.Failure)
		}
		state := readState(t, enrollment.ID)
		if !state.continued || state.outcome != nil || state.secretCount != 0 {
			t.Fatalf("persisted state = %+v, want ended without outcome and secret deleted", state)
		}
	})

	t.Run("terminal non-abi error preserves problem and deletes secret", func(t *testing.T) {
		enrollment := claimDevice(t, 5)
		stale := problem.Fail(409, "grant_enrollment_stale", "slot changed")
		standing, err := settle(t, enrollment, stale, false)
		if err != nil {
			t.Fatalf("Settle error: %v", err)
		}
		if !standing.Ended || !errors.Is(standing.Failure, stale) {
			t.Fatalf("standing = %+v, want ended with stale problem", standing)
		}
		state := readState(t, enrollment.ID)
		if !state.continued || state.outcome != nil || state.secretCount != 0 {
			t.Fatalf("persisted state = %+v, want ended with secret deleted", state)
		}
	})

	t.Run("rolled back transaction leaves enrollment pending and secret intact", func(t *testing.T) {
		enrollment := claimDevice(t, 5)
		tx, err := env.pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		standing, err := enrollment.Settle(ctx, tx, &abi.Error{Code: abi.CodeAccessDenied}, false)
		if err != nil || standing.Status != grants.Denied {
			_ = tx.Rollback(ctx)
			t.Fatalf("Settle = (%+v, %v), want denied", standing, err)
		}
		if err := tx.Rollback(ctx); err != nil {
			t.Fatal(err)
		}
		state := readState(t, enrollment.ID)
		if state.continued || state.outcome != nil || state.secretCount != 1 {
			t.Fatalf("persisted state after rollback = %+v, want pending with secret intact", state)
		}
	})

	t.Run("cancelled enrollment returns pgx.ErrNoRows", func(t *testing.T) {
		enrollment := claimDevice(t, 5)
		cancelTx, err := env.pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if err := grants.Cancel(ctx, cancelTx, providerID, enrollment.ID, env.ownerID); err != nil {
			_ = cancelTx.Rollback(ctx)
			t.Fatal(err)
		}
		if err := cancelTx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		standing, err := settle(t, enrollment, &abi.Error{Code: abi.CodeAccessDenied}, false)
		if !errors.Is(err, pgx.ErrNoRows) || standing != (grants.Standing{}) {
			t.Fatalf("Settle after cancel = (%+v, %v), want (zero, pgx.ErrNoRows)", standing, err)
		}
	})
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

type seededGrant struct{ credential, token string }

func seedRefreshGrant(t *testing.T, pool *pgxpool.Pool, providerID string, version int) seededGrant {
	t.Helper()
	g := seededGrant{credential: uuid.NewString(), token: placeholderSecret(t, pool, secrets.ProviderGrantRefresh)}
	mustExec(t, pool, `INSERT INTO olp.provider_credentials(id,provider_id,version,principal,plugin_digest,grant_facts) VALUES($1,$2,$3,'account',repeat('0',64),'{}')`,
		g.credential, providerID, version)
	mustExec(t, pool, `INSERT INTO olp.provider_grants(credential_id,refresh_token_id) VALUES($1,$2)`, g.credential, g.token)
	return g
}

func TestEndingAGrantEnrollmentDiscardsOnlyItsSessionSecret(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	env := newProviderAPITestEnv(t, nil)
	provider := func(t *testing.T) string {
		t.Helper()
		id := uuid.NewString()
		mustExec(t, env.pool, `INSERT INTO olp.providers(id,name,kind,state,configuration,etag,slots_etag,created_by) VALUES($1::uuid,$1::text,'openai_compatible','draft',$2,$1::uuid,$1::uuid,$3)`,
			id, providerEndpoint, env.ownerID)
		return id
	}
	enroll := func(t *testing.T, providerID string) grants.Enrollment {
		t.Helper()
		id, slotID := uuid.NewString(), uuid.NewString()
		mustExec(t, env.pool, `INSERT INTO olp.provider_slots(id,provider_id,is_default,position,name,enabled,priority,weight,restrictions,limits)
			SELECT $1::uuid,$2::uuid,false,count(*),$1::text,true,0,1,'{}','{}' FROM olp.provider_slots WHERE provider_id=$2::uuid`, slotID, providerID)
		expires := time.Now().Add(10 * time.Minute)
		if err := pgx.BeginFunc(ctx, env.pool, func(tx pgx.Tx) error {
			if err := env.client.security.store.Keys.Store(ctx, tx, env.client.security.store.Installation, id, secrets.GrantEnrollment, []byte("session"), &expires); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, `INSERT INTO olp.grant_enrollments(id,provider_id,slot_id,plugin_digest,profile_id,started_by,expires_at)
				VALUES($1,$2,$3,repeat('0',64),'fixture-profile',$4,$5)`, id, providerID, slotID, env.ownerID, expires)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return grants.Enrollment{ID: id, ProviderID: providerID, SlotID: slotID, StartedBy: env.ownerID}
	}
	endings := []struct {
		name         string
		endsProvider bool
		end          func(*testing.T, pgx.Tx, grants.Enrollment) error
	}{
		{name: "claim", end: func(_ *testing.T, tx pgx.Tx, e grants.Enrollment) error {
			_, err := grants.Claim(ctx, tx, env.client.security.store, e.ProviderID, e.ID, env.ownerID)
			return err
		}},
		{name: "cancellation", end: func(_ *testing.T, tx pgx.Tx, e grants.Enrollment) error {
			return grants.Cancel(ctx, tx, e.ProviderID, e.ID, env.ownerID)
		}},
		{name: "completion", end: func(t *testing.T, tx pgx.Tx, e grants.Enrollment) error {
			credentialID := uuid.NewString()
			if _, err := tx.Exec(ctx, `INSERT INTO olp.provider_credentials(id,provider_id,version) VALUES($1,$2,1)`, credentialID, e.ProviderID); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `UPDATE olp.grant_enrollments SET continued_at=now() WHERE id=$1`, e.ID); err != nil {
				return err
			}
			return e.Complete(ctx, tx, credentialID)
		}},
		{name: "slot removal", end: func(_ *testing.T, tx pgx.Tx, e grants.Enrollment) error {
			return grants.DiscardSlotEnrollments(ctx, tx, e.ProviderID, e.SlotID)
		}},
		{name: "provider removal", endsProvider: true, end: func(_ *testing.T, tx pgx.Tx, e grants.Enrollment) error {
			return grants.DiscardProvider(ctx, tx, e.ProviderID)
		}},
	}
	for _, ending := range endings {
		t.Run(ending.name, func(t *testing.T) {
			t.Parallel()
			providerID, strangerID := provider(t), provider(t)
			ended, sibling, stranger := enroll(t, providerID), enroll(t, providerID), enroll(t, strangerID)
			grant, strangerGrant := seedRefreshGrant(t, env.pool, providerID, 2), seedRefreshGrant(t, env.pool, strangerID, 2)
			if err := pgx.BeginFunc(ctx, env.pool, func(tx pgx.Tx) error { return ending.end(t, tx, ended) }); err != nil {
				t.Fatal(err)
			}
			if secretStored(t, env.pool, ended.ID) {
				t.Error("the ended enrollment kept its session secret")
			}
			if kept := secretStored(t, env.pool, sibling.ID); kept == ending.endsProvider {
				t.Errorf("another slot's session secret stored = %t, want %t", kept, !ending.endsProvider)
			}
			if !secretStored(t, env.pool, stranger.ID) {
				t.Error("another provider's enrollment lost its session secret")
			}
			if kept := secretStored(t, env.pool, grant.token); kept == ending.endsProvider {
				t.Errorf("the provider's refresh token stored = %t, want %t", kept, !ending.endsProvider)
			}
			if !secretStored(t, env.pool, strangerGrant.token) {
				t.Error("another provider's grant lost its refresh token")
			}
		})
	}
}

func TestRevokingAndRetiringAGrantDiscardItsRefreshToken(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	env := newProviderAPITestEnv(t, nil)
	providerID := uuid.NewString()
	mustExec(t, env.pool, `INSERT INTO olp.providers(id,name,kind,state,configuration,etag,slots_etag,created_by) VALUES($1,'unused-grants','openai_compatible','draft',$2,$1,$1,$3)`,
		providerID, providerEndpoint, env.ownerID)
	revoked, unused := seedRefreshGrant(t, env.pool, providerID, 1), seedRefreshGrant(t, env.pool, providerID, 2)
	if err := pgx.BeginFunc(ctx, env.pool, func(tx pgx.Tx) error { return grants.Revoke(ctx, tx, revoked.credential) }); err != nil {
		t.Fatal(err)
	}
	if secretStored(t, env.pool, revoked.token) || !secretStored(t, env.pool, unused.token) {
		t.Fatal("revoking a grant must discard its refresh token and no other")
	}
	refresher := &grants.Refresher{Pool: env.pool, Keys: env.client.security.store.Keys, Installation: env.client.security.store.Installation,
		Plugins: plugins.NewHost(nil, env.pool), Egress: &egress.Policy{}, Log: slog.New(slog.DiscardHandler)}
	if outcome, progress := refresher.Pass(ctx); outcome != worker.OutcomeSuccess || !progress {
		t.Fatalf("retirement pass = %v, progress = %t", outcome, progress)
	}
	if secretStored(t, env.pool, unused.token) {
		t.Fatal("the retired grant kept its refresh token")
	}
	var audited int
	if err := env.pool.QueryRow(ctx, `SELECT count(*) FROM olp.audit WHERE action='provider.grant.retire' AND resource_type='provider_credential' AND resource_id=$1
		AND outcome='success' AND user_agent_family='olp-worker' AND actor_user_id IS NULL AND actor_management_token_id IS NULL`, unused.credential).Scan(&audited); err != nil || audited != 1 {
		t.Fatalf("worker audit rows for the retirement = %d, error = %v", audited, err)
	}
}

func TestPluginUninstallRetiresOnlyItsUnrevokedGrants(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool, _ := harness.Database(t)
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	ownerID, providerID := uuid.NewString(), uuid.NewString()
	exec(`INSERT INTO olp.users(id,email,display_name,role,etag) VALUES($1::uuid,$1::text||'@example.com','Owner','owner',$1::uuid)`, ownerID)
	exec(`INSERT INTO olp.providers(id,name,kind,state,configuration,etag,slots_etag,created_by) VALUES($1,'uninstall-fixture','openai_compatible','draft',$2,$3,$3,$4)`,
		providerID, providerEndpoint, uuid.NewString(), ownerID)
	client := managementHTTPAs(t, pool, ownerID, func(mux *http.ServeMux, accessServer *access.Server, security managementSecurity) {
		pluginsadmin.NewAPI(accessServer, nil, plugins.NewHost(nil, pool), nil, grants.RetireByPlugin).Register(mux)
	})
	removed, kept, unused := strings.Repeat("a", 64), strings.Repeat("b", 64), strings.Repeat("c", 64)
	etag := uuid.NewString()
	for _, digest := range []string{removed, kept, unused} {
		exec(`INSERT INTO olp.plugins(digest,abi_version,manifest,module,size_bytes,etag,installed_by)
			VALUES($1,2,'{"name":"grant-fixture","version":"0.1.0","origins":[],"profiles":[]}','\x00',1,$2,$3)`, digest, etag, ownerID)
	}
	grantCases := []struct {
		name, digest                   string
		revoked, refreshable, retiring bool
	}{
		{name: "refreshable", digest: removed, refreshable: true, retiring: true},
		{name: "without a refresh token", digest: removed, retiring: true},
		{name: "revoked", digest: removed, revoked: true, refreshable: true},
		{name: "of another plugin", digest: kept, refreshable: true},
	}
	credentials, tokens := make([]string, len(grantCases)), make([]*string, len(grantCases))
	for i, grant := range grantCases {
		credentials[i] = uuid.NewString()
		exec(`INSERT INTO olp.provider_credentials(id,provider_id,version,principal,plugin_digest,grant_facts,revoked_at)
			VALUES($1,$2,$3,$4,$5,'{}',CASE WHEN $6 THEN now() END)`, credentials[i], providerID, i+1, grant.name, grant.digest, grant.revoked)
		if grant.refreshable {
			token := uuid.NewString()
			tokens[i] = &token
			exec(`INSERT INTO olp.secrets(id,purpose,key_version,ciphertext) VALUES($1,'provider_grant_refresh',1,'\x00')`, token)
		}
		exec(`INSERT INTO olp.provider_grants(credential_id,refresh_token_id) VALUES($1,$2)`, credentials[i], tokens[i])
	}

	for _, digest := range []string{removed, unused} {
		res := client.call(t, http.MethodDelete, "/api/v1/plugins/"+digest, `"`+etag+`"`, "", "")
		if res.status != http.StatusNoContent {
			t.Fatalf("uninstall %s HTTP %d: %s", digest[:1], res.status, res.body)
		}
	}

	for i, grant := range grantCases {
		var lapsed, holdsToken, secretStored bool
		var audits int
		if err := pool.QueryRow(ctx, `SELECT lapsed_at IS NOT NULL,refresh_token_id IS NOT NULL,EXISTS(SELECT 1 FROM olp.secrets WHERE id=$2),
			(SELECT count(*) FROM olp.audit WHERE action='provider.grant.retire' AND resource_id::text=$3)
			FROM olp.provider_grants WHERE credential_id=$1`, credentials[i], tokens[i], credentials[i]).Scan(&lapsed, &holdsToken, &secretStored, &audits); err != nil {
			t.Fatal(err)
		}
		keepsToken := grant.refreshable && !grant.retiring
		wantAudits := 0
		if grant.retiring {
			wantAudits = 1
		}
		if lapsed != grant.retiring || holdsToken != keepsToken || secretStored != keepsToken || audits != wantAudits {
			t.Errorf("grant %s: lapsed=%t holds token=%t secret stored=%t audits=%d, want %t/%t/%t/%d",
				grant.name, lapsed, holdsToken, secretStored, audits, grant.retiring, keepsToken, keepsToken, wantAudits)
		}
	}
}

func TestActivePolicyKeepsItsGuardrailPluginAfterDefinitionUpgrade(t *testing.T) {
	t.Parallel()
	pool, _ := harness.Database(t)
	owner, project := keyOwner(t, pool)
	client := managementHTTPAs(t, pool, owner, func(mux *http.ServeMux, server *access.Server, _ managementSecurity) {
		pluginsadmin.NewAPI(server, nil, plugins.NewHost(nil, pool), nil, grants.RetireByPlugin).Register(mux)
	})
	oldDigest, newDigest := strings.Repeat("a", 64), strings.Repeat("b", 64)
	for _, digest := range []string{oldDigest, newDigest} {
		manifest := abi.Manifest{Name: "check", Version: "1", Capabilities: abi.Capabilities{Guardrail: true}}
		mustExec(t, pool, `INSERT INTO olp.plugins(digest,abi_version,manifest,module,size_bytes,etag,installed_by,approved_by,approved_at)
			VALUES($1,$2,$3,'\x00',1,uuidv7(),$4,$4,now())`, digest, abi.Version, encoded(t, manifest), owner)
	}
	path := "/api/v1/plugins/" + oldDigest
	installed := expectStatus(t, "read plugin", client.call(t, "GET", path, "", ""), http.StatusOK)
	var plugin struct {
		Manifest abi.Manifest `json:"manifest"`
	}
	if err := json.Unmarshal(installed.body, &plugin); err != nil || plugin.Manifest.Origins == nil || len(plugin.Manifest.Origins) != 0 {
		t.Errorf("expected an empty origins list, got %s, %v", installed.body, err)
	}
	id, original, upgraded := uuid.NewString(), uuid.NewString(), uuid.NewString()
	mustExec(t, pool, `WITH definition AS (
		INSERT INTO olp.guardrails(id,project_id,name,type,latest_revision_id,active_revision_id,etag,created_by)
		VALUES($1,$2,'check','plugin',$3,$3,uuidv7(),$4) RETURNING id)
		INSERT INTO olp.guardrail_revisions(id,guardrail_id,revision,created_by,configuration)
		SELECT v.id,d.id,v.revision,$4,jsonb_build_object('plugin_id','check','plugin_version',v.digest)
		FROM definition d CROSS JOIN (VALUES ($5::uuid,1,$6::text),($3::uuid,2,$7::text)) v(id,revision,digest)`,
		id, project, upgraded, owner, original, oldDigest, newDigest)
	mustExec(t, pool, `WITH policy AS (
		INSERT INTO olp.guardrail_policies(id,project_id,name,latest_revision_id,active_revision_id,etag,created_by)
		VALUES($1,$2,'pinned',$1,$1,uuidv7(),$3) RETURNING id)
		INSERT INTO olp.guardrail_policy_revisions(id,policy_id,revision,created_by,entries)
		SELECT id,id,1,$3,jsonb_build_array(jsonb_build_object('guardrail_id',$4::uuid,'revision_id',$5::uuid,'phase','input','action','block')) FROM policy`,
		uuid.NewString(), project, owner, id, original)
	refusal := expectStatus(t, "uninstall pinned build", client.call(t, "DELETE", path, installed.etag, ""), http.StatusConflict)
	if !strings.Contains(string(refusal.body), "/plugin_pinned") {
		t.Fatalf("unexpected refusal: %s", refusal.body)
	}
	mustExec(t, pool, "UPDATE olp.guardrails SET retired_at=now() WHERE id=$1", id)
	currentPath := "/api/v1/plugins/" + newDigest
	current := expectStatus(t, "read current build", client.call(t, "GET", currentPath, "", ""), http.StatusOK)
	expectStatus(t, "retired definition still in the release", client.call(t, "DELETE", currentPath, current.etag, ""), http.StatusConflict)
}

func TestRetainedFileKeepsItsProviderPluginUntilDeletion(t *testing.T) {
	t.Parallel()
	pool, _ := harness.Database(t)
	f := newUsageFixture(t, pool)
	client := managementHTTPAs(t, pool, f.ownerID, func(mux *http.ServeMux, server *access.Server, _ managementSecurity) {
		pluginsadmin.NewAPI(server, nil, plugins.NewHost(nil, pool), nil, grants.RetireByPlugin).Register(mux)
	})
	digest, etag := strings.Repeat("c", 64), uuid.NewString()
	mustExec(t, pool, `INSERT INTO olp.plugins(digest,abi_version,manifest,module,size_bytes,etag,installed_by,approved_by,approved_at)
		VALUES($1,$2,'{"name":"files","version":"1","origins":[]}','\x00',1,$3,$4,$4,now())`, digest, abi.Version, etag, f.ownerID)
	rev, file := uuid.NewString(), uuid.NewString()
	mustExec(t, pool, `INSERT INTO olp.provider_revisions(id,provider_id,revision,name,configuration,models,slots,source_etag,activated_by)
		VALUES($1,$2,1,'files',json_build_object('kind','plugin','profile_revision',$3::text),'[]','[]',$1,$4)`, rev, f.providerID, digest, f.ownerID)
	mustExec(t, pool, `INSERT INTO olp.provider_resources(id,kind,api_key_id,route_slug,provider_id,provider_revision_id,route_revision_id,slot_id,upstream_id,state)
		VALUES($1,'file',$2,'files',$3,$4,uuidv7(),uuidv7(),'file-1','completed')`, file, f.keyID, f.providerID, rev)
	path := "/api/v1/plugins/" + digest
	expectStatus(t, "file retained", client.call(t, "DELETE", path, `"`+etag+`"`, ""), http.StatusConflict)
	mustExec(t, pool, "UPDATE olp.provider_resources SET state='deleted' WHERE id=$1", file)
	expectStatus(t, "file deleted", client.call(t, "DELETE", path, `"`+etag+`"`, ""), http.StatusNoContent)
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
