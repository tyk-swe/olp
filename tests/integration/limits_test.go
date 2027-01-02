//go:build integration

package integration_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/tyk-swe/olp/internal/limits"
	"github.com/tyk-swe/olp/internal/limits/admission"
	"github.com/tyk-swe/olp/internal/limits/debits"
	"github.com/tyk-swe/olp/internal/limits/ledger"
	"github.com/tyk-swe/olp/internal/limits/scripts"
	"github.com/tyk-swe/olp/internal/platform/database"
	"github.com/tyk-swe/olp/internal/usage"
	"github.com/tyk-swe/olp/internal/usage/ingest"
	"github.com/tyk-swe/olp/tests/harness"
)

func newRunner(t *testing.T) scripts.Runner {
	t.Helper()
	return runnerOver(t, harness.Valkey(t))
}

func runnerOver(t *testing.T, client scripts.Commander) scripts.Runner {
	t.Helper()
	runner, err := scripts.NewRunner(client, "olp:"+uuid.NewString()+":")
	if err != nil {
		t.Fatal(err)
	}
	return runner
}

func rated(rate admission.RateLimits) admission.Request {
	return admission.Request{Lookup: limits.RouteLookup(uuid.NewString()), LeaseTTL: time.Minute, Rate: rate}
}

func awayFromMinuteRollover() {
	if left := time.Until(time.Now().Truncate(time.Minute).Add(time.Minute)); left < 2*time.Second {
		time.Sleep(left)
	}
}

func refusal(err error) limits.ExceededError {
	if exceeded, ok := errors.AsType[*limits.ExceededError](err); ok {
		return *exceeded
	}
	return limits.ExceededError{}
}

func splitRated(inputLimit, outputLimit, input, output int64) admission.RateLimits {
	return admission.RateLimits{
		InputTokensPerMinute: new(inputLimit), OutputTokensPerMinute: new(outputLimit),
		Tokens: input + output, InputTokens: input, OutputTokens: output,
	}
}

func TestSplitTokenRefundReturnsBothDimensions(t *testing.T) {
	t.Parallel()
	awayFromMinuteRollover()
	limiter := admission.NewDurable(newRunner(t), nil)
	request := rated(splitRated(100, 50, 60, 40))
	lease, err := limiter.Reserve(t.Context(), request)
	if err != nil {
		t.Fatal(err)
	}
	if err := lease.Refund(t.Context()); err != nil {
		t.Fatal(err)
	}
	full := request
	full.Rate = splitRated(100, 50, 100, 50)
	if _, err := limiter.Reserve(t.Context(), full); err != nil {
		t.Fatalf("the refund kept part of a dimension: %v", err)
	}
}

func TestTokenWindowChargesWhatARequestActuallyUsed(t *testing.T) {
	t.Parallel()
	awayFromMinuteRollover()
	limiter := admission.NewDurable(newRunner(t), nil)
	request := rated(admission.RateLimits{TokensPerMinute: new(int64(100)), Tokens: 40})
	asking := func(tokens int64) admission.Request {
		sized := request
		sized.Rate.Tokens = tokens
		return sized
	}
	lease, err := limiter.Reserve(t.Context(), request)
	if err != nil {
		t.Fatal(err)
	}
	if err := lease.Reconcile(t.Context(), 70); err != nil {
		t.Fatal(err)
	}
	if _, err := limiter.Reserve(t.Context(), asking(31)); refusal(err).Dimension != limits.DimensionTokens {
		t.Fatalf("got %v for 31 tokens after 70 of 100 were used, want a token refusal", err)
	}
	if _, err := limiter.Reserve(t.Context(), asking(30)); err != nil {
		t.Errorf("got %v for the 30 tokens that were left", err)
	}
}

