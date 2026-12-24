package tasks

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/limits"
	"github.com/tyk-swe/olp/internal/limits/admission"
	"github.com/tyk-swe/olp/internal/limits/debits"
	"github.com/tyk-swe/olp/internal/limits/scripts"
)

func TestRateRequestsMergeByLookup(t *testing.T) {
	t.Parallel()

	a := authority.Authority{ID: "ab-cd", LookupID: "key"}
	base := rateRequests(a)
	if len(base) != 1 || base[0].Lookup != "a2a_abcd" || *base[0].Rate.RequestsPerMinute != 60 || base[0].Rate.MaxConcurrency != nil {
		t.Fatalf("default %+v", base)
	}
	a.Policy.RequestsPerMinute = new(int64(20))
	a.Policy.MaxConcurrency = new(int64(2))
	a.DelegationAgentLimits = &authority.DelegationAgentLimits{LookupID: "key"}
	a.DelegationAgentLimits.Limits.RequestsPerMinute = new(int64(10))
	a.DelegationAgentLimits.Limits.MaxConcurrency = new(int64(4))
	a.BudgetGroup.ID = new("group")
	a.BudgetGroup.Limits.MaxConcurrency = new(int64(3))
	got := rateRequests(a)
	if len(got) != 3 {
		t.Fatalf("duplicate or missing limits %+v", got)
	}
	seen := map[string]bool{}
	for _, r := range got {
		if seen[r.Lookup] || r.LeaseTTL <= time.Hour {
			t.Errorf("duplicate or short lease %+v", r)
		}
		seen[r.Lookup] = true
		switch r.Lookup {
		case "key":
			if *r.Rate.RequestsPerMinute != 10 || *r.Rate.MaxConcurrency != 2 {
				t.Error("did not take strictest limits independently")
			}
		case limits.BudgetGroupLookup("group"):
			if r.Rate.RequestsPerMinute != nil || *r.Rate.MaxConcurrency != 3 {
				t.Error("incorrect group limits")
			}
		case "a2a_abcd":
			if r.Rate.RequestsPerMinute == nil || *r.Rate.RequestsPerMinute != 60 || r.Rate.MaxConcurrency != nil {
				t.Error("other policies changed task ceiling")
			}
		default:
			t.Errorf("unexpected lookup %q", r.Lookup)
		}
	}
}

type taskRateCommander struct {
	mu            sync.Mutex
	doCalls       int
	pipelineCalls int
	pipelineSizes []int
	denyLookup    string
	failLookup    string
	held          map[string]int
}

func (c *taskRateCommander) Do(_ context.Context, args ...string) (any, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.doCalls++
	return c.execLocked(args)
}

func (c *taskRateCommander) Pipeline(_ context.Context, cmds ...[]string) ([]any, error) {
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

func (c *taskRateCommander) execLocked(args []string) (any, error) {
	if len(args) < 4 {
		return nil, context.Canceled
	}
	key := args[3]
	switch {
	case strings.HasSuffix(key, ":concurrency"):
		if c.held != nil {
			c.held[strings.TrimSuffix(key, ":concurrency")+":rate"]--
		}
		return int64(1), nil
	case strings.HasSuffix(key, ":rate") && len(args) >= 12:
		if c.failLookup != "" && strings.Contains(key, c.failLookup) {
			return nil, context.DeadlineExceeded
		}
		if c.denyLookup != "" && strings.Contains(key, c.denyLookup) {
			return []any{int64(2), int64(0), "rpm", int64(2000), int64(1), int64(0)}, nil
		}
		if c.held != nil {
			c.held[key]++
		}
		var expiry int64
		if args[8] != "0" {
			expiry = 1
		}
		return []any{int64(2), int64(1), "ok", int64(0), int64(5), expiry}, nil
	case strings.HasSuffix(key, ":rate"):
		if c.held != nil {
			c.held[key]--
		}
		return int64(1), nil
	default:
		return int64(1), nil
	}
}

func (c *taskRateCommander) roundTrips() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.doCalls + c.pipelineCalls
}

func (c *taskRateCommander) resetCounts() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.doCalls = 0
	c.pipelineCalls = 0
	c.pipelineSizes = nil
}

func newTestTaskLimiter(tb testing.TB, cmd scripts.Commander) *admission.Limiter {
	tb.Helper()
	runner, err := scripts.NewRunner(cmd, "olp:test")
	if err != nil {
		tb.Fatal(err)
	}
	return admission.NewDurable(runner, nil)
}

func BenchmarkTaskRateAdmissionAndFinish(b *testing.B) {
	cmd := &taskRateCommander{}
	store := &Store{limiter: newTestTaskLimiter(b, cmd)}
	caller := authority.Authority{
		ID:       "ab-cd",
		LookupID: "keylookup",
		Policy:   authority.KeyPolicy{RequestsPerMinute: new(int64(60)), MaxConcurrency: new(int64(5))},
		DelegationAgentLimits: &authority.DelegationAgentLimits{
			LookupID: "agentlookup",
			Limits:   authority.AdmissionLimits{RequestsPerMinute: new(int64(60)), MaxConcurrency: new(int64(5))},
		},
		BudgetGroup: authority.BudgetGroupPolicy{
			ID:     new("group1"),
			Limits: authority.AdmissionLimits{RequestsPerMinute: new(int64(60)), MaxConcurrency: new(int64(5))},
		},
	}
	ctx := b.Context()
	cmd.resetCounts()
	b.ResetTimer()
	for b.Loop() {
		leases, err := store.admitRate(ctx, caller)
		if err != nil {
			b.Fatal(err)
		}
		finishRate(ctx, leases, true)
	}
	b.StopTimer()
	b.ReportMetric(float64(cmd.roundTrips())/float64(b.N), "valkey-roundtrips/op")
}

