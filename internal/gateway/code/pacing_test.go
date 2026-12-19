package code

import (
	"testing"
	"time"

	codemode "github.com/tyk-swe/olp/internal/code"
	codeadapter "github.com/tyk-swe/olp/internal/code/adapter"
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
