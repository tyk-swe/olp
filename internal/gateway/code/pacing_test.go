package code

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/google/uuid"
	codemode "github.com/tyk-swe/olp/internal/code"
	codeadapter "github.com/tyk-swe/olp/internal/code/adapter"
	"github.com/tyk-swe/olp/internal/code/auth/codex"
	"github.com/tyk-swe/olp/internal/code/cloak"
	"github.com/tyk-swe/olp/internal/code/plans"
	"github.com/tyk-swe/olp/internal/code/sessions"
	providerconfig "github.com/tyk-swe/olp/internal/connectors/config"
	"github.com/tyk-swe/olp/internal/gateway/ingress"
	"github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/platform/egress"
	"github.com/tyk-swe/olp/internal/release"
	"github.com/tyk-swe/olp/internal/routing"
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

	pThrottle := &codexPacer{}
	pThrottle.RecordThrottle("acct-3", now, now.Add(500*time.Millisecond))
	if pThrottle.entries == nil {
		t.Fatal("RecordThrottle did not initialize entries map")
	}
}

func TestCodexPacerEviction(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 19, 4, 0, 0, 0, time.UTC)

	t.Run("evicts expired entries and keeps fresh ones at capacity", func(t *testing.T) {
		t.Parallel()

		p := newCodexPacer()
		expiredAt := now.Add(-codexPacerDecayTTL - time.Second)
		for i := range codexPacerMaxEntries - 2 {
			p.ReserveDelay(fmt.Sprintf("expired-%d", i), expiredAt)
		}
		p.ReserveDelay("fresh-dispatch", now.Add(-time.Minute))
		p.EscalateCooldown("fresh-failure", codeadapter.Classification{
			Class:   codemode.CooldownRate,
			Scope:   codeadapter.ScopeCredential,
			RetryAt: now.Add(10 * time.Second),
		}, now.Add(-time.Minute))

		if d := p.ReserveDelay("new-acct", now); d != 0 {
			t.Fatalf("ReserveDelay for new account = %v, want 0", d)
		}
		if _, ok := p.entries["fresh-dispatch"]; !ok {
			t.Fatal("fresh-dispatch entry was unexpectedly evicted")
		}
		if _, ok := p.entries["fresh-failure"]; !ok {
			t.Fatal("fresh-failure entry was unexpectedly evicted")
		}
		if _, ok := p.entries["expired-0"]; ok {
			t.Fatal("expired entry should have been evicted")
		}
		if _, ok := p.entries["new-acct"]; !ok {
			t.Fatal("new-acct entry was not recorded")
		}
		if len(p.entries) != 3 {
			t.Fatalf("len(entries) = %d, want 3", len(p.entries))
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
			tc.forwarder.recordCodexThrottle(tc.attempt, now, now.Add(time.Second))
			got := tc.forwarder.escalateCodexCooldown(tc.attempt, base, now)
			if !got.RetryAt.Equal(base.RetryAt) || got.EvictEdgePool {
				t.Fatalf("escalateCodexCooldown modified classification: %+v", got)
			}
			if tc.forwarder != nil && tc.forwarder.pacer != nil && len(tc.forwarder.pacer.entries) != 0 {
				t.Fatalf("guarded call mutated pacer entries: %#v", tc.forwarder.pacer.entries)
			}
		})
	}

	t.Run("eligible codex attempt paces, throttles, escalates, and resets", func(t *testing.T) {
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

		f.recordCodexThrottle(attempt, now.Add(3*time.Second), now.Add(4*time.Second))
		afterThrottle := f.escalateCodexCooldown(attempt, base, now.Add(4*time.Second))
		if got := afterThrottle.RetryAt.Sub(now.Add(4 * time.Second)); got != 40*time.Second {
			t.Fatalf("escalateCodexCooldown after recordCodexThrottle = %v, want 40s", got)
		}
	})
}