func TestSupplyReportsEachLookupsTightestHeadroom(t *testing.T) {
	t.Parallel()
	awayFromMinuteRollover()
	limiter := admission.NewDurable(newRunner(t), nil)
	busy := rated(admission.RateLimits{RequestsPerMinute: new(int64(4)), TokensPerMinute: new(int64(100)), Tokens: 10})
	for range 3 {
		if _, err := limiter.Reserve(t.Context(), busy); err != nil {
			t.Fatal(err)
		}
	}
	probe := func(lookup string) admission.QuotaProbe {
		return admission.QuotaProbe{Lookup: lookup, RequestsPerMinute: busy.Rate.RequestsPerMinute, TokensPerMinute: busy.Rate.TokensPerMinute}
	}
	headroom, _ := limiter.Supply(t.Context(), []admission.QuotaProbe{probe(busy.Lookup), probe(limits.RouteLookup(uuid.NewString()))}, nil)
	want := []admission.Headroom{{Fraction: 0.25, Known: true}, {Fraction: 1, Known: true}}
	if !slices.Equal(headroom, want) {
		t.Errorf("got %+v, want %+v for 3 of 4 requests used and for an idle lookup", headroom, want)
	}
}

func TestAdmitRefusesAZeroBoundDebitAtAnExhaustedBudget(t *testing.T) {
	t.Parallel()
	pool, _ := harness.Database(t)
	fixture := newUsageFixture(t, pool)
	store := debits.NewStore(pool)
	syncer := debits.NewSyncer(store, newRunner(t))
	owner := limits.Owner{ID: fixture.keyID, Kind: limits.OwnerKey, Basis: limits.BasisCost}
	boundaries := []limits.Boundary{{Owner: owner, Budget: limits.Budget(owner, new("1.00"), nil, nil, "")}}
	spend := func(cost string) {
		tx, err := pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if _, err := ledger.AddDelta(t.Context(), tx, limits.OwnerKey, fixture.keyID, ledger.Delta{ObservedAt: time.Now().UTC(), Cost: cost, Charge: cost}); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	admit := func(bound string) (debits.Intent, error) {
		intent := debits.Intent{
			ID: uuid.NewString(), APIKeyID: fixture.keyID, ProjectID: fixture.projectID, Kind: debits.KindAPI, ClaimID: uuid.NewString(),
			Affinity: debits.Affinity{ReleaseID: fixture.generationID, RevisionID: uuid.NewString()},
			Currency: "USD", CostBound: bound, ChargeBound: bound, PreparedUntil: time.Now().Add(time.Minute),
		}
		if _, err := store.Prepare(t.Context(), intent, []limits.Owner{owner}); err != nil {
			t.Fatal(err)
		}
		return intent, syncer.Admit(t.Context(), intent.ID, intent.ClaimID, boundaries)
	}
	spend("0.80")
	fitting, err := admit("0.20")
	if err != nil {
		t.Fatalf("got %v for a bound that fills the 1.00 budget exactly", err)
	}
	if err := store.ReleaseUndispatched(t.Context(), fitting.ID, fitting.ClaimID); err != nil {
		t.Fatal(err)
	}
	spend("0.20")
	if _, err := admit("0"); refusal(err).Dimension != limits.DimensionDailyCost {
		t.Fatalf("got %v for a zero bound with the whole budget spent, want a daily cost refusal", err)
	}
}

func TestBudgetExposureSurvivesLosingValkey(t *testing.T) {
	t.Parallel()
	pool, _ := harness.Database(t)
	fixture := newUsageFixture(t, pool)
	store := debits.NewStore(pool)
	owner := limits.Owner{ID: fixture.keyID, Kind: limits.OwnerKey, Basis: limits.BasisCost}
	boundaries := []limits.Boundary{{Owner: owner, Budget: limits.Budget(owner, new("1.00"), nil, nil, "")}}
	admit := func(syncer *debits.Syncer, bound string) (debits.Intent, error) {
		intent := debits.Intent{
			ID: uuid.NewString(), APIKeyID: fixture.keyID, ProjectID: fixture.projectID, Kind: debits.KindAPI, ClaimID: uuid.NewString(),
			Affinity: debits.Affinity{ReleaseID: fixture.generationID, RevisionID: uuid.NewString()},
			Currency: "USD", CostBound: bound, ChargeBound: bound, PreparedUntil: time.Now().Add(time.Minute),
		}
		if _, err := store.Prepare(t.Context(), intent, []limits.Owner{owner}); err != nil {
			t.Fatal(err)
		}
		return intent, syncer.Admit(t.Context(), intent.ID, intent.ClaimID, boundaries)
	}
	release := func(intent debits.Intent) {
		if err := store.ReleaseUndispatched(t.Context(), intent.ID, intent.ClaimID); err != nil {
			t.Fatal(err)
		}
	}
	syncer := debits.NewSyncer(store, newRunner(t))
	held, err := admit(syncer, "0.60")
	if err != nil {
		t.Fatal(err)
	}
	over, err := admit(syncer, "0.60")
	if refusal(err).Dimension != limits.DimensionDailyCost {
		t.Fatalf("got %v for 0.60 on top of 0.60 held under a 1.00 budget, want a daily cost refusal", err)
	}
	release(over)
	if _, err := admit(syncer, "0.40"); err != nil {
		t.Fatalf("got %v for the 0.40 that was left", err)
	}

	recovered := debits.NewSyncer(store, newRunner(t))
	lost, err := admit(recovered, "0.10")
	if refusal(err).Dimension != limits.DimensionDailyCost {
		t.Fatalf("got %v on an empty Valkey, want the 1.00 held in PostgreSQL to refuse 0.10 more", err)
	}
	release(lost)
	release(held)
	if _, err := admit(recovered, "0.60"); err != nil {
		t.Errorf("got %v for the 0.60 that a release gave back", err)
	}
}

func TestLedgerLeaderLiftsStatementTimeout(t *testing.T) {
	t.Parallel()
	const poolTimeout = 100 * time.Millisecond
	owner, address := harness.Database(t)
	config, err := database.Configuration(address, 2, 10*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	config.ConnConfig.RuntimeParams["statement_timeout"] = strconv.FormatInt(poolTimeout.Milliseconds(), 10)
	pool, err := database.Open(t.Context(), config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	leader, err := ledger.TryAcquireLeader(t.Context(), pool, uuid.NewString())
	if err != nil {
		t.Fatal(err)
	}
	if leader == nil {
		t.Fatal("got no leader on a fresh database, want the reconciliation leader")
	}
	defer leader.Close(t.Context())
	blocker, err := owner.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = blocker.Rollback(context.WithoutCancel(t.Context())) }()
	if _, err := blocker.Exec(t.Context(), `LOCK TABLE olp.api_keys IN ACCESS EXCLUSIVE MODE`); err != nil {
		t.Fatal(err)
	}
	installer := admission.NewDurable(newRunner(t), nil)
	reconciled := make(chan error, 1)
	go func() {
		_, err := leader.Reconcile(context.WithoutCancel(t.Context()), installer, time.Now())
		reconciled <- err
	}()
	select {
	case err := <-reconciled:
		t.Fatalf("got %v from a pass that waits behind a table lock, want it still waiting after the pool's %s statement timeout", err, poolTimeout)
	case <-time.After(3 * poolTimeout):
	}
	if err := blocker.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := <-reconciled; err != nil {
		t.Fatalf("got %v from a pass that outlasted the pool's %s statement timeout, want the leader pass to run under its own budget", err, poolTimeout)
	}
}

func TestSupplyBudgetChanges(t *testing.T) {
	t.Parallel()
	pool, _ := harness.Database(t)
	ctx := t.Context()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	a, b := uuid.NewString(), uuid.NewString()
	replace := func(budgets ...ledger.SupplyBudget) {
		t.Helper()
		if err := ledger.ReplaceSupplyBudgets(ctx, tx, budgets); err != nil {
			t.Fatal(err)
		}
	}
	replace(ledger.SupplyBudget{OwnerID: a, Kind: "route", Daily: new("1.5")}, ledger.SupplyBudget{OwnerID: b, Kind: "slot", Daily: new("1")})
	replace(ledger.SupplyBudget{OwnerID: a, Kind: "route", Monthly: new("7.25")})
	var matches bool
	if err := tx.QueryRow(ctx, `SELECT count(*)=1 AND bool_and(owner_id=$1 AND daily_cost_limit IS NULL AND monthly_cost_limit=7.25) FROM olp.supply_budgets`, a).Scan(&matches); err != nil || !matches {
		t.Fatalf("updated caps: %v %v", matches, err)
	}
	replace()
	if err := tx.QueryRow(ctx, "SELECT NOT EXISTS (SELECT FROM olp.supply_budgets)").Scan(&matches); err != nil || !matches {
		t.Fatalf("retired caps: %v %v", matches, err)
	}
}

func TestSpendResetIgnoresLateUsageAndPreservesReservations(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool, _ := harness.Database(t)
	f := newUsageFixture(t, pool)
	mustExec(t, pool, `UPDATE olp.api_keys SET policy='{"total_cost_limit":"10","model_limits":{"test":{"total_cost_limit":"10","budget_duration":"1h"}}}' WHERE id=$1`, f.keyID)
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := ledger.EnsureKeyModelBudget(ctx, tx, f.keyID, "test"); err != nil {
		t.Fatal(err)
	}
	resetAt := time.Now().UTC().Truncate(time.Second).Add(-time.Millisecond)
	reset, err := ledger.ResetKeySpend(ctx, tx, f.keyID, "", resetAt)
	if err != nil {
		t.Fatal(err)
	}
	for kind, owner := range map[limits.OwnerKind]string{limits.OwnerKey: f.keyID, limits.OwnerAggregate: limits.KeyModelBudgetID(f.keyID, "test")} {
		for _, at := range []time.Time{resetAt.Add(-time.Microsecond), resetAt} {
			_, err := ledger.AddDelta(ctx, tx, kind, owner, ledger.Delta{ObservedAt: at, Cost: "2", Charge: "3", Unpriced: 1, Uncharged: 1})
			if err != nil {
				t.Fatal(err)
			}
		}
		var valid bool
		err := tx.QueryRow(ctx, `SELECT count(*)=4 AND bool_and(accrued=2 AND charged=3) AND sum(unpriced_attempts)=1 AND sum(uncharged_attempts)=1
			FROM olp.execution_owner_spend WHERE owner_id=$1`, owner).Scan(&valid)
		if err != nil || !valid {
			t.Errorf("%s balances must include only the usage at the reset boundary: %v", kind, err)
		}
	}

	runner := newRunner(t)
	caps := scripts.CostCaps{Owner: limits.Owner{Kind: limits.OwnerKey, ID: f.keyID, Basis: limits.BasisCost}, Total: "10"}
	for _, s := range reset {
		if s.OwnerID == f.keyID && s.Basis == limits.BasisCost {
			s.ForceReset = false
			s.TotalAccrued = "3"
			if _, err := runner.InstallSnapshot(ctx, s, &scripts.Durable{Open: "0"}); err != nil {
				t.Fatal(err)
			}
		}
	}
	reserve := func(amount string) error {
		return runner.ReserveCost(ctx, caps, amount, uuid.NewString(), time.Minute)
	}
	if err := reserve("6"); err != nil {
		t.Fatal(err)
	}
	if err := admission.NewDurable(runner, nil).InstallResetSnapshots(ctx, reset); err != nil {
		t.Fatal(err)
	}
	if err := reserve("5"); refusal(err).Dimension != limits.DimensionTotalCost {
		t.Fatalf("reset lost the pending reservation: %v", err)
	}
	if err := reserve("4"); err != nil {
		t.Fatalf("reset retained the old accrued spend: %v", err)
	}
}

func TestTotalBudgetDurationChangeRequiresReconciliation(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool, _ := harness.Database(t)
	f := newUsageFixture(t, pool)
	now := time.Now().UTC()
	f.observedAt = now.Add(-90 * time.Minute)
	mustExec(t, pool, `UPDATE olp.api_keys SET created_at=$2, policy='{"total_cost_limit":"0.000000000001"}' WHERE id=$1`, f.keyID, now.Add(-150*time.Minute))
	mustExec(t, pool, `UPDATE olp.pricing_revisions SET effective_at=$1`, f.observedAt.Add(-time.Hour))
	event, err := usage.NewAccountingEvent(f.event(f.attempt(1)))
	if err != nil {
		t.Fatal(err)
	}
	result, err := ingest.PersistEvent(ctx, pool, event)
	if err != nil {
		t.Fatal(err)
	}

	runner := newRunner(t)
	owner := limits.Owner{Kind: limits.OwnerKey, ID: f.keyID, Basis: limits.BasisCost}
	caps := func(duration *string) scripts.CostCaps {
		return scripts.BudgetCaps(*limits.BudgetWithTotal(owner, nil, nil, nil, new("0.000000000001"), duration, ""))
	}
	lifetime, hourly := caps(nil), caps(new("1h"))
	install := func(snapshots []limits.Snapshot) {
		t.Helper()
		for _, s := range snapshots {
			if s.OwnerID == f.keyID && s.Basis == limits.BasisCost {
				if _, err := runner.InstallSnapshot(ctx, s, &scripts.Durable{Open: "0"}); err != nil {
					t.Fatal(err)
				}
			}
		}
	}
	reconcile := func() []limits.Snapshot {
		t.Helper()
		snapshots, err := ledger.Snapshots(ctx, pool, now)
		if err != nil {
			t.Fatal(err)
		}
		install(snapshots)
		return snapshots
	}
	install(result.CostSnapshots)
	if err := runner.CheckCost(ctx, lifetime); !errors.Is(err, limits.ErrUninitializedCost) {
		t.Fatalf("an incremental event initialized an unreconciled total: %v", err)
	}
	old := reconcile()
	if err := runner.CheckCost(ctx, lifetime); refusal(err).Dimension != limits.DimensionTotalCost {
		t.Fatalf("lifetime should include the old event: %v", err)
	}
	mustExec(t, pool, `UPDATE olp.api_keys SET policy=policy || '{"budget_duration":"1h"}' WHERE id=$1`, f.keyID)
	if err := runner.CheckCost(ctx, hourly); !errors.Is(err, limits.ErrUninitializedCost) {
		t.Fatalf("hourly policy used a lifetime window: %v", err)
	}
	reconcile()
	install(old)
	install(result.CostSnapshots)
	if err := runner.CheckCost(ctx, hourly); err != nil {
		t.Fatalf("hourly window should exclude the old event even after replay: %v", err)
	}
	mustExec(t, pool, `UPDATE olp.api_keys SET policy=policy - 'budget_duration' WHERE id=$1`, f.keyID)
	if err := runner.CheckCost(ctx, lifetime); !errors.Is(err, limits.ErrUninitializedCost) {
		t.Fatalf("lifetime policy used an hourly window: %v", err)
	}
	reconcile()
	if err := runner.CheckCost(ctx, lifetime); refusal(err).Dimension != limits.DimensionTotalCost {
		t.Fatalf("reverting to lifetime should recover historical spend: %v", err)
	}
}

func TestLifetimeTotalCostRetrySemantics(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	runner := newRunner(t)
	now := time.Now().UTC()
	dayStart := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
	dayEnd := dayStart.Add(24 * time.Hour)
	weekEnd := dayStart.Add(7 * 24 * time.Hour)
	monthEnd := dayStart.AddDate(0, 1, 0)

	install := func(ownerID string, totalStart, totalEnd time.Time, totalAccrued string) {
		t.Helper()
		snap := limits.Snapshot{
			Basis:   limits.BasisCost,
			OwnerID: ownerID,
			Windows: limits.Windows{
				DailyID: 1, DailyStart: dayStart, DailyEnd: dayEnd,
				WeeklyID: 1, WeeklyStart: dayStart, WeeklyEnd: weekEnd,
				MonthlyID: 1, MonthlyStart: dayStart, MonthlyEnd: monthEnd,
				HasTotal: true, TotalID: max(1, totalStart.Unix()), TotalStart: totalStart, TotalEnd: totalEnd,
			},
			DailyAccrued: "1", WeeklyAccrued: "1", MonthlyAccrued: "1", TotalAccrued: totalAccrued,
		}
		if _, err := runner.InstallSnapshot(ctx, snap, &scripts.Durable{Open: "0"}); err != nil {
			t.Fatal(err)
		}
	}

	t.Run("permanent lifetime accrued exhaustion returns NoRetry and RetryAfter 0", func(t *testing.T) {
		t.Parallel()
		ownerID := uuid.NewString()
		install(ownerID, now.Add(-time.Hour), limits.LifetimeWindowEnd, "10")
		caps := scripts.CostCaps{Owner: limits.Owner{Kind: limits.OwnerKey, ID: ownerID, Basis: limits.BasisCost}, Daily: "1", Total: "10"}
		err := runner.ReserveCost(ctx, caps, "1", uuid.NewString(), time.Minute)
		ex := refusal(err)
		if ex.Dimension != limits.DimensionTotalCost || !ex.NoRetry || ex.RetryAfter != 0 || ex.Estimate {
			t.Fatalf("permanent accrued lifetime refusal = %+v, want DimensionTotalCost NoRetry=true RetryAfter=0 Estimate=false", ex)
		}
	})

	t.Run("permanent lifetime estimate exhaustion returns NoRetry and RetryAfter 0 even alongside daily cap", func(t *testing.T) {
		t.Parallel()
		ownerID := uuid.NewString()
		install(ownerID, now.Add(-time.Hour), limits.LifetimeWindowEnd, "8")
		caps := scripts.CostCaps{Owner: limits.Owner{Kind: limits.OwnerKey, ID: ownerID, Basis: limits.BasisCost}, Total: "10"}
		for _, daily := range []string{"1", "2"} {
			caps.Daily = daily
			ex := refusal(runner.ReserveCost(ctx, caps, "3", uuid.NewString(), time.Minute))
			if ex.Dimension != limits.DimensionTotalCost || !ex.NoRetry || ex.RetryAfter != 0 || !ex.Estimate {
				t.Errorf("daily cap %s: permanent estimate lifetime refusal = %+v, want DimensionTotalCost NoRetry=true RetryAfter=0 Estimate=true", daily, ex)
			}
		}
	})

	t.Run("pending-lease contention on lifetime budget returns 1s RetryAfter without NoRetry", func(t *testing.T) {
		t.Parallel()
		ownerID := uuid.NewString()
		install(ownerID, now.Add(-time.Hour), limits.LifetimeWindowEnd, "4")
		caps := scripts.CostCaps{Owner: limits.Owner{Kind: limits.OwnerKey, ID: ownerID, Basis: limits.BasisCost}, Total: "10"}
		if err := runner.ReserveCost(ctx, caps, "6", uuid.NewString(), time.Minute); err != nil {
			t.Fatalf("initial reserve failed: %v", err)
		}
		err := runner.ReserveCost(ctx, caps, "5", uuid.NewString(), time.Minute)
		ex := refusal(err)
		if ex.Dimension != limits.DimensionTotalCost || ex.NoRetry || ex.RetryAfter != time.Second || !ex.Estimate {
			t.Fatalf("pending-lease lifetime refusal = %+v, want DimensionTotalCost NoRetry=false RetryAfter=1s Estimate=true", ex)
		}
		checkEx := refusal(runner.CheckCost(ctx, caps))
		if checkEx.Dimension != limits.DimensionTotalCost || checkEx.NoRetry || checkEx.RetryAfter != time.Second {
			t.Fatalf("read-only pending-lease lifetime refusal = %+v, want DimensionTotalCost NoRetry=false RetryAfter=1s", checkEx)
		}
	})

	t.Run("custom-duration resetting total_cost returns exact window TTL without NoRetry", func(t *testing.T) {
		t.Parallel()
		ownerID := uuid.NewString()
		totalStart := now.Add(-15 * time.Minute)
		totalEnd := totalStart.Add(time.Hour)
		install(ownerID, totalStart, totalEnd, "10")
		caps := scripts.CostCaps{Owner: limits.Owner{Kind: limits.OwnerKey, ID: ownerID, Basis: limits.BasisCost}, Total: "10", Duration: time.Hour}
		err := runner.ReserveCost(ctx, caps, "1", uuid.NewString(), time.Minute)
		ex := refusal(err)
		if ex.Dimension != limits.DimensionTotalCost || ex.NoRetry || ex.RetryAfter <= 30*time.Minute || ex.RetryAfter > time.Hour {
			t.Fatalf("resetting total_cost refusal = %+v, want DimensionTotalCost NoRetry=false RetryAfter in (30m, 1h]", ex)
		}
	})
}

func TestCustomBudgetRolloverAndNamedTier(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool, _ := harness.Database(t)
	f := newUsageFixture(t, pool)
	now := time.Now().UTC()
	anchor := now.Add(-30 * time.Minute)
	group, digest := uuid.NewString(), fmt.Sprintf("%064x", 123)
	projectOwner := limits.AggregateBudgetID("project", f.projectID)
	endUserOwner := limits.EndUserProjectID(f.projectID, digest)
	const policy = `{"total_cost_limit":"10","budget_duration":"1h","rollover_unused_cap":"3"}`
	mustExec(t, pool, `UPDATE olp.projects SET budget_policy=$2,limit_templates=jsonb_build_object('gold',$2::jsonb) WHERE id=$1`, f.projectID, policy)
	mustExec(t, pool, `INSERT INTO olp.aggregate_budget_accounts(id,project_id,created_at,initialized) VALUES($1,$2,$3,true)`, projectOwner, f.projectID, anchor)
	mustExec(t, pool, `INSERT INTO olp.budget_groups(id,name,project_id,limit_template,etag,created_by,created_at) VALUES($1,'test',$2,'gold',gen_random_uuid(),$3,$4)`, group, f.projectID, f.ownerID, anchor)
	mustExec(t, pool, `UPDATE olp.api_keys SET policy=$2,created_at=$3,budget_group_id=$4 WHERE id=$1`, f.keyID, policy, anchor, group)
	mustExec(t, pool, `INSERT INTO olp.project_end_users(project_id,end_user_digest,limit_template,etag) VALUES($1,$2,'gold',gen_random_uuid())`, f.projectID, digest)
	mustExec(t, pool, `INSERT INTO olp.end_user_accounts(id,project_id,end_user_digest,created_at) VALUES($1,$2,$3,$4)`, endUserOwner, f.projectID, digest, anchor)
	owners := []string{f.keyID, group, projectOwner, endUserOwner}
	check := func(when time.Time, credit float64) []limits.Snapshot {
		t.Helper()
		snapshots, err := ledger.Snapshots(ctx, pool, when)
		if err != nil {
			t.Fatal(err)
		}
		for _, id := range owners {
			i := slices.IndexFunc(snapshots, func(s limits.Snapshot) bool { return s.OwnerID == id && s.Basis == limits.BasisCost })
			if i < 0 || !snapshots[i].Windows.HasTotal {
				t.Fatalf("missing total window for %s", id)
			}
			got, err := strconv.ParseFloat(snapshots[i].TotalRolloverCredit, 64)
			if err != nil || got != credit {
				t.Fatalf("owner %s at %v got credit %q, want %v (%v)", id, when, snapshots[i].TotalRolloverCredit, credit, err)
			}
		}
		return snapshots
	}
	// Reconciliation in the initial window must never grant credit from itself.
	check(now, 0)
	check(now, 0)
	for _, table := range []string{"api_keys", "budget_groups", "aggregate_budget_accounts", "end_user_accounts"} {
		mustExec(t, pool, "UPDATE olp."+table+" SET created_at=$1", anchor.Add(-time.Hour))
	}
	snapshots := check(now, 3)
	check(now, 3)
	for _, q := range []struct{ sql, id string }{
		{"SELECT olp.budget_allowances(g.id,g.effective_limits," + ledger.GroupBudgetSQL("g") + ") FROM olp.budget_groups_with_limits g WHERE g.id=$1", group},
		{"SELECT olp.budget_allowances($2,p.budget_policy," + ledger.ProjectBudgetSQL("p") + ") FROM olp.projects p WHERE p.id=$1", f.projectID},
	} {
		var report struct {
			Total struct {
				EffectiveLimit string `json:"effective_limit"`
				Adjustment     string `json:"rollover_adjustment"`
			} `json:"total"`
		}
		args := []any{q.id}
		if q.id == f.projectID {
			args = append(args, projectOwner)
		}
		if err := pool.QueryRow(ctx, q.sql, args...).Scan(&report); err != nil {
			t.Fatal(err)
		}
		capValue, err := strconv.ParseFloat(report.Total.EffectiveLimit, 64)
		credit, creditErr := strconv.ParseFloat(report.Total.Adjustment, 64)
		if err != nil || creditErr != nil || capValue != 13 || credit != 3 {
			t.Fatalf("report for %s: %+v", q.id, report)
		}
	}
	runner := newRunner(t)
	for _, s := range snapshots {
		if s.OwnerID != f.keyID || s.Basis != limits.BasisCost {
			continue
		}
		if _, err := runner.InstallSnapshot(ctx, s, &scripts.Durable{Open: "0"}); err != nil {
			t.Fatal(err)
		}
		owner := limits.Owner{Kind: limits.OwnerKey, ID: f.keyID, Basis: limits.BasisCost}
		caps := scripts.BudgetCaps(*limits.BudgetWithTotal(owner, nil, nil, nil, new("10"), new("1h"), ""))
		if err := runner.ReserveCost(ctx, caps, "12", uuid.NewString(), time.Minute); err != nil {
			t.Fatalf("rollover credit missing in admission: %v", err)
		}
		if err := runner.ReserveCost(ctx, caps, "2", uuid.NewString(), time.Minute); err == nil {
			t.Fatal("reserved more than the rollover cap")
		}
	}
}

func TestBudgetRolloverDebtIsAppliedOnce(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool, _ := harness.Database(t)
	f := newUsageFixture(t, pool)
	now := time.Now().UTC()
	f.observedAt = now.Add(-time.Hour)
	mustExec(t, pool, `UPDATE olp.api_keys SET created_at=$2,policy='{"total_cost_limit":"0.000000000001","budget_duration":"1h","rollover_overspend":true}' WHERE id=$1`, f.keyID, now.Add(-90*time.Minute))
	mustExec(t, pool, `UPDATE olp.pricing_revisions SET effective_at=$1`, f.observedAt.Add(-time.Hour))
	event, err := usage.NewAccountingEvent(f.event(f.attempt(1)))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ingest.PersistEvent(ctx, pool, event); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if _, err := ledger.Snapshots(ctx, pool, now); err != nil {
			t.Fatal(err)
		}
		var balanced bool
		err := pool.QueryRow(ctx, `SELECT cw.accrued > 0 AND cw.accrued=rw.rollover_debt
		 AND rw.rollover_credit=0 AND cw.accrued+0.000000000001=(SELECT SUM(estimated_cost) FROM olp.attempt_usage_facts WHERE api_key_id=$1)
		 FROM olp.api_key_cost_windows cw JOIN olp.budget_window_rollovers rw
		 ON rw.owner_id=cw.api_key_id AND rw.window_kind=cw.window_kind AND rw.window_id=cw.window_id
		 WHERE cw.window_kind='total' AND cw.api_key_id=$1`, f.keyID).Scan(&balanced)
		if err != nil || !balanced {
			t.Fatalf("rollover debt and previous window spend differ: %v", err)
		}
	}
}

func TestDurableRefreshPreservesCalendarCredit(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool, _ := harness.Database(t)
	f := newUsageFixture(t, pool)
	mustExec(t, pool, `UPDATE olp.api_keys SET created_at=now()-interval '2 days',
		policy='{"daily_cost_limit":"10","rollover_unused_cap":"5"}' WHERE id=$1`, f.keyID)
	snapshots, err := ledger.Snapshots(ctx, pool, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	runner := newRunner(t)
	for _, s := range snapshots {
		if s.OwnerID == f.keyID && s.Basis == limits.BasisCost {
			if _, err := runner.InstallSnapshot(ctx, s, nil); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := debits.NewSyncer(debits.NewStore(pool), runner).SyncOwner(ctx, f.keyID); err != nil {
		t.Fatal(err)
	}
	caps := scripts.CostCaps{Owner: limits.Owner{ID: f.keyID, Kind: limits.OwnerKey, Basis: limits.BasisCost}, Daily: "10"}
	if err := runner.ReserveCost(ctx, caps, "12", uuid.NewString(), time.Minute); err != nil {
		t.Fatalf("refresh discarded unused credit: %v", err)
	}
	if err := runner.ReserveCost(ctx, caps, "4", uuid.NewString(), time.Minute); err == nil {
		t.Fatal("exceeded daily limit plus rollover credit")
	}
}
