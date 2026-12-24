package code

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/tyk-swe/olp/internal/gateway/quota"
	"github.com/tyk-swe/olp/internal/limits"
	"github.com/tyk-swe/olp/internal/limits/admission"
	"github.com/tyk-swe/olp/internal/limits/scripts"
	"github.com/tyk-swe/olp/internal/routing"
)

type paidAdmissionCommander struct {
	mu            sync.Mutex
	doCalls       int
	pipelineCalls int
	pipelineSizes []int
	denyOwner     string
	failOwner     string
	costHeld      map[string]int
	rateHeld      map[string]int
}

func (c *paidAdmissionCommander) Do(_ context.Context, args ...string) (any, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.doCalls++
	return c.execLocked(args)
}

func (c *paidAdmissionCommander) Pipeline(_ context.Context, cmds ...[]string) ([]any, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.pipelineCalls++
	c.pipelineSizes = append(c.pipelineSizes, len(cmds))
	replies := make([]any, len(cmds))
	for i, cmd := range cmds {
		val, err := c.execLocked(cmd)
		if err != nil {
			replies[i] = err
		} else {
			replies[i] = val
		}
	}
	return replies, nil
}

func (c *paidAdmissionCommander) execLocked(args []string) (any, error) {
	if len(args) < 4 {
		return nil, errors.New("unexpected command")
	}
	key := args[3]
	switch {
	case strings.HasSuffix(key, ":pending"):
		if c.costHeld != nil && c.costHeld[hashTag(key)] > 0 {
			c.costHeld[hashTag(key)]--
		}
		return []any{int64(1), int64(1), "ok", int64(1), int64(0)}, nil
	case strings.HasSuffix(key, ":day"):
		if c.failOwner != "" && strings.Contains(key, strings.ReplaceAll(c.failOwner, "-", "")) {
			return nil, errors.New("valkey unavailable")
		}
		if c.denyOwner != "" && strings.Contains(key, strings.ReplaceAll(c.denyOwner, "-", "")) {
			return []any{int64(1), int64(0), string(limits.DimensionDailyCost), int64(5000), int64(1), int64(1)}, nil
		}
		if c.costHeld != nil {
			c.costHeld[hashTag(key)]++
		}
		return []any{int64(1), int64(1), "ok", int64(0), int64(1), int64(1)}, nil
	case strings.HasSuffix(key, ":concurrency"):
		return int64(1), nil
	case strings.HasSuffix(key, ":rate") && len(args) >= 12:
		if c.rateHeld != nil {
			c.rateHeld[key]++
		}
		var expiry int64
		if args[8] != "0" {
			expiry = 1
		}
		return []any{int64(2), int64(1), "ok", int64(0), int64(5), expiry}, nil
	case strings.HasSuffix(key, ":rate"):
		if c.rateHeld != nil {
			c.rateHeld[key]--
		}
		return int64(1), nil
	default:
		return int64(1), nil
	}
}

func hashTag(key string) string {
	start := strings.IndexByte(key, '{')
	end := strings.IndexByte(key, '}')
	if start >= 0 && end > start {
		return key[start+1 : end]
	}
	return key
}

func (c *paidAdmissionCommander) roundTrips() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.doCalls + c.pipelineCalls
}

func (c *paidAdmissionCommander) resetCounts() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.doCalls = 0
	c.pipelineCalls = 0
	c.pipelineSizes = nil
}

func newTestPaidAdmission(tb testing.TB, cmd scripts.Commander) *quota.Admission {
	tb.Helper()
	runner, err := scripts.NewRunner(cmd, "olp:test")
	if err != nil {
		tb.Fatal(err)
	}
	return quota.NewAdmission(admission.NewDurable(runner, nil), nil, func() admission.OutagePolicy { return admission.FailClosed }, slog.New(slog.DiscardHandler))
}

