//go:build integration

package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/code"
	"github.com/tyk-swe/olp/internal/code/runner/bundles"
	"github.com/tyk-swe/olp/internal/code/sessions"
	"github.com/tyk-swe/olp/internal/code/sessions/accounts"
	"github.com/tyk-swe/olp/internal/platform/database"
	"github.com/tyk-swe/olp/internal/release"
	"github.com/tyk-swe/olp/tests/harness"
)

func TestCodeAccountPermanentDeactivationGrantLapseAndRotation(t *testing.T) {
	t.Parallel()
	pool, _ := harness.Database(t)
	journey := seedCooldownJourney(t, pool)

	var userID, credentialID string
	if err := pool.QueryRow(t.Context(), `SELECT created_by::text, credential_id::text FROM olp.code_accounts WHERE id=$1`, journey.first).Scan(&userID, &credentialID); err != nil {
		t.Fatal(err)
	}

	// Attach a refresh token secret to the grant and configure a grant-lapse notification rule.
	refreshSecretID := uuid.NewString()
	mustExec(t, pool, `INSERT INTO olp.secrets(id, purpose, key_version, ciphertext) VALUES($1, 'provider_grant_refresh', 1, '\x010203')`, refreshSecretID)
	mustExec(t, pool, `UPDATE olp.provider_grants SET refresh_token_id=$2 WHERE credential_id=$1`, credentialID, refreshSecretID)

	destID, ruleID := uuid.NewString(), uuid.NewString()
	mustExec(t, pool, `INSERT INTO olp.notification_destinations(id, name, url, etag, created_by) VALUES($1, $2, 'https://example.invalid/hook', $3, $4)`, destID, "lapse-"+destID, uuid.NewString(), userID)
	mustExec(t, pool, `INSERT INTO olp.notification_rules(id, name, event, destination_id, enabled, etag, created_by) VALUES($1, $2, 'provider.grant.lapsed', $3, true, $4, $5)`, ruleID, "lapse-"+ruleID, destID, uuid.NewString(), userID)

	// Record an initial unavailable cooldown so we verify DeactivateAccount clears unavailable_until.
	now := time.Now().UTC().Truncate(time.Second)
	future := now.Add(time.Minute)
	if err := journey.store.ObserveHealth(t.Context(), journey.first, code.HealthObservation{Status: "unavailable", ObservedAt: now.Add(-10 * time.Second), RetryAt: &future}); err != nil {
		t.Fatal(err)
	}

	// Run concurrent DeactivateAccount calls to verify atomicity and idempotency.
	var wg sync.WaitGroup
	errs := make([]error, 4)
	for i := range errs {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			errs[idx] = journey.store.DeactivateAccount(t.Context(), journey.first, "codex_account_deactivated", now)
		}(i)
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Fatalf("concurrent DeactivateAccount[%d] = %v", i, err)
		}
	}

	// Verify account health is 'deactivated', unavailable_until is NULL, and code_account_available is false.
	var health string
	var unavailableUntil *time.Time
	var available bool
	if err := pool.QueryRow(t.Context(), `SELECT health, unavailable_until, olp.code_account_available(a) FROM olp.code_accounts a WHERE id=$1`, journey.first).Scan(&health, &unavailableUntil, &available); err != nil {
		t.Fatal(err)
	}
	if health != "deactivated" || unavailableUntil != nil || available {
		t.Fatalf("after deactivation: health=%q unavailable_until=%v available=%v, want deactivated/nil/false", health, unavailableUntil, available)
	}

	// Verify grant is lapsed, refresh_token_id is cleared, and refresh secret is deleted.
	var lapsedAt *time.Time
	var refreshToken *string
	var refreshFailure *string
	if err := pool.QueryRow(t.Context(), `SELECT lapsed_at, refresh_token_id::text, refresh_failure FROM olp.provider_grants WHERE credential_id=$1`, credentialID).Scan(&lapsedAt, &refreshToken, &refreshFailure); err != nil {
		t.Fatal(err)
	}
	if lapsedAt == nil || refreshToken != nil || refreshFailure == nil || *refreshFailure != "codex_account_deactivated" {
		t.Fatalf("grant after deactivation: lapsed_at=%v refresh_token=%v failure=%v", lapsedAt, refreshToken, refreshFailure)
	}
	var secretCount int
	if err := pool.QueryRow(t.Context(), `SELECT count(*) FROM olp.secrets WHERE id=$1`, refreshSecretID).Scan(&secretCount); err != nil {
		t.Fatal(err)
	}
	if secretCount != 0 {
		t.Fatalf("refresh secret still present: count=%d", secretCount)
	}

	// Verify exactly one audit event and one notification delivery were recorded despite concurrent calls.
	var auditCount, deliveryCount int
	if err := pool.QueryRow(t.Context(), `SELECT count(*) FROM olp.audit WHERE action='provider.grant.lapse' AND resource_id=$1`, credentialID).Scan(&auditCount); err != nil {
		t.Fatal(err)
	}
	if auditCount != 1 {
		t.Fatalf("audit count = %d, want 1", auditCount)
	}
	if err := pool.QueryRow(t.Context(), `SELECT count(*) FROM olp.notification_deliveries WHERE rule_id=$1`, ruleID).Scan(&deliveryCount); err != nil {
		t.Fatal(err)
	}
	if deliveryCount != 1 {
		t.Fatalf("notification delivery count = %d, want 1", deliveryCount)
	}

	// Verify ObserveHealth cannot transition deactivated back to healthy or unavailable.
	later := now.Add(2 * time.Minute)
	if err := journey.store.ObserveHealth(t.Context(), journey.first, code.HealthObservation{Status: "healthy", ObservedAt: later}); err != nil {
		t.Fatal(err)
	}
	if err := journey.store.ObserveHealth(t.Context(), journey.first, code.HealthObservation{Status: "unavailable", ObservedAt: later.Add(time.Second)}); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(t.Context(), `SELECT health, unavailable_until, olp.code_account_available(a) FROM olp.code_accounts a WHERE id=$1`, journey.first).Scan(&health, &unavailableUntil, &available); err != nil {
		t.Fatal(err)
	}
	if health != "deactivated" || unavailableUntil != nil || available {
		t.Fatalf("after ObserveHealth attempts: health=%q unavailable_until=%v available=%v", health, unavailableUntil, available)
	}

	// Verify routing excludes the deactivated account even when the second account is disabled.
	journey.setSecondEnabled(t, pool, false)
	if _, err := journey.admit(t, "model", "deactivated-excluded"); err == nil {
		t.Fatal("admit succeeded on deactivated account, want 503 code_account_unavailable")
	} else if refusal, ok := errors.AsType[*code.Refusal](err); !ok || refusal.Code != "code_account_unavailable" || refusal.RetryAt != nil {
		t.Fatalf("admit refusal = %v (%+v), want code_account_unavailable with nil RetryAt", err, refusal)
	}

	// Verify admin account list/detail query surfaces health='deactivated', grant_state='lapsed', eligible=false.
	var listHealth, grantState string
	var eligible bool
	if err := pool.QueryRow(t.Context(), `SELECT health, grant_state, eligible FROM (`+accounts.AccountListQuery+`) q WHERE q.id=@id`, pgx.NamedArgs{"id": journey.first, "viewer": userID, "pool": ""}).Scan(&listHealth, &grantState, &eligible); err != nil {
		t.Fatalf("AccountListQuery: %v", err)
	}
	if listHealth != "deactivated" || grantState != "lapsed" || eligible {
		t.Fatalf("AccountListQuery = health:%q grant_state:%q eligible:%v, want deactivated/lapsed/false", listHealth, grantState, eligible)
	}

	// Verify recoverCodeGrant refuses to re-enable a deactivated account even if a higher grant generation exists.
	var boundAttempt string
	// Seed a settled nonexecution attempt on journey.first to exercise recoverCodeGrant directly.
	bindingID, attemptID := uuid.NewString(), uuid.NewString()
	mustExec(t, pool, `INSERT INTO olp.code_bindings(id, project_id, route_id, api_key_id, conversation, root_id, account_id, principal) VALUES($1, $2, $3, $4, 'recover-deactivated', $1, $5, 'first-principal')`, bindingID, journey.route.ProjectID, journey.route.ID, journey.key, journey.first)
	mustExec(t, pool, `INSERT INTO olp.code_pins(root_id, model, target_model, account_id, principal, adapter) VALUES($1, 'model', 'model', $2, 'first-principal', 'codex')`, bindingID, journey.first)
	mustExec(t, pool, `INSERT INTO olp.code_attempts(id, project_id, route_id, route_revision_id, api_key_id, binding_id, account_id, operation, model, state, reserved_tokens, reported_tokens, initial_recovery, nonexecution) VALUES($1, $2, $3, $4, $5, $6, $7, 'responses', 'model', 'settled', 0, 0, true, true)`, attemptID, journey.route.ProjectID, journey.route.ID, journey.route.RevisionID, journey.key, bindingID, journey.first)
	boundAttempt = attemptID

	// Even if grant were somehow unlapsed with a higher generation, recoverCodeGrant must refuse because health='deactivated'.
	recoveryAdmission := journey.admission("model", "recover-deactivated")
	recoveryAdmission.InitialRecovery = true
	recoveryAdmission.Route.InitialRecoveryAttempts = 1
	recoveryAdmission.Recovery = &sessions.Recovery{
		From:            boundAttempt,
		AccountID:       journey.first,
		CredentialID:    credentialID,
		GrantGeneration: 1,
		RejectedUntil:   later,
		Number:          1,
	}
	if _, err := journey.store.Admit(t.Context(), recoveryAdmission); err == nil {
		t.Fatal("recoverCodeGrant re-enabled deactivated account, want refusal")
	}

	// Verify accounts.Save without credential rotation preserves health='deactivated'.
	principal := authz.Principal{User: authz.User{ID: userID}, AllProjects: true}
	tx, err := pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(t.Context()) }()
	savedBody, err := accounts.Save(t.Context(), tx, principal, journey.first, uuid.NewString(), accounts.Input{
		ProjectID:    journey.route.ProjectID,
		ProviderID:   journey.provider,
		CredentialID: credentialID,
		Settings:     accounts.Settings{Name: "first-renamed", Enabled: false, Models: []string{"model", "other"}},
	}, true)
	if err != nil {
		t.Fatalf("Save without rotation: %v", err)
	}
	var savedDoc struct {
		Health     string `json:"health"`
		GrantState string `json:"grant_state"`
		Eligible   bool   `json:"eligible"`
	}
	if err := json.Unmarshal(savedBody, &savedDoc); err != nil {
		t.Fatal(err)
	}
	if savedDoc.Health != "deactivated" || savedDoc.GrantState != "lapsed" || savedDoc.Eligible {
		t.Fatalf("Save without rotation doc = %+v, want health=deactivated grant_state=lapsed eligible=false", savedDoc)
	}

	// Rotate to a replacement credential with a live grant for the same principal.
	replacementCred := uuid.NewString()
	if _, err := tx.Exec(t.Context(), `INSERT INTO olp.provider_credentials(id, provider_id, version, principal, plugin_digest, grant_facts, profile_id) VALUES($1, $2, 3, 'first-principal', repeat('0',64), '{}', 'codex-subscription')`, replacementCred, journey.provider); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(t.Context(), `INSERT INTO olp.provider_grants(credential_id) VALUES($1)`, replacementCred); err != nil {
		t.Fatal(err)
	}
	rotatedBody, err := accounts.Save(t.Context(), tx, principal, journey.first, uuid.NewString(), accounts.Input{
		ProjectID:    journey.route.ProjectID,
		ProviderID:   journey.provider,
		CredentialID: replacementCred,
		Settings:     accounts.Settings{Name: "first-rotated", Enabled: true, Models: []string{"model", "other"}},
	}, true)
	if err != nil {
		t.Fatalf("Save with rotation: %v", err)
	}
	if err := json.Unmarshal(rotatedBody, &savedDoc); err != nil {
		t.Fatal(err)
	}
	if savedDoc.Health != "unknown" || savedDoc.GrantState != "current" || !savedDoc.Eligible {
		t.Fatalf("Save with rotation doc = %+v, want health=unknown grant_state=current eligible=true", savedDoc)
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func TestCodeAccountDeactivationAcquiresOrderedLocks(t *testing.T) {
	t.Parallel()

	t.Run("authority_exclusive", func(t *testing.T) {
		t.Parallel()
		pool, _ := harness.Database(t)
		journey := seedCooldownJourney(t, pool)
		now := time.Now().UTC().Truncate(time.Second)

		tx, err := pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(t.Context()) }()
		if err := database.Acquire(t.Context(), tx, database.Authority(database.Exclusive)); err != nil {
			t.Fatal(err)
		}

		done := make(chan error, 1)
		go func() {
			done <- journey.store.DeactivateAccount(t.Context(), journey.first, "codex_account_deactivated", now)
		}()

		waitForWriters(t, pool, tx, 1)
		if _, err := release.AdvanceAuthority(t.Context(), tx); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(t.Context()); err != nil {
			t.Fatal(err)
		}
		if err := <-done; err != nil {
			t.Fatalf("DeactivateAccount after Authority(Exclusive) = %v", err)
		}

		var health string
		var lapsedAt *time.Time
		if err := pool.QueryRow(t.Context(), `SELECT a.health, g.lapsed_at FROM olp.code_accounts a JOIN olp.provider_grants g ON g.credential_id=a.credential_id WHERE a.id=$1`, journey.first).Scan(&health, &lapsedAt); err != nil {
			t.Fatal(err)
		}
		if health != "deactivated" || lapsedAt == nil {
			t.Fatalf("after deactivation: health=%q lapsed_at=%v, want deactivated and non-nil", health, lapsedAt)
		}
	})

	t.Run("provider_exclusive", func(t *testing.T) {
		t.Parallel()
		pool, _ := harness.Database(t)
		journey := seedCooldownJourney(t, pool)
		now := time.Now().UTC().Truncate(time.Second)

		tx, err := pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(t.Context()) }()
		if err := database.Acquire(t.Context(), tx, database.Root("providers", journey.provider, database.Exclusive)); err != nil {
			t.Fatal(err)
		}

		done := make(chan error, 1)
		go func() {
			done <- journey.store.DeactivateAccount(t.Context(), journey.first, "codex_account_deactivated", now)
		}()

		waitForWriters(t, pool, tx, 1)
		if err := tx.Commit(t.Context()); err != nil {
			t.Fatal(err)
		}
		if err := <-done; err != nil {
			t.Fatalf("DeactivateAccount after Root(providers, Exclusive) = %v", err)
		}

		var health string
		var lapsedAt *time.Time
		if err := pool.QueryRow(t.Context(), `SELECT a.health, g.lapsed_at FROM olp.code_accounts a JOIN olp.provider_grants g ON g.credential_id=a.credential_id WHERE a.id=$1`, journey.first).Scan(&health, &lapsedAt); err != nil {
			t.Fatal(err)
		}
		if health != "deactivated" || lapsedAt == nil {
			t.Fatalf("after deactivation: health=%q lapsed_at=%v, want deactivated and non-nil", health, lapsedAt)
		}
	})

	t.Run("already_deactivated_and_missing_skip_locks", func(t *testing.T) {
		t.Parallel()
		pool, _ := harness.Database(t)
		journey := seedCooldownJourney(t, pool)
		now := time.Now().UTC().Truncate(time.Second)

		if err := journey.store.DeactivateAccount(t.Context(), journey.first, "codex_account_deactivated", now); err != nil {
			t.Fatalf("initial DeactivateAccount = %v", err)
		}

		tx, err := pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(t.Context()) }()
		if err := database.Acquire(t.Context(), tx,
			database.Authority(database.Exclusive),
			database.Root("providers", journey.provider, database.Exclusive),
		); err != nil {
			t.Fatal(err)
		}

		shortCtx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
		defer cancel()
		if err := journey.store.DeactivateAccount(shortCtx, journey.first, "codex_account_deactivated", now.Add(time.Second)); err != nil {
			t.Fatalf("already-deactivated DeactivateAccount = %v, want immediate nil", err)
		}
		if err := journey.store.DeactivateAccount(shortCtx, uuid.NewString(), "codex_account_deactivated", now.Add(time.Second)); err != nil {
			t.Fatalf("missing-account DeactivateAccount = %v, want immediate nil", err)
		}
	})

	t.Run("runner_backed_account_omits_provider_lock", func(t *testing.T) {
		t.Parallel()
		pool, _ := harness.Database(t)
		journey := seedCooldownJourney(t, pool)
		now := time.Now().UTC().Truncate(time.Second)

		var userID string
		if err := pool.QueryRow(t.Context(), `SELECT created_by::text FROM olp.code_accounts WHERE id=$1`, journey.first).Scan(&userID); err != nil {
			t.Fatal(err)
		}
		buildID, runnerID := uuid.NewString(), uuid.NewString()
		digest, err := (bundles.PostgresStore{Pool: pool}).Put(t.Context(), []byte("bundle"))
		if err != nil {
			t.Fatal(err)
		}
		mustExec(t, pool, `INSERT INTO olp.code_plugin_builds(id, digest, manifest, approved_by, bundle_digest) VALUES($1, $2, '{}', $3, $2)`, buildID, digest, userID)
		mustExec(t, pool, `INSERT INTO olp.code_plugin_runners(id, project_id, owner_id, build_id, placement, name, provider, fingerprint, settings_digest, etag, execution_mode, desired_state, runtime_state)
			VALUES($1, $2, $3, $4, 'managed', 'runner-deact', 'chat', $5, $5, $1, 'container', 'sleeping', 'sleeping')`,
			runnerID, journey.route.ProjectID, userID, buildID, digest)
		mustExec(t, pool, `INSERT INTO olp.code_accounts(id, project_id, runner_id, principal, name, models, etag, created_by)
			VALUES($1, $2, $1, 'runner-principal', 'runner-account', '["model"]', $3, $4)`,
			runnerID, journey.route.ProjectID, uuid.NewString(), userID)

		tx, err := pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(t.Context()) }()
		if err := database.Acquire(t.Context(), tx, database.Authority(database.Exclusive)); err != nil {
			t.Fatal(err)
		}

		done := make(chan error, 1)
		go func() {
			done <- journey.store.DeactivateAccount(t.Context(), runnerID, "runner_deactivated", now)
		}()

		waitForWriters(t, pool, tx, 1)
		if err := tx.Commit(t.Context()); err != nil {
			t.Fatal(err)
		}
		if err := <-done; err != nil {
			t.Fatalf("runner DeactivateAccount = %v", err)
		}

		var health string
		if err := pool.QueryRow(t.Context(), `SELECT health FROM olp.code_accounts WHERE id=$1`, runnerID).Scan(&health); err != nil {
			t.Fatal(err)
		}
		if health != "deactivated" {
			t.Fatalf("runner health = %q, want deactivated", health)
		}
	})
}

