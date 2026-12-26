package debits

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/tyk-swe/olp/internal/domain/ids"
	"github.com/tyk-swe/olp/internal/limits"
	"github.com/tyk-swe/olp/internal/limits/scripts"
)

const (
	testID  = "0192cf87-d4ab-7f2e-a8b1-c2d3e4f50607"
	otherID = "0192cf87-d4ab-7f2e-a8b1-c2d3e4f50608"
)

func intent(kind Kind) Intent {
	return Intent{
		ID: testID, APIKeyID: testID, ProjectID: testID, ClaimID: testID, Kind: kind, Currency: "USD",
		CostBound: "1", ChargeBound: "1", PreparedUntil: time.Now().Add(time.Minute),
		Affinity: Affinity{ReleaseID: testID, RevisionID: testID},
	}
}

func unreachablePool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	pool, err := pgxpool.New(t.Context(), "postgres://olp:olp@127.0.0.1:1/olp?sslmode=disable")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	return pool
}

func TestResolutionEvidenceIdentity(t *testing.T) {
	a, b := make([]byte, 32), make([]byte, 32)
	b[0] = 1
	one, err := resolutionDigest([][]byte{a, b})
	if err != nil {
		t.Fatal(err)
	}
	two, err := resolutionDigest([][]byte{b, a})
	if err != nil || !bytes.Equal(one, two) {
		t.Fatal("resolution identity depends on ordering")
	}
	if _, err = resolutionDigest([][]byte{a, a}); err == nil {
		t.Fatal("duplicate resolution accepted")
	}
	if _, err = resolutionDigest([][]byte{[]byte("runtime body")}); err == nil {
		t.Fatal("content accepted as result digest")
	}
}

func TestIntentCurrencySyntax(t *testing.T) {
	for _, tc := range []struct {
		currency string
		valid    bool
	}{{"ABC", true}, {"", false}, {"AB", false}, {"ABCD", false}, {"abc", false}, {"AB1", false}} {
		i := intent(KindTool)
		i.Currency = tc.currency
		if err := i.validate(); (err == nil) != tc.valid {
			t.Errorf("currency %q, valid %t, error %v", tc.currency, tc.valid, err)
		}
	}
}

func TestIntentAcceptsPublishedToolAliases(t *testing.T) {
	alias := ids.ToolAlias(testID, "lookup")
	for _, tc := range []struct {
		alias string
		valid bool
	}{{alias, true}, {"", true}, {strings.ToUpper(alias), false}, {alias[:len(alias)-1], false}, {"invalid_" + alias, false}} {
		i := intent(KindTool)
		i.Affinity.ToolAlias = tc.alias
		if err := i.validate(); (err == nil) != tc.valid {
			t.Errorf("alias %q, valid %t, error %v", tc.alias, tc.valid, err)
		}
	}
}

func TestIntentKindsAndProjectScope(t *testing.T) {
	global := intent(KindAPI)
	global.ProjectID = ""
	if err := global.validate(); err != nil {
		t.Fatalf("global API namespace refused: %v", err)
	}
	global.Kind = KindTool
	if global.validate() == nil {
		t.Fatal("projectless tool accepted")
	}
	unknown := intent(Kind("batch"))
	if unknown.validate() == nil {
		t.Fatal("unknown debit kind accepted")
	}
}

func TestIntentIdentityAndOwners(t *testing.T) {
	i := intent(KindAPI)
	i.CostBound, i.ChargeBound = "0.125", "0.25"
	if err := i.validate(); err != nil {
		t.Fatal(err)
	}
	owners, err := normalizedOwners([]limits.Owner{{ID: testID, Kind: limits.OwnerKey}})
	if err != nil || len(owners) != 2 || owners[0].Basis != limits.BasisCharge || owners[1].Basis != limits.BasisCost {
		t.Fatalf("both accounting bases must survive policy changes: %+v %v", owners, err)
	}
	digest := func(i Intent) [32]byte {
		sum, err := intentDigest(i, owners)
		if err != nil {
			t.Fatal(err)
		}
		return sum
	}
	original := digest(i)
	i.ClaimID = otherID
	if digest(i) != original {
		t.Fatal("private fence changed logical identity")
	}
	i.CostBound = "0.126"
	if digest(i) == original {
		t.Fatal("bound change reused logical identity")
	}
	for _, bad := range []string{"-1", "1e3", "1.0000000000001", strings.Repeat("9", 17)} {
		i.CostBound = bad
		if i.validate() == nil {
			t.Fatalf("accepted invalid finite amount %s", bad)
		}
	}
	i.CostBound = "1"
	i.Affinity.InputDigest = "raw arguments"
	if i.validate() == nil {
		t.Fatal("accepted runtime body in digest metadata")
	}
	for name, refused := range map[string][]limits.Owner{
		"duplicate budget boundary": {{ID: testID, Kind: limits.OwnerKey}, {ID: testID, Kind: limits.OwnerKey}},
		"conflicting account kind":  {{ID: testID, Kind: limits.OwnerKey}, {ID: testID, Kind: limits.OwnerSupply, Basis: limits.BasisCharge}},
		"unknown account kind":      {{ID: testID, Kind: limits.OwnerKind("tenant")}},
	} {
		if _, err := normalizedOwners(refused); err == nil {
			t.Fatalf("accepted %s", name)
		}
	}
}

