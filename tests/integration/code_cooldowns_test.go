//go:build integration

package integration_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/oapi-codegen/nullable"
	openapi_types "github.com/oapi-codegen/runtime/types"
	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/access/contract"
	"github.com/tyk-swe/olp/internal/code"
	"github.com/tyk-swe/olp/internal/code/adapter"
	"github.com/tyk-swe/olp/internal/code/client"
	"github.com/tyk-swe/olp/internal/code/sessions"
	"github.com/tyk-swe/olp/internal/code/sessions/accounts"
	codeallowance "github.com/tyk-swe/olp/internal/code/sessions/allowance"
	"github.com/tyk-swe/olp/internal/domain/ids"
	"github.com/tyk-swe/olp/internal/promotion"
	codepromotion "github.com/tyk-swe/olp/internal/promotion/code"
	projectspec "github.com/tyk-swe/olp/internal/promotion/project"
	providerpromotion "github.com/tyk-swe/olp/internal/promotion/provider"
	"github.com/tyk-swe/olp/tests/harness"
)

func (j cooldownJourney) bind(t *testing.T, model, conversation string) (sessions.Permit, error) {
	t.Helper()
	return j.store.BindConnection(t.Context(), j.route, j.key, code.Identity{Conversation: conversation}, model, []string{j.provider})
}

func (j cooldownJourney) requireBinding(t *testing.T, model, conversation, account string) sessions.Permit {
	t.Helper()
	bound, err := j.bind(t, model, conversation)
	if err != nil || bound.Account.ID != account {
		t.Fatalf("binding %q with model %q = %+v, %v, want account %s", conversation, model, bound, err, account)
	}
	return bound
}

func (j cooldownJourney) admit(t *testing.T, model, conversation string) (sessions.Permit, error) {
	t.Helper()
	return j.store.Admit(t.Context(), j.admission(model, conversation))
}

func (j cooldownJourney) observe(t *testing.T, account, model string, classification adapter.Classification, at time.Time) {
	t.Helper()
	if err := j.store.ObserveCooldownClass(t.Context(), account, model, classification, at); err != nil {
		t.Fatalf("cooldown for account %s model %q: %v", account, model, err)
	}
}

func (j cooldownJourney) setSecondEnabled(t *testing.T, pool *pgxpool.Pool, enabled bool) {
	t.Helper()
	mustExec(t, pool, `UPDATE olp.code_accounts SET enabled=$2 WHERE id=$1`, j.second, enabled)
}

func requireCodeCooldown(t *testing.T, step string, err error, retry time.Time) {
	t.Helper()
	if refusal, ok := errors.AsType[*code.Refusal](err); !ok || refusal.Code != "code_account_unavailable" || refusal.RetryAt == nil || !refusal.RetryAt.Equal(retry) {
		t.Fatalf("%s = %v (%+v), want code_account_unavailable until %s", step, err, refusal, retry)
	}
}

func TestCodeCooldownScope(t *testing.T) {
	t.Parallel()
	pool, _ := harness.Database(t)
	journey := seedCooldownJourney(t, pool)
	base := time.Now().UTC().Truncate(time.Second)
	modelRetry := base.Add(30 * time.Minute)
	credentialRetry := base.Add(3 * time.Hour)
	journey.observe(t, journey.first, "model", adapter.Classification{Class: code.CooldownCapacity, Scope: adapter.ScopeModel, RetryAt: modelRetry, Envelope: "codex_model_at_capacity"}, base)
	permit, err := journey.admit(t, "model", "cooldown-model-conversation")
	if err != nil {
		t.Fatal(err)
	}
	if permit.Account.ID != journey.second {
		t.Fatalf("model cooled admission chose %s, want %s", permit.Account.ID, journey.second)
	}
	decision := codeDecisionForAttempt(t, pool, permit.Attempt.ID)
	if len(decision.Skipped) != 1 || decision.Skipped[0].AccountID != journey.first || decision.Skipped[0].Class != code.SkipCooldown {
		t.Fatalf("model cooldown decision = %+v", decision)
	}
	journey.observe(t, journey.second, "", adapter.Classification{Class: code.CooldownQuota, Scope: adapter.ScopeCredential, RetryAt: credentialRetry, Envelope: "codex_usage_limit_reached"}, base.Add(time.Second))
	other, err := journey.admit(t, "other", "cooldown-other-conversation")
	if err != nil {
		t.Fatal(err)
	}
	if other.Account.ID != journey.first {
		t.Fatalf("other model admission chose %s, want the model cooled account %s", other.Account.ID, journey.first)
	}
	_, err = journey.admit(t, "model", "cooldown-refused-conversation")
	requireCodeCooldown(t, "refusal", err, modelRetry)
	journey.observe(t, journey.first, "model", adapter.Classification{Class: code.CooldownCapacity, Scope: adapter.ScopeModel, RetryAt: base.Add(10 * time.Minute)}, base.Add(2*time.Second))
	journey.observe(t, journey.second, "", adapter.Classification{Class: code.CooldownQuota, Scope: adapter.ScopeCredential, RetryAt: base.Add(time.Hour)}, base.Add(3*time.Second))
	var modelStored, credentialStored, unavailable time.Time
	if err := pool.QueryRow(t.Context(), `SELECT retry_at FROM olp.code_account_cooldowns WHERE account_id=$1 AND model='model'`, journey.first).Scan(&modelStored); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(t.Context(), `SELECT retry_at FROM olp.code_account_cooldowns WHERE account_id=$1 AND model IS NULL`, journey.second).Scan(&credentialStored); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(t.Context(), `SELECT unavailable_until FROM olp.code_accounts WHERE id=$1`, journey.second).Scan(&unavailable); err != nil {
		t.Fatal(err)
	}
	if !modelStored.Equal(modelRetry) || !credentialStored.Equal(credentialRetry) || !unavailable.Equal(credentialRetry) {
		t.Fatalf("shortened cooldowns: model %s credential %s unavailable %s", modelStored, credentialStored, unavailable)
	}
	var modelHealth string
	var modelUnavailable *time.Time
	if err := pool.QueryRow(t.Context(), `SELECT health, unavailable_until FROM olp.code_accounts WHERE id=$1`, journey.first).Scan(&modelHealth, &modelUnavailable); err != nil {
		t.Fatal(err)
	}
	if modelUnavailable != nil {
		t.Fatalf("model scope cooldown mirrored to account health: %s until %s", modelHealth, modelUnavailable)
	}
}

