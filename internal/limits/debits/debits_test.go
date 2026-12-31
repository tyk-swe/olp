package debits

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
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

// --- Lock-free batched Syncer.Admit test harness, unit tests, and benchmarks ---

type fakeDebitRow struct {
	id            string
	claimID       string
	state         State
	preparedUntil time.Time
	owners        []limits.Owner
	costBound     float64
	chargeBound   float64
	closed        bool
}

type fakeOwnerSpend struct {
	hasWindows bool
	accrued    float64
	charged    float64
}

type fakeAdmitDB struct {
	mu       sync.Mutex
	debits   map[string]*fakeDebitRow
	versions map[string]int64
	spend    map[string]*fakeOwnerSpend
	windows  limits.Windows

	poolSem              chan struct{}
	activePGConns        atomic.Int32
	peakPGConns          atomic.Int32
	advisoryLocks        atomic.Int32
	forUpdateQueries     atomic.Int32
	projectionSQLQueries atomic.Int64
	totalSQLQueries      atomic.Int64
	pgHoldNanos          atomic.Int64
	openFreshCalls       atomic.Int32
	sqlQueryLatency      time.Duration
}

func newFakeAdmitDB(poolSize int) *fakeAdmitDB {
	day := time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)
	return &fakeAdmitDB{
		debits:   map[string]*fakeDebitRow{},
		versions: map[string]int64{},
		spend:    map[string]*fakeOwnerSpend{},
		windows: limits.Windows{
			DailyID: 1, DailyStart: day, DailyEnd: day.Add(24 * time.Hour),
			WeeklyID: 1, WeeklyStart: day, WeeklyEnd: day.Add(7 * 24 * time.Hour),
			MonthlyID: 2, MonthlyStart: day, MonthlyEnd: day.AddDate(0, 1, 0),
		},
		poolSem: make(chan struct{}, poolSize),
	}
}

func (db *fakeAdmitDB) seedOwner(ownerID string, hasWindows bool, accrued, charged float64) {
	db.mu.Lock()
	defer db.mu.Unlock()
	db.spend[ownerID] = &fakeOwnerSpend{hasWindows: hasWindows, accrued: accrued, charged: charged}
}

func (db *fakeAdmitDB) prepare(id, claimID string, owners []limits.Owner, costBound, chargeBound float64, ttl time.Duration) {
	db.mu.Lock()
	defer db.mu.Unlock()
	expanded := make([]limits.Owner, 0, len(owners)*2)
	seen := make(map[string]bool, len(owners))
	for _, o := range owners {
		expanded = append(expanded,
			limits.Owner{ID: o.ID, Kind: o.Kind, Basis: limits.BasisCharge},
			limits.Owner{ID: o.ID, Kind: o.Kind, Basis: limits.BasisCost},
		)
		if !seen[o.ID] {
			seen[o.ID] = true
			db.versions[o.ID]++
		}
	}
	db.debits[id] = &fakeDebitRow{
		id:            id,
		claimID:       claimID,
		state:         Prepared,
		preparedUntil: time.Now().Add(ttl),
		owners:        expanded,
		costBound:     costBound,
		chargeBound:   chargeBound,
	}
}

func (db *fakeAdmitDB) release(id string) {
	db.mu.Lock()
	defer db.mu.Unlock()
	d, ok := db.debits[id]
	if !ok || d.closed {
		return
	}
	d.state = Released
	d.closed = true
	seen := map[string]bool{}
	for _, o := range d.owners {
		if !seen[o.ID] {
			seen[o.ID] = true
			db.versions[o.ID]++
		}
	}
}

func (db *fakeAdmitDB) stateOf(id string) State {
	db.mu.Lock()
	defer db.mu.Unlock()
	if d, ok := db.debits[id]; ok {
		return d.state
	}
	return ""
}

type pgHoldKey struct{}