func TestVersionCacheEvictsOneOwnerWhenFull(t *testing.T) {
	cache := versionCache{seen: map[string]int64{}}
	owner := func(i int) string { return fmt.Sprintf("owner-%d", i) }
	for i := range versionCacheSize {
		cache.record(owner(i), 1)
	}
	cache.record("owner-new", 1)
	current := 0
	for i := range versionCacheSize {
		if cache.current(owner(i), 1) {
			current++
		}
	}
	if current != versionCacheSize-1 || !cache.current("owner-new", 1) {
		t.Fatalf("got %d of the original owners current after recording a new owner at capacity, want %d and the new owner", current, versionCacheSize-1)
	}
	existing := ""
	for i := range versionCacheSize {
		if cache.current(owner(i), 1) {
			existing = owner(i)
			break
		}
	}
	if existing == "" {
		t.Fatal("no original owner stayed current at capacity")
	}
	cache.record(existing, 2)
	current = 0
	for i := range versionCacheSize {
		if cache.current(owner(i), 1) || cache.current(owner(i), 2) {
			current++
		}
	}
	if current != versionCacheSize-1 || !cache.current(existing, 2) || !cache.current("owner-new", 1) {
		t.Fatalf("got %d original owners current after re-recording %s at capacity, want %d with its new version", current, existing, versionCacheSize-1)
	}
}

func TestSettlementRequiresEveryOwnerBasis(t *testing.T) {
	owners := []limits.Owner{
		{ID: testID, Kind: limits.OwnerKey, Basis: limits.BasisCost}, {ID: testID, Kind: limits.OwnerKey, Basis: limits.BasisCharge},
		{ID: otherID, Kind: limits.OwnerSupply, Basis: limits.BasisCost}, {ID: otherID, Kind: limits.OwnerSupply, Basis: limits.BasisCharge},
	}
	accounting := []limits.Snapshot{{OwnerID: testID, Basis: limits.BasisCost}, {OwnerID: testID, Basis: limits.BasisCharge}, {OwnerID: otherID}}
	if !ownersAccounted(owners, accounting) {
		t.Fatal("complete accounting refused")
	}
	if ownersAccounted(owners, accounting[:2]) {
		t.Fatal("unaccounted supply exposure released")
	}
	accounting[1].Basis = limits.BasisCost
	if ownersAccounted(owners, accounting) {
		t.Fatal("consumer charge exposure released with cost-only accounting")
	}
}

func TestUnreadableLedgerNeverClearsExposure(t *testing.T) {
	store := NewStore(unreachablePool(t))
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if held, err := store.HasUnknownDebit(ctx, testID, time.Hour); held || err == nil {
		t.Fatalf("an unreadable ledger cleared the key's exposure: %v %v", held, err)
	}
	if err := store.MarkNotSent(ctx, testID, testID); err == nil {
		t.Fatal("an unreadable ledger accepted a not-sent debit")
	}
	runner, err := scripts.NewRunner(refusing{}, "limits")
	if err != nil {
		t.Fatal(err)
	}
	syncer := NewSyncer(store, runner)
	if err := syncer.SyncOwner(ctx, testID); !errors.Is(err, context.Canceled) {
		t.Fatalf("an unreadable ledger rebuilt a projection: %v", err)
	}
	if err := syncer.CheckOwnerAccounting(ctx, testID); !errors.Is(err, context.Canceled) {
		t.Fatalf("unreadable accounting was considered current: %v", err)
	}
	if err := syncer.ReconcileDebits(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("reconciliation silently accepted an unreadable ledger: %v", err)
	}
}

type refusing struct{}

func (refusing) Do(context.Context, ...string) (any, error) {
	return nil, errors.New("connection refused")
}

