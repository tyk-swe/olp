package cloak

import (
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestBetaSuppressionCacheTTLExpiration(t *testing.T) {
	t.Parallel()

	now := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
	cache := newBetaSuppressionCacheWithConfig(func() time.Time { return now }, 10*time.Minute, 8, 8)

	body := []byte(`{"error":{"message":"unexpected value ` + "`redact-thinking-2026-02-12`" + ` for the ` + "`anthropic-beta`" + ` header"}}`)
	fresh := cache.RecordRefusal("claude:api.anthropic.com", http.StatusBadRequest, body)
	if !slices.Equal(fresh, []string{betaRedactThinking}) {
		t.Fatalf("first RecordRefusal = %v, want [%s]", fresh, betaRedactThinking)
	}
	if got := cache.ActiveCount(); got != 1 {
		t.Fatalf("ActiveCount = %d, want 1", got)
	}

	// Re-recording before TTL returns no fresh tokens.
	now = now.Add(5 * time.Minute)
	if repeat := cache.RecordRefusal("claude:api.anthropic.com", http.StatusBadRequest, body); len(repeat) != 0 {
		t.Fatalf("repeat RecordRefusal before TTL = %v, want empty", repeat)
	}

	// Advance past TTL: entry expires from Suppressed, Filter, and ActiveCount.
	now = now.Add(11 * time.Minute)
	if got := cache.Suppressed("claude:api.anthropic.com"); len(got) != 0 {
		t.Fatalf("Suppressed after TTL = %v, want empty", got)
	}
	if got := cache.Filter("claude:api.anthropic.com", []string{betaRedactThinking, betaOAuth}); !slices.Equal(got, []string{betaRedactThinking, betaOAuth}) {
		t.Fatalf("Filter after TTL = %v, want both betas kept", got)
	}
	if got := cache.ActiveCount(); got != 0 {
		t.Fatalf("ActiveCount after TTL = %d, want 0", got)
	}

	// Recording again after expiry treats the token as fresh again.
	again := cache.RecordRefusal("claude:api.anthropic.com", http.StatusBadRequest, body)
	if !slices.Equal(again, []string{betaRedactThinking}) {
		t.Fatalf("RecordRefusal after TTL = %v, want [%s]", again, betaRedactThinking)
	}
}

func TestBetaSuppressionCacheCapacityBoundsAndEviction(t *testing.T) {
	t.Parallel()

	now := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
	cache := newBetaSuppressionCacheWithConfig(func() time.Time { return now }, 10*time.Minute, 2, 2)

	refuse := func(key, beta string) []string {
		return cache.RecordRefusal(key, http.StatusBadRequest, []byte("unsupported beta header(s): "+beta))
	}

	// Fill upstream key capacity (maxKeys=2) with key-1 and key-2.
	refuse("key-1", "beta-a-2026-01-01")
	now = now.Add(time.Minute)
	refuse("key-2", "beta-b-2026-01-01")
	if got := cache.ActiveCount(); got != 2 {
		t.Fatalf("ActiveCount = %d, want 2", got)
	}

	// Inserting key-3 evicts earliest-expiring upstream key (key-1).
	now = now.Add(time.Minute)
	refuse("key-3", "beta-c-2026-01-01")
	if len(cache.upstreams.entries) > 2 {
		t.Fatalf("upstream keys exceeded bound: %d > 2", len(cache.upstreams.entries))
	}
	if got := cache.Suppressed("key-1"); len(got) != 0 {
		t.Fatalf("expected key-1 to be evicted, got %v", got)
	}
	if got := cache.Suppressed("key-2"); !slices.Equal(got, []string{"beta-b-2026-01-01"}) {
		t.Fatalf("key-2 suppressed = %v, want [beta-b-2026-01-01]", got)
	}
	if got := cache.Suppressed("key-3"); !slices.Equal(got, []string{"beta-c-2026-01-01"}) {
		t.Fatalf("key-3 suppressed = %v, want [beta-c-2026-01-01]", got)
	}

	// Enforce per-key token bound (maxTokensPerKey=2).
	now = now.Add(time.Minute)
	refuse("key-3", "beta-d-2026-01-01")
	now = now.Add(time.Minute)
	refuse("key-3", "beta-e-2026-01-01")
	suppressed := cache.Suppressed("key-3")
	if len(suppressed) != 2 {
		t.Fatalf("key-3 suppressed count = %d (%v), want 2", len(suppressed), suppressed)
	}
	if slices.Contains(suppressed, "beta-c-2026-01-01") {
		t.Fatalf("expected earliest token beta-c-2026-01-01 to be evicted, got %v", suppressed)
	}

	// Expired entries are evicted before inserting new ones without evicting live entries.
	now = now.Add(8 * time.Minute) // key-2 expired (recorded at t+1m, expires at t+11m; now is t+12m), key-3 still live (t+4m -> t+14m)
	refuse("key-4", "beta-f-2026-01-01")
	if got := cache.Suppressed("key-3"); len(got) == 0 {
		t.Fatalf("expected live key-3 to survive when expired key-2 was evicted")
	}
	if got := cache.Suppressed("key-4"); !slices.Equal(got, []string{"beta-f-2026-01-01"}) {
		t.Fatalf("key-4 suppressed = %v, want [beta-f-2026-01-01]", got)
	}
}

func TestClaudeBetaPassthroughValidationAndAllowlist(t *testing.T) {
	t.Parallel()

	now := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
	engine := NewEngine(func() time.Time { return now })

	// Without allowlist, invalid and unknown passthrough tokens are ignored while valid managed tokens are honored.
	reqHeaders := http.Header{
		"Anthropic-Beta": {
			strings.Join([]string{
				betaContext1M,
				"unknown-custom-2026-05-01",
				"INVALID_UPPERCASE",
				"has space",
				"bad;injection=1",
				"-leading-dash",
				strings.Repeat("a", 80),
			}, ","),
		},
	}
	cloaked, err := engine.Cloak(RequestInput{
		Profile:     ProfileClaudeCodeCLI,
		Path:        "v1/messages",
		Headers:     reqHeaders,
		Body:        []byte(`{"model":"claude-sonnet-4-5","messages":[{"role":"user","content":"hi"}]}`),
		UpstreamKey: "claude:api.anthropic.com",
		Now:         now,
	})
	if err != nil {
		t.Fatalf("Cloak error: %v", err)
	}
	gotBetas := strings.Split(cloaked.Headers.Get("Anthropic-Beta"), ",")
	if !slices.Contains(gotBetas, betaContext1M) {
		t.Fatalf("expected managed beta %s in %v", betaContext1M, gotBetas)
	}
	for _, rejected := range []string{"unknown-custom-2026-05-01", "INVALID_UPPERCASE", "has space", "bad;injection=1", "-leading-dash"} {
		if slices.Contains(gotBetas, rejected) {
			t.Fatalf("unexpected non-allowlisted/invalid beta %q in %v", rejected, gotBetas)
		}
	}

	// Configuring allowlist permits only valid allowlisted tokens (invalid entries in allowlist are ignored).
	engine.SetBetaPassthroughAllowlist([]string{"allowed-beta-2026-05-01", "BAD_ALLOWLIST_ENTRY"})
	cloakedAllowed, err := engine.Cloak(RequestInput{
		Profile: ProfileClaudeCodeCLI,
		Path:    "v1/messages",
		Headers: http.Header{
			"Anthropic-Beta": {"allowed-beta-2026-05-01,unlisted-beta-2026-05-01,BAD_ALLOWLIST_ENTRY"},
		},
		Body:        []byte(`{"model":"claude-sonnet-4-5","messages":[{"role":"user","content":"hi"}]}`),
		UpstreamKey: "claude:api.anthropic.com",
		Now:         now,
	})
	if err != nil {
		t.Fatalf("Cloak with allowlist error: %v", err)
	}
	gotAllowed := strings.Split(cloakedAllowed.Headers.Get("Anthropic-Beta"), ",")
	if !slices.Contains(gotAllowed, "allowed-beta-2026-05-01") {
		t.Fatalf("expected allowlisted beta in %v", gotAllowed)
	}
	if slices.Contains(gotAllowed, "unlisted-beta-2026-05-01") || slices.Contains(gotAllowed, "BAD_ALLOWLIST_ENTRY") {
		t.Fatalf("unexpected rejected beta in %v", gotAllowed)
	}
}

func TestEngineRecordBetaRefusalReturnsFreshAndTracksActiveCount(t *testing.T) {
	t.Parallel()

	now := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
	engine := NewEngine(func() time.Time { return now })

	body := []byte(`unsupported beta header(s): redact-thinking-2026-02-12, custom-beta-2026-01-01`)
	fresh := engine.RecordBetaRefusal("claude:api.anthropic.com", http.StatusBadRequest, body)
	if len(fresh) != 2 {
		t.Fatalf("fresh = %v, want 2 tokens", fresh)
	}
	if got := engine.ActiveSuppressedBetaCount(); got != 2 {
		t.Fatalf("ActiveSuppressedBetaCount = %d, want 2", got)
	}
	if repeat := engine.RecordBetaRefusal("claude:api.anthropic.com", http.StatusBadRequest, body); len(repeat) != 0 {
		t.Fatalf("repeat fresh = %v, want empty", repeat)
	}
}
