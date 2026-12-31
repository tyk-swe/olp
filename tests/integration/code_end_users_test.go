//go:build integration

package integration_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/tyk-swe/olp/internal/code"
	"github.com/tyk-swe/olp/internal/code/plans"
	"github.com/tyk-swe/olp/internal/code/sessions"
	"github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/tests/harness"
)

type endUserQueryCounter struct {
	count atomic.Int64
}

func (c *endUserQueryCounter) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if strings.Contains(data.SQL, "project_end_users") {
		c.count.Add(1)
	}
	return ctx
}

func (c *endUserQueryCounter) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func tracedPool(t testing.TB, address string) (*pgxpool.Pool, *endUserQueryCounter) {
	t.Helper()
	counter := &endUserQueryCounter{}
	cfg, err := pgxpool.ParseConfig(address)
	if err != nil {
		t.Fatal(err)
	}
	cfg.ConnConfig.Tracer = counter
	pool, err := pgxpool.NewWithConfig(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	return pool, counter
}

func testDigest(seed string) string {
	sum := sha256.Sum256([]byte(seed))
	return hex.EncodeToString(sum[:])
}

func seedProjectEndUsers(t testing.TB, pool *pgxpool.Pool, projectID string, count int) (targetDigest, blockedDigest string) {
	t.Helper()
	tx, err := pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(t.Context()) }()

	rows := make([][]any, 0, count)
	for i := range count {
		digest := testDigest(fmt.Sprintf("%s:user:%05d", projectID, i))
		var template *string
		limitsJSON := `{}`
		blocked := false
		switch i {
		case 0:
			tier := "pro"
			template = &tier
			limitsJSON = `{"requests_per_minute":77}`
			targetDigest = digest
		case 1:
			tier := "pro"
			template = &tier
			blocked = true
			blockedDigest = digest
		default:
			tier := "pro"
			template = &tier
		}
		rows = append(rows, []any{projectID, digest, template, limitsJSON, blocked, uuid.NewString()})
	}
	_, err = tx.CopyFrom(
		t.Context(),
		pgx.Identifier{"olp", "project_end_users"},
		[]string{"project_id", "end_user_digest", "limit_template", "limits", "blocked", "etag"},
		pgx.CopyFromRows(rows),
	)
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	return targetDigest, blockedDigest
}

