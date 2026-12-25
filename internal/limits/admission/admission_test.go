package admission

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/tyk-swe/olp/internal/limits"
	"github.com/tyk-swe/olp/internal/limits/scripts"
	"github.com/tyk-swe/olp/internal/platform/coordination"
)

const (
	owner     = "0192cf87-d4ab-7f2e-a8b1-c2d3e4f50607"
	requestID = "0192CF87-D4AB-7F2E-A8B1-C2D3E4F50608"
)

var (
	costGranted = []any{int64(1), int64(1), "ok", int64(0), int64(20_000), int64(24_000)}
	costSettled = []any{int64(1), int64(1), "ok", int64(1), int64(0)}
	rateGranted = []any{int64(2), int64(1), "ok", int64(0), int64(5), int64(0)}
)

type answer struct {
	value any
	err   error
}

type server struct {
	mu            sync.Mutex
	asked         [][]string
	pipelineSizes []int
	answers       map[string]answer
}

func touched(args []string) string {
	switch {
	case len(args) < 4:
		return ""
	case strings.HasSuffix(args[3], ":pending"):
		return "settle_cost"
	case strings.HasSuffix(args[3], ":day"):
		return "reserve_cost"
	case strings.HasSuffix(args[3], ":concurrency"):
		return "release_concurrency"
	case strings.HasSuffix(args[3], ":rate") && len(args) >= 12:
		return "reserve_rate"
	case strings.HasSuffix(args[3], ":rate") && args[2] == "1":
		return "reconcile_rate"
	case strings.HasSuffix(args[3], ":rate"):
		return "refund_rate"
	}
	return ""
}

func (s *server) Do(_ context.Context, args ...string) (any, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.asked = append(s.asked, slices.Clone(args))
	found, ok := s.answers[touched(args)]
	if !ok {
		return nil, &coordination.CommandError{Cause: errors.New("connection refused")}
	}
	return found.value, found.err
}

func (s *server) Pipeline(ctx context.Context, commands ...[]string) ([]any, error) {
	s.mu.Lock()
	s.pipelineSizes = append(s.pipelineSizes, len(commands))
	s.mu.Unlock()
	replies := make([]any, len(commands))
	for index, command := range commands {
		value, err := s.Do(ctx, command...)
		replies[index] = value
		if err != nil {
			replies[index] = err
		}
	}
	return replies, nil
}

func (s *server) sent(name string) [][]string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.DeleteFunc(slices.Clone(s.asked), func(args []string) bool { return touched(args) != name })
}

func (s *server) pipelines() []int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.pipelineSizes)
}

func limiterOn(t *testing.T, client scripts.Commander) *Limiter {
	t.Helper()
	runner, err := scripts.NewRunner(client, "olp:test")
	if err != nil {
		t.Fatal(err)
	}
	return NewDurable(runner, nil)
}

func costRequest(basis limits.Basis, rate bool) Request {
	budget := limits.Budget(limits.Owner{ID: owner, Kind: limits.OwnerKey, Basis: basis}, new("10"), nil, nil, "")
	r := Request{Lookup: "lookup_one_abc", LeaseTTL: 5 * time.Second, Cost: budget.Holding("0.25", requestID)}
	if rate {
		r.Rate.RequestsPerMinute = new(int64(10))
	}
	return r
}

func TestChargeBasisSettlesItsOwnReservation(t *testing.T) {
	t.Parallel()
	inner := &server{answers: map[string]answer{"reserve_cost": {value: costGranted}, "settle_cost": {value: costSettled}}}
	lease, err := limiterOn(t, inner).Reserve(t.Context(), costRequest(limits.BasisCharge, false))
	if err != nil {
		t.Fatalf("Reserve: %v", err)
	}
	if err := lease.GrowCost(t.Context(), "0.3", "0.7", requestID, time.Second); err != nil {
		t.Fatalf("GrowCost: %v", err)
	}
	lease.SetActualCost("0.25", "0.55")
	if err := lease.Settle(t.Context(), nil); err != nil {
		t.Fatalf("Settle: %v", err)
	}
	reserved, settled := inner.sent("reserve_cost"), inner.sent("settle_cost")
	if len(reserved) != 2 || len(settled) != 1 {
		t.Fatalf("reserved %d times and settled %d times, want 2 and 1", len(reserved), len(settled))
	}
	if grown := strings.Join(reserved[1], " "); !strings.Contains(grown, ":charge:pending") || !strings.Contains(grown, " 0.7 ") {
		t.Fatalf("the estimate grew on %q, want the charge amount on the charge keys", grown)
	}
	if actual := strings.Join(settled[0], " "); !strings.Contains(actual, ":charge:pending") || !strings.Contains(actual, " 0.55 ") {
		t.Fatalf("the actual settled %q, want the charge amount on the charge keys", actual)
	}
}