func TestCodeModelLessCooldowns(t *testing.T) {
	t.Parallel()
	pool, _ := harness.Database(t)
	journey := seedCooldownJourney(t, pool)
	journey.setSecondEnabled(t, pool, false)
	journey.requireBinding(t, "", "pinned-model-less", journey.first)
	journey.setSecondEnabled(t, pool, true)
	now := time.Now().UTC().Truncate(time.Second)
	late := now.Add(20 * time.Minute)
	journey.observe(t, journey.first, "other", adapter.Classification{Class: code.CooldownCapacity, Scope: adapter.ScopeModel, RetryAt: late}, now)
	journey.requireBinding(t, "", "pinned-model-less", journey.first)
	healthy, err := journey.admit(t, "model", "pinned-model-less")
	if err != nil || healthy.Account.ID != journey.first {
		t.Fatalf("healthy generation = %+v, %v, want account %s", healthy, err, journey.first)
	}
	_, err = journey.admit(t, "other", "pinned-model-less")
	requireCodeCooldown(t, "cooled generation", err, late)
	bound := journey.requireBinding(t, "", "new-model-less", journey.second)
	decisions := codeConnectionDecisions(t, pool, bound.Binding.RootID)
	if len(decisions) != 1 || len(decisions[0].Skipped) != 1 || decisions[0].Skipped[0].AccountID != journey.first || decisions[0].Skipped[0].Class != code.SkipCooldown {
		t.Fatalf("model-less selection = %+v", decisions)
	}
	journey.setSecondEnabled(t, pool, false)
	journey.requireBinding(t, "model", "hinted-model", journey.first)
	journey.observe(t, journey.first, "model", adapter.Classification{Class: code.CooldownCapacity, Scope: adapter.ScopeModel, RetryAt: now.Add(10 * time.Minute)}, now)
	journey.requireBinding(t, "", "pinned-model-less", journey.first)
	_, err = journey.bind(t, "model", "pinned-model-less")
	requireCodeCooldown(t, "hinted reconnect", err, now.Add(10*time.Minute))
	_, err = journey.bind(t, "", "new-model-less-both")
	requireCodeCooldown(t, "new model-less connection", err, late)
	credentialReset := now.Add(30 * time.Minute)
	journey.observe(t, journey.first, "", adapter.Classification{Class: code.CooldownQuota, Scope: adapter.ScopeCredential, RetryAt: credentialReset}, now)
	_, err = journey.bind(t, "", "pinned-model-less")
	requireCodeCooldown(t, "credential-cooled reconnect", err, credentialReset)
}

func TestCodeConnectionModelHints(t *testing.T) {
	t.Parallel()
	pool, _ := harness.Database(t)
	for _, tc := range []struct {
		name        string
		credential  bool
		splitModels bool
		disjoint    bool
		disabled    bool
		wantCode    string
	}{
		{name: "credential cooldown", credential: true, wantCode: "code_account_unavailable"},
		{name: "different model cooldowns", splitModels: true, wantCode: "code_connection_model_required"},
		{name: "disjoint capabilities", disjoint: true, wantCode: "code_connection_model_required"},
		{name: "disjoint capabilities cooling", credential: true, disjoint: true, wantCode: "code_connection_model_required"},
		{name: "no usable accounts", disabled: true, wantCode: "code_account_unavailable"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			journey := seedCooldownJourney(t, pool)
			accounts := []string{journey.first, journey.second}
			now := time.Now().UTC().Truncate(time.Second)
			if tc.credential {
				for i, account := range accounts {
					journey.observe(t, account, "", adapter.Classification{Class: code.CooldownQuota, Scope: adapter.ScopeCredential, RetryAt: now.Add(time.Duration(i+1) * 10 * time.Minute)}, now)
				}
			}
			if tc.splitModels {
				for i, account := range accounts {
					journey.observe(t, account, journey.route.Models[i], adapter.Classification{Class: code.CooldownCapacity, Scope: adapter.ScopeModel, RetryAt: now.Add(10 * time.Minute)}, now)
				}
			}
			if tc.disjoint {
				mustExec(t, pool, `UPDATE olp.code_accounts SET models=CASE WHEN id=$1 THEN '["model"]'::jsonb ELSE '["other"]'::jsonb END WHERE id=ANY($2::uuid[])`, journey.first, accounts)
			}
			if tc.disabled {
				mustExec(t, pool, `UPDATE olp.code_accounts SET enabled=false WHERE id=ANY($1::uuid[])`, accounts)
			}
			conversation := uuid.NewString()
			_, err := journey.bind(t, "", "model-less-"+conversation)
			var refusal *code.Refusal
			if !errors.As(err, &refusal) || refusal.Code != tc.wantCode {
				t.Fatalf("model-less refusal = %v (%+v), want %s", err, refusal, tc.wantCode)
			}
			if tc.credential && (refusal.RetryAt == nil || !refusal.RetryAt.Equal(now.Add(10*time.Minute))) {
				t.Fatalf("credential retry = %+v, want %s", refusal.RetryAt, now.Add(10*time.Minute))
			}
			for _, model := range journey.route.Models {
				_, err := journey.bind(t, model, "hinted-"+model+"-"+conversation)
				if (err != nil) != (tc.credential || tc.disabled) {
					t.Errorf("hinted connection for %s = %v", model, err)
				}
			}
		})
	}
}

