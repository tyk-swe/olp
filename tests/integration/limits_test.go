//go:build integration

package integration_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/limits"
	"github.com/tyk-swe/olp/internal/limits/admission"
	"github.com/tyk-swe/olp/internal/limits/debits"
	"github.com/tyk-swe/olp/internal/limits/ledger"
	"github.com/tyk-swe/olp/internal/limits/scripts"
	"github.com/tyk-swe/olp/internal/platform/database"
	"github.com/tyk-swe/olp/internal/projects"
	"github.com/tyk-swe/olp/internal/projects/budgets"
	"github.com/tyk-swe/olp/internal/promotion/project"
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

func contend(t *testing.T, limiter *admission.Limiter, request admission.Request, contenders int) []*admission.Lease {
	t.Helper()
	type outcome struct {
		lease *admission.Lease
		err   error
	}
	outcomes := make(chan outcome, contenders)
	var group sync.WaitGroup
	for range contenders {
		group.Go(func() {
			lease, err := limiter.Reserve(t.Context(), request)
			outcomes <- outcome{lease, err}
		})
	}
	group.Wait()
	close(outcomes)
	admitted := make([]*admission.Lease, 0, contenders)
	for o := range outcomes {
		switch {
		case o.err == nil:
			admitted = append(admitted, o.lease)
		case refusal(o.err).Dimension != limits.DimensionConcurrency:
			t.Errorf("got %v, want a concurrency refusal", o.err)
		}
	}
	return admitted
}

func TestConcurrencyLimitAdmitsExactlyItsCapacityUnderContention(t *testing.T) {
	t.Parallel()
	const capacity, contenders = 5, 40
	limiter := admission.NewDurable(newRunner(t), nil)
	request := rated(admission.RateLimits{MaxConcurrency: new(int64(capacity))})
	first := contend(t, limiter, request, contenders)
	if len(first) != capacity {
		t.Fatalf("%d of %d contenders were admitted, want %d", len(first), contenders, capacity)
	}
	for _, lease := range first {
		for range 2 {
			if err := lease.Settle(t.Context(), nil); err != nil {
				t.Fatal(err)
			}
		}
	}
	if again := contend(t, limiter, request, contenders); len(again) != capacity {
		t.Errorf("%d contenders were admitted after every slot was released twice, want %d", len(again), capacity)
	}
}

func TestAbandonedConcurrencySlotComesBackWhenItsLeaseLapses(t *testing.T) {
	t.Parallel()
	limiter := admission.NewDurable(newRunner(t), nil)
	request := rated(admission.RateLimits{MaxConcurrency: new(int64(2))})
	abandoned := request
	abandoned.LeaseTTL = 50 * time.Millisecond
	for _, held := range []admission.Request{abandoned, request} {
		if _, err := limiter.Reserve(t.Context(), held); err != nil {
			t.Fatal(err)
		}
	}
	harness.Eventually(t, "the abandoned slot to come back", 5*time.Second, func() (bool, string) {
		_, err := limiter.Reserve(t.Context(), request)
		return err == nil, fmt.Sprint(err)
	})
	if _, err := limiter.Reserve(t.Context(), request); refusal(err).Dimension != limits.DimensionConcurrency {
		t.Errorf("got %v with both slots held again, want a concurrency refusal", err)
	}
}

func TestRequestWindowRefusesTheOverflowAndGivesBackRefunds(t *testing.T) {
	t.Parallel()
	awayFromMinuteRollover()
	limiter := admission.NewDurable(newRunner(t), nil)
	request := rated(admission.RateLimits{RequestsPerMinute: new(int64(3)), Report: true})
	reserve := func() *admission.Lease {
		lease, err := limiter.Reserve(t.Context(), request)
		if err != nil {
			t.Fatal(err)
		}
		return lease
	}
	first := reserve()
	for _, remaining := range []int64{1, 0} {
		if state := reserve().RateState(); state.RequestLimit != 3 || state.RequestRemaining != remaining {
			t.Fatalf("got %+v, want %d of 3 requests remaining", state, remaining)
		}
	}
	_, err := limiter.Reserve(t.Context(), request)
	if refused := refusal(err); refused.Dimension != limits.DimensionRequests || refused.RetryAfter <= 0 || refused.RetryAfter > time.Minute {
		t.Fatalf("got %v, want a request refusal that ends within the minute", err)
	}
	if err := first.Refund(t.Context()); err != nil {
		t.Fatal(err)
	}
	reserve()
	if _, err := limiter.Reserve(t.Context(), request); refusal(err).Dimension != limits.DimensionRequests {
		t.Errorf("got %v after the refunded request was used again, want a request refusal", err)
	}
}