func tokenCostRequest() Request {
	budget := limits.Budget(limits.Owner{ID: owner, Kind: limits.OwnerKey, Basis: limits.BasisCost}, new("10"), nil, nil, "")
	return Request{Lookup: "lookup_one_abc", LeaseTTL: 5 * time.Second, Rate: RateLimits{TokensPerMinute: new(int64(1000)), Tokens: 40}, Cost: budget.Holding("0.25", requestID)}
}

func TestSettleChargesTokensAboveTheEstimate(t *testing.T) {
	t.Parallel()
	inner := &server{answers: map[string]answer{"reserve_cost": {value: costGranted}, "reserve_rate": {value: rateGranted}, "reconcile_rate": {value: costSettled}, "settle_cost": {value: costSettled}}}
	lease, err := limiterOn(t, inner).Reserve(t.Context(), tokenCostRequest())
	if err != nil {
		t.Fatalf("Reserve: %v", err)
	}
	if err := lease.Settle(t.Context(), new(int64(70))); err != nil {
		t.Fatalf("Settle: %v", err)
	}
	reconciled := inner.sent("reconcile_rate")
	if len(reconciled) != 1 || !strings.Contains(strings.Join(reconciled[0], " "), " 30 ") {
		t.Fatalf("settling 70 actual tokens on a 40 token estimate reconciled %v, want the 30 above the estimate charged once", reconciled)
	}
	if got := inner.sent("refund_rate"); len(got) != 0 {
		t.Fatalf("a settled request was refunded %d times, want its consumption kept", len(got))
	}
}