func fullTaskRateAuthority() authority.Authority {
	return authority.Authority{
		ID:       "ab-cd",
		LookupID: "keylookup",
		Policy:   authority.KeyPolicy{RequestsPerMinute: new(int64(60)), MaxConcurrency: new(int64(5))},
		DelegationAgentLimits: &authority.DelegationAgentLimits{
			LookupID: "agentlookup",
			Limits:   authority.AdmissionLimits{RequestsPerMinute: new(int64(60)), MaxConcurrency: new(int64(5))},
		},
		BudgetGroup: authority.BudgetGroupPolicy{
			ID:     new("group1"),
			Limits: authority.AdmissionLimits{RequestsPerMinute: new(int64(60)), MaxConcurrency: new(int64(5))},
		},
	}
}

func TestAdmitAndFinishRateBatchInSinglePipelines(t *testing.T) {
	t.Parallel()

	t.Run("dispatched settles in one pipeline", func(t *testing.T) {
		t.Parallel()
		cmd := &taskRateCommander{held: map[string]int{}}
		store := &Store{limiter: newTestTaskLimiter(t, cmd)}
		leases, err := store.admitRate(t.Context(), fullTaskRateAuthority())
		if err != nil || len(leases) != 4 {
			t.Fatalf("admitRate() = (%d leases, %v), want 4 leases and nil err", len(leases), err)
		}
		if cmd.doCalls != 0 || cmd.pipelineCalls != 1 || !slices.Equal(cmd.pipelineSizes, []int{4}) {
			t.Fatalf("admission Valkey calls = do:%d pipeline:%d sizes:%v, want do:0 pipeline:1 sizes:[4]", cmd.doCalls, cmd.pipelineCalls, cmd.pipelineSizes)
		}
		finishRate(t.Context(), leases, true)
		// 3 of the 4 scopes hold concurrency (key, agent, group); a2a_abcd is RPM-only.
		if cmd.doCalls != 0 || cmd.pipelineCalls != 2 || !slices.Equal(cmd.pipelineSizes, []int{4, 3}) {
			t.Fatalf("after finishRate(dispatched) Valkey calls = do:%d pipeline:%d sizes:%v, want do:0 pipeline:2 sizes:[4 3]", cmd.doCalls, cmd.pipelineCalls, cmd.pipelineSizes)
		}
	})

	t.Run("aborted refunds all scopes in one pipeline", func(t *testing.T) {
		t.Parallel()
		cmd := &taskRateCommander{held: map[string]int{}}
		store := &Store{limiter: newTestTaskLimiter(t, cmd)}
		leases, err := store.admitRate(t.Context(), fullTaskRateAuthority())
		if err != nil || len(leases) != 4 {
			t.Fatalf("admitRate() = (%d leases, %v), want 4 leases and nil err", len(leases), err)
		}
		finishRate(t.Context(), leases, false)
		if cmd.doCalls != 0 || cmd.pipelineCalls != 2 || !slices.Equal(cmd.pipelineSizes, []int{4, 4}) {
			t.Fatalf("after finishRate(aborted) Valkey calls = do:%d pipeline:%d sizes:%v, want do:0 pipeline:2 sizes:[4 4]", cmd.doCalls, cmd.pipelineCalls, cmd.pipelineSizes)
		}
		for key, count := range cmd.held {
			if count != 0 {
				t.Errorf("unrefunded hold for %s: %d", key, count)
			}
		}
	})
}

func TestAdmitRateErrorsAndPartialRefund(t *testing.T) {
	t.Parallel()

	t.Run("nil store or limiter returns ErrAuthority", func(t *testing.T) {
		t.Parallel()
		var nilStore *Store
		if _, err := nilStore.admitRate(t.Context(), fullTaskRateAuthority()); !errors.Is(err, debits.ErrAuthority) {
			t.Fatalf("nil store err = %v, want ErrAuthority", err)
		}
		if _, err := (&Store{}).admitRate(t.Context(), fullTaskRateAuthority()); !errors.Is(err, debits.ErrAuthority) {
			t.Fatalf("nil limiter err = %v, want ErrAuthority", err)
		}
	})

	t.Run("exceeded returns ExceededError and refunds partial holds", func(t *testing.T) {
		t.Parallel()
		cmd := &taskRateCommander{denyLookup: "agentlookup", held: map[string]int{}}
		store := &Store{limiter: newTestTaskLimiter(t, cmd)}
		leases, err := store.admitRate(t.Context(), fullTaskRateAuthority())
		var exceeded *limits.ExceededError
		if leases != nil || !errors.As(err, &exceeded) {
			t.Fatalf("admitRate() = (%v, %v), want ExceededError", leases, err)
		}
		if cmd.doCalls != 0 || cmd.pipelineCalls != 2 || !slices.Equal(cmd.pipelineSizes, []int{4, 3}) {
			t.Fatalf("Valkey calls = do:%d pipeline:%d sizes:%v, want do:0 pipeline:2 sizes:[4 3]", cmd.doCalls, cmd.pipelineCalls, cmd.pipelineSizes)
		}
		for key, count := range cmd.held {
			if count != 0 {
				t.Errorf("partial hold not refunded for %s: %d", key, count)
			}
		}
	})
}