func BenchmarkPaidCodeCapAdmissionAndFinish(b *testing.B) {
	cmd := &paidAdmissionCommander{}
	adm := newTestPaidAdmission(b, cmd)
	var costChecks, pendingChecks atomic.Int64
	adm.CostAccountingReady = func(context.Context) error {
		costChecks.Add(1)
		return nil
	}
	adm.PendingCostAccountingReady = func(context.Context, string) error {
		pendingChecks.Add(1)
		return nil
	}
	adm.PendingCostOwnersReady = func(context.Context, []string) error {
		pendingChecks.Add(1)
		return nil
	}
	f := &Forwarder{admission: adm, ledger: &fakeCodeLedger{}, log: slog.New(slog.DiscardHandler), now: time.Now}
	providerID := uuid.NewString()
	slotID := uuid.NewString()
	credID := uuid.NewString()
	credVer := 1
	provider := routing.Provider{
		ID:     providerID,
		Limits: &routing.Limits{DailyCostLimit: new("100")},
	}
	slot := routing.Slot{
		ID:                slotID,
		CredentialID:      &credID,
		CredentialVersion: &credVer,
		Supply:            routing.Supply{DailyCostLimit: new("50")},
	}
	caps := quota.AttemptCaps(&routing.Route{}, &provider, &slot)
	owners := caps[1:]
	// Build a key lease request to settle alongside supply leases.
	keyReq := admission.Request{
		Lookup:   "key_bench",
		LeaseTTL: time.Minute,
		Rate:     admission.RateLimits{RequestsPerMinute: new(int64(100)), MaxConcurrency: new(int64(10))},
		Cost:     limits.Budget(limits.Owner{ID: uuid.NewString(), Kind: limits.OwnerKey, Basis: limits.BasisCost}, new("100"), nil, nil, "").Holding("0.10", uuid.NewString()),
	}
	ctx := b.Context()
	cmd.resetCounts()
	costChecks.Store(0)
	pendingChecks.Store(0)
	var totalRoundTrips int
	b.ResetTimer()
	for b.Loop() {
		hold := quota.CostReservation{Amount: "0.10", Charge: "0.10", RequestID: uuid.NewString()}
		keyLease, err := adm.Reserve(ctx, keyReq)
		if err != nil {
			b.Fatal(err)
		}
		before := cmd.roundTrips()
		supplyLeases, err := f.reservePaidCaps(ctx, owners, hold)
		if err != nil {
			b.Fatal(err)
		}
		keyLease.SetActualCost("0.05", "0.05")
		for _, l := range supplyLeases {
			l.SetActualCost("0.05", "0.05")
		}
		attempt := &paidAttempt{
			forwarder:    f,
			lease:        keyLease,
			supplyLeases: supplyLeases,
			end:          attemptResult{dispatched: false},
			provider:     routing.Provider{ID: providerID},
			slot:         routing.Slot{ID: slotID, CredentialID: &credID, CredentialVersion: &credVer},
			started:      time.Now(),
		}
		attempt.finish(ctx)
		totalRoundTrips += cmd.roundTrips() - before
	}
	b.StopTimer()
	b.ReportMetric(float64(totalRoundTrips)/float64(b.N), "valkey-roundtrips/op")
	b.ReportMetric(float64(costChecks.Load())/float64(b.N), "cost-checks/op")
	b.ReportMetric(float64(pendingChecks.Load())/float64(b.N), "pending-checks/op")
}