func TestCodexPacerBoundedLRUEvictionAtCapacity(t *testing.T) {
	t.Parallel()

	p := newCodexPacer()
	now := time.Date(2026, 12, 19, 4, 0, 0, 0, time.UTC)

	for i := range codexPacerMaxEntries {
		id := fmt.Sprintf("acct-%04d", i)
		p.ReserveDelay(id, now.Add(time.Duration(i)*time.Millisecond))
	}
	if got := len(p.entries); got != codexPacerMaxEntries {
		t.Fatalf("entries len = %d, want %d", got, codexPacerMaxEntries)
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
	if got := len(p.entries); got != codexPacerMaxEntries {
		t.Fatalf("entries len after overflow = %d, want %d (must not wipe map)", got, codexPacerMaxEntries)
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
	if d := p.ReserveDelay("acct-0000", activeAt); d < codexPacerBaseGap {
		t.Fatalf("acct-0000 burst delay after overflow = %v, want >= %v", d, codexPacerBaseGap)
	}
}

func TestCodexPacerConcurrentRetryInPlaceThrottling(t *testing.T) {
	t.Parallel()

	p := newCodexPacer()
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
	// First caller must wait at least (retryAt - callAt) + streak-1 minimum gap (2 * codexPacerBaseGap).
	minFirst := retryAt.Sub(callAt) + (codexPacerBaseGap << 1)
	if delays[0] < minFirst {
		t.Fatalf("smallest concurrent delay = %v, want >= %v", delays[0], minFirst)
	}
	// Each subsequent caller must be spaced at least streak-1 minimum gap beyond the previous caller.
	for i := 1; i < callers; i++ {
		if step := delays[i] - delays[i-1]; step < codexPacerBaseGap<<1 {
			t.Fatalf("concurrent delay step[%d] = %v, want >= %v (delays=%v)", i, step, codexPacerBaseGap<<1, delays)
		}
	}

	// Non-Codex adapter must remain a no-op.
	f := &Forwarder{pacer: p}
	nonCodex := &codeAttempt{attemptSpec: attemptSpec{adapter: codemode.AdapterClaude, permit: sessions.Permit{Account: codemode.Account{ID: "claude-acct"}}}}
	f.recordCodexThrottle(nonCodex, now, retryAt)
	if _, exists := p.entries["claude-acct"]; exists {
		t.Fatal("non-Codex adapter should not record throttle in codexPacer")
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (fn roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return fn(r)
}

func TestDispatchCodeHTTPPacesInPlaceRetriesAndSkipsZstdStreak(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 19, 4, 0, 0, 0, time.UTC)
	policy := &egress.Policy{
		AllowedNetworks: []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")},
		PlainHTTPHosts:  []string{"127.0.0.1"},
	}

	t.Run("in-place retry shares throttle state and paces retry iteration", func(t *testing.T) {
		t.Parallel()
		var sleeps []time.Duration
		f := &Forwarder{
			egress: policy,
			pacer:  newCodexPacer(),
			now:    func() time.Time { return now },
			retrySleep: func(_ context.Context, d time.Duration) error {
				sleeps = append(sleeps, d)
				return nil
			},
		}
		var calls atomic.Int32
		client := &http.Client{
			Transport: roundTripFunc(func(_ *http.Request) (*http.Response, error) {
				if calls.Add(1) == 1 {
					return &http.Response{
						StatusCode: http.StatusTooManyRequests,
						Header:     http.Header{"Content-Type": []string{"application/json"}, "Retry-After": []string{"1"}},
						Body:       io.NopCloser(strings.NewReader(`{"error":{"code":"Throttling.AllocationQuota","message":"Allocated quota exceeded"}}`)),
					}, nil
				}
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": []string{"application/json"}},
					Body:       io.NopCloser(strings.NewReader(`{"id":"resp_ok"}`)),
				}, nil
			}),
		}
		attempt := &codeAttempt{
			attemptSpec: attemptSpec{
				adapter:   codemode.AdapterCodex,
				forwarder: f,
				permit:    sessions.Permit{Account: codemode.Account{ID: "acct-retry"}},
				config: routing.Configuration{
					Identity: providerconfig.Identity[string]{Kind: "plugin", AuthMode: "grant", ProfileID: plans.QwenTokenPlanProfile, Endpoint: "http://127.0.0.1:8080"},
				},
				endpoint: codeadapter.Endpoint{UpstreamPath: "v1/responses"},
			},
		}
		req := httptest.NewRequest(http.MethodPost, "/code/c/v1/responses", nil)
		resp, err := f.dispatchCodeHTTP(t.Context(), req, client, attempt, codePayload{body: []byte(`{}`)}, cloak.CloakedRequest{Body: []byte(`{}`), Headers: http.Header{}}, false, false)
		if err != nil {
			t.Fatalf("dispatchCodeHTTP: %v", err)
		}
		_ = resp.Body.Close()
		if calls.Load() != 2 {
			t.Fatalf("upstream calls = %d, want 2", calls.Load())
		}
		// Expect two sleeps: the RetryInPlace backoff (1s) and the post-sleep paceCodex delay.
		if len(sleeps) != 2 {
			t.Fatalf("sleep calls = %v, want 2 (retry backoff + paceCodex)", sleeps)
		}
		if sleeps[0] != time.Second {
			t.Fatalf("first sleep (in-place backoff) = %v, want 1s", sleeps[0])
		}
		if sleeps[1] < time.Second+(codexPacerBaseGap<<1) {
			t.Fatalf("second sleep (paceCodex after throttle) = %v, want >= %v", sleeps[1], time.Second+(codexPacerBaseGap<<1))
		}
	})

	t.Run("zstd encoding refusal retry does not increment failure streak", func(t *testing.T) {
		t.Parallel()
		f := &Forwarder{
			egress: policy,
			pacer:  newCodexPacer(),
			cloak:  cloak.NewEngine(func() time.Time { return now }),
			now:    func() time.Time { return now },
			retrySleep: func(context.Context, time.Duration) error {
				return nil
			},
		}
		var calls atomic.Int32
		client := &http.Client{
			Transport: roundTripFunc(func(_ *http.Request) (*http.Response, error) {
				if calls.Add(1) == 1 {
					return &http.Response{
						StatusCode: http.StatusUnsupportedMediaType,
						Header:     http.Header{},
						Body:       io.NopCloser(strings.NewReader("unsupported content-encoding")),
					}, nil
				}
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": []string{"application/json"}},
					Body:       io.NopCloser(strings.NewReader(`{"id":"resp_ok"}`)),
				}, nil
			}),
		}
		attempt := &codeAttempt{
			attemptSpec: attemptSpec{
				adapter:      codemode.AdapterCodex,
				cloakProfile: cloak.ProfileNone,
				forwarder:    f,
				permit:       sessions.Permit{Account: codemode.Account{ID: "acct-zstd"}},
				config: routing.Configuration{
					Identity: providerconfig.Identity[string]{Kind: "plugin", AuthMode: "grant", ProfileID: codex.ProfileID, Endpoint: "http://127.0.0.1:8080"},
				},
				endpoint: codeadapter.Endpoint{UpstreamPath: "v1/responses"},
			},
		}
		req := httptest.NewRequest(http.MethodPost, "/code/c/v1/responses", nil)
		resp, err := f.dispatchCodeHTTP(t.Context(), req, client, attempt, codePayload{body: []byte(`{}`)}, cloak.CloakedRequest{Body: []byte(`{}`), Headers: http.Header{}, ContentEncoded: "zstd"}, false, false)
		if err != nil {
			t.Fatalf("dispatchCodeHTTP: %v", err)
		}
		_ = resp.Body.Close()
		if calls.Load() != 2 {
			t.Fatalf("upstream calls = %d, want 2", calls.Load())
		}
		if entry := f.pacer.entries["acct-zstd"]; entry != nil && entry.streak != 0 {
			t.Fatalf("zstd refusal incremented streak to %d, want 0", entry.streak)
		}
	})
}

type wsTrackLedger struct {
	fakeCodeLedger
	mu           sync.Mutex
	dispatched   int
	aborted      int
	events       []string
	refusals     []string
	onDispatched func()
}

func (l *wsTrackLedger) RecordRefusal(_ context.Context, _ codemode.Route, _, _, code string) error {
	l.mu.Lock()
	l.refusals = append(l.refusals, code)
	l.mu.Unlock()
	return nil
}

func (l *wsTrackLedger) MarkDispatched(ctx context.Context, id string) error {
	l.mu.Lock()
	l.dispatched++
	l.events = append(l.events, "dispatch")
	fn := l.onDispatched
	l.mu.Unlock()
	if fn != nil {
		fn()
	}
	return l.fakeCodeLedger.MarkDispatched(ctx, id)
}

func (l *wsTrackLedger) Abort(ctx context.Context, id string) error {
	l.mu.Lock()
	l.aborted++
	l.events = append(l.events, "abort")
	l.mu.Unlock()
	return l.fakeCodeLedger.Abort(ctx, id)
}

type wsFakeAuthorizer struct {
	auth codemode.Authorization
}

func (a wsFakeAuthorizer) AuthorizeCode(context.Context, routing.Configuration, codemode.Account, codemode.Dispatch) (codemode.Authorization, error) {
	return a.auth, nil
}

func newLoopbackWSPair(t *testing.T) (client *websocket.Conn, peer *websocket.Conn) {
	t.Helper()
	accepted := make(chan *websocket.Conn, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		accepted <- conn
	}))
	t.Cleanup(srv.Close)

	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http")
	dialed, _, err := websocket.Dial(t.Context(), wsURL, nil)
	if err != nil {
		t.Fatalf("websocket.Dial: %v", err)
	}
	t.Cleanup(func() { _ = dialed.CloseNow() })
	serverConn := <-accepted
	t.Cleanup(func() { _ = serverConn.CloseNow() })
	return dialed, serverConn
}