func TestCodeAliasCooldown(t *testing.T) {
	t.Parallel()
	pool, _ := harness.Database(t)
	journey := seedCooldownJourney(t, pool)
	journey.setSecondEnabled(t, pool, false)
	observed := time.Now().UTC().Truncate(time.Second)
	reset := observed.Add(time.Hour)
	journey.observe(t, journey.first, "model", adapter.Classification{Class: code.CooldownCapacity, Scope: adapter.ScopeModel, RetryAt: reset}, observed)
	journey.route.ModelRewriting = true
	journey.route.Aliases = map[string]string{"first-alias": "model", "second-alias": "model"}
	route := journey.route
	document, err := json.Marshal(route)
	if err != nil {
		t.Fatal(err)
	}
	mustExec(t, pool, `UPDATE olp.code_route_revisions SET document=$2 WHERE id=$1`, route.RevisionID, document)
	for _, alias := range []string{"first-alias", "second-alias"} {
		_, err := journey.admit(t, alias, uuid.NewString())
		requireCodeCooldown(t, alias, err, reset)
	}
	checkCatalog := func(want []string) {
		t.Helper()
		offers, err := sessions.Offers(t.Context(), pool, route.RevisionID, journey.key)
		if err != nil {
			t.Fatal(err)
		}
		models := slices.Sorted(func(yield func(string) bool) {
			for _, model := range client.Catalog(route, offers) {
				if !yield(model.ID) {
					return
				}
			}
		})
		if !slices.Equal(models, want) {
			t.Fatalf("offered models = %v, want %v", models, want)
		}
	}
	checkCatalog([]string{"other"})
	journey.setSecondEnabled(t, pool, true)
	checkCatalog([]string{"first-alias", "model", "other", "second-alias"})
	journey.setSecondEnabled(t, pool, false)
	republished := route
	republished.RevisionID = uuid.NewString()
	republished.Revision = 2
	republished.Aliases = map[string]string{"first-alias": "other", "second-alias": "model"}
	republishedDocument, err := json.Marshal(republished)
	if err != nil {
		t.Fatal(err)
	}
	mustExec(t, pool, `INSERT INTO olp.code_route_revisions(id,route_id,revision,document,connections,created_by) SELECT $1,route_id,2,$2,connections,created_by FROM olp.code_route_revisions WHERE id=$3`, republished.RevisionID, republishedDocument, route.RevisionID)
	mustExec(t, pool, `UPDATE olp.code_routes SET latest_revision_id=$2 WHERE id=$1`, route.ID, republished.RevisionID)
	journey.route = republished
	permit, err := journey.admit(t, "first-alias", uuid.NewString())
	if err != nil || permit.Account.ID != journey.first || permit.Attempt.Model != "other" {
		t.Fatalf("same alias with a different target = %+v, %v", permit, err)
	}
}

func TestCodeRecoverySelection(t *testing.T) {
	t.Parallel()
	pool, _ := harness.Database(t)
	journey := seedCooldownJourney(t, pool)
	third, credential := uuid.NewString(), uuid.NewString()
	mustExec(t, pool, `INSERT INTO olp.provider_credentials(id,provider_id,version,principal,plugin_digest,grant_facts,profile_id) VALUES($1,$2,3,'third-principal',repeat('0',64),'{}','codex-subscription')`, credential, journey.provider)
	mustExec(t, pool, `INSERT INTO olp.provider_grants(credential_id) VALUES($1)`, credential)
	mustExec(t, pool, `INSERT INTO olp.code_accounts(id,project_id,provider_id,credential_id,principal,name,models,etag,created_by,enabled) SELECT $1,project_id,provider_id,$2,'third-principal','third',models,$3,created_by,false FROM olp.code_accounts WHERE id=$4`, third, credential, uuid.NewString(), journey.first)
	mustExec(t, pool, `INSERT INTO olp.code_pool_accounts(pool_id,account_id,weight) VALUES($1,$2,1)`, journey.route.PoolID, third)
	mustExec(t, pool, `UPDATE olp.code_accounts SET enabled=false WHERE id=$1`, journey.second)
	journey.route.InitialRecoveryAttempts = 1
	journey.route.ModelRewriting = true
	journey.route.ModelPools = map[string][]string{"model": {"model", "other"}}
	document, err := json.Marshal(journey.route)
	if err != nil {
		t.Fatal(err)
	}
	mustExec(t, pool, `UPDATE olp.code_route_revisions SET document=$2 WHERE id=$1`, journey.route.RevisionID, document)
	admission := journey.admission("model", "recovery-decision")
	admission.InitialRecovery = true
	first, err := journey.store.Admit(t.Context(), admission)
	if err != nil || first.Account.ID != journey.first {
		t.Fatalf("initial admission = %+v, %v", first, err)
	}
	settleRejectedCodeAttempt(t, journey.store, first.Attempt.ID, 429)
	now := time.Now().UTC()
	journey.observe(t, journey.first, "", adapter.Classification{Class: code.CooldownQuota, Scope: adapter.ScopeCredential, RetryAt: now.Add(time.Hour)}, now)
	mustExec(t, pool, `UPDATE olp.code_accounts SET enabled=true WHERE id=ANY($1::uuid[])`, []string{journey.second, third})
	for _, account := range []string{journey.second, third} {
		journey.observe(t, account, "model", adapter.Classification{Class: code.CooldownCapacity, Scope: adapter.ScopeModel, RetryAt: now.Add(time.Hour)}, now)
	}
	admission.Recovery = &sessions.Recovery{From: first.Attempt.ID, Envelope: "codex_usage_limit_reached", Number: 1}
	recovered, err := journey.store.Admit(t.Context(), admission)
	if err != nil || recovered.Attempt.Model != "other" {
		t.Fatalf("model-pool recovery = %+v, %v", recovered, err)
	}
	decision := codeDecisionForAttempt(t, pool, recovered.Attempt.ID)
	if decision.Reason != code.DecisionChosen || decision.ChosenAccountID != recovered.Account.ID || decision.RecoveryEnvelope == nil || *decision.RecoveryEnvelope != "codex_usage_limit_reached" || decision.RecoveryOrdinal == nil || *decision.RecoveryOrdinal != 1 || len(decision.Skipped) != 1 || decision.Skipped[0].Class != code.SkipWeight || decision.Skipped[0].AccountID == recovered.Account.ID {
		t.Fatalf("recovery decision = %+v", decision)
	}
}