func splitRated(inputLimit, outputLimit, input, output int64) admission.RateLimits {
	return admission.RateLimits{
		InputTokensPerMinute: new(inputLimit), OutputTokensPerMinute: new(outputLimit),
		Tokens: input + output, InputTokens: input, OutputTokens: output,
	}
}

func TestSplitTokenLimitsRefuseEachDimensionWithoutPartialReservation(t *testing.T) {
	t.Parallel()
	awayFromMinuteRollover()
	runner := newRunner(t)
	limiter := admission.NewDurable(runner, nil)
	request := rated(splitRated(100, 50, 60, 40))
	asking := func(input, output int64) admission.Request {
		sized := request
		sized.Rate = splitRated(100, 50, input, output)
		return sized
	}
	if _, err := limiter.Reserve(t.Context(), request); err != nil {
		t.Fatal(err)
	}
	if _, err := limiter.Reserve(t.Context(), asking(30, 20)); refusal(err).Dimension != limits.DimensionOutputTokens {
		t.Fatalf("got %v for output past its limit, want an output token refusal", err)
	}
	if _, err := limiter.Reserve(t.Context(), asking(40, 10)); err != nil {
		t.Fatalf("the refused reservation left input behind: %v", err)
	}
	if _, err := limiter.Reserve(t.Context(), asking(1, 0)); refusal(err).Dimension != limits.DimensionInputTokens {
		t.Fatalf("got %v for input past its limit, want an input token refusal", err)
	}
	usage, err := runner.Usage(t.Context(), request.Lookup)
	if err != nil {
		t.Fatal(err)
	}
	if usage.InputTokensThisMinute != 100 || usage.OutputTokensThisMinute != 50 || usage.TokensThisMinute != 0 {
		t.Fatalf("usage = %+v, want 100 input and 50 output counted apart", usage)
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

func TestSplitTokenSettlementCreditsUnusedOutputOnce(t *testing.T) {
	t.Parallel()
	awayFromMinuteRollover()
	limiter := admission.NewDurable(newRunner(t), nil)
	request := rated(splitRated(1000, 100, 10, 80))
	asking := func(input, output int64) admission.Request {
		sized := request
		sized.Rate = splitRated(1000, 100, input, output)
		return sized
	}
	lease, err := limiter.Reserve(t.Context(), request)
	if err != nil {
		t.Fatal(err)
	}
	settled := &admission.TokenUsage{Input: 10, Output: 5, Total: 15, Credit: true}
	if err := lease.SettleUsage(t.Context(), settled); err != nil {
		t.Fatal(err)
	}
	if err := lease.SettleUsage(t.Context(), settled); err != nil {
		t.Fatal(err)
	}
	if _, err := limiter.Reserve(t.Context(), asking(0, 96)); refusal(err).Dimension != limits.DimensionOutputTokens {
		t.Fatalf("got %v for output settled twice over, want an output token refusal", err)
	}
	if _, err := limiter.Reserve(t.Context(), asking(0, 95)); err != nil {
		t.Fatalf("the credited output did not come back: %v", err)
	}
	if err := lease.Refund(t.Context()); err == nil {
		t.Fatal("a reconciled lease refunded without error")
	}
}

func TestSplitTokenLimitsCannotBeOverbookedAcrossReplicas(t *testing.T) {
	t.Parallel()
	awayFromMinuteRollover()
	prefix := "olp:" + uuid.NewString() + ":"
	limiters := make([]*admission.Limiter, 2)
	for i := range limiters {
		runner, err := scripts.NewRunner(harness.Valkey(t), prefix)
		if err != nil {
			t.Fatal(err)
		}
		limiters[i] = admission.NewDurable(runner, nil)
	}
	request := rated(splitRated(100, 100, 30, 30))
	type outcome struct {
		lease *admission.Lease
		err   error
	}
	outcomes := make(chan outcome, 12)
	var group sync.WaitGroup
	for i := range 12 {
		group.Go(func() {
			lease, err := limiters[i%len(limiters)].Reserve(t.Context(), request)
			outcomes <- outcome{lease, err}
		})
	}
	group.Wait()
	close(outcomes)
	admitted := 0
	for o := range outcomes {
		switch {
		case o.err == nil:
			admitted++
		case refusal(o.err).Dimension == limits.DimensionInputTokens || refusal(o.err).Dimension == limits.DimensionOutputTokens:
		default:
			t.Errorf("got %v, want a split token refusal", o.err)
		}
	}
	if admitted != 3 {
		t.Fatalf("admitted %d concurrent reservations, want exactly 3 of 30 tokens in a 100-token window", admitted)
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

func TestOrganizationBudgetCountsProjectSpendOnlyAfterCommittedAssignment(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool, _ := harness.Database(t)
	f := newUsageFixture(t, pool)
	f.observedAt = time.Now().UTC()
	mustExec(t, pool, "UPDATE olp.prices SET per_request=9 WHERE provider_id=$1", f.providerID)
	event, err := usage.NewAccountingEvent(f.event(f.attempt(1)))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ingest.PersistEvent(ctx, pool, event); err != nil {
		t.Fatal(err)
	}

	const orgName = "budgeted organization"
	var org string
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		id, _, err := projects.CreateOrganization(ctx, tx, orgName, f.ownerID)
		if err != nil {
			return err
		}
		org = id
		if _, err := budgets.SetOrganizationBudget(ctx, tx, id, &authority.BudgetPolicy{DailyCostLimit: new("5")}); err != nil {
			return err
		}
		_, err = ledger.ReconcileAggregateBudget(ctx, tx, "organization", id, time.Now())
		return err
	}); err != nil {
		t.Fatal(err)
	}

	owner := limits.Owner{Kind: limits.OwnerAggregate, Basis: limits.BasisCost, ID: limits.AggregateBudgetID("organization", org)}
	runner := newRunner(t)
	syncer := debits.NewSyncer(debits.NewStore(pool), runner)
	limiter := admission.NewDurable(runner, syncer)
	budget := limits.Budget(owner, new("5"), nil, nil, "")
	reserve := func() error {
		if err := syncer.CheckOwnerAccounting(ctx, owner.ID); err != nil {
			return err
		}
		lease, err := limiter.Reserve(ctx, admission.Request{Lookup: limits.AggregateBudgetLookup(owner.ID), LeaseTTL: time.Minute, Cost: budget.Holding("1", uuid.NewString())})
		if err != nil {
			return err
		}
		return lease.Refund(ctx)
	}
	if err := reserve(); err != nil {
		t.Fatal(err)
	}
	principal := authz.Principal{Kind: "user", User: authz.User{ID: f.ownerID, Role: "owner", Active: true, AccessScope: "global"}, AllProjects: true}
	place := project.Applier([]project.Project{{Name: f.projectID, Organization: new(orgName)}})
	apply := func(ctx context.Context, tx pgx.Tx, p authz.Principal) error {
		changes, err := place(ctx, tx, p)
		if err != nil {
			return err
		}
		return changes.Publish(ctx, tx, p.UserID())
	}
	rollback := errors.New("roll back after assignment")
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		if err := apply(ctx, tx, principal); err != nil {
			return err
		}
		return rollback
	}); !errors.Is(err, rollback) {
		t.Fatal(err)
	}
	if err := reserve(); err != nil {
		t.Fatalf("organization refused a reservation after assignment rolled back: %v", err)
	}
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error { return apply(ctx, tx, principal) }); err != nil {
		t.Fatal(err)
	}
	if err := reserve(); refusal(err).Dimension != limits.DimensionDailyCost {
		t.Fatalf("after committing the assignment, got %v, want refusal for the project's existing spend", err)
	}
}