func TestCodeAccountDeactivationConcurrentWithGrantWriterAndAdmission(t *testing.T) {
	t.Parallel()
	pool, _ := harness.Database(t)
	journey := seedCooldownJourney(t, pool)
	now := time.Now().UTC().Truncate(time.Second)

	var credentialID string
	if err := pool.QueryRow(t.Context(), `SELECT credential_id::text FROM olp.code_accounts WHERE id=$1`, journey.first).Scan(&credentialID); err != nil {
		t.Fatal(err)
	}

	const (
		grantWorkers = 4
		admitWorkers = 4
		iterations   = 6
	)
	start := make(chan struct{})
	errCh := make(chan error, 1+grantWorkers*iterations+admitWorkers*iterations)
	var wg sync.WaitGroup

	// Concurrent DeactivateAccount on journey.first.
	wg.Go(func() {
		<-start
		if err := journey.store.DeactivateAccount(t.Context(), journey.first, "codex_account_deactivated", now); err != nil {
			errCh <- fmt.Errorf("DeactivateAccount: %w", err)
		}
	})

	// Concurrent grant writers acquiring the same ordered locks as endGrant.
	for worker := range grantWorkers {
		wg.Go(func() {
			<-start
			for iter := range iterations {
				tx, err := pool.Begin(t.Context())
				if err != nil {
					errCh <- fmt.Errorf("grant worker %d/%d begin: %w", worker, iter, err)
					return
				}
				err = database.Acquire(t.Context(), tx,
					database.Root("providers", journey.provider, database.Exclusive),
					database.Authority(database.Exclusive),
				)
				if err != nil {
					_ = tx.Rollback(t.Context())
					errCh <- fmt.Errorf("grant worker %d/%d acquire: %w", worker, iter, err)
					return
				}
				var provider string
				if err := tx.QueryRow(t.Context(), `SELECT provider_id::text FROM olp.provider_credentials WHERE id=$1 AND revoked_at IS NULL FOR UPDATE`, credentialID).Scan(&provider); err != nil {
					_ = tx.Rollback(t.Context())
					errCh <- fmt.Errorf("grant worker %d/%d lock cred: %w", worker, iter, err)
					return
				}
				if _, err := tx.Exec(t.Context(), `UPDATE olp.provider_grants SET updated_at=now() WHERE credential_id=$1`, credentialID); err != nil {
					_ = tx.Rollback(t.Context())
					errCh <- fmt.Errorf("grant worker %d/%d update grant: %w", worker, iter, err)
					return
				}
				if _, err := release.AdvanceAuthority(t.Context(), tx); err != nil {
					_ = tx.Rollback(t.Context())
					errCh <- fmt.Errorf("grant worker %d/%d advance authority: %w", worker, iter, err)
					return
				}
				if err := tx.Commit(t.Context()); err != nil {
					errCh <- fmt.Errorf("grant worker %d/%d commit: %w", worker, iter, err)
					return
				}
			}
		})
	}

	// Concurrent session admissions acquiring lockCodeAdmission (Authority(Shared)).
	for worker := range admitWorkers {
		wg.Go(func() {
			<-start
			for iter := range iterations {
				conv := fmt.Sprintf("concurrent-deact-%d-%d", worker, iter)
				if _, err := journey.store.Admit(t.Context(), journey.admission("model", conv)); err != nil {
					errCh <- fmt.Errorf("admit worker %d/%d: %w", worker, iter, err)
					return
				}
			}
		})
	}

	close(start)
	wg.Wait()
	close(errCh)

	for err := range errCh {
		t.Error(err)
	}

	var health string
	var lapsedAt *time.Time
	if err := pool.QueryRow(t.Context(), `SELECT a.health, g.lapsed_at FROM olp.code_accounts a JOIN olp.provider_grants g ON g.credential_id=a.credential_id WHERE a.id=$1`, journey.first).Scan(&health, &lapsedAt); err != nil {
		t.Fatal(err)
	}
	if health != "deactivated" || lapsedAt == nil {
		t.Fatalf("after concurrent deactivation: health=%q lapsed_at=%v, want deactivated and non-nil", health, lapsedAt)
	}
}