func TestCodeEndUsersScopedLookupAndQueryCount(t *testing.T) {
	t.Parallel()
	pool, address := harness.Database(t)
	traced, counter := tracedPool(t, address)

	journey := seedCooldownJourney(t, pool)
	store := sessions.New(traced)

	// Configure a limit template on the project.
	mustExec(t, pool, `UPDATE olp.projects SET limit_templates = '{"pro":{"requests_per_minute":120,"monthly_cost_limit":"250.00"}}'::jsonb WHERE id = $1`, journey.route.ProjectID)

	// 1. Inactive project (0 rows in project_end_users): Admit returns nil ProjectEndUsers.
	counter.count.Store(0)
	inactivePermit, err := store.Admit(t.Context(), journey.admission("model", "inactive-conv"))
	if err != nil {
		t.Fatalf("inactive Admit: %v", err)
	}
	if got := counter.count.Load(); got != 1 {
		t.Fatalf("inactive Admit project_end_users queries = %d, want 1", got)
	}
	if inactivePermit.Authority.ProjectEndUsers != nil || inactivePermit.Authority.HasEndUserPolicy() {
		t.Fatalf("inactive Admit ProjectEndUsers = %+v, want nil", inactivePermit.Authority.ProjectEndUsers)
	}

	// Seed 500 end users in this project.
	targetDigest, blockedDigest := seedProjectEndUsers(t, pool, journey.route.ProjectID, 500)
	unregisteredDigest := testDigest("unregistered-user")

	// 2. Non-enforcing operations must run ZERO queries against olp.project_end_users.
	counter.count.Store(0)
	if _, err := store.Models(t.Context(), journey.route, journey.key); err != nil {
		t.Fatalf("Models: %v", err)
	}
	if got := counter.count.Load(); got != 0 {
		t.Fatalf("Models queried olp.project_end_users %d times, want 0", got)
	}

	counter.count.Store(0)
	if _, err := store.ThreadStatus(t.Context(), journey.route, journey.key, code.Identity{Conversation: "inactive-conv"}, time.Now()); err != nil {
		t.Fatalf("ThreadStatus: %v", err)
	}
	if got := counter.count.Load(); got != 0 {
		t.Fatalf("ThreadStatus queried olp.project_end_users %d times, want 0", got)
	}

	// ResolvePaidModel with an alias (PublicModel != Model) must run ZERO queries against olp.project_end_users.
	aliasRoute := journey.route
	aliasRoute.ModelRewriting = true
	aliasRoute.Aliases = map[string]string{"alias-model": "model"}
	mustExec(t, pool, `UPDATE olp.code_route_revisions SET document = $2 WHERE id = $1`, aliasRoute.RevisionID, encoded(t, aliasRoute))
	counter.count.Store(0)
	aliasOp := code.Operation{Name: "responses", Model: "model", RequestedModel: "alias-model", Identity: code.Identity{Conversation: "paid-alias-conv"}}
	if _, err := store.ResolvePaidModel(t.Context(), sessions.Admission{
		Route: aliasRoute, APIKeyID: journey.key, Operation: aliasOp, EndUserDigest: targetDigest,
	}, authority.Authority{}); err != nil {
		t.Fatalf("ResolvePaidModel: %v", err)
	}
	if got := counter.count.Load(); got != 0 {
		t.Fatalf("ResolvePaidModel queried olp.project_end_users %d times, want 0", got)
	}

	// 3. Admit with registered digest: exactly 1 query, returns scoped 1-entry registry with tier+custom limits.
	counter.count.Store(0)
	admitIn := journey.admission("model", "target-conv")
	admitIn.EndUserDigest = targetDigest
	permit, err := store.Admit(t.Context(), admitIn)
	if err != nil {
		t.Fatalf("Admit registered: %v", err)
	}
	if got := counter.count.Load(); got != 1 {
		t.Fatalf("Admit registered project_end_users queries = %d, want 1", got)
	}
	if permit.Authority.ProjectEndUsers == nil || !permit.Authority.ProjectEndUsers.Active() || permit.Authority.ProjectEndUsers.Len() != 1 {
		t.Fatalf("scoped ProjectEndUsers = %+v, want active len=1", permit.Authority.ProjectEndUsers)
	}
	resolved, ok := permit.Authority.ProjectEndUsers.Lookup(targetDigest)
	if !ok || resolved.RequestsPerMinute == nil || *resolved.RequestsPerMinute != 77 || resolved.MonthlyCostLimit == nil || *resolved.MonthlyCostLimit != "250.00" {
		t.Fatalf("target limits = (%+v, %v), want rpm=77 monthly=250.00", resolved, ok)
	}

	// 4. Admit with blocked digest: exactly 1 query, blocks digest.
	counter.count.Store(0)
	blockedIn := journey.admission("model", "blocked-conv")
	blockedIn.EndUserDigest = blockedDigest
	blockedPermit, err := store.Admit(t.Context(), blockedIn)
	if err != nil {
		t.Fatalf("Admit blocked: %v", err)
	}
	if got := counter.count.Load(); got != 1 {
		t.Fatalf("Admit blocked project_end_users queries = %d, want 1", got)
	}
	if !blockedPermit.Authority.ProjectEndUsers.Blocks(blockedDigest) {
		t.Fatal("expected blockedDigest to be blocked")
	}

	// 5. Admit with empty digest under active registry: exactly 1 query, preserves HasEndUserPolicy() and EndUserRequired.
	counter.count.Store(0)
	emptyPermit, err := store.Admit(t.Context(), journey.admission("model", "empty-digest-conv"))
	if err != nil {
		t.Fatalf("Admit empty digest: %v", err)
	}
	if got := counter.count.Load(); got != 1 {
		t.Fatalf("Admit empty digest project_end_users queries = %d, want 1", got)
	}
	if !emptyPermit.Authority.HasEndUserPolicy() || emptyPermit.Authority.ProjectEndUsers.Len() != 0 {
		t.Fatalf("empty digest authority: HasEndUserPolicy=%v len=%d", emptyPermit.Authority.HasEndUserPolicy(), emptyPermit.Authority.ProjectEndUsers.Len())
	}
	emptyLimits := emptyPermit.Authority.LimitsFor(journey.route.Slug)
	if emptyLimits.EndUser() != authority.EndUserRequired {
		t.Fatalf("empty digest status = %v, want EndUserRequired", emptyLimits.EndUser())
	}

	// 6. Admit with unregistered digest: exactly 1 query, Active()==true, Len()==0, AllowsEndUser==true.
	counter.count.Store(0)
	unregIn := journey.admission("model", "unreg-conv")
	unregIn.EndUserDigest = unregisteredDigest
	unregPermit, err := store.Admit(t.Context(), unregIn)
	if err != nil {
		t.Fatalf("Admit unregistered: %v", err)
	}
	if got := counter.count.Load(); got != 1 {
		t.Fatalf("Admit unregistered project_end_users queries = %d, want 1", got)
	}
	if !unregPermit.Authority.HasEndUserPolicy() || unregPermit.Authority.ProjectEndUsers.Len() != 0 || !unregPermit.Authority.AllowsEndUser(unregisteredDigest) {
		t.Fatalf("unregistered digest authority mismatch")
	}

	// 7. Pinned model alias re-check inside resolveAdmitOperation: still only 1 query and preserves ProjectEndUsers.
	// First pin "alias-model" to "other", then request "alias-model" which resolves initially to "model" and re-checks "other".
	firstAlias := sessions.Admission{
		Route: aliasRoute, APIKeyID: journey.key, EndUserDigest: targetDigest,
		Operation: code.Operation{Name: "responses", Model: "alias-model", Identity: code.Identity{Conversation: "pinned-alias-conv"}},
		Providers: []string{journey.provider},
	}
	if _, err := store.Admit(t.Context(), firstAlias); err != nil {
		t.Fatalf("first alias Admit: %v", err)
	}
	// Change the route's alias target to "other" while the conversation stays pinned to "model",
	// so the next Admit hits selected.Model ("model") != referenced.Operation.Model ("other").
	updatedAliasRoute := aliasRoute
	updatedAliasRoute.Aliases = map[string]string{"alias-model": "other"}
	mustExec(t, pool, `UPDATE olp.code_route_revisions SET document = $2 WHERE id = $1`, updatedAliasRoute.RevisionID, encoded(t, updatedAliasRoute))
	secondAlias := firstAlias
	secondAlias.Route = updatedAliasRoute
	counter.count.Store(0)
	recheckPermit, err := store.Admit(t.Context(), secondAlias)
	if err != nil {
		t.Fatalf("pinned alias re-check Admit: %v", err)
	}
	if got := counter.count.Load(); got != 1 {
		t.Fatalf("pinned alias re-check queried olp.project_end_users %d times, want 1", got)
	}
	if recheckPermit.Authority.ProjectEndUsers == nil || recheckPermit.Authority.ProjectEndUsers.Len() != 1 {
		t.Fatalf("pinned alias re-check lost ProjectEndUsers: %+v", recheckPermit.Authority.ProjectEndUsers)
	}

	// 8. AuthorizeResearch uses single-digest lookup (1 query) and preserves blocked/active/limits.
	zaiProvider := uuid.NewString()
	zaiCred := uuid.NewString()
	zaiAccount := uuid.NewString()
	mustExec(t, pool, `INSERT INTO olp.providers(id, project_id, name, kind, state, configuration, etag, slots_etag, created_by)
		SELECT $1, project_id, 'zai-research', 'plugin', 'active', $2, $3, $4, created_by FROM olp.providers WHERE id = $5`,
		zaiProvider, fmt.Sprintf(`{"kind":"plugin","auth_mode":"grant","profile_id":%q}`, plans.ZAIProfile), uuid.NewString(), uuid.NewString(), journey.provider)
	mustExec(t, pool, `INSERT INTO olp.provider_credentials(id, provider_id, version, principal, plugin_digest, grant_facts, profile_id)
		VALUES($1, $2, 1, 'zai-principal', repeat('0',64), '{}', $3)`, zaiCred, zaiProvider, plans.ZAIProfile)
	mustExec(t, pool, `INSERT INTO olp.provider_grants(credential_id) VALUES($1)`, zaiCred)
	mustExec(t, pool, `INSERT INTO olp.code_accounts(id, project_id, provider_id, credential_id, principal, name, models, etag, created_by)
		SELECT $1, project_id, $2, $3, 'zai-principal', 'zai-acct', '["model"]', $4, created_by FROM olp.code_accounts WHERE id = $5`,
		zaiAccount, zaiProvider, zaiCred, uuid.NewString(), journey.first)
	mustExec(t, pool, `INSERT INTO olp.code_pool_accounts(pool_id, account_id, weight) VALUES($1, $2, 1)`, journey.route.PoolID, zaiAccount)

	researchRoute := journey.route
	researchRoute.Tools = &code.ResearchTools{AccountID: zaiAccount, Services: []string{"search"}}
	mustExec(t, pool, `UPDATE olp.code_route_revisions SET document = $2 WHERE id = $1`, researchRoute.RevisionID, encoded(t, researchRoute))

	counter.count.Store(0)
	resAuth, _, err := store.AuthorizeResearch(t.Context(), researchRoute, journey.key, "search", targetDigest)
	if err != nil {
		t.Fatalf("AuthorizeResearch target: %v", err)
	}
	if got := counter.count.Load(); got != 1 {
		t.Fatalf("AuthorizeResearch project_end_users queries = %d, want 1", got)
	}
	if resAuth.ProjectEndUsers == nil || resAuth.ProjectEndUsers.Len() != 1 || !resAuth.ProjectEndUsers.Active() {
		t.Fatalf("AuthorizeResearch scoped ProjectEndUsers = %+v, want active len=1", resAuth.ProjectEndUsers)
	}
	counter.count.Store(0)
	resBlocked, _, err := store.AuthorizeResearch(t.Context(), researchRoute, journey.key, "search", blockedDigest)
	if err != nil {
		t.Fatalf("AuthorizeResearch blocked: %v", err)
	}
	if got := counter.count.Load(); got != 1 {
		t.Fatalf("AuthorizeResearch blocked project_end_users queries = %d, want 1", got)
	}
	if !resBlocked.ProjectEndUsers.Blocks(blockedDigest) {
		t.Fatal("AuthorizeResearch failed to load blocked flag for blockedDigest")
	}
	counter.count.Store(0)
	resEmpty, _, err := store.AuthorizeResearch(t.Context(), researchRoute, journey.key, "search", "")
	if err != nil {
		t.Fatalf("AuthorizeResearch empty: %v", err)
	}
	if got := counter.count.Load(); got != 1 {
		t.Fatalf("AuthorizeResearch empty project_end_users queries = %d, want 1", got)
	}
	if !resEmpty.HasEndUserPolicy() || resEmpty.AllowsEndUser("") {
		t.Fatal("AuthorizeResearch with empty digest must preserve HasEndUserPolicy and reject empty digest")
	}
}

