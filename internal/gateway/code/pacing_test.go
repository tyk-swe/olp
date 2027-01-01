package code

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	codemode "github.com/tyk-swe/olp/internal/code"
	codeadapter "github.com/tyk-swe/olp/internal/code/adapter"
	"github.com/tyk-swe/olp/internal/code/sessions"
)

func TestCodexPacerSpacingEscalationAndReset(t *testing.T) {
	t.Parallel()

	p := newCodexPacer()
	now := time.Date(2026, 12, 19, 4, 0, 0, 0, time.UTC)

	if d := p.ReserveDelay("acct-1", now); d != 0 {
		t.Fatalf("first dispatch delay = %v, want 0", d)
	}
	burst := p.ReserveDelay("acct-1", now)
	if burst < codexPacerBaseGap || burst >= codexPacerBaseGap+codexPacerJitterSpan {
		t.Fatalf("burst delay = %v, want [%v, %v)", burst, codexPacerBaseGap, codexPacerBaseGap+codexPacerJitterSpan)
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

func TestCodexPacerZeroValueInitialization(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 19, 4, 0, 0, 0, time.UTC)

	p := &codexPacer{}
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
	if burst := p.ReserveDelay("acct-1", now); burst < codexPacerBaseGap || burst >= codexPacerBaseGap+codexPacerJitterSpan {
		t.Fatalf("burst delay on zero-value pacer = %v, want [%v, %v)", burst, codexPacerBaseGap, codexPacerBaseGap+codexPacerJitterSpan)
	}

	pEscalate := &codexPacer{}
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

func TestCodexPacerEviction(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 19, 4, 0, 0, 0, time.UTC)

	t.Run("evicts expired entries and keeps fresh ones at capacity", func(t *testing.T) {
		t.Parallel()

		p := newCodexPacer()
		p.entries["fresh-dispatch"] = codexPaceEntry{
			lastDispatch: now.Add(-time.Minute),
		}
		p.entries["fresh-failure"] = codexPaceEntry{
			lastDispatch: now.Add(-2 * codexPacerDecayTTL),
			lastFailure:  now.Add(-time.Minute),
			streak:       1,
		}
		p.entries["zero-seen"] = codexPaceEntry{}
		for i := len(p.entries); i < codexPacerMaxEntries; i++ {
			p.entries[fmt.Sprintf("expired-%d", i)] = codexPaceEntry{
				lastDispatch: now.Add(-codexPacerDecayTTL - time.Second),
			}
		}

		if d := p.ReserveDelay("new-acct", now); d != 0 {
			t.Fatalf("ReserveDelay for new account = %v, want 0", d)
		}
		if _, ok := p.entries["fresh-dispatch"]; !ok {
			t.Fatal("fresh-dispatch entry was unexpectedly evicted")
		}
		if _, ok := p.entries["fresh-failure"]; !ok {
			t.Fatal("fresh-failure entry was unexpectedly evicted")
		}
		if _, ok := p.entries["zero-seen"]; ok {
			t.Fatal("zero-seen entry should have been evicted")
		}
		if _, ok := p.entries["expired-3"]; ok {
			t.Fatal("expired entry should have been evicted")
		}
		if _, ok := p.entries["new-acct"]; !ok {
			t.Fatal("new-acct entry was not recorded")
		}
		if len(p.entries) != 3 {
			t.Fatalf("len(entries) = %d, want 3", len(p.entries))
		}
	})

	t.Run("resets map when all entries are fresh at capacity", func(t *testing.T) {
		t.Parallel()

		p := newCodexPacer()
		for i := range codexPacerMaxEntries {
			p.entries[fmt.Sprintf("fresh-%d", i)] = codexPaceEntry{
				lastDispatch: now.Add(-time.Second),
			}
		}

		base := codeadapter.Classification{
			Class:   codemode.CooldownRate,
			Scope:   codeadapter.ScopeCredential,
			RetryAt: now.Add(10 * time.Second),
		}
		_ = p.EscalateCooldown("new-acct", base, now)

		if len(p.entries) != 1 {
			t.Fatalf("len(entries) after full-capacity reset = %d, want 1", len(p.entries))
		}
		if _, ok := p.entries["new-acct"]; !ok {
			t.Fatal("new-acct entry missing after capacity reset")
		}
	})
}

func TestForwarderCodexPacingGuards(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 19, 4, 0, 0, 0, time.UTC)
	base := codeadapter.Classification{
		Class:   codemode.CooldownRate,
		Scope:   codeadapter.ScopeCredential,
		RetryAt: now.Add(10 * time.Second),
	}
	validAttempt := func(accountID string) *codeAttempt {
		return &codeAttempt{
			attemptSpec: attemptSpec{
				adapter: codemode.AdapterCodex,
				permit: sessions.Permit{
					Account: codemode.Account{ID: accountID},
				},
			},
		}
	}

	cases := []struct {
		name      string
		forwarder *Forwarder
		attempt   *codeAttempt
	}{
		{
			name:      "nil forwarder",
			forwarder: nil,
			attempt:   validAttempt("acct-1"),
		},
		{
			name:      "nil pacer",
			forwarder: &Forwarder{now: func() time.Time { return now }},
			attempt:   validAttempt("acct-1"),
		},
		{
			name: "nil attempt",
			forwarder: &Forwarder{
				pacer: newCodexPacer(),
				now:   func() time.Time { return now },
			},
			attempt: nil,
		},
		{
			name: "non-codex adapter",
			forwarder: &Forwarder{
				pacer: newCodexPacer(),
				now:   func() time.Time { return now },
			},
			attempt: &codeAttempt{
				attemptSpec: attemptSpec{
					adapter: codemode.AdapterClaude,
					permit: sessions.Permit{
						Account: codemode.Account{ID: "acct-1"},
					},
				},
			},
		},
		{
			name: "empty account id",
			forwarder: &Forwarder{
				pacer: newCodexPacer(),
				now:   func() time.Time { return now },
			},
			attempt: validAttempt(""),
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			if err := tc.forwarder.paceCodex(context.Background(), tc.attempt); err != nil {
				t.Fatalf("paceCodex returned unexpected error: %v", err)
			}
			tc.forwarder.recordCodexSuccess(tc.attempt)
			got := tc.forwarder.escalateCodexCooldown(tc.attempt, base, now)
			if !got.RetryAt.Equal(base.RetryAt) || got.EvictEdgePool {
				t.Fatalf("escalateCodexCooldown modified classification: %+v", got)
			}
			if tc.forwarder != nil && tc.forwarder.pacer != nil && len(tc.forwarder.pacer.entries) != 0 {
				t.Fatalf("guarded call mutated pacer entries: %#v", tc.forwarder.pacer.entries)
			}
		})
	}

	t.Run("eligible codex attempt paces, escalates, and resets", func(t *testing.T) {
		t.Parallel()

		var slept []time.Duration
		sleepErr := error(nil)
		f := &Forwarder{
			pacer: newCodexPacer(),
			now:   func() time.Time { return now },
			retrySleep: func(_ context.Context, d time.Duration) error {
				slept = append(slept, d)
				return sleepErr
			},
		}
		attempt := validAttempt("acct-eligible")

		if err := f.paceCodex(context.Background(), attempt); err != nil {
			t.Fatalf("first paceCodex error = %v", err)
		}
		if len(slept) != 0 {
			t.Fatalf("first paceCodex slept %v, want no sleep", slept)
		}

		if err := f.paceCodex(context.Background(), attempt); err != nil {
			t.Fatalf("second paceCodex error = %v", err)
		}
		if len(slept) != 1 || slept[0] < codexPacerBaseGap || slept[0] >= codexPacerBaseGap+codexPacerJitterSpan {
			t.Fatalf("second paceCodex slept %v, want 1 duration in [%v, %v)", slept, codexPacerBaseGap, codexPacerBaseGap+codexPacerJitterSpan)
		}

		sleepErr = errors.New("canceled")
		if err := f.paceCodex(context.Background(), attempt); err == nil {
			t.Fatal("paceCodex with failing sleep returned nil error, want refusal")
		}

		first := f.escalateCodexCooldown(attempt, base, now)
		if !first.RetryAt.Equal(base.RetryAt) {
			t.Fatalf("first escalateCodexCooldown = %v, want %v", first.RetryAt, base.RetryAt)
		}
		second := f.escalateCodexCooldown(attempt, base, now.Add(time.Second))
		if got := second.RetryAt.Sub(now.Add(time.Second)); got != 20*time.Second || !second.EvictEdgePool {
			t.Fatalf("second escalateCodexCooldown = %+v (delta=%v), want 20s and EvictEdgePool", second, got)
		}

		f.recordCodexSuccess(attempt)
		afterSuccess := f.escalateCodexCooldown(attempt, base, now.Add(2*time.Second))
		if !afterSuccess.RetryAt.Equal(base.RetryAt) {
			t.Fatalf("escalateCodexCooldown after recordCodexSuccess = %v, want unescalated %v", afterSuccess.RetryAt, base.RetryAt)
		}
	})
}