func (refusing) Pipeline(context.Context, ...[]string) ([]any, error) {
	return nil, errors.New("connection refused")
}

func testProjection(owner string, version int64) ownerProjection {
	day := time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)
	w := limits.Windows{
		DailyID: 1, DailyStart: day, DailyEnd: day.Add(24 * time.Hour),
		WeeklyID: 1, WeeklyStart: day, WeeklyEnd: day.Add(7 * 24 * time.Hour),
		MonthlyID: 2, MonthlyStart: day, MonthlyEnd: day.AddDate(0, 1, 0),
	}
	return ownerProjection{
		version: version,
		bases: [2]basisProjection{
			{
				snapshot: limits.Snapshot{OwnerID: owner, Basis: limits.BasisCost, Windows: w, DailyAccrued: "1", WeeklyAccrued: "1", MonthlyAccrued: "1"},
				durable:  scripts.Durable{Version: version, Open: "0.5"},
			},
			{
				snapshot: limits.Snapshot{OwnerID: owner, Basis: limits.BasisCharge, Windows: w, DailyAccrued: "2", WeeklyAccrued: "2", MonthlyAccrued: "2"},
				durable:  scripts.Durable{Version: version, Open: "0.75"},
			},
		},
	}
}

func TestVersionCacheRecordIsMonotonic(t *testing.T) {
	t.Parallel()
	cache := versionCache{seen: map[string]int64{}}
	cache.record(testID, 5)
	cache.record(testID, 3)
	if !cache.current(testID, 5) {
		t.Fatal("older version regressed cached version 5")
	}
	if !cache.current(testID, 3) {
		t.Fatal("cached version 5 should satisfy older version 3")
	}
	if cache.current(testID, 6) {
		t.Fatal("cached version 5 should not satisfy newer version 6")
	}
	cache.record(testID, 6)
	if !cache.current(testID, 6) {
		t.Fatal("newer version 6 did not advance cache")
	}
}

func TestSyncOwnerReleasesReadBeforeInstall(t *testing.T) {
	t.Parallel()
	var dbHeld atomic.Bool
	var installCalls atomic.Int32
	syncer := &Syncer{
		versions: versionCache{seen: map[string]int64{}},
		readProjection: func(_ context.Context, owner string) (ownerProjection, error) {
			dbHeld.Store(true)
			defer dbHeld.Store(false)
			return testProjection(owner, 4), nil
		},
		installSnapshot: func(_ context.Context, _ limits.Snapshot, _ *scripts.Durable) (limits.Installed, error) {
			if dbHeld.Load() {
				return limits.Installed{}, errors.New("postgresql connection still held during Valkey InstallSnapshot")
			}
			installCalls.Add(1)
			return limits.Installed{Daily: true, Monthly: true}, nil
		},
	}
	if err := syncer.SyncOwner(t.Context(), testID); err != nil {
		t.Fatalf("SyncOwner: %v", err)
	}
	if got := installCalls.Load(); got != 2 {
		t.Fatalf("install calls = %d, want 2", got)
	}
	if !syncer.versions.current(testID, 4) {
		t.Fatal("synced version 4 was not recorded in versionCache")
	}
}

func TestSyncOwnerCoalescesConcurrentCallers(t *testing.T) {
	t.Parallel()
	started := make(chan struct{})
	release := make(chan struct{})
	var reads, installs atomic.Int32

	syncer := &Syncer{
		versions: versionCache{seen: map[string]int64{}},
		readProjection: func(_ context.Context, owner string) (ownerProjection, error) {
			if reads.Add(1) == 1 {
				close(started)
				<-release
			}
			return testProjection(owner, 7), nil
		},
		installSnapshot: func(_ context.Context, _ limits.Snapshot, _ *scripts.Durable) (limits.Installed, error) {
			installs.Add(1)
			return limits.Installed{Daily: true, Monthly: true}, nil
		},
	}

	const callers = 32
	errs := make(chan error, callers)
	var wg sync.WaitGroup
	wg.Go(func() {
		errs <- syncer.SyncOwner(t.Context(), testID)
	})
	<-started
	for range callers - 1 {
		wg.Go(func() {
			errs <- syncer.SyncOwner(t.Context(), testID)
		})
	}
	// Give peer waiters a moment to join the in-flight singleflight group.
	time.Sleep(15 * time.Millisecond)
	close(release)
	wg.Wait()
	close(errs)

	for err := range errs {
		if err != nil {
			t.Fatalf("concurrent SyncOwner failed: %v", err)
		}
	}
	if got := reads.Load(); got != 1 {
		t.Fatalf("SQL reads = %d, want 1 coalesced read", got)
	}
	if got := installs.Load(); got != 2 {
		t.Fatalf("InstallSnapshot calls = %d, want 2 (cost + charge)", got)
	}
}

