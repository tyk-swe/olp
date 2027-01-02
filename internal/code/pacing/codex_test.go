package pacing

import (
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	codemode "github.com/tyk-swe/olp/internal/code"
	codeadapter "github.com/tyk-swe/olp/internal/code/adapter"
)

func TestCodexPacerSpacingEscalationAndReset(t *testing.T) {
	t.Parallel()

	p := NewCodexPacer()
	now := time.Date(2026, 12, 19, 4, 0, 0, 0, time.UTC)

	if d := p.ReserveDelay("acct-1", now); d != 0 {
		t.Fatalf("first dispatch delay = %v, want 0", d)
	}
	burst := p.ReserveDelay("acct-1", now)
	if burst < CodexBaseGap || burst >= CodexBaseGap+CodexJitterSpan {
		t.Fatalf("burst delay = %v, want [%v, %v)", burst, CodexBaseGap, CodexBaseGap+CodexJitterSpan)
	}
	if d := p.ReserveDelay("acct-2", now); d != 0 {
		t.Fatalf("independent account should not wait, got %v", d)
	}
	if d := p.ReserveDelay("acct-1", now.Add(time.Minute)); d != 0 {
		t.Fatalf("normal spaced turn should have 0 delay, got %v", d)
	}

	base := codeadapter.Classification{
		Class:    codemode.CooldownRate,
		Scope:    codeadapter.ScopeCredential,
		RetryAt:  now.Add(10 * time.Second),
		Envelope: "edge_cloudflare_challenge",
	}
	first := p.EscalateCooldown("acct-1", base, now)
	if !first.RetryAt.Equal(base.RetryAt) {
		t.Fatalf("first transient failure altered RetryAt: %v want %v", first.RetryAt, base.RetryAt)
	}
	second := p.EscalateCooldown("acct-1", base, now.Add(time.Second))
	if got := second.RetryAt.Sub(now.Add(time.Second)); got != 20*time.Second || !second.EvictEdgePool {
		t.Fatalf("second transient failure = %+v (delta=%v), want 20s and EvictEdgePool", second, got)
	}
	third := p.EscalateCooldown("acct-1", base, now.Add(2*time.Second))
	if got := third.RetryAt.Sub(now.Add(2 * time.Second)); got != 40*time.Second {
		t.Fatalf("third transient failure delta = %v, want 40s", got)
	}

	quota := codeadapter.Classification{
		Class:   codemode.CooldownQuota,
		Scope:   codeadapter.ScopeCredential,
		RetryAt: now.Add(2 * time.Hour),
	}
	if got := p.EscalateCooldown("acct-1", quota, now.Add(3*time.Second)); !got.RetryAt.Equal(quota.RetryAt) {
		t.Fatalf("quota cooldown must not escalate: %+v", got)
	}

	p.RecordSuccess("acct-1", now.Add(4*time.Second))
	afterSuccess := p.EscalateCooldown("acct-1", base, now.Add(5*time.Second))
	if !afterSuccess.RetryAt.Equal(base.RetryAt) {
		t.Fatalf("cooldown after success reset = %v, want unescalated %v", afterSuccess.RetryAt, base.RetryAt)
	}
}