func settleRejectedCodeAttempt(t *testing.T, store *sessions.Store, id string, status int) {
	t.Helper()
	if err := store.MarkDispatched(t.Context(), id); err != nil {
		t.Fatal(err)
	}
	if err := store.ObserveOutcome(t.Context(), id, code.Outcome{Origin: "upstream", Kind: "rejected", UpstreamStatus: &status, ObservedAt: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}
	if err := store.ConfirmNonexecution(t.Context(), id, status); err != nil {
		t.Fatal(err)
	}
	if err := store.Settle(t.Context(), id, code.Usage{Total: new(int64(0))}); err != nil {
		t.Fatal(err)
	}
}

func TestCodeTreeRecovery(t *testing.T) {
	t.Parallel()
	pool, _ := harness.Database(t)
	journey := seedCooldownJourney(t, pool)
	journey.setSecondEnabled(t, pool, false)
	root, err := journey.admit(t, "model", "tree-recovery")
	if err != nil || root.Account.ID != journey.first {
		t.Fatalf("root admission = %+v, %v", root, err)
	}
	provider, credential, alternative := uuid.NewString(), uuid.NewString(), uuid.NewString()
	mustExec(t, pool, `INSERT INTO olp.providers(id,project_id,name,kind,state,configuration,etag,slots_etag,created_by) SELECT $1,project_id,'tree-alternative','plugin','active','{}',$2,$3,created_by FROM olp.code_accounts WHERE id=$4`, provider, uuid.NewString(), uuid.NewString(), journey.first)
	mustExec(t, pool, `INSERT INTO olp.provider_credentials(id,provider_id,version,principal,plugin_digest,grant_facts,profile_id) VALUES($1,$2,1,'alternative',repeat('0',64),'{}','zai-coding-plan')`, credential, provider)
	mustExec(t, pool, `INSERT INTO olp.provider_grants(credential_id) VALUES($1)`, credential)
	mustExec(t, pool, `INSERT INTO olp.code_accounts(id,project_id,provider_id,credential_id,principal,name,models,etag,created_by) SELECT $1,project_id,$2,$3,'alternative','alternative','["other"]',$4,created_by FROM olp.code_accounts WHERE id=$5`, alternative, provider, credential, uuid.NewString(), journey.first)
	mustExec(t, pool, `INSERT INTO olp.code_pool_accounts(pool_id,account_id,weight) VALUES($1,$2,1)`, journey.route.PoolID, alternative)
	mustExec(t, pool, `UPDATE olp.code_route_revisions SET connections=jsonb_set(connections,ARRAY[$2::text],$3::jsonb,true) WHERE id=$1`, journey.route.RevisionID, provider, `{"kind":"plugin","auth_mode":"grant","profile_id":"zai-coding-plan","profile_revision":"`+strings.Repeat("0", 64)+`"}`)
	base := time.Now().UTC().Truncate(time.Second)
	preferredRetry := base.Add(30 * time.Minute)
	for _, observation := range []struct {
		account string
		retryAt time.Time
	}{{journey.first, preferredRetry}, {alternative, base.Add(5 * time.Minute)}} {
		journey.observe(t, observation.account, "other", adapter.Classification{Class: code.CooldownRate, Scope: adapter.ScopeModel, RetryAt: observation.retryAt}, base)
	}
	admission := journey.admission("other", "tree-recovery")
	admission.Providers = []string{journey.provider, provider}
	_, err = journey.store.Admit(t.Context(), admission)
	var refusal *code.Refusal
	if !errors.As(err, &refusal) || refusal.RetryAt == nil || !refusal.RetryAt.Equal(preferredRetry) {
		t.Fatalf("tree refusal = %v (%+v), want preferred account recovery at %s", err, refusal, preferredRetry)
	}
}

func seedActiveAllowance(t *testing.T, pool *pgxpool.Pool, profile, model string) cooldownJourney {
	t.Helper()
	user, project, provider := uuid.NewString(), uuid.NewString(), uuid.NewString()
	active, unknown := uuid.NewString(), uuid.NewString()
	key, poolID, routeID, revisionID := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	route := code.Route{ID: routeID, ProjectID: project, Slug: "active-allowance", PoolID: poolID, Models: []string{model}, Enabled: true, RevisionID: revisionID, Revision: 1, ETag: uuid.NewString()}
	configuration := `{"kind":"plugin","auth_mode":"grant","profile_id":"` + profile + `","profile_revision":"` + strings.Repeat("0", 64) + `"}`
	connections := `{"` + provider + `":` + configuration + `}`
	mustExec(t, pool, `INSERT INTO olp.users(id, email, display_name, role, etag) VALUES($1, $2, 'Journey', 'owner', $3)`, user, "active@example.invalid", uuid.NewString())
	mustExec(t, pool, `INSERT INTO olp.projects(id, name, etag, created_by) VALUES($1, $2, $3, $4)`, project, "active-band", uuid.NewString(), user)
	mustExec(t, pool, `INSERT INTO olp.providers(id, project_id, name, kind, state, configuration, etag, slots_etag, created_by) VALUES($1, $2, $3, 'plugin', 'active', $4, $5, $6, $7)`, provider, project, "active-band", configuration, uuid.NewString(), uuid.NewString(), user)
	mustExec(t, pool, `INSERT INTO olp.api_keys(id, lookup_id, digest, name, created_by, policy, etag, project_id) VALUES($1, $2, '\x00', 'journey', $3, '{"scopes":["inference"]}', $4, $5)`, key, "active-lookup", user, uuid.NewString(), project)
	mustExec(t, pool, `INSERT INTO olp.code_pools(id, project_id, name, kind, etag, created_by) VALUES($1, $2, $3, 'shared', $4, $5)`, poolID, project, "active-band", uuid.NewString(), user)
	mustExec(t, pool, `INSERT INTO olp.code_pool_keys(pool_id, api_key_id) VALUES($1, $2)`, poolID, key)
	seedCodeRoute(t, pool, route, user, connections)
	for index, account := range []struct {
		id        string
		principal string
	}{{active, "active-principal"}, {unknown, "unknown-principal"}} {
		credential := uuid.NewString()
		mustExec(t, pool, `INSERT INTO olp.provider_credentials(id, provider_id, version, principal, plugin_digest, grant_facts, profile_id) VALUES($1, $2, $3, $4, repeat('0',64), '{}', $5)`, credential, provider, index+1, account.principal, profile)
		mustExec(t, pool, `INSERT INTO olp.provider_grants(credential_id) VALUES($1)`, credential)
		mustExec(t, pool, `INSERT INTO olp.code_accounts(id, project_id, provider_id, credential_id, principal, name, models, etag, created_by) VALUES($1, $2, $3, $4, $5, $6, $7, $8, $9)`, account.id, project, provider, credential, account.principal, account.principal, route.Models, uuid.NewString(), user)
		mustExec(t, pool, `INSERT INTO olp.code_pool_accounts(pool_id, account_id, weight) VALUES($1, $2, 1)`, poolID, account.id)
	}

	return cooldownJourney{store: sessions.New(pool), route: route, key: key, provider: provider, first: active, second: unknown}
}

func (j cooldownJourney) requireActiveAccount(t *testing.T, pool *pgxpool.Pool, operation, conversation string) {
	t.Helper()
	j.setSecondEnabled(t, pool, false)
	admission := j.admission(j.route.Models[0], conversation)
	admission.Operation.Name = operation
	permit, err := j.store.Admit(t.Context(), admission)
	if err != nil || permit.Account.ID != j.first {
		t.Fatalf("%s chose account %s with error %v, want %s", operation, permit.Account.ID, err, j.first)
	}
}

func TestCodeCodexActiveAllowance(t *testing.T) {
	t.Parallel()
	pool, _ := harness.Database(t)
	journey := seedActiveAllowance(t, pool, "codex-subscription", "model")
	active, unknown := journey.first, journey.second
	base := time.Now().UTC().Truncate(time.Second)
	mustExec(t, pool, `UPDATE olp.code_accounts SET allowance_read_requested_at=$2 WHERE id=$1`, active, base.Add(-time.Minute))
	store := journey.store
	due, err := store.DueAllowanceReads(t.Context(), base, 50, []string{"codex-subscription"})
	if err != nil {
		t.Fatal(err)
	}
	if len(due) != 2 || due[0].Account.ID != active || due[0].Configuration.ProfileID != "codex-subscription" {
		t.Fatalf("due reads = %+v, want the requested Codex account first with its live connection", due)
	}
	reset := base.Add(2 * time.Hour)
	body := fmt.Sprintf(`{"plan_type":"plus","rate_limit":{"allowed":true,"limit_reached":false,"primary_window":{"used_percent":20,"limit_window_seconds":18000,"reset_after_seconds":3600,"reset_at":%d},"secondary_window":null},"credits":{"has_credits":true,"unlimited":false,"balance":"3.25"}}`, reset.Unix())
	allowance, ok := codeallowance.ParseUsage([]byte(body), base)
	if !ok {
		t.Fatal("pinned usage payload must parse")
	}
	if err := store.ObserveAllowance(t.Context(), active, allowance); err != nil {
		t.Fatal(err)
	}
	if err := store.CompleteAllowanceRead(t.Context(), active, base); err != nil {
		t.Fatal(err)
	}
	var requestedAt, readAt *time.Time
	if err := pool.QueryRow(t.Context(), `SELECT allowance_read_requested_at, allowance_read_at FROM olp.code_accounts WHERE id=$1`, active).Scan(&requestedAt, &readAt); err != nil {
		t.Fatal(err)
	}
	if requestedAt != nil || readAt == nil || !readAt.Equal(base) {
		t.Fatalf("completed read state requested %v read %v", requestedAt, readAt)
	}
	due, err = store.DueAllowanceReads(t.Context(), base, 50, []string{"codex-subscription"})
	if err != nil {
		t.Fatal(err)
	}
	if len(due) != 1 || due[0].Account.ID != unknown {
		t.Fatalf("fresh active evidence must not be due again, got %+v", due)
	}
	journey.requireActiveAccount(t, pool, "responses", "active-conv-0")
	passive := code.Allowance{Windows: []code.AllowanceWindow{{LimitID: "codex", Window: "primary", Unit: code.AllowanceUnitPercent, Evidence: code.AllowanceEvidencePassive, UsedPercent: 40, RemainingPercent: 60, ResetsAt: &reset, ObservedAt: base}}, ObservedAt: base}
	if err := store.ObserveAllowance(t.Context(), active, passive); err != nil {
		t.Fatal(err)
	}
	if err := store.InvalidateActiveAllowance(t.Context(), active); err != nil {
		t.Fatal(err)
	}
	var stored code.Allowance
	if err := pool.QueryRow(t.Context(), `SELECT allowance FROM olp.code_accounts WHERE id=$1`, active).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if len(stored.Windows) != 1 || stored.Windows[0].Evidence != code.AllowanceEvidencePassive || stored.Windows[0].RemainingPercent != 60 || stored.Credits == nil {
		t.Fatalf("allowance after failed read = %+v, want passive window and credits preserved", stored)
	}
}

func TestCodeMiniMaxActiveAllowance(t *testing.T) {
	t.Parallel()
	pool, _ := harness.Database(t)
	journey := seedActiveAllowance(t, pool, "minimax-plan", "MiniMax-M3")
	active, unknown := journey.first, journey.second
	base := time.Now().UTC().Truncate(time.Second)
	mustExec(t, pool, `UPDATE olp.code_accounts SET allowance_read_requested_at=$2 WHERE id=$1`, active, base.Add(-time.Minute))
	store := journey.store
	due, err := store.DueAllowanceReads(t.Context(), base, 50, []string{"minimax-plan"})
	if err != nil {
		t.Fatal(err)
	}
	if len(due) != 2 || due[0].Account.ID != active || due[0].Configuration.ProfileID != "minimax-plan" || len(due[0].Account.Models) != 1 || due[0].Account.Models[0] != "MiniMax-M3" {
		t.Fatalf("due reads = %+v, want the requested MiniMax account first with its live connection and models", due)
	}
	reset := base.Add(2 * time.Hour)
	start := reset.Add(-5 * time.Hour)
	body := fmt.Sprintf(`{"model_remains":[{"model_name":"MiniMax-M3","start_time":%d,"end_time":%d,"remains_time":7200000,"current_interval_total_count":100,"current_interval_usage_count":20,"current_interval_remaining_percent":80,"current_weekly_total_count":500,"current_weekly_usage_count":200,"current_weekly_remaining_percent":60,"current_interval_status":1,"current_weekly_status":1,"weekly_start_time":%d,"weekly_end_time":%d,"weekly_remains_time":604800000}],"base_resp":{"status_code":0,"status_msg":"success"}}`,
		start.UnixMilli(), reset.UnixMilli(), start.UnixMilli(), start.Add(7*24*time.Hour).UnixMilli())
	allowance, ok := codeallowance.ParseRemains([]byte(body), due[0].Account.Models, base)
	if !ok {
		t.Fatal("pinned remains payload must parse")
	}
	if err := store.ObserveAllowance(t.Context(), active, allowance); err != nil {
		t.Fatal(err)
	}
	if err := store.CompleteAllowanceRead(t.Context(), active, base); err != nil {
		t.Fatal(err)
	}
	due, err = store.DueAllowanceReads(t.Context(), base, 50, []string{"minimax-plan"})
	if err != nil {
		t.Fatal(err)
	}
	if len(due) != 1 || due[0].Account.ID != unknown {
		t.Fatalf("fresh MiniMax active evidence must not be due again, got %+v", due)
	}
	journey.requireActiveAccount(t, pool, "messages", "minimax-active-conv-0")
}

func TestDueAllowanceReadsExcludesUnhealthyCooledDownAndRevoked(t *testing.T) {
	t.Parallel()
	pool, _ := harness.Database(t)
	journey := seedActiveAllowance(t, pool, "codex-subscription", "model")
	first, second := journey.first, journey.second
	store := journey.store
	base := time.Now().UTC().Truncate(time.Second)

	dueIDs := func(now time.Time) []string {
		t.Helper()
		due, err := store.DueAllowanceReads(t.Context(), now, 50, []string{"codex-subscription"})
		if err != nil {
			t.Fatal(err)
		}
		ids := make([]string, len(due))
		for i, entry := range due {
			ids[i] = entry.Account.ID
		}
		return ids
	}

	if got := dueIDs(base); len(got) != 2 {
		t.Fatalf("baseline due accounts = %v, want both accounts", got)
	}

	// Active unavailable health excludes first; once unavailable_until elapses, first is eligible again.
	retryAt := base.Add(5 * time.Minute)
	if err := store.ObserveHealth(t.Context(), first, code.HealthObservation{Status: "unavailable", ObservedAt: base, RetryAt: &retryAt}); err != nil {
		t.Fatal(err)
	}
	if got := dueIDs(base); len(got) != 1 || got[0] != second {
		t.Fatalf("active unavailable health must exclude first, got %v", got)
	}
	if got := dueIDs(retryAt); len(got) != 2 {
		t.Fatalf("expired unavailable_until must re-include first, got %v", got)
	}

	// Active quota_limited health excludes first.
	quotaRetry := base.Add(10 * time.Minute)
	if err := store.ObserveHealth(t.Context(), first, code.HealthObservation{Status: "quota_limited", ObservedAt: base.Add(time.Second), RetryAt: &quotaRetry}); err != nil {
		t.Fatal(err)
	}
	if got := dueIDs(base.Add(2 * time.Second)); len(got) != 1 || got[0] != second {
		t.Fatalf("active quota_limited health must exclude first, got %v", got)
	}

	// Model-scoped cooldown on second does not exclude second; credential-scoped cooldown does.
	mustExec(t, pool, `INSERT INTO olp.code_account_cooldowns(account_id,model,class,retry_at,observed_at) VALUES($1,'model','capacity',$2,$3)`, second, base.Add(10*time.Minute), base)
	if got := dueIDs(base.Add(2 * time.Second)); len(got) != 1 || got[0] != second {
		t.Fatalf("model-scoped cooldown must not exclude second, got %v", got)
	}
	mustExec(t, pool, `INSERT INTO olp.code_account_cooldowns(account_id,model,class,retry_at,observed_at) VALUES($1,NULL,'rate',$2,$3)`, second, base.Add(10*time.Minute), base)
	if got := dueIDs(base.Add(2 * time.Second)); len(got) != 0 {
		t.Fatalf("credential-scoped cooldown must exclude second, got %v", got)
	}

	// Clear health/cooldowns and verify lapsed grants, expired grants, and revoked credentials are excluded.
	mustExec(t, pool, `DELETE FROM olp.code_account_cooldowns WHERE account_id IN ($1,$2)`, first, second)
	mustExec(t, pool, `UPDATE olp.code_accounts SET health='healthy', unavailable_until=NULL WHERE id IN ($1,$2)`, first, second)
	if got := dueIDs(base); len(got) != 2 {
		t.Fatalf("healthy accounts without cooldowns must both be due, got %v", got)
	}

	mustExec(t, pool, `UPDATE olp.code_accounts SET health='deactivated' WHERE id=$1`, first)
	if got := dueIDs(base); len(got) != 1 || got[0] != second {
		t.Fatalf("deactivated health must exclude first, got %v", got)
	}
	mustExec(t, pool, `UPDATE olp.code_accounts SET health='healthy' WHERE id=$1`, first)

	mustExec(t, pool, `UPDATE olp.provider_grants g SET lapsed_at=now() FROM olp.code_accounts a WHERE a.id=$1 AND g.credential_id=a.credential_id`, first)
	if got := dueIDs(base); len(got) != 1 || got[0] != second {
		t.Fatalf("lapsed grant must exclude first, got %v", got)
	}

	mustExec(t, pool, `UPDATE olp.provider_grants g SET lapsed_at=NULL, expires_at=now()-interval '1 minute' FROM olp.code_accounts a WHERE a.id=$1 AND g.credential_id=a.credential_id`, first)
	if got := dueIDs(base); len(got) != 1 || got[0] != second {
		t.Fatalf("expired grant must exclude first, got %v", got)
	}

	mustExec(t, pool, `UPDATE olp.provider_grants g SET expires_at=NULL FROM olp.code_accounts a WHERE a.id=$1 AND g.credential_id=a.credential_id`, first)
	mustExec(t, pool, `UPDATE olp.provider_credentials c SET revoked_at=now() FROM olp.code_accounts a WHERE a.id=$1 AND c.id=a.credential_id`, first)
	if got := dueIDs(base); len(got) != 1 || got[0] != second {
		t.Fatalf("revoked credential must exclude first, got %v", got)
	}
}

func TestCodeAccountExtraUsageIsKimiOnly(t *testing.T) {
	t.Parallel()
	pool, _ := harness.Database(t)
	user, project := uuid.NewString(), uuid.NewString()
	kimiProvider, codexProvider := uuid.NewString(), uuid.NewString()
	kimiCredential, codexCredential := uuid.NewString(), uuid.NewString()
	kimiAccount, codexAccount := uuid.NewString(), uuid.NewString()
	mustExec(t, pool, `INSERT INTO olp.users(id, email, display_name, role, etag) VALUES($1, 'extra-usage@example.invalid', 'Journey', 'owner', $2)`, user, uuid.NewString())
	mustExec(t, pool, `INSERT INTO olp.projects(id, name, etag, created_by) VALUES($1, 'extra-usage-journey', $2, $3)`, project, uuid.NewString(), user)
	mustExec(t, pool, `INSERT INTO olp.providers(id, project_id, name, kind, state, configuration, etag, slots_etag, created_by) VALUES($1, $2, 'extra-usage-kimi', 'plugin', 'active', '{"kind":"plugin","auth_mode":"grant","profile_id":"kimi-code"}', $3, $4, $5)`, kimiProvider, project, uuid.NewString(), uuid.NewString(), user)
	mustExec(t, pool, `INSERT INTO olp.providers(id, project_id, name, kind, state, configuration, etag, slots_etag, created_by) VALUES($1, $2, 'extra-usage-codex', 'plugin', 'active', '{"kind":"plugin","auth_mode":"grant","profile_id":"codex-subscription"}', $3, $4, $5)`, codexProvider, project, uuid.NewString(), uuid.NewString(), user)
	mustExec(t, pool, `INSERT INTO olp.provider_credentials(id, provider_id, version, principal, plugin_digest, grant_facts) VALUES($1, $2, 1, 'kimi-principal', repeat('0',64), '{}')`, kimiCredential, kimiProvider)
	mustExec(t, pool, `INSERT INTO olp.provider_credentials(id, provider_id, version, principal, plugin_digest, grant_facts) VALUES($1, $2, 1, 'codex-principal', repeat('0',64), '{}')`, codexCredential, codexProvider)
	mustExec(t, pool, `INSERT INTO olp.provider_grants(credential_id) VALUES($1)`, kimiCredential)
	mustExec(t, pool, `INSERT INTO olp.provider_grants(credential_id) VALUES($1)`, codexCredential)
	operator := authz.Principal{User: authz.User{ID: user}, AllProjects: true}
	enabled, disabled := true, false
	save := func(id string, input accounts.Input, existing bool) (map[string]any, error) {
		t.Helper()
		tx, err := pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(t.Context()) }()
		body, err := accounts.Save(t.Context(), tx, operator, id, ids.New(), input, existing)
		if err != nil {
			return nil, err
		}
		if err := tx.Commit(t.Context()); err != nil {
			t.Fatal(err)
		}
		var account map[string]any
		if err := json.Unmarshal(body, &account); err != nil {
			t.Fatal(err)
		}
		return account, nil
	}
	kimiInput := accounts.Input{ProjectID: project, ProviderID: kimiProvider, CredentialID: kimiCredential, Settings: accounts.Settings{Name: "kimi", Enabled: true, Models: []string{"model"}, ExtraUsageEnabled: &enabled}}
	created, err := save(kimiAccount, kimiInput, false)
	if err != nil {
		t.Fatal(err)
	}
	if created["adapter"] != "kimi_code" || created["extra_usage_enabled"] != true {
		t.Fatalf("created kimi account = %v, want extra_usage_enabled true in the management projection", created)
	}
	kimiInput.ExtraUsageEnabled = &disabled
	updated, err := save(kimiAccount, kimiInput, true)
	if err != nil {
		t.Fatal(err)
	}
	if updated["extra_usage_enabled"] != false {
		t.Fatalf("updated kimi account = %v, want extra_usage_enabled false", updated)
	}
	kimiInput.ExtraUsageEnabled = nil
	cleared, err := save(kimiAccount, kimiInput, true)
	if err != nil {
		t.Fatal(err)
	}
	if value, present := cleared["extra_usage_enabled"]; !present || value != nil {
		t.Fatalf("cleared kimi account = %v, want extra_usage_enabled present and null (not recorded)", cleared)
	}
	codexInput := accounts.Input{ProjectID: project, ProviderID: codexProvider, CredentialID: codexCredential, Settings: accounts.Settings{Name: "codex", Enabled: true, Models: []string{"model"}, ExtraUsageEnabled: &enabled}}
	if _, err := save(codexAccount, codexInput, false); err == nil {
		t.Fatal("extra usage on a Codex account saved, want a refusal")
	}
	var storedAccounts int
	if err := pool.QueryRow(t.Context(), `SELECT count(*) FROM olp.code_accounts WHERE id=$1`, codexAccount).Scan(&storedAccounts); err != nil {
		t.Fatal(err)
	}
	if storedAccounts != 0 {
		t.Fatal("refused non-Kimi account was stored")
	}
	kimiInput.ExtraUsageEnabled = &enabled
	if _, err := save(kimiAccount, kimiInput, true); err != nil {
		t.Fatal(err)
	}
	exported, err := codepromotion.Read(t.Context(), pool)
	if err != nil {
		t.Fatal(err)
	}
	index := slices.IndexFunc(exported.Accounts, func(entry codepromotion.Account) bool { return entry.ID == kimiAccount })
	if index < 0 || exported.Accounts[index].ExtraUsageEnabled == nil || !*exported.Accounts[index].ExtraUsageEnabled {
		t.Fatalf("exported accounts = %+v, want the kimi account carrying extra usage on", exported.Accounts)
	}
}