func TestReserveRejectsBypassableLimits(t *testing.T) {
	t.Parallel()
	base := func() Request {
		return Request{
			Lookup: "lookup_one_abc", LeaseTTL: 5 * time.Second,
			Rate: RateLimits{RequestsPerMinute: new(int64(10)), TokensPerMinute: new(int64(1000)), MaxConcurrency: new(int64(10)), Tokens: 5},
			Cost: limits.Budget(limits.Owner{ID: owner, Kind: limits.OwnerKey}, new("10"), nil, new("100"), ""),
		}
	}
	reserve := func(r Request) error {
		_, err := limiterOn(t, &server{answers: map[string]answer{"reserve_cost": {value: costGranted}, "reserve_rate": {value: []any{int64(2), int64(1), "ok", int64(0), int64(5), int64(1)}}}}).Reserve(t.Context(), r)
		return err
	}
	accepted := append([]Request{base()}, func() []Request {
		connection, slot, split := base(), base(), base()
		connection.Lookup, slot.Lookup = limits.ConnectionLookup(owner), limits.SlotLookup(owner)
		split.Rate.InputTokensPerMinute, split.Rate.OutputTokensPerMinute = new(int64(600)), new(int64(400))
		split.Rate.InputTokens, split.Rate.OutputTokens = 3, 2
		return []Request{connection, slot, split}
	}()...)
	for _, request := range accepted {
		if err := reserve(request); err != nil {
			t.Fatalf("Reserve rejected the lookup %q: %v", request.Lookup, err)
		}
	}
	for _, test := range []struct {
		name   string
		mutate func(*Request)
	}{
		{"zero requests per minute", func(r *Request) { r.Rate.RequestsPerMinute = new(int64(0)) }},
		{"negative tokens per minute", func(r *Request) { r.Rate.TokensPerMinute = new(int64(-1)) }},
		{"negative input tokens per minute", func(r *Request) {
			r.Rate.InputTokensPerMinute, r.Rate.InputTokens = new(int64(-1)), 5
		}},
		{"negative output tokens per minute", func(r *Request) {
			r.Rate.OutputTokensPerMinute, r.Rate.InputTokens, r.Rate.OutputTokens = new(int64(-1)), 0, 5
		}},
		{"split input above the request", func(r *Request) {
			r.Rate.InputTokensPerMinute, r.Rate.InputTokens = new(int64(100)), 6
		}},
		{"split output above the request", func(r *Request) {
			r.Rate.OutputTokensPerMinute, r.Rate.OutputTokens = new(int64(100)), 6
		}},
		{"negative requested input tokens", func(r *Request) { r.Rate.InputTokens = -1 }},
		{"negative requested tokens", func(r *Request) { r.Rate.Tokens = -1 }},
		{"no tokens requested under a token limit", func(r *Request) { r.Rate.Tokens = 0 }},
		{"concurrency beyond the Lua range", func(r *Request) { r.Rate.MaxConcurrency = new(limits.MaxCounter + 1) }},
		{"requested tokens beyond the Lua range", func(r *Request) { r.Rate.Tokens = limits.MaxCounter + 1 }},
		{"zero lease TTL", func(r *Request) { r.LeaseTTL = 0 }},
		{"sub-millisecond lease TTL", func(r *Request) { r.LeaseTTL = 999 * time.Microsecond }},
		{"lookup with a hash tag", func(r *Request) { r.Lookup = "bad}{slot" }},
		{"lookup too short", func(r *Request) { r.Lookup = "short" }},
		{"lookup too long", func(r *Request) { r.Lookup = strings.Repeat("a", 41) }},
		{"lookup with a dash", func(r *Request) { r.Lookup = "lookup-one-abc" }},
		{"cost owner that is not a UUID", func(r *Request) { r.Cost.Owner.ID = "not-a-uuid" }},
		{"zero daily cost limit", func(r *Request) { r.Cost.Daily = new("0.000") }},
		{"negative monthly cost limit", func(r *Request) { r.Cost.Monthly = new("-1") }},
		{"cost limit in scientific notation", func(r *Request) { r.Cost.Daily = new("1e3") }},
		{"an estimate without the request it is accounted under", func(r *Request) { r.Cost.Estimate = &limits.Estimate{Amount: "1"} }},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			request := base()
			test.mutate(&request)
			if _, invalid := errors.AsType[*limits.InvalidRequestError](reserve(request)); !invalid {
				t.Fatalf("Reserve accepted %+v", request)
			}
		})
	}
}

func TestSettleSkipsZeroDeltaAdjustTokens(t *testing.T) {
	t.Parallel()
	inner := &server{answers: map[string]answer{
		"reserve_cost":   {value: costGranted},
		"reserve_rate":   {value: rateGranted},
		"reconcile_rate": {value: costSettled},
	}}
	lease, err := limiterOn(t, inner).Reserve(t.Context(), tokenCostRequest())
	if err != nil {
		t.Fatalf("Reserve: %v", err)
	}
	if err := lease.Settle(t.Context(), new(int64(25))); err != nil {
		t.Fatalf("Settle below estimate: %v", err)
	}
	if got := len(inner.sent("reconcile_rate")); got != 0 {
		t.Fatalf("sent %d reconcile_rate calls for zero-delta settle, want 0", got)
	}
	if err := lease.Settle(t.Context(), new(int64(-1))); err == nil {
		t.Fatal("negative actual tokens accepted")
	}
}