func TestCodexPacerBoundedLRUEvictionAtCapacity(t *testing.T) {
	t.Parallel()

	p := NewCodexPacer()
	now := time.Date(2026, 12, 19, 4, 0, 0, 0, time.UTC)

	for i := range CodexMaxEntries {
		id := fmt.Sprintf("acct-%04d", i)
		p.ReserveDelay(id, now.Add(time.Duration(i)*time.Millisecond))
	}
	if got := len(p.entries); got != CodexMaxEntries {
		t.Fatalf("entries len = %d, want %d", got, CodexMaxEntries)
	}

	// Touch acct-0000 and escalate acct-0001 so acct-0002 becomes the least recently active entry.
	activeAt := now.Add(10 * time.Second)
	p.ReserveDelay("acct-0000", activeAt)
	base := codeadapter.Classification{
		Class:   codemode.CooldownRate,
		Scope:   codeadapter.ScopeCredential,
		RetryAt: activeAt.Add(10 * time.Second),
	}
	p.EscalateCooldown("acct-0001", base, activeAt)
	p.EscalateCooldown("acct-0001", base, activeAt.Add(time.Second))

	// Inserting a 4097th account must evict only acct-0002 and keep the remaining 4095 active entries.
	overflowAt := activeAt.Add(2 * time.Second)
	if d := p.ReserveDelay("acct-overflow", overflowAt); d != 0 {
		t.Fatalf("overflow first dispatch delay = %v, want 0", d)
	}
	if got := len(p.entries); got != CodexMaxEntries {
		t.Fatalf("entries len after overflow = %d, want %d (must not wipe map)", got, CodexMaxEntries)
	}
	if _, exists := p.entries["acct-0002"]; exists {
		t.Fatal("least recently active entry acct-0002 should have been evicted")
	}
	if _, exists := p.entries["acct-0000"]; !exists {
		t.Fatal("recently active entry acct-0000 was unexpectedly evicted")
	}
	if _, exists := p.entries["acct-0001"]; !exists {
		t.Fatal("recently escalated entry acct-0001 was unexpectedly evicted")
	}

	// Verify acct-0001 preserved its streak (next escalation is streak=3 => 40s, not streak=1 => 10s).
	third := p.EscalateCooldown("acct-0001", codeadapter.Classification{
		Class:   codemode.CooldownRate,
		Scope:   codeadapter.ScopeCredential,
		RetryAt: overflowAt.Add(10 * time.Second),
	}, overflowAt)
	if got := third.RetryAt.Sub(overflowAt); got != 40*time.Second {
		t.Fatalf("acct-0001 escalation after overflow = %v, want 40s", got)
	}
	// Verify acct-0000 is still paced relative to its recent dispatch.
	if d := p.ReserveDelay("acct-0000", activeAt); d < CodexBaseGap {
		t.Fatalf("acct-0000 burst delay after overflow = %v, want >= %v", d, CodexBaseGap)
	}
}

func TestCodexPacerConcurrentThrottling(t *testing.T) {
	t.Parallel()

	p := NewCodexPacer()
	now := time.Date(2026, 12, 19, 4, 0, 0, 0, time.UTC)
	retryAt := now.Add(500 * time.Millisecond)

	p.RecordThrottle("acct-1", now, retryAt)

	const callers = 6
	callAt := now.Add(100 * time.Millisecond)
	delays := make([]time.Duration, callers)
	var wg sync.WaitGroup
	wg.Add(callers)
	for i := range callers {
		go func(idx int) {
			defer wg.Done()
			delays[idx] = p.ReserveDelay("acct-1", callAt)
		}(i)
	}
	wg.Wait()

	slices.Sort(delays)
	minFirst := retryAt.Sub(callAt) + (CodexBaseGap << 1)
	if delays[0] < minFirst {
		t.Fatalf("smallest concurrent delay = %v, want >= %v", delays[0], minFirst)
	}
	for i := 1; i < callers; i++ {
		if step := delays[i] - delays[i-1]; step < CodexBaseGap<<1 {
			t.Fatalf("concurrent delay step[%d] = %v, want >= %v (delays=%v)", i, step, CodexBaseGap<<1, delays)
		}
	}
}

func TestCodexPacerZeroValueInitialization(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 19, 4, 0, 0, 0, time.UTC)

	p := &CodexPacer{}
	p.RecordSuccess("acct-absent", now)
	if p.entries != nil {
		t.Fatalf("RecordSuccess on absent account allocated entries map: %#v", p.entries)
	}

	if d := p.ReserveDelay("acct-1", now); d != 0 {
		t.Fatalf("first ReserveDelay on zero-value pacer = %v, want 0", d)
	}
	if p.entries == nil {
		t.Fatal("ReserveDelay did not initialize entries map")
	}
	if burst := p.ReserveDelay("acct-1", now); burst < CodexBaseGap || burst >= CodexBaseGap+CodexJitterSpan {
		t.Fatalf("burst delay on zero-value pacer = %v, want [%v, %v)", burst, CodexBaseGap, CodexBaseGap+CodexJitterSpan)
	}

	pEscalate := &CodexPacer{}
	base := codeadapter.Classification{
		Class:   codemode.CooldownRate,
		Scope:   codeadapter.ScopeCredential,
		RetryAt: now.Add(10 * time.Second),
	}
	first := pEscalate.EscalateCooldown("acct-2", base, now)
	if pEscalate.entries == nil {
		t.Fatal("EscalateCooldown did not initialize entries map")
	}
	if !first.RetryAt.Equal(base.RetryAt) {
		t.Fatalf("first EscalateCooldown altered RetryAt = %v, want %v", first.RetryAt, base.RetryAt)
	}
	second := pEscalate.EscalateCooldown("acct-2", base, now.Add(time.Second))
	if got := second.RetryAt.Sub(now.Add(time.Second)); got != 20*time.Second || !second.EvictEdgePool {
		t.Fatalf("second EscalateCooldown = %+v (delta=%v), want 20s and EvictEdgePool", second, got)
	}
}