func TestReservePaidCapsBatchesAccountingAndValkey(t *testing.T) {
	t.Parallel()

	cmd := &paidAdmissionCommander{costHeld: map[string]int{}}
	adm := newTestPaidAdmission(t, cmd)
	var costChecks, singlePendingChecks, batchPendingChecks int
	var seenOwners []string
	adm.CostAccountingReady = func(context.Context) error {
		costChecks++
		return nil
	}
	adm.PendingCostAccountingReady = func(context.Context, string) error {
		singlePendingChecks++
		return nil
	}
	adm.PendingCostOwnersReady = func(_ context.Context, ids []string) error {
		batchPendingChecks++
		seenOwners = append(seenOwners, ids...)
		return nil
	}
	f := &Forwarder{admission: adm, log: slog.New(slog.DiscardHandler), now: time.Now}
	providerID := uuid.NewString()
	slotID := uuid.NewString()
	provider := routing.Provider{ID: providerID, Limits: &routing.Limits{DailyCostLimit: new("100")}}
	slot := routing.Slot{ID: slotID, Supply: routing.Supply{DailyCostLimit: new("50")}}
	caps := quota.AttemptCaps(&routing.Route{}, &provider, &slot)
	// Include uncapped route owner (caps[0].Limits == nil) to verify filtering.
	hold := quota.CostReservation{Amount: "0.10", Charge: "0.10", RequestID: uuid.NewString()}

	leases, err := f.reservePaidCaps(t.Context(), caps[:], hold)
	if err != nil {
		t.Fatalf("reservePaidCaps() error = %v", err)
	}
	if len(leases) != 2 {
		t.Fatalf("len(leases) = %d, want 2", len(leases))
	}
	if costChecks != 1 || singlePendingChecks != 0 || batchPendingChecks != 1 {
		t.Fatalf("checks = cost:%d single:%d batch:%d, want 1, 0, 1", costChecks, singlePendingChecks, batchPendingChecks)
	}
	if len(seenOwners) != 2 || seenOwners[0] != providerID || seenOwners[1] != slotID {
		t.Fatalf("CheckPendingCostOwners ids = %v, want [%s %s]", seenOwners, providerID, slotID)
	}
	if cmd.doCalls != 0 || cmd.pipelineCalls != 1 || len(cmd.pipelineSizes) != 1 || cmd.pipelineSizes[0] != 2 {
		t.Fatalf("Valkey calls = do:%d pipeline:%d sizes:%v, want do:0 pipeline:1 sizes:[2]", cmd.doCalls, cmd.pipelineCalls, cmd.pipelineSizes)
	}
}

func TestReservePaidCapsRefusalCodesAndPartialRefund(t *testing.T) {
	t.Parallel()

	providerID := uuid.NewString()
	slotID := uuid.NewString()
	provider := routing.Provider{ID: providerID, Limits: &routing.Limits{DailyCostLimit: new("100")}}
	slot := routing.Slot{ID: slotID, Supply: routing.Supply{DailyCostLimit: new("50")}}
	caps := quota.AttemptCaps(&routing.Route{}, &provider, &slot)
	owners := caps[1:]
	hold := quota.CostReservation{Amount: "0.10", Charge: "0.10", RequestID: uuid.NewString()}

	t.Run("budget exhausted returns 429 and refunds partial holds", func(t *testing.T) {
		t.Parallel()
		cmd := &paidAdmissionCommander{denyOwner: slotID, costHeld: map[string]int{}}
		adm := newTestPaidAdmission(t, cmd)
		f := &Forwarder{admission: adm, log: slog.New(slog.DiscardHandler), now: time.Now}
		leases, err := f.reservePaidCaps(t.Context(), owners, hold)
		if leases != nil {
			t.Fatalf("leases = %v, want nil on failure", leases)
		}
		if err == nil || !strings.Contains(err.Error(), "code_budget_exhausted") {
			t.Fatalf("err = %v, want code_budget_exhausted", err)
		}
		for key, count := range cmd.costHeld {
			if count != 0 {
				t.Errorf("partial cost hold not refunded for %s: %d", key, count)
			}
		}
	})

	t.Run("backend error returns 503 code_limits_unavailable and refunds partial holds", func(t *testing.T) {
		t.Parallel()
		cmd := &paidAdmissionCommander{failOwner: slotID, costHeld: map[string]int{}}
		adm := newTestPaidAdmission(t, cmd)
		f := &Forwarder{admission: adm, log: slog.New(slog.DiscardHandler), now: time.Now}
		leases, err := f.reservePaidCaps(t.Context(), owners, hold)
		if leases != nil {
			t.Fatalf("leases = %v, want nil on failure", leases)
		}
		if err == nil || !strings.Contains(err.Error(), "code_limits_unavailable") {
			t.Fatalf("err = %v, want code_limits_unavailable", err)
		}
		for key, count := range cmd.costHeld {
			if count != 0 {
				t.Errorf("partial cost hold not refunded for %s: %d", key, count)
			}
		}
	})

	t.Run("pending cost accounting failure returns 503 without Valkey call", func(t *testing.T) {
		t.Parallel()
		cmd := &paidAdmissionCommander{costHeld: map[string]int{}}
		adm := newTestPaidAdmission(t, cmd)
		adm.PendingCostOwnersReady = func(context.Context, []string) error { return errors.New("pending") }
		f := &Forwarder{admission: adm, log: slog.New(slog.DiscardHandler), now: time.Now}
		leases, err := f.reservePaidCaps(t.Context(), owners, hold)
		if leases != nil || err == nil || !strings.Contains(err.Error(), "code_cost_accounting_incomplete") {
			t.Fatalf("got (%v, %v), want code_cost_accounting_incomplete", leases, err)
		}
		if cmd.roundTrips() != 0 {
			t.Fatalf("Valkey round trips = %d, want 0", cmd.roundTrips())
		}
	})

	t.Run("not ready returns 503 code_limits_unavailable", func(t *testing.T) {
		t.Parallel()
		adm := quota.NewAdmission(nil, nil, nil, slog.New(slog.DiscardHandler))
		f := &Forwarder{admission: adm, log: slog.New(slog.DiscardHandler), now: time.Now}
		leases, err := f.reservePaidCaps(t.Context(), owners, hold)
		if leases != nil || err == nil || !strings.Contains(err.Error(), "code_limits_unavailable") {
			t.Fatalf("got (%v, %v), want code_limits_unavailable", leases, err)
		}
	})
}