func TestJoinedLeasesPipelineSettleAndRefund(t *testing.T) {
	t.Parallel()
	rateWithConcurrency := []any{int64(2), int64(1), "ok", int64(0), int64(5), int64(1)}
	answers := map[string]answer{
		"reserve_cost":        {value: costGranted},
		"reserve_rate":        {value: rateWithConcurrency},
		"reconcile_rate":      {value: costSettled},
		"release_concurrency": {value: int64(1)},
		"settle_cost":         {value: costSettled},
		"refund_rate":         {value: costSettled},
	}
	makeReq := func(lookup string) Request {
		budget := limits.Budget(limits.Owner{ID: owner, Kind: limits.OwnerKey}, new("10"), nil, nil, "")
		return Request{
			Lookup:   lookup,
			LeaseTTL: 5 * time.Second,
			Rate:     RateLimits{TokensPerMinute: new(int64(1000)), MaxConcurrency: new(int64(5)), Tokens: 40},
			Cost:     budget.Holding("0.25", requestID),
		}
	}

	t.Run("settle pipelines cleanup and cost settlement across joined leases", func(t *testing.T) {
		t.Parallel()
		inner := &server{answers: answers}
		lim := limiterOn(t, inner)
		l1, err := lim.Reserve(t.Context(), makeReq("lookup_one_abc"))
		if err != nil {
			t.Fatal(err)
		}
		l2, err := lim.Reserve(t.Context(), makeReq("lookup_two_abc"))
		if err != nil {
			t.Fatal(err)
		}
		l1.Join(l2)
		l1.SetActualCost("0.15", "0.15")
		if err := l1.Settle(t.Context(), new(int64(70))); err != nil {
			t.Fatalf("Settle: %v", err)
		}
		if got := inner.pipelines(); !slices.Equal(got, []int{6}) {
			t.Fatalf("pipeline batches = %v, want [6]", got)
		}
	})

	t.Run("refund pipelines all releases across multiple independent leases", func(t *testing.T) {
		t.Parallel()
		inner := &server{answers: answers}
		lim := limiterOn(t, inner)
		l1, err := lim.Reserve(t.Context(), makeReq("lookup_one_abc"))
		if err != nil {
			t.Fatal(err)
		}
		l2, err := lim.Reserve(t.Context(), makeReq("lookup_two_abc"))
		if err != nil {
			t.Fatal(err)
		}
		if err := RefundAll(t.Context(), l1, l2); err != nil {
			t.Fatalf("RefundAll: %v", err)
		}
		if got := inner.pipelines(); !slices.Equal(got, []int{4}) {
			t.Fatalf("pipeline batches = %v, want [4]", got)
		}
	})

	t.Run("reserve all pipelines cost and rate reservations across boundaries", func(t *testing.T) {
		t.Parallel()
		inner := &server{answers: answers}
		lim := limiterOn(t, inner)
		leases, failIdx, err := lim.ReserveAll(t.Context(), []Request{makeReq("lookup_one_abc"), makeReq("lookup_two_abc")})
		if err != nil || failIdx != -1 || len(leases) != 2 {
			t.Fatalf("ReserveAll = (%d, %d, %v), want 2 leases", len(leases), failIdx, err)
		}
		if got := inner.pipelines(); !slices.Equal(got, []int{2, 2}) {
			t.Fatalf("pipeline batches = %v, want [2 2]", got)
		}
	})
}

func TestGrowCostHonorsSoftTotalBudget(t *testing.T) {
	t.Parallel()
	for _, soft := range []bool{false, true} {
		s := &server{answers: map[string]answer{"reserve_cost": {value: costGranted}}}
		req := costRequest(limits.BasisCost, false)
		req.Cost.Daily, req.Cost.Total = nil, new("10")
		req.Cost.Soft = soft
		lease, err := limiterOn(t, s).Reserve(t.Context(), req)
		if err != nil {
			t.Fatal(err)
		}
		s.answers["reserve_cost"] = answer{value: []any{int64(1), int64(0), "total_cost_estimate", int64(1000), int64(0), int64(0)}}
		err = lease.GrowCost(t.Context(), "11", "11", requestID, time.Second)
		if soft && err != nil {
			t.Fatalf("soft total blocked cost growth: %v", err)
		}
		if !soft {
			if exceeded, ok := errors.AsType[*limits.ExceededError](err); !ok || exceeded.Dimension != limits.DimensionTotalCost {
				t.Fatalf("hard total should reject cost growth, got %v", err)
			}
		}
	}
}

type recordingSyncer struct {
	mu    sync.Mutex
	calls map[string]int
	errs  map[string]error
}

func (r *recordingSyncer) SyncOwner(_ context.Context, ownerID string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.calls == nil {
		r.calls = map[string]int{}
	}
	r.calls[ownerID]++
	return r.errs[ownerID]
}