func TestCodeWSLoopPacesTurnsAndCleansUpOnCanceledPace(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 19, 4, 0, 0, 0, time.UTC)
	projectID := "project-1"
	route := codemode.Route{
		ID: "route-1", ProjectID: projectID, Slug: "code", PoolID: "pool-1",
		Enabled: true, RevisionID: "rev-1", Revision: 1, PublishedAt: new(now),
		Models: []string{"gpt-5"},
	}
	cfg := routing.Configuration{
		Identity: providerconfig.Identity[string]{Kind: "plugin", AuthMode: "grant", ProfileID: codex.ProfileID, Endpoint: "https://chatgpt.com/backend-api/codex"},
	}
	rel, err := release.NewRelease("", 0, &routing.Snapshot{
		Generation:      routing.Generation{ID: uuid.NewString()},
		CodeRoutes:      map[string]codemode.Route{"code": route},
		CodeConnections: map[string]routing.Configuration{"rev-1:prov-codex": cfg},
	}, nil)
	if err != nil {
		t.Fatalf("NewRelease: %v", err)
	}
	auth := authority.Authority{
		ID: "key-1", ProjectID: &projectID,
		Policy: authority.KeyPolicy{Scopes: []string{"inference"}},
	}
	permit := sessions.Permit{
		Authority: auth,
		Account:   codemode.Account{ID: "acct-ws", ProviderID: "prov-codex", Principal: "p-1", ProjectID: projectID, Enabled: true},
		Pin:       codemode.Pin{AccountID: "acct-ws", Principal: "p-1", TargetModel: "gpt-5"},
		Binding:   codemode.Binding{ID: "bind-1", RootID: "root-1", RouteID: route.ID},
		Attempt:   codemode.Attempt{ID: "att-1", AccountID: "acct-ws", BindingID: "bind-1", RouteRevisionID: "rev-1", Model: "gpt-5"},
	}
	codexAuth := codemode.Authorization{
		CredentialID: "cred-1",
		Principal:    "p-1",
		Headers:      http.Header{"Authorization": []string{"Bearer tok"}},
	}
	inbound, ok := codeIngressFor("responses")
	if !ok {
		t.Fatal("responses ingress missing")
	}
	turnBody := []byte(`{"type":"response.create","model":"gpt-5","input":"hello"}`)

	t.Run("paces Codex WebSocket turn before dispatching", func(t *testing.T) {
		t.Parallel()
		clientConn, clientPeer := newLoopbackWSPair(t)
		go func() { _, _, _ = clientPeer.Read(t.Context()) }()
		upstreamConn, upstreamServer := newLoopbackWSPair(t)

		ledger := &wsTrackLedger{fakeCodeLedger: fakeCodeLedger{admitPermit: permit}}
		rt := &fakeRuntime{rel: rel}
		f := New(Dependencies{
			Services: Services{Ledger: ledger, Authorizer: wsFakeAuthorizer{auth: codexAuth}},
			Runtime:  rt,
			Gate:     ingress.NewGate(codeKeyFixture{authority: auth}, nil, nil, 0, func() time.Time { return now }),
			Now:      func() time.Time { return now },
		})
		// Seed prior handshake dispatch so the first turn requires pacing.
		f.pacer.ReserveDelay("acct-ws", now)

		var pacedDelays []time.Duration
		f.retrySleep = func(_ context.Context, d time.Duration) error {
			ledger.mu.Lock()
			ledger.events = append(ledger.events, "pace")
			ledger.mu.Unlock()
			pacedDelays = append(pacedDelays, d)
			return nil
		}

		req := httptest.NewRequest(http.MethodGet, "/code/code/v1/responses", nil)
		req.Header.Set("Authorization", "Bearer test")
		loop := &codeWSLoop{
			f: f, r: req, release: rel, route: route, authority: auth, inbound: inbound,
			handshake: codeWebSocketHandshake{
				connection: &codeAttempt{attemptSpec: attemptSpec{
					adapter: codemode.AdapterCodex,
					config:  cfg,
					auth:    codexAuth,
				}},
			},
			client:   clientConn,
			upstream: upstreamConn,
			account:  "acct-ws",
		}
		defer loop.cleanup(t.Context())

		genCtx, ok := loop.handleClient(t.Context(), codeMessage{kind: websocket.MessageText, body: turnBody}, true)
		if !ok || genCtx == nil {
			t.Fatalf("handleClient failed on paced Codex turn (refusals=%v)", ledger.refusals)
		}
		if len(pacedDelays) != 1 || pacedDelays[0] < codexPacerBaseGap {
			t.Fatalf("paced delays = %v, want 1 delay >= %v", pacedDelays, codexPacerBaseGap)
		}
		if !slices.Equal(ledger.events, []string{"pace", "dispatch"}) {
			t.Fatalf("event order = %v, want [pace dispatch]", ledger.events)
		}
		_, gotBody, err := upstreamServer.Read(t.Context())
		if err != nil {
			t.Fatalf("upstream read: %v", err)
		}
		if len(gotBody) == 0 {
			t.Fatal("expected non-empty turn body written to upstream")
		}
	})

	t.Run("canceled context during paceCodex refuses and aborts permit cleanly", func(t *testing.T) {
		t.Parallel()
		clientConn, clientPeer := newLoopbackWSPair(t)
		go func() { _, _, _ = clientPeer.Read(t.Context()) }()
		upstreamConn, _ := newLoopbackWSPair(t)

		ledger := &wsTrackLedger{fakeCodeLedger: fakeCodeLedger{admitPermit: permit}}
		rt := &fakeRuntime{rel: rel}
		f := New(Dependencies{
			Services: Services{Ledger: ledger, Authorizer: wsFakeAuthorizer{auth: codexAuth}},
			Runtime:  rt,
			Gate:     ingress.NewGate(codeKeyFixture{authority: auth}, nil, nil, 0, func() time.Time { return now }),
			Now:      func() time.Time { return now },
		})
		f.pacer.ReserveDelay("acct-ws", now)
		f.retrySleep = func(context.Context, time.Duration) error {
			return context.Canceled
		}

		req := httptest.NewRequest(http.MethodGet, "/code/code/v1/responses", nil)
		req.Header.Set("Authorization", "Bearer test")
		loop := &codeWSLoop{
			f: f, r: req, release: rel, route: route, authority: auth, inbound: inbound,
			handshake: codeWebSocketHandshake{
				connection: &codeAttempt{attemptSpec: attemptSpec{
					adapter: codemode.AdapterCodex,
					config:  cfg,
					auth:    codexAuth,
				}},
			},
			client:   clientConn,
			upstream: upstreamConn,
			account:  "acct-ws",
		}

		genCtx, ok := loop.handleClient(t.Context(), codeMessage{kind: websocket.MessageText, body: turnBody}, true)
		if ok || genCtx != nil {
			t.Fatalf("handleClient on canceled pace = (%v, %v), want (nil, false)", genCtx, ok)
		}
		loop.cleanup(t.Context())
		if ledger.dispatched != 0 {
			t.Fatalf("dispatched = %d, want 0", ledger.dispatched)
		}
		if ledger.aborted != 1 {
			t.Fatalf("aborted = %d, want 1 (permit must not leak)", ledger.aborted)
		}
		if len(ledger.settlements) != 0 {
			t.Fatalf("settlements = %d, want 0", len(ledger.settlements))
		}
		if !loop.active.end.finished {
			t.Fatal("expected active attempt to be finished after cleanup")
		}
	})
}