func TestSyncOwnerCanceledWaiterDoesNotAbortPeers(t *testing.T) {
	t.Parallel()
	started := make(chan struct{})
	release := make(chan struct{})
	var reads atomic.Int32

	syncer := &Syncer{
		versions: versionCache{seen: map[string]int64{}},
		readProjection: func(ctx context.Context, owner string) (ownerProjection, error) {
			reads.Add(1)
			close(started)
			select {
			case <-release:
				return testProjection(owner, 9), nil
			case <-ctx.Done():
				return ownerProjection{}, ctx.Err()
			}
		},
		installSnapshot: func(ctx context.Context, _ limits.Snapshot, _ *scripts.Durable) (limits.Installed, error) {
			if err := ctx.Err(); err != nil {
				return limits.Installed{}, err
			}
			return limits.Installed{Daily: true, Monthly: true}, nil
		},
	}

	canceledCtx, cancel := context.WithCancel(t.Context())
	caller1Err := make(chan error, 1)
	go func() {
		caller1Err <- syncer.SyncOwner(canceledCtx, testID)
	}()
	<-started

	caller2Err := make(chan error, 1)
	go func() {
		caller2Err <- syncer.SyncOwner(t.Context(), testID)
	}()
	time.Sleep(10 * time.Millisecond)

	cancel()
	if err := <-caller1Err; !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled waiter error = %v, want context.Canceled", err)
	}

	close(release)
	if err := <-caller2Err; err != nil {
		t.Fatalf("peer waiter failed after first caller canceled: %v", err)
	}
	if got := reads.Load(); got != 1 {
		t.Fatalf("SQL reads = %d, want 1", got)
	}
}

func TestSyncOwnerHandlesStaleDurableVersionWithoutCaching(t *testing.T) {
	t.Parallel()
	var installCalls atomic.Int32
	syncer := &Syncer{
		versions: versionCache{seen: map[string]int64{}},
		readProjection: func(_ context.Context, owner string) (ownerProjection, error) {
			return testProjection(owner, 5), nil
		},
		installSnapshot: func(_ context.Context, _ limits.Snapshot, _ *scripts.Durable) (limits.Installed, error) {
			installCalls.Add(1)
			return limits.Installed{}, scripts.ErrStaleDurableVersion
		},
	}
	if err := syncer.SyncOwner(t.Context(), testID); err != nil {
		t.Fatalf("stale durable version should succeed, got %v", err)
	}
	if got := installCalls.Load(); got != 2 {
		t.Fatalf("install calls = %d, want 2", got)
	}
	if syncer.versions.current(testID, 5) {
		t.Fatal("stale version 5 should not be cached in versionCache")
	}
}

func TestEnsureOwnerVersionResyncsOnceOnVersionAdvance(t *testing.T) {
	t.Parallel()
	versions := &versionCache{seen: map[string]int64{}}
	var calls int
	syncOwner := func(_ context.Context, owner string) (int64, error) {
		calls++
		if calls == 1 {
			versions.record(owner, 5)
			return 5, nil
		}
		versions.record(owner, 6)
		return 6, nil
	}
	if err := ensureOwnerVersion(t.Context(), testID, 6, versions, syncOwner); err != nil {
		t.Fatalf("ensureOwnerVersion: %v", err)
	}
	if calls != 2 {
		t.Fatalf("sync calls = %d, want 2 (joined older flight v5, then re-synced v6)", calls)
	}
	if !versions.current(testID, 6) {
		t.Fatal("version 6 should be cached after re-sync")
	}
}