func mustExecTB(tb testing.TB, pool *pgxpool.Pool, query string, args ...any) {
	tb.Helper()
	if _, err := pool.Exec(tb.Context(), query, args...); err != nil {
		tb.Fatalf("%s: %v", query, err)
	}
}

func encodedTB(tb testing.TB, value any) []byte {
	tb.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		tb.Fatal(err)
	}
	return raw
}

func BenchmarkCodeAdmitEndUsersScale(b *testing.B) {
	pool, _ := harness.Database(b)
	for _, count := range []int{10, 500, 5000} {
		b.Run(fmt.Sprintf("EndUsers/%d", count), func(b *testing.B) {
			journey := seedCooldownJourneyForBench(b, pool)
			mustExecTB(b, pool, `UPDATE olp.projects SET limit_templates = '{"pro":{"requests_per_minute":120,"monthly_cost_limit":"250.00"}}'::jsonb WHERE id = $1`, journey.route.ProjectID)
			targetDigest, _ := seedProjectEndUsers(b, pool, journey.route.ProjectID, count)
			in := journey.admission("model", fmt.Sprintf("bench-%d", count))
			in.EndUserDigest = targetDigest

			// Warm up the binding once so each iteration measures steady-state admission.
			if _, err := journey.store.Admit(b.Context(), in); err != nil {
				b.Fatalf("warmup Admit: %v", err)
			}

			b.ResetTimer()
			for b.Loop() {
				if _, err := journey.store.Admit(b.Context(), in); err != nil {
					b.Fatalf("Admit: %v", err)
				}
			}
		})
	}
}