func TestRepairCostBatchDeduplicatesOwners(t *testing.T) {
	t.Parallel()
	const otherOwner = "0192cf87-d4ab-7f2e-a8b1-c2d3e4f50609"
	durableMissing := []any{int64(1), int64(-1), "uninitialized_durable_cost_state", int64(0), int64(0), int64(0)}

	makeCostReq := func(ownerID string, basis limits.Basis) Request {
		budget := limits.Budget(limits.Owner{ID: ownerID, Kind: limits.OwnerKey, Basis: basis}, new("10"), nil, nil, "")
		return Request{Lookup: "lookup_one_abc", LeaseTTL: 5 * time.Second, Cost: budget}
	}

	t.Run("syncs each missing owner once and retries all entries", func(t *testing.T) {
		t.Parallel()
		var attempt int
		var mu sync.Mutex
		client := &scriptedBatchServer{
			handle: func(commands [][]string) []any {
				mu.Lock()
				attempt++
				cur := attempt
				mu.Unlock()
				replies := make([]any, len(commands))
				for i := range commands {
					if cur == 1 {
						replies[i] = durableMissing
					} else {
						replies[i] = costGranted
					}
				}
				return replies
			},
		}
		runner, err := scripts.NewRunner(client, "olp:test")
		if err != nil {
			t.Fatal(err)
		}
		syncer := &recordingSyncer{}
		lim := NewDurable(runner, syncer)

		reqs := []Request{
			makeCostReq(owner, limits.BasisCost),
			makeCostReq(owner, limits.BasisCharge),
			makeCostReq(otherOwner, limits.BasisCost),
			makeCostReq(owner, limits.BasisCost),
		}
		leases, failIdx, err := lim.ReserveAll(t.Context(), reqs)
		if err != nil || failIdx != -1 || len(leases) != 4 {
			t.Fatalf("ReserveAll = (%d, %d, %v), want 4 leases", len(leases), failIdx, err)
		}
		if got := syncer.calls[owner]; got != 1 {
			t.Fatalf("SyncOwner(%s) calls = %d, want 1", owner, got)
		}
		if got := syncer.calls[otherOwner]; got != 1 {
			t.Fatalf("SyncOwner(%s) calls = %d, want 1", otherOwner, got)
		}
	})

	t.Run("reuses sync error across duplicate entries without resyncing", func(t *testing.T) {
		t.Parallel()
		syncFailure := errors.New("sync boom")
		var retryCount int
		client := &scriptedBatchServer{
			handle: func(commands [][]string) []any {
				retryCount++
				replies := make([]any, len(commands))
				for i := range commands {
					if retryCount == 1 {
						replies[i] = durableMissing
					} else {
						replies[i] = costGranted
					}
				}
				return replies
			},
		}
		runner, err := scripts.NewRunner(client, "olp:test")
		if err != nil {
			t.Fatal(err)
		}
		syncer := &recordingSyncer{errs: map[string]error{owner: syncFailure}}
		lim := NewDurable(runner, syncer)

		reqs := []Request{
			makeCostReq(owner, limits.BasisCost),
			makeCostReq(owner, limits.BasisCharge),
			makeCostReq(otherOwner, limits.BasisCost),
		}
		_, failIdx, err := lim.ReserveAll(t.Context(), reqs)
		if !errors.Is(err, syncFailure) || failIdx != 0 {
			t.Fatalf("ReserveAll = (failIdx=%d, err=%v), want (0, %v)", failIdx, err, syncFailure)
		}
		if got := syncer.calls[owner]; got != 1 {
			t.Fatalf("SyncOwner(%s) calls = %d, want 1", owner, got)
		}
		if got := syncer.calls[otherOwner]; got != 1 {
			t.Fatalf("SyncOwner(%s) calls = %d, want 1", otherOwner, got)
		}
	})
}

type scriptedBatchServer struct {
	handle func(commands [][]string) []any
}

func (s *scriptedBatchServer) Do(_ context.Context, args ...string) (any, error) {
	replies := s.handle([][]string{args})
	if err, ok := replies[0].(error); ok {
		return nil, err
	}
	return replies[0], nil
}

func (s *scriptedBatchServer) Pipeline(_ context.Context, commands ...[]string) ([]any, error) {
	return s.handle(commands), nil
}