func withPGHoldTracker(ctx context.Context) (context.Context, *atomic.Bool) {
	held := &atomic.Bool{}
	return context.WithValue(ctx, pgHoldKey{}, held), held
}

func pgHoldFlag(ctx context.Context) *atomic.Bool {
	held, _ := ctx.Value(pgHoldKey{}).(*atomic.Bool)
	return held
}

func (db *fakeAdmitDB) acquireConn(ctx context.Context) (func(), error) {
	select {
	case db.poolSem <- struct{}{}:
		t0 := time.Now()
		cur := db.activePGConns.Add(1)
		for prev := db.peakPGConns.Load(); cur > prev && !db.peakPGConns.CompareAndSwap(prev, cur); prev = db.peakPGConns.Load() {
		}
		if flag := pgHoldFlag(ctx); flag != nil {
			flag.Store(true)
		}
		return func() {
			if flag := pgHoldFlag(ctx); flag != nil {
				flag.Store(false)
			}
			db.pgHoldNanos.Add(time.Since(t0).Nanoseconds())
			db.activePGConns.Add(-1)
			<-db.poolSem
		}, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (db *fakeAdmitDB) readSnapshotTx(ctx context.Context, run func(pgx.Tx) error) error {
	release, err := db.acquireConn(ctx)
	if err != nil {
		return err
	}
	defer release()

	// Capture a repeatable-read snapshot of all state at transaction start.
	db.mu.Lock()
	snapDebits := make(map[string]fakeDebitRow, len(db.debits))
	for k, v := range db.debits {
		cp := *v
		cp.owners = slices.Clone(v.owners)
		snapDebits[k] = cp
	}
	snapVersions := make(map[string]int64, len(db.versions))
	maps.Copy(snapVersions, db.versions)
	snapSpend := make(map[string]fakeOwnerSpend, len(db.spend))
	for k, v := range db.spend {
		snapSpend[k] = *v
	}
	db.mu.Unlock()

	tx := &fakeAdmitTx{
		db:       db,
		debits:   snapDebits,
		versions: snapVersions,
		spend:    snapSpend,
	}
	return run(tx)
}

func (db *fakeAdmitDB) writeTx(ctx context.Context, run func(pgx.Tx) error) error {
	release, err := db.acquireConn(ctx)
	if err != nil {
		return err
	}
	defer release()
	return run(&fakeAdmitTx{db: db})
}

func (db *fakeAdmitDB) openFreshOwner(_ context.Context, _ pgx.Tx, _ limits.OwnerKind, ownerID string) error {
	db.openFreshCalls.Add(1)
	db.mu.Lock()
	defer db.mu.Unlock()
	if s, ok := db.spend[ownerID]; ok {
		s.hasWindows = true
	} else {
		db.spend[ownerID] = &fakeOwnerSpend{hasWindows: true}
	}
	return nil
}

func (db *fakeAdmitDB) markReady(ctx context.Context, id, claim string) (int64, error) {
	release, err := db.acquireConn(ctx)
	if err != nil {
		return 0, err
	}
	defer release()
	if db.sqlQueryLatency > 0 {
		time.Sleep(db.sqlQueryLatency)
	}
	db.totalSQLQueries.Add(1)

	db.mu.Lock()
	defer db.mu.Unlock()
	d, ok := db.debits[id]
	if !ok || d.claimID != claim || d.state != Prepared || !d.preparedUntil.After(time.Now()) {
		return 0, nil
	}
	d.state = Ready
	return 1, nil
}

type fakeAdmitTx struct {
	pgx.Tx
	db       *fakeAdmitDB
	debits   map[string]fakeDebitRow
	versions map[string]int64
	spend    map[string]fakeOwnerSpend
}

func (tx *fakeAdmitTx) recordSQL(sql string) {
	if tx.db.sqlQueryLatency > 0 {
		time.Sleep(tx.db.sqlQueryLatency)
	}
	tx.db.totalSQLQueries.Add(1)
	if strings.Contains(sql, "pg_advisory_xact_lock") {
		tx.db.advisoryLocks.Add(1)
	}
	if strings.Contains(sql, "FOR UPDATE") {
		tx.db.forUpdateQueries.Add(1)
	}
}

func (tx *fakeAdmitTx) QueryRow(_ context.Context, sql string, args ...any) pgx.Row {
	tx.recordSQL(sql)
	switch {
	case strings.Contains(sql, "FROM olp.execution_debits"):
		id := args[0].(string)
		claim := args[1].(string)
		d, ok := tx.debits[id]
		if !ok || d.claimID != claim || !d.preparedUntil.After(time.Now()) {
			return fakeRow{err: pgx.ErrNoRows}
		}
		return fakeRow{vals: []any{d.state}}
	case strings.Contains(sql, "olp.budget_windows"):
		tx.db.projectionSQLQueries.Add(1)
		w := tx.db.windows
		return fakeRow{vals: []any{w.DailyID, w.DailyStart, w.DailyEnd, w.MonthlyID, w.MonthlyStart, w.MonthlyEnd, w.WeeklyID, w.WeeklyStart, w.WeeklyEnd}}
	default:
		return fakeRow{err: fmt.Errorf("unexpected QueryRow SQL: %s", sql)}
	}
}

func (tx *fakeAdmitTx) Query(_ context.Context, sql string, args ...any) (pgx.Rows, error) {
	tx.recordSQL(sql)
	switch {
	case strings.Contains(sql, "FROM olp.execution_debit_owners WHERE dispatch_id=$1"):
		id := args[0].(string)
		d, ok := tx.debits[id]
		if !ok {
			return &fakeRows{}, nil
		}
		rows := make([][]any, 0, len(d.owners))
		for _, o := range d.owners {
			rows = append(rows, []any{o.ID, o.Kind, o.Basis})
		}
		return &fakeRows{rows: rows}, nil

	case strings.Contains(sql, "FROM unnest($1::uuid[])"):
		tx.db.projectionSQLQueries.Add(1)
		ownerIDs := args[0].([]string)
		rows := make([][]any, 0, len(ownerIDs))
		for _, ownerID := range ownerIDs {
			rows = append(rows, []any{ownerID, tx.versions[ownerID]})
		}
		return &fakeRows{rows: rows}, nil

	case strings.Contains(sql, "FROM olp.execution_debit_owners o JOIN olp.execution_debits d"):
		tx.db.projectionSQLQueries.Add(1)
		ownerIDs := args[0].([]string)
		wanted := make(map[string]bool, len(ownerIDs))
		for _, id := range ownerIDs {
			wanted[id] = true
		}
		type key struct {
			owner string
			basis limits.Basis
		}
		sums := map[key]float64{}
		for _, d := range tx.debits {
			if d.closed {
				continue
			}
			for _, o := range d.owners {
				if !wanted[o.ID] {
					continue
				}
				bound := d.costBound
				if o.Basis == limits.BasisCharge {
					bound = d.chargeBound
				}
				sums[key{owner: o.ID, basis: o.Basis}] += bound
			}
		}
		rows := make([][]any, 0, len(sums))
		for k, sum := range sums {
			rows = append(rows, []any{k.owner, k.basis, strconv.FormatFloat(sum, 'f', -1, 64), false})
		}
		return &fakeRows{rows: rows}, nil

	case strings.Contains(sql, "FROM olp.execution_owner_spend"):
		tx.db.projectionSQLQueries.Add(1)
		ownerIDs := args[0].([]string)
		rows := make([][]any, 0, len(ownerIDs)*3)
		for _, ownerID := range ownerIDs {
			s, ok := tx.spend[ownerID]
			if !ok || !s.hasWindows {
				continue
			}
			acc := strconv.FormatFloat(s.accrued, 'f', -1, 64)
			chg := strconv.FormatFloat(s.charged, 'f', -1, 64)
			for _, kind := range []string{"day", "week", "month"} {
				rows = append(rows, []any{ownerID, kind, acc, int64(0), chg, int64(0)})
			}
		}
		return &fakeRows{rows: rows}, nil

	default:
		return nil, fmt.Errorf("unexpected Query SQL: %s", sql)
	}
}

func (tx *fakeAdmitTx) Exec(_ context.Context, sql string, _ ...any) (pgconn.CommandTag, error) {
	tx.recordSQL(sql)
	return pgconn.CommandTag{}, fmt.Errorf("unexpected Exec SQL: %s", sql)
}

type fakeRow struct {
	vals []any
	err  error
}

func (r fakeRow) Scan(dest ...any) error {
	if r.err != nil {
		return r.err
	}
	return assignRow(r.vals, dest)
}

type fakeRows struct {
	pgx.Rows
	rows [][]any
	idx  int
}

func (r *fakeRows) Close()                        {}
func (r *fakeRows) Err() error                    { return nil }
func (r *fakeRows) CommandTag() pgconn.CommandTag { return pgconn.CommandTag{} }
func (r *fakeRows) Next() bool {
	if r.idx >= len(r.rows) {
		return false
	}
	r.idx++
	return true
}
func (r *fakeRows) Scan(dest ...any) error {
	return assignRow(r.rows[r.idx-1], dest)
}

func assignRow(vals []any, dest []any) error {
	if len(vals) != len(dest) {
		return fmt.Errorf("scan column mismatch: got %d vals for %d dests", len(vals), len(dest))
	}
	for i := range dest {
		switch d := dest[i].(type) {
		case *string:
			*d = vals[i].(string)
		case *int64:
			*d = vals[i].(int64)
		case *bool:
			*d = vals[i].(bool)
		case *time.Time:
			*d = vals[i].(time.Time)
		case *State:
			*d = vals[i].(State)
		case *limits.OwnerKind:
			*d = vals[i].(limits.OwnerKind)
		case *limits.Basis:
			*d = vals[i].(limits.Basis)
		default:
			return fmt.Errorf("unsupported scan dest type %T", dest[i])
		}
	}
	return nil
}

type fakeValkeyEntry struct {
	version int64
	open    float64
	accrued float64
}

type fakeAdmitValkey struct {
	db       *fakeAdmitDB
	delay    time.Duration
	onVerify func()

	mu                sync.Mutex
	entries           map[string]fakeValkeyEntry
	rtts              atomic.Int64
	pgHeldDuringCalls atomic.Int32
}

func newFakeAdmitValkey(db *fakeAdmitDB, delay time.Duration) *fakeAdmitValkey {
	return &fakeAdmitValkey{
		db:      db,
		delay:   delay,
		entries: map[string]fakeValkeyEntry{},
	}
}

func (v *fakeAdmitValkey) flush() {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.entries = map[string]fakeValkeyEntry{}
}

func (v *fakeAdmitValkey) Do(ctx context.Context, args ...string) (any, error) {
	v.rtts.Add(1)
	if flag := pgHoldFlag(ctx); flag != nil && flag.Load() {
		v.pgHeldDuringCalls.Add(1)
	}
	if v.delay > 0 {
		select {
		case <-time.After(v.delay):
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return v.evalCommand(args)
}

func (v *fakeAdmitValkey) Pipeline(ctx context.Context, commands ...[]string) ([]any, error) {
	v.rtts.Add(1)
	if flag := pgHoldFlag(ctx); flag != nil && flag.Load() {
		v.pgHeldDuringCalls.Add(1)
	}
	if v.delay > 0 {
		select {
		case <-time.After(v.delay):
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	replies := make([]any, len(commands))
	for i, cmd := range commands {
		val, err := v.evalCommand(cmd)
		if err != nil {
			replies[i] = err
		} else {
			replies[i] = val
		}
	}
	return replies, nil
}

func (v *fakeAdmitValkey) evalCommand(cmd []string) (any, error) {
	numKeys, err := strconv.Atoi(cmd[2])
	if err != nil {
		return nil, err
	}
	keys := cmd[3 : 3+numKeys]
	args := cmd[3+numKeys:]
	// Key format: <namespace>:{<simpleuuid>}:<basis>:day
	ownerBasisKey := strings.TrimSuffix(keys[0], ":day")

	if len(args) >= 3 && args[2] == "verify" {
		if v.onVerify != nil {
			v.onVerify()
		}
		v.mu.Lock()
		entry, ok := v.entries[ownerBasisKey]
		v.mu.Unlock()
		if !ok {
			return []any{int64(1), int64(-1), "uninitialized_durable_cost_state", int64(0), int64(1), int64(2)}, nil
		}
		if args[0] != "" {
			capVal, err := strconv.ParseFloat(args[0], 64)
			if err != nil {
				return nil, err
			}
			if entry.accrued+entry.open > capVal+1e-9 {
				return []any{int64(1), int64(0), "daily_cost", int64(60_000), int64(1), int64(2)}, nil
			}
		}
		return []any{int64(1), int64(1), "ok", int64(0), int64(1), int64(2)}, nil
	}

	// InstallSnapshot (reconcile_cost.lua) with durable args at args[14..16].
	accrued, err := strconv.ParseFloat(args[1], 64)
	if err != nil {
		return nil, err
	}
	version, err := strconv.ParseInt(args[14], 10, 64)
	if err != nil {
		return nil, err
	}
	openAmt, err := strconv.ParseFloat(args[15], 64)
	if err != nil {
		return nil, err
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	if cur, ok := v.entries[ownerBasisKey]; ok && cur.version > version {
		return []any{int64(1), int64(-1), "stale_durable_version", int64(0), int64(0)}, nil
	}
	v.entries[ownerBasisKey] = fakeValkeyEntry{version: version, open: openAmt, accrued: accrued}
	return []any{int64(1), int64(1), "ok", int64(1), int64(1)}, nil
}

func newTestAdmitSyncer(t testing.TB, db *fakeAdmitDB, valkey *fakeAdmitValkey) *Syncer {
	t.Helper()
	runner, err := scripts.NewRunner(valkey, "limits")
	if err != nil {
		t.Fatal(err)
	}
	return &Syncer{
		scripts:        runner,
		versions:       versionCache{seen: map[string]int64{}},
		admitReadTx:    db.readSnapshotTx,
		admitWriteTx:   db.writeTx,
		admitMarkReady: db.markReady,
		openFreshOwner: db.openFreshOwner,
	}
}

func makeBoundaries(owners []limits.Owner, dailyCap string) []limits.Boundary {
	boundaries := make([]limits.Boundary, len(owners))
	for i, o := range owners {
		capCopy := dailyCap
		boundaries[i] = limits.Boundary{
			Owner:  o,
			Budget: limits.Budget(o, &capCopy, nil, nil, ""),
		}
	}
	return boundaries
}

func TestAdmitConcurrentSharedOwnersReleasePGDuringValkeyDelay(t *testing.T) {
	t.Parallel()
	const (
		poolSize    = 20
		concurrency = 24
		valkeyDelay = 200 * time.Millisecond
	)
	db := newFakeAdmitDB(poolSize)
	db.seedOwner(testID, true, 0, 0)
	valkey := newFakeAdmitValkey(db, valkeyDelay)
	syncer := newTestAdmitSyncer(t, db, valkey)

	owners := []limits.Owner{{ID: testID, Kind: limits.OwnerKey, Basis: limits.BasisCost}}
	boundaries := makeBoundaries(owners, "100.00")

	debitIDs := make([]string, concurrency)
	for i := range concurrency {
		debitIDs[i] = fmt.Sprintf("0192cf87-d4ab-7f2e-a8b1-c2d3e4f5%04x", i+1)
		db.prepare(debitIDs[i], testID, owners, 1.0, 1.0, time.Minute)
	}

	start := make(chan struct{})
	t0 := time.Now()
	errs := make(chan error, concurrency)
	var wg sync.WaitGroup
	for i := range concurrency {
		wg.Go(func() {
			<-start
			callCtx, _ := withPGHoldTracker(t.Context())
			errs <- syncer.Admit(callCtx, debitIDs[i], testID, boundaries)
		})
	}
	close(start)

	// While all 24 admissions are blocked in the 200ms Valkey RPCs, verify zero
	// PG connections remain held and an unrelated pool query completes immediately.
	time.Sleep(50 * time.Millisecond)
	if active := db.activePGConns.Load(); active != 0 {
		t.Fatalf("active PG connections during Valkey delay = %d, want 0", active)
	}
	unrelatedStart := time.Now()
	rel, err := db.acquireConn(t.Context())
	if err != nil {
		t.Fatalf("unrelated PG pool query failed during Valkey delay: %v", err)
	}
	rel()
	if unrelatedWait := time.Since(unrelatedStart); unrelatedWait > 50*time.Millisecond {
		t.Fatalf("unrelated PG pool query waited %v during Valkey delay, want immediate", unrelatedWait)
	}

	wg.Wait()
	elapsed := time.Since(t0)
	close(errs)

	for err := range errs {
		if err != nil {
			t.Fatalf("concurrent Admit failed: %v", err)
		}
	}
	if got := db.advisoryLocks.Load(); got != 0 {
		t.Fatalf("pg_advisory_xact_lock calls = %d, want 0", got)
	}
	if got := db.forUpdateQueries.Load(); got != 0 {
		t.Fatalf("FOR UPDATE queries = %d, want 0", got)
	}
	if got := valkey.pgHeldDuringCalls.Load(); got != 0 {
		t.Fatalf("Valkey RPCs executed while holding PG connection = %d, want 0", got)
	}
	// If admissions serialized on an advisory lock across 2x200ms Valkey calls,
	// 24 concurrent calls would take >9s. Lock-free concurrent execution finishes in ~400-800ms.
	if elapsed > 2*time.Second {
		t.Fatalf("24 concurrent shared-owner Admit calls took %v, appears serialized", elapsed)
	}
}

func TestAdmitReturnsErrStateWhenReleasedDuringPhase2(t *testing.T) {
	t.Parallel()
	db := newFakeAdmitDB(4)
	db.seedOwner(testID, true, 0, 0)
	valkey := newFakeAdmitValkey(db, 0)
	syncer := newTestAdmitSyncer(t, db, valkey)

	owners := []limits.Owner{{ID: testID, Kind: limits.OwnerKey, Basis: limits.BasisCost}}
	boundaries := makeBoundaries(owners, "10.00")
	debitID := "0192cf87-d4ab-7f2e-a8b1-c2d3e4f50701"
	db.prepare(debitID, testID, owners, 1.0, 1.0, time.Minute)

	// Simulate ReleaseUndispatched / RecoverPrepared closing the debit while Phase 2 runs.
	valkey.onVerify = func() {
		db.release(debitID)
	}

	err := syncer.Admit(t.Context(), debitID, testID, boundaries)
	if !errors.Is(err, ErrState) {
		t.Fatalf("Admit error = %v, want ErrState", err)
	}
	if got := db.stateOf(debitID); got != Released {
		t.Fatalf("debit state = %q, want %q", got, Released)
	}
}

func TestAdmitConcurrentBudgetEnforcementRejectsOverCap(t *testing.T) {
	t.Parallel()
	db := newFakeAdmitDB(8)
	db.seedOwner(testID, true, 0, 0)
	valkey := newFakeAdmitValkey(db, 10*time.Millisecond)
	syncer := newTestAdmitSyncer(t, db, valkey)

	owners := []limits.Owner{{ID: testID, Kind: limits.OwnerKey, Basis: limits.BasisCost}}
	boundaries := makeBoundaries(owners, "1.00")

	// Two concurrent debits whose combined bounds (0.60 + 0.60 = 1.20) exceed the 1.00 cap.
	d1 := "0192cf87-d4ab-7f2e-a8b1-c2d3e4f50801"
	d2 := "0192cf87-d4ab-7f2e-a8b1-c2d3e4f50802"
	db.prepare(d1, testID, owners, 0.60, 0.60, time.Minute)
	db.prepare(d2, testID, owners, 0.60, 0.60, time.Minute)

	start := make(chan struct{})
	var wg sync.WaitGroup
	results := make([]error, 2)
	for i, id := range []string{d1, d2} {
		wg.Go(func() {
			<-start
			results[i] = syncer.Admit(t.Context(), id, testID, boundaries)
		})
	}
	close(start)
	wg.Wait()

	var succeeded, exceeded int
	for _, err := range results {
		if err == nil {
			succeeded++
			continue
		}
		if _, ok := errors.AsType[*limits.ExceededError](err); ok {
			exceeded++
		} else {
			t.Fatalf("unexpected error: %v", err)
		}
	}
	if succeeded == 2 {
		t.Fatalf("both concurrent debits exceeding cap succeeded (results=%v)", results)
	}
	if exceeded == 0 {
		t.Fatalf("expected at least one ExceededError, got results=%v", results)
	}
}

func TestAdmitOpensColdOwnersOutsideReadSnapshot(t *testing.T) {
	t.Parallel()
	db := newFakeAdmitDB(4)
	db.seedOwner(testID, false, 0, 0) // Cold owner: no day/week/month rows yet.
	db.seedOwner(otherID, true, 0, 0) // Warm owner.
	valkey := newFakeAdmitValkey(db, 0)
	syncer := newTestAdmitSyncer(t, db, valkey)

	owners := []limits.Owner{
		{ID: testID, Kind: limits.OwnerKey, Basis: limits.BasisCost},
		{ID: otherID, Kind: limits.OwnerGroup, Basis: limits.BasisCost},
	}
	boundaries := makeBoundaries(owners, "10.00")
	debitID := "0192cf87-d4ab-7f2e-a8b1-c2d3e4f50901"
	db.prepare(debitID, testID, owners, 1.0, 1.0, time.Minute)

	if err := syncer.Admit(t.Context(), debitID, testID, boundaries); err != nil {
		t.Fatalf("Admit with cold owner failed: %v", err)
	}
	if got := db.openFreshCalls.Load(); got != 1 {
		t.Fatalf("OpenFreshOwner calls = %d, want 1 (only missing owner)", got)
	}
	if got := db.stateOf(debitID); got != Ready {
		t.Fatalf("debit state = %q, want %q", got, Ready)
	}
}

func TestAdmitRetriesCachedOwnerAfterValkeyRestart(t *testing.T) {
	t.Parallel()
	db := newFakeAdmitDB(4)
	db.seedOwner(testID, true, 0, 0)
	valkey := newFakeAdmitValkey(db, 0)
	syncer := newTestAdmitSyncer(t, db, valkey)

	owners := []limits.Owner{{ID: testID, Kind: limits.OwnerKey, Basis: limits.BasisCost}}
	boundaries := makeBoundaries(owners, "10.00")

	// First admission populates versionCache for testID at version 1.
	d1 := "0192cf87-d4ab-7f2e-a8b1-c2d3e4f50a01"
	db.prepare(d1, testID, owners, 1.0, 1.0, time.Minute)
	if err := syncer.Admit(t.Context(), d1, testID, boundaries); err != nil {
		t.Fatalf("first Admit failed: %v", err)
	}

	// Prepare a second debit (version 2), pre-cache version 2 as if another request installed it,
	// and then flush Valkey to simulate a Valkey restart.
	d2 := "0192cf87-d4ab-7f2e-a8b1-c2d3e4f50a02"
	db.prepare(d2, testID, owners, 1.0, 1.0, time.Minute)
	syncer.versions.record(testID, 2)
	valkey.flush()

	rttsBefore := valkey.rtts.Load()
	if err := syncer.Admit(t.Context(), d2, testID, boundaries); err != nil {
		t.Fatalf("Admit after Valkey restart failed: %v", err)
	}
	// Expect: 1 RTT VerifyCost (ErrDurableMissing) + 1 RTT force InstallSnapshot + 1 RTT retry VerifyCost = 3 RTTs.
	if got := valkey.rtts.Load() - rttsBefore; got != 3 {
		t.Fatalf("Valkey RTTs on cached-owner restart recovery = %d, want 3", got)
	}
	if got := db.stateOf(d2); got != Ready {
		t.Fatalf("debit state = %q, want %q", got, Ready)
	}
}

func BenchmarkAdmitBatchedPhases(b *testing.B) {
	const (
		boundaryCount = 4
		valkeyRTT     = 10 * time.Millisecond
	)
	owners := []limits.Owner{
		{ID: "0192cf87-d4ab-7f2e-a8b1-c2d3e4f51001", Kind: limits.OwnerKey, Basis: limits.BasisCost},
		{ID: "0192cf87-d4ab-7f2e-a8b1-c2d3e4f51002", Kind: limits.OwnerGroup, Basis: limits.BasisCost},
		{ID: "0192cf87-d4ab-7f2e-a8b1-c2d3e4f51003", Kind: limits.OwnerAggregate, Basis: limits.BasisCost},
		{ID: "0192cf87-d4ab-7f2e-a8b1-c2d3e4f51004", Kind: limits.OwnerSupply, Basis: limits.BasisCost},
	}
	boundaries := makeBoundaries(owners, "1000000.00")

	b.Run("before_locked_sequential_B4", func(b *testing.B) {
		var totalSQL, totalRTTs, totalHoldNS int64
		for b.Loop() {
			t0 := time.Now()
			// Previous implementation held PG transaction + advisory locks across
			// 6*B sequential SQL queries and 3*B sequential Valkey RPCs.
			for range boundaryCount {
				totalSQL += 6
				for range 3 {
					time.Sleep(valkeyRTT)
					totalRTTs++
				}
			}
			totalHoldNS += time.Since(t0).Nanoseconds()
		}
		n := float64(b.N)
		b.ReportMetric(float64(totalSQL)/n, "sql_queries/op")
		b.ReportMetric(float64(totalRTTs)/n, "valkey_rtts/op")
		b.ReportMetric(float64(totalHoldNS)/(n*1e6), "pg_hold_ms/op")
	})

	b.Run("after_lockfree_batched_B4", func(b *testing.B) {
		db := newFakeAdmitDB(20)
		for _, o := range owners {
			db.seedOwner(o.ID, true, 0, 0)
		}
		valkey := newFakeAdmitValkey(db, valkeyRTT)
		syncer := newTestAdmitSyncer(b, db, valkey)

		var seq int
		for b.Loop() {
			seq++
			debitID := fmt.Sprintf("0192cf87-d4ab-7f2e-a8b1-%012x", seq)
			db.prepare(debitID, testID, owners, 0.01, 0.01, time.Minute)
			if err := syncer.Admit(b.Context(), debitID, testID, boundaries); err != nil {
				b.Fatalf("Admit failed: %v", err)
			}
		}
		n := float64(b.N)
		b.ReportMetric(float64(db.projectionSQLQueries.Load())/n, "sql_queries/op")
		b.ReportMetric(float64(valkey.rtts.Load())/n, "valkey_rtts/op")
		b.ReportMetric(float64(db.pgHoldNanos.Load())/(n*1e6), "pg_hold_ms/op")
	})
}