func TestSyncOwnerBurst256WithoutPoolExhaustion(t *testing.T) {
	t.Parallel()
	const (
		poolSize  = 20
		burstSize = 256
	)
	poolSem := make(chan struct{}, poolSize)
	var activeConns, peakConns, reads, poolExhausted atomic.Int32

	syncer := &Syncer{
		versions: versionCache{seen: map[string]int64{}},
		readProjection: func(ctx context.Context, owner string) (ownerProjection, error) {
			select {
			case poolSem <- struct{}{}:
				cur := activeConns.Add(1)
				for prev := peakConns.Load(); cur > prev && !peakConns.CompareAndSwap(prev, cur); prev = peakConns.Load() {
				}
				defer func() {
					activeConns.Add(-1)
					<-poolSem
				}()
			case <-ctx.Done():
				poolExhausted.Add(1)
				return ownerProjection{}, ctx.Err()
			}
			reads.Add(1)
			time.Sleep(2 * time.Millisecond)
			return testProjection(owner, 10), nil
		},
		installSnapshot: func(_ context.Context, _ limits.Snapshot, _ *scripts.Durable) (limits.Installed, error) {
			time.Sleep(4 * time.Millisecond)
			return limits.Installed{Daily: true, Monthly: true}, nil
		},
	}

	start := make(chan struct{})
	var wg sync.WaitGroup
	errs := make(chan error, burstSize)
	for range burstSize {
		wg.Go(func() {
			<-start
			reqCtx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			errs <- syncer.SyncOwner(reqCtx, testID)
		})
	}
	close(start)
	wg.Wait()
	close(errs)

	for err := range errs {
		if err != nil {
			t.Fatalf("burst request failed: %v", err)
		}
	}
	if got := poolExhausted.Load(); got != 0 {
		t.Fatalf("pool exhausted %d times, want 0", got)
	}
	if got := peakConns.Load(); got > 1 {
		t.Fatalf("peak active PostgreSQL connections = %d, want <= 1", got)
	}
	if got := reads.Load(); got != 1 {
		t.Fatalf("total SQL reads = %d, want 1", got)
	}
}

func BenchmarkSyncOwnerContention(b *testing.B) {
	const (
		poolSize    = 20
		burstSize   = 256
		dbReadTime  = 500 * time.Microsecond
		valkeyTime  = 2 * time.Millisecond
		reserveWait = 50 * time.Millisecond
	)

	runBurst := func(b *testing.B, coalesced bool) {
		var peakConns, poolExhausted atomic.Int64
		latencies := make([]time.Duration, 0, b.N*burstSize)
		var latMu sync.Mutex

		for b.Loop() {
			poolSem := make(chan struct{}, poolSize)
			var activeConns atomic.Int64
			var lockMu sync.Mutex

			acquirePG := func(ctx context.Context) error {
				select {
				case poolSem <- struct{}{}:
					cur := activeConns.Add(1)
					for prev := peakConns.Load(); cur > prev && !peakConns.CompareAndSwap(prev, cur); prev = peakConns.Load() {
					}
					return nil
				case <-ctx.Done():
					poolExhausted.Add(1)
					return ctx.Err()
				}
			}
			releasePG := func() {
				activeConns.Add(-1)
				<-poolSem
			}

			syncer := &Syncer{
				versions: versionCache{seen: map[string]int64{}},
				readProjection: func(ctx context.Context, owner string) (ownerProjection, error) {
					if err := acquirePG(ctx); err != nil {
						return ownerProjection{}, err
					}
					defer releasePG()
					time.Sleep(dbReadTime)
					return testProjection(owner, 1), nil
				},
				installSnapshot: func(_ context.Context, _ limits.Snapshot, _ *scripts.Durable) (limits.Installed, error) {
					time.Sleep(valkeyTime)
					return limits.Installed{Daily: true, Monthly: true}, nil
				},
			}

			start := make(chan struct{})
			var wg sync.WaitGroup
			for range burstSize {
				wg.Go(func() {
					<-start
					t0 := time.Now()
					reqCtx, cancel := context.WithTimeout(b.Context(), reserveWait)
					defer cancel()
					if coalesced {
						_ = syncer.SyncOwner(reqCtx, testID)
					} else {
						if err := acquirePG(reqCtx); err == nil {
							lockMu.Lock()
							time.Sleep(dbReadTime)
							time.Sleep(valkeyTime)
							time.Sleep(valkeyTime)
							lockMu.Unlock()
							releasePG()
						}
					}
					lat := time.Since(t0)
					latMu.Lock()
					latencies = append(latencies, lat)
					latMu.Unlock()
				})
			}
			close(start)
			wg.Wait()
		}

		slices.Sort(latencies)
		p95 := latencies[(len(latencies)*95)/100]
		p99 := latencies[(len(latencies)*99)/100]
		b.ReportMetric(float64(p95.Microseconds())/1000.0, "p95_ms")
		b.ReportMetric(float64(p99.Microseconds())/1000.0, "p99_ms")
		b.ReportMetric(float64(peakConns.Load()), "peak_pg_conns")
		b.ReportMetric(float64(poolExhausted.Load()), "pool_exhausted")
	}

	b.Run("baseline_uncoalesced_held_lock", func(b *testing.B) {
		runBurst(b, false)
	})
	b.Run("coalesced_released_before_valkey", func(b *testing.B) {
		runBurst(b, true)
	})
}