func seedCooldownJourneyForBench(b *testing.B, pool *pgxpool.Pool) cooldownJourney {
	b.Helper()
	user, project, provider := uuid.NewString(), uuid.NewString(), uuid.NewString()
	firstCredential := uuid.NewString()
	first := uuid.NewString()
	key, poolID, routeID, revisionID := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	route := code.Route{ID: routeID, ProjectID: project, Slug: "bench-" + routeID, PoolID: poolID, Models: []string{"model"}, Enabled: true, RevisionID: revisionID, Revision: 1, ETag: uuid.NewString()}
	connections := `{"` + provider + `":{"kind":"plugin","auth_mode":"grant","profile_id":"codex-subscription","profile_revision":"` + strings.Repeat("0", 64) + `"}}`
	mustExecTB(b, pool, `INSERT INTO olp.users(id, email, display_name, role, etag) VALUES($1, $2, 'Bench', 'owner', $3)`, user, user+"@example.invalid", uuid.NewString())
	mustExecTB(b, pool, `INSERT INTO olp.projects(id, name, etag, created_by) VALUES($1, $2, $3, $4)`, project, "bench-"+project, uuid.NewString(), user)
	mustExecTB(b, pool, `INSERT INTO olp.providers(id, project_id, name, kind, state, configuration, etag, slots_etag, created_by) VALUES($1, $2, $3, 'plugin', 'active', '{}', $4, $5, $6)`, provider, project, "bench-"+provider, uuid.NewString(), uuid.NewString(), user)
	mustExecTB(b, pool, `INSERT INTO olp.provider_credentials(id, provider_id, version, principal, plugin_digest, grant_facts, profile_id) VALUES($1, $2, 1, 'first-principal', repeat('0',64), '{}', 'codex-subscription')`, firstCredential, provider)
	mustExecTB(b, pool, `INSERT INTO olp.provider_grants(credential_id) VALUES($1)`, firstCredential)
	mustExecTB(b, pool, `INSERT INTO olp.code_accounts(id, project_id, provider_id, credential_id, principal, name, models, etag, created_by) VALUES($1, $2, $3, $4, 'first-principal', 'first', '["model"]', $5, $6)`, first, project, provider, firstCredential, uuid.NewString(), user)
	mustExecTB(b, pool, `INSERT INTO olp.api_keys(id, lookup_id, digest, name, created_by, policy, etag, project_id) VALUES($1, $2, '\x00', 'bench', $3, '{"scopes":["inference"]}', $4, $5)`, key, "bench-"+key, user, uuid.NewString(), project)
	mustExecTB(b, pool, `INSERT INTO olp.code_pools(id, project_id, name, kind, etag, created_by) VALUES($1, $2, 'bench', 'shared', $3, $4)`, poolID, project, uuid.NewString(), user)
	mustExecTB(b, pool, `INSERT INTO olp.code_pool_accounts(pool_id, account_id, weight) VALUES($1, $2, 1)`, poolID, first)
	mustExecTB(b, pool, `INSERT INTO olp.code_pool_keys(pool_id, api_key_id) VALUES($1, $2)`, poolID, key)
	mustExecTB(b, pool, `INSERT INTO olp.code_routes(id, project_id, slug, draft, etag, created_by) VALUES($1, $2, $3, '{}', $4, $5)`, route.ID, project, route.Slug, route.ETag, user)
	mustExecTB(b, pool, `INSERT INTO olp.code_route_revisions(id, route_id, revision, document, connections, created_by) VALUES($1, $2, 1, $3, $4, $5)`, route.RevisionID, route.ID, encodedTB(b, route), connections, user)
	mustExecTB(b, pool, `UPDATE olp.code_routes SET latest_revision_id=$2 WHERE id=$1`, route.ID, route.RevisionID)
	return cooldownJourney{store: sessions.New(pool), route: route, key: key, provider: provider, first: first}
}