func TestCodeAccountPromotionCycleAnchor(t *testing.T) {
	t.Parallel()
	pool, _ := harness.Database(t)
	user, project, provider, credential, account := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	anchor, changedAnchor, etag := "2026-10-04", "2026-10-12", uuid.NewString()
	mustExec(t, pool, `INSERT INTO olp.users(id, email, display_name, role, etag) VALUES($1, 'cycle-anchor@example.invalid', 'Journey', 'owner', $2)`, user, uuid.NewString())
	mustExec(t, pool, `INSERT INTO olp.projects(id, name, etag, created_by) VALUES($1, 'cycle-anchor-journey', $2, $3)`, project, uuid.NewString(), user)
	mustExec(t, pool, `INSERT INTO olp.providers(id, project_id, name, kind, state, configuration, etag, slots_etag, created_by) VALUES($1, $2, 'cycle-anchor-provider', 'plugin', 'active', '{"kind":"plugin","auth_mode":"grant","profile_id":"qwen-token-plan"}', $3, $4, $5)`, provider, project, uuid.NewString(), uuid.NewString(), user)
	mustExec(t, pool, `INSERT INTO olp.provider_credentials(id, provider_id, version, principal, plugin_digest, grant_facts) VALUES($1, $2, 1, 'cycle-anchor-principal', repeat('0',64), '{}')`, credential, provider)
	mustExec(t, pool, `INSERT INTO olp.provider_grants(credential_id) VALUES($1)`, credential)
	mustExec(t, pool, `INSERT INTO olp.code_accounts(id, project_id, provider_id, credential_id, principal, name, models, cycle_anchor, etag, created_by) VALUES($1, $2, $3, $4, 'cycle-anchor-principal', 'cycle-anchor-account', '["model"]', $5, $6, $7)`, account, project, provider, credential, anchor, etag, user)
	date := func(value string) nullable.Nullable[openapi_types.Date] {
		parsed, err := time.Parse(time.DateOnly, value)
		if err != nil {
			t.Fatal(err)
		}
		return nullable.NewNullableWithValue(openapi_types.Date{Time: parsed})
	}
	for _, tc := range []struct {
		name     string
		declared nullable.Nullable[openapi_types.Date]
		anchor   *string
		action   contract.ConfigurationPlanItemAction
	}{
		{"unchanged", date(anchor), &anchor, contract.ConfigurationPlanItemActionNoop},
		{"cleared", nullable.NewNullNullable[openapi_types.Date](), nil, contract.ConfigurationPlanItemActionReplace},
		{"changed", date(changedAnchor), &changedAnchor, contract.ConfigurationPlanItemActionReplace},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tx, err := pool.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback(t.Context()) }()
			document := &contract.ConfigurationCode{Accounts: nullable.NewNullableWithValue([]contract.ConfigurationCodeAccount{{Id: uuid.MustParse(account), Project: "cycle-anchor-journey", Provider: "cycle-anchor-provider", CredentialRef: "account-credential", Name: "cycle-anchor-account", Enabled: true, Models: []string{"model"}, CycleAnchor: tc.declared}})}
			bindings := &contract.ConfigurationCodeBindings{Credentials: &map[string]openapi_types.UUID{"account-credential": uuid.MustParse(credential)}}
			desired, err := codepromotion.Parse(document, bindings, promotion.Names{}, providerpromotion.Deps{})
			if err != nil {
				t.Fatal(err)
			}
			directory, err := projectspec.ReadDirectory(t.Context(), tx)
			if err != nil {
				t.Fatal(err)
			}
			items, err := codepromotion.SectionPlanner(desired, providerpromotion.Deps{}).Plan(t.Context(), tx, directory)
			if err != nil {
				t.Fatal(err)
			}
			if len(items) != 1 || items[0].Kind != contract.ConfigurationPlanItemKindCodeAccount || items[0].Action != tc.action {
				t.Fatalf("promotion plan = %+v, want one account %s", items, tc.action)
			}
			operator := authz.Principal{User: authz.User{ID: user}, AllProjects: true}
			if _, err := codepromotion.ApplierWithDirectory(desired, providerpromotion.Deps{}, directory)(t.Context(), tx, operator); err != nil {
				t.Fatal(err)
			}
			var storedAnchor *string
			var storedETag string
			if err := tx.QueryRow(t.Context(), `SELECT cycle_anchor::text,etag FROM olp.code_accounts WHERE id=$1`, account).Scan(&storedAnchor, &storedETag); err != nil {
				t.Fatal(err)
			}
			if (storedAnchor == nil) != (tc.anchor == nil) || storedAnchor != nil && tc.anchor != nil && *storedAnchor != *tc.anchor {
				t.Fatalf("stored cycle anchor = %v, want %v", storedAnchor, tc.anchor)
			}
			if tc.action == contract.ConfigurationPlanItemActionNoop && storedETag != etag {
				t.Fatal("unchanged account was replaced")
			}
		})
	}
}