func TestCostBudgetCountsHeldEstimatesAndSettledActuals(t *testing.T) {
	t.Parallel()
	pool, _ := harness.Database(t)
	fixture := newUsageFixture(t, pool)
	owner := limits.Owner{ID: fixture.keyID, Kind: limits.OwnerKey, Basis: limits.BasisCost}
	tx, err := pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(ledger.OpenFreshOwner(t.Context(), tx, owner.Kind, owner.ID), tx.Commit(t.Context())); err != nil {
		t.Fatal(err)
	}
	runner := newRunner(t)
	limiter := admission.NewDurable(runner, debits.NewSyncer(debits.NewStore(pool), runner))
	budget := limits.Budget(owner, new("1.00"), nil, nil, "")
	holding := func(amount string) (*admission.Lease, error) {
		return limiter.Reserve(t.Context(), admission.Request{
			Lookup: limits.RouteLookup(uuid.NewString()), LeaseTTL: time.Minute, Cost: budget.Holding(amount, uuid.NewString()),
		})
	}
	first, err := holding("0.60")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := holding("0.60"); refusal(err).Dimension != limits.DimensionDailyCost || !refusal(err).Estimate {
		t.Fatalf("got %v for 0.60 on top of a held 0.60 under a 1.00 budget, want a daily cost refusal of the estimate", err)
	}
	first.SetActualCost("0.10", "0.10")
	if err := first.Settle(t.Context(), nil); err != nil {
		t.Fatal(err)
	}
	second, err := holding("0.60")
	if err != nil {
		t.Fatalf("got %v for 0.60 after the first request settled at 0.10", err)
	}
	if _, err := holding("0.40"); refusal(err).Dimension != limits.DimensionDailyCost {
		t.Fatalf("got %v for 0.40 on top of 0.10 spent and 0.60 held, want a daily cost refusal", err)
	}
	if err := second.Refund(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := holding("0.40"); err != nil {
		t.Errorf("got %v for 0.40 after the held 0.60 was refunded", err)
	}
}

type stubLedgerInstaller struct{}

func (stubLedgerInstaller) InstallSnapshot(context.Context, limits.Snapshot) (limits.Installed, error) {
	return limits.Installed{}, nil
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
	reconciled := make(chan error, 1)
	go func() {
		_, err := leader.Reconcile(context.WithoutCancel(t.Context()), stubLedgerInstaller{}, time.Now())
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

func TestBlockingStreamReadDoesNotStallOtherCommands(t *testing.T) {
	t.Parallel()
	client := harness.Valkey(t)
	stream := "service:usage:" + uuid.NewString()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if _, err := client.Do(ctx, "DEL", stream); err != nil {
			t.Error(err)
		}
	})
	if _, err := client.Do(t.Context(), "XGROUP", "CREATE", stream, "readers", "0", "MKSTREAM"); err != nil {
		t.Fatal(err)
	}
	read := make(chan error, 1)
	go func() {
		reply, err := client.DoBlocking(t.Context(), "XREADGROUP", "GROUP", "readers", "reader", "BLOCK", "3000", "STREAMS", stream, ">")
		if err == nil && reply == nil {
			err = errors.New("blocking read returned no entries")
		}
		read <- err
	}()
	time.Sleep(100 * time.Millisecond)
	started := time.Now()
	if _, err := client.Do(t.Context(), "PING"); err != nil {
		t.Fatal(err)
	}
	if elapsed := time.Since(started); elapsed > time.Second {
		t.Fatalf("PING waited %s behind a blocking stream read", elapsed)
	}
	if _, err := client.Do(t.Context(), "XADD", stream, "*", "event", "wake"); err != nil {
		t.Fatal(err)
	}
	if err := <-read; err != nil {
		t.Fatal(err)
	}
}