func TestPaidAttemptFinishBatchesSupplyAndKeyLeases(t *testing.T) {
	t.Parallel()

	cmd := &paidAdmissionCommander{costHeld: map[string]int{}, rateHeld: map[string]int{}}
	adm := newTestPaidAdmission(t, cmd)
	f := &Forwarder{admission: adm, ledger: &fakeCodeLedger{}, log: slog.New(slog.DiscardHandler), now: time.Now}
	providerID := uuid.NewString()
	slotID := uuid.NewString()
	credID := uuid.NewString()
	credVer := 1
	provider := routing.Provider{ID: providerID, Limits: &routing.Limits{DailyCostLimit: new("100")}}
	slot := routing.Slot{ID: slotID, CredentialID: &credID, CredentialVersion: &credVer, Supply: routing.Supply{DailyCostLimit: new("50")}}
	caps := quota.AttemptCaps(&routing.Route{}, &provider, &slot)
	keyReq := admission.Request{
		Lookup:   "key_finish",
		LeaseTTL: time.Minute,
		Rate:     admission.RateLimits{RequestsPerMinute: new(int64(100)), MaxConcurrency: new(int64(10))},
		Cost:     limits.Budget(limits.Owner{ID: uuid.NewString(), Kind: limits.OwnerKey, Basis: limits.BasisCost}, new("100"), nil, nil, "").Holding("0.10", uuid.NewString()),
	}
	keyLease, err := adm.Reserve(t.Context(), keyReq)
	if err != nil {
		t.Fatal(err)
	}
	supplyLeases, err := f.reservePaidCaps(t.Context(), caps[1:], quota.CostReservation{Amount: "0.10", Charge: "0.10", RequestID: uuid.NewString()})
	if err != nil {
		t.Fatal(err)
	}
	cmd.resetCounts()

	attempt := &paidAttempt{
		forwarder:    f,
		lease:        keyLease,
		supplyLeases: supplyLeases,
		end:          attemptResult{dispatched: false},
		provider:     provider,
		slot:         slot,
		started:      time.Now(),
	}
	attempt.finish(t.Context())

	// All 2 supply cost leases + 1 key cost + 1 key rate refund must execute in 1 Pipeline round trip.
	if cmd.doCalls != 0 || cmd.pipelineCalls != 1 || len(cmd.pipelineSizes) != 1 || cmd.pipelineSizes[0] != 4 {
		t.Fatalf("finish Valkey calls = do:%d pipeline:%d sizes:%v, want do:0 pipeline:1 sizes:[4]", cmd.doCalls, cmd.pipelineCalls, cmd.pipelineSizes)
	}
	for key, count := range cmd.costHeld {
		if count != 0 {
			t.Errorf("unreleased cost hold for %s: %d", key, count)
		}
	}
	for key, count := range cmd.rateHeld {
		if count != 0 {
			t.Errorf("unreleased rate hold for %s: %d", key, count)
		}
	}
}
