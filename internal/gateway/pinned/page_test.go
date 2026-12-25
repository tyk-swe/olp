package pinned

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/tyk-swe/olp/internal/gateway/events"
	"github.com/tyk-swe/olp/internal/gateway/quota"
	"github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/limits/admission"
	"github.com/tyk-swe/olp/internal/limits/scripts"
	"github.com/tyk-swe/olp/internal/routing"
	"github.com/tyk-swe/olp/internal/usage/rates"
)

type delayedQuotaStore struct {
	delay time.Duration

	inFlight    atomic.Int64
	maxInFlight atomic.Int64

	mu             sync.Mutex
	doCalls        int
	pipelineCalls  int
	pipelineSizes  []int
	routeReserves  map[string]int
	costReserves   map[string][]string
	settledActuals map[string][]string
}

func newDelayedQuotaStore(delay time.Duration) *delayedQuotaStore {
	return &delayedQuotaStore{
		delay:          delay,
		routeReserves:  map[string]int{},
		costReserves:   map[string][]string{},
		settledActuals: map[string][]string{},
	}
}

func (s *delayedQuotaStore) track(ctx context.Context) error {
	cur := s.inFlight.Add(1)
	defer s.inFlight.Add(-1)
	for {
		prev := s.maxInFlight.Load()
		if cur <= prev || s.maxInFlight.CompareAndSwap(prev, cur) {
			break
		}
	}
	if s.delay <= 0 {
		return nil
	}
	timer := time.NewTimer(s.delay)
	defer timer.Stop()
	select {
	case <-timer.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (s *delayedQuotaStore) resetOverlap() {
	s.maxInFlight.Store(0)
}

func (s *delayedQuotaStore) Pipeline(ctx context.Context, cmds ...[]string) ([]any, error) {
	if err := s.track(ctx); err != nil {
		return nil, err
	}
	s.mu.Lock()
	s.pipelineCalls++
	s.pipelineSizes = append(s.pipelineSizes, len(cmds))
	s.mu.Unlock()
	replies := make([]any, len(cmds))
	for i, cmd := range cmds {
		reply, err := s.exec(cmd...)
		if err != nil {
			return nil, err
		}
		replies[i] = reply
	}
	return replies, nil
}

func (s *delayedQuotaStore) Do(ctx context.Context, a ...string) (any, error) {
	if err := s.track(ctx); err != nil {
		return nil, err
	}
	s.mu.Lock()
	s.doCalls++
	s.mu.Unlock()
	return s.exec(a...)
}

func (s *delayedQuotaStore) exec(a ...string) (any, error) {
	key := a[3]
	if strings.HasSuffix(key, ":pending") {
		s.mu.Lock()
		if len(a) >= 7 {
			s.settledActuals[key] = append(s.settledActuals[key], a[6])
		}
		s.mu.Unlock()
		return []any{int64(1), int64(1), "ok", int64(1), int64(0)}, nil
	}
	if !strings.HasSuffix(key, ":rate") {
		s.mu.Lock()
		if len(a) >= 12 {
			s.costReserves[key] = append(s.costReserves[key], a[11])
		}
		s.mu.Unlock()
		return []any{int64(1), int64(1), "ok", int64(0), int64(1), int64(0)}, nil
	}
	// RefundRate / AdjustTokens / ReleaseConcurrency
	if len(a[5:]) <= 6 {
		return int64(1), nil
	}
	s.mu.Lock()
	s.routeReserves[key]++
	s.mu.Unlock()
	var expiry int64
	if a[8] != "0" {
		expiry = 1
	}
	return []any{int64(2), int64(1), "ok", int64(0), int64(1), expiry}, nil
}

func newTestAdmission(tb testing.TB, store *delayedQuotaStore) *quota.Admission {
	tb.Helper()
	runner, err := scripts.NewRunner(store, "quota")
	if err != nil {
		tb.Fatal(err)
	}
	return quota.NewAdmission(admission.NewDurable(runner, nil), nil, func() admission.OutagePolicy { return admission.FailClosed }, slog.New(slog.DiscardHandler))
}

func routeAuthority(slugs []string) authority.Authority {
	routeLimits := make(authority.RouteLimits, len(slugs))
	for _, slug := range slugs {
		routeLimits[slug] = authority.AdmissionLimits{
			RequestsPerMinute: new(int64(100)),
			TokensPerMinute:   new(int64(100000)),
			DailyCostLimit:    new("100.00"),
		}
	}
	return authority.Authority{
		ID:       uuid.NewString(),
		LookupID: "keylookup",
		Policy: authority.KeyPolicy{
			RequestsPerMinute: new(int64(100)),
			DailyCostLimit:    new("500.00"),
			RouteLimits:       routeLimits,
		},
	}
}

func TestPageConcurrentAccessRace(t *testing.T) {
	t.Parallel()
	page := NewPage(nil, authority.Authority{}, "openai", "req-1")
	one, ok := rates.ParseCost("1")
	if !ok {
		t.Fatal("parse cost 1 failed")
	}
	two, ok := rates.ParseCost("2")
	if !ok {
		t.Fatal("parse cost 2 failed")
	}
	unit := quota.Bounds{Cost: one, Charge: two}

	const workers = 16
	const perWorker = 50
	var wg sync.WaitGroup
	wg.Add(workers)
	for w := range workers {
		go func(id int) {
			defer wg.Done()
			slug := fmt.Sprintf("route-%d", id%4)
			for range perWorker {
				fact := &events.AttemptFact{}
				page.Answered(slug, func() *events.AttemptFact { return fact })
				page.Spent(slug, unit)
			}
		}(w)
	}
	wg.Wait()

	var totalCost, totalCharge rates.Cost
	for i := range 4 {
		slug := fmt.Sprintf("route-%d", i)
		acct := page.routes[slug]
		if acct == nil || acct.lastRead == nil {
			t.Fatalf("route %s missing account", slug)
		}
		totalCost = totalCost.Add(acct.actual.Cost)
		totalCharge = totalCharge.Add(acct.actual.Charge)
	}
	wantCost, _ := rates.ParseCost(fmt.Sprintf("%d", workers*perWorker))
	wantCharge, _ := rates.ParseCost(fmt.Sprintf("%d", 2*workers*perWorker))
	if totalCost.String() != wantCost.String() || totalCharge.String() != wantCharge.String() {
		t.Fatalf("totals = (%s, %s), want (%s, %s)", totalCost, totalCharge, wantCost, wantCharge)
	}
	page.Settle(t.Context())
}

func TestPageConcurrentAdmitGrowAndBatchedSettle(t *testing.T) {
	t.Parallel()
	const numRoutes = 6
	slugs := make([]string, numRoutes)
	for i := range numRoutes {
		slugs[i] = fmt.Sprintf("route-%d", i)
	}
	store := newDelayedQuotaStore(15 * time.Millisecond)
	adm := newTestAdmission(t, store)
	key := routeAuthority(slugs)
	page := NewPage(adm, key, "", uuid.NewString())

	// Start with unpaid caller reservation so AdmitRoute triggers caller cost upgrade.
	if _, err := page.Reserve(t.Context(), false, quota.ResourceEstimate, time.Minute); err != nil {
		t.Fatalf("Reserve failed: %v", err)
	}

	// 1. Concurrent AdmitRoute across distinct routes must overlap in flight,
	// while concurrent workers targeting the same route and caller cost upgrade must coalesce.
	store.resetOverlap()
	store.mu.Lock()
	clear(store.routeReserves)
	store.mu.Unlock()
	var joinCalls atomic.Int64
	var wg sync.WaitGroup
	// Launch 2 workers per route (12 total) so both distinct-route parallelism
	// and same-route + caller-cost coalescing are exercised simultaneously.
	for i := range numRoutes * 2 {
		wg.Add(1)
		slug := slugs[i%numRoutes]
		go func() {
			defer wg.Done()
			if err := page.AdmitRoute(t.Context(), slug, AdmissionPlan{Free: false}, false, time.Minute, func(*admission.Lease) {
				joinCalls.Add(1)
			}); err != nil {
				t.Errorf("AdmitRoute(%s) failed: %v", slug, err)
			}
		}()
	}
	wg.Wait()

	if got := joinCalls.Load(); got != 1 {
		t.Fatalf("caller cost upgrade join calls = %d, want 1", got)
	}
	if got := store.maxInFlight.Load(); got < 2 {
		t.Fatalf("AdmitRoute max in-flight across distinct routes = %d, want >= 2", got)
	}
	store.mu.Lock()
	if len(store.routeReserves) != numRoutes {
		t.Fatalf("distinct route rate keys = %d, want %d", len(store.routeReserves), numRoutes)
	}
	for k, count := range store.routeReserves {
		if count != 1 {
			t.Fatalf("route %s reserved %d times, want 1 (coalesced)", k, count)
		}
	}
	store.mu.Unlock()

	// 2. Concurrent Grow across distinct routes must overlap in flight,
	// while concurrent Grow on the same route preserves monotonic cumulative totals.
	store.resetOverlap()
	unitCost, _ := rates.ParseCost("1.5")
	unit := quota.Bounds{Cost: unitCost, Charge: unitCost}
	for i := range numRoutes * 2 {
		wg.Add(1)
		slug := slugs[i%numRoutes]
		go func() {
			defer wg.Done()
			route := &routing.Route{Slug: slug, OverallTimeout: 5000}
			if err := page.Grow(t.Context(), route, unit); err != nil {
				t.Errorf("Grow(%s) failed: %v", slug, err)
			}
		}()
	}
	wg.Wait()

	if got := store.maxInFlight.Load(); got < 2 {
		t.Fatalf("Grow max in-flight across distinct routes = %d, want >= 2", got)
	}
	wantReserved, _ := rates.ParseCost("3")
	for _, slug := range slugs {
		acct := page.routes[slug]
		if acct == nil {
			t.Fatalf("missing route account for %s", slug)
		}
		if acct.reserved.Cost.String() != wantReserved.String() {
			t.Fatalf("route %s reserved cost = %s, want %s", slug, acct.reserved.Cost, wantReserved)
		}
	}

	// Mark half the routes as dispatched (with one billing-uncertain) and leave half undispatched.
	spent, _ := rates.ParseCost("0.75")
	for i, slug := range slugs {
		if i < numRoutes/2 {
			uncertain := i == 0
			fact := &events.AttemptFact{BillingUncertain: uncertain}
			page.Answered(slug, func() *events.AttemptFact { return fact })
			page.Spent(slug, quota.Bounds{Cost: spent, Charge: spent})
		}
	}

	// 3. Settle must batch dispatched leases in one SettleKeys call and undispatched in one SettleKeys call.
	store.mu.Lock()
	pipelinesBefore := store.pipelineCalls
	store.mu.Unlock()

	page.Settle(t.Context())

	store.mu.Lock()
	settlePipelines := store.pipelineCalls - pipelinesBefore
	store.mu.Unlock()

	if settlePipelines != 2 {
		t.Fatalf("Settle pipeline round-trips = %d, want 2 (1 dispatched batch + 1 undispatched batch)", settlePipelines)
	}
}

func BenchmarkPageConcurrentAdmitGrowSettle(b *testing.B) {
	const workers = 12
	slugs := make([]string, workers)
	routes := make([]*routing.Route, workers)
	for i := range workers {
		slugs[i] = fmt.Sprintf("route-%d", i)
		routes[i] = &routing.Route{Slug: slugs[i], OverallTimeout: 5000}
	}
	key := routeAuthority(slugs)
	unitCost, _ := rates.ParseCost("1")
	unit := quota.Bounds{Cost: unitCost, Charge: unitCost}

	b.ResetTimer()
	for range b.N {
		store := newDelayedQuotaStore(5 * time.Millisecond)
		adm := newTestAdmission(b, store)
		page := NewPage(adm, key, "", uuid.NewString())
		if _, err := page.Reserve(b.Context(), true, quota.ResourceEstimate, time.Minute); err != nil {
			b.Fatalf("Reserve failed: %v", err)
		}
		var wg sync.WaitGroup
		wg.Add(workers)
		for i := range workers {
			go func(idx int) {
				defer wg.Done()
				if err := page.AdmitRoute(b.Context(), slugs[idx], AdmissionPlan{Free: false}, false, time.Minute, func(*admission.Lease) {}); err != nil {
					b.Errorf("AdmitRoute failed: %v", err)
					return
				}
				if err := page.Grow(b.Context(), routes[idx], unit); err != nil {
					b.Errorf("Grow failed: %v", err)
					return
				}
				fact := &events.AttemptFact{}
				page.Answered(slugs[idx], func() *events.AttemptFact { return fact })
				page.Spent(slugs[idx], unit)
			}(i)
		}
		wg.Wait()
		page.Settle(b.Context())
	}
}
