package health

import (
	"context"
	"log/slog"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/tyk-swe/olp/internal/gateway/events"
	"github.com/tyk-swe/olp/internal/platform/upstream"
	"github.com/tyk-swe/olp/internal/routing"
)

func TestCredentialCooldownIsScopedAndExpires(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		const provider, otherProvider = "primary", "secondary"
		const slot, otherSlot = "default", "backup"
		const delay, maximumDelay = 30 * time.Second, time.Minute
		tracker := NewTracker(time.Now)

		tracker.Cooldown(provider, slot, delay)
		if !tracker.CoolingDown(provider, slot) {
			t.Fatal("rejected credential did not enter cooldown")
		}
		if tracker.CoolingDown(provider, otherSlot) || tracker.CoolingDown(otherProvider, slot) {
			t.Fatal("one rejected credential cooled a different slot or provider")
		}

		tracker.Cooldown(provider, otherSlot, time.Hour)
		tracker.Cooldown(otherProvider, slot, delay)
		tracker.EndCooldown(provider, slot)
		if tracker.CoolingDown(provider, slot) {
			t.Fatal("cleared credential stayed in cooldown")
		}
		if !tracker.CoolingDown(provider, otherSlot) || !tracker.CoolingDown(otherProvider, slot) {
			t.Fatal("clearing one credential ended a different cooldown")
		}

		time.Sleep(delay - time.Nanosecond)
		if !tracker.CoolingDown(otherProvider, slot) {
			t.Fatal("credential cooldown ended before its retry delay")
		}
		time.Sleep(time.Nanosecond)
		if tracker.CoolingDown(otherProvider, slot) {
			t.Fatal("credential stayed in cooldown past its retry delay")
		}
		time.Sleep(maximumDelay - delay - time.Nanosecond)
		if !tracker.CoolingDown(provider, otherSlot) {
			t.Fatal("capped cooldown ended before its deadline")
		}
		time.Sleep(time.Nanosecond)
		if tracker.CoolingDown(provider, otherSlot) {
			t.Fatal("excessive retry delay kept the credential in cooldown past the cap")
		}
	})
}

func TestLateSuccessCannotBypassHalfOpenProbe(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		const provider = "provider"
		tracker := NewTracker(time.Now)
		for range circuitFailures {
			tracker.Record(provider, events.AttemptFact{Class: "upstream_server"}, false)
		}
		success := events.AttemptFact{Class: events.ClassSuccess}
		tracker.Record(provider, success, false)
		if _, granted := tracker.Claim(provider); granted {
			t.Error("late success admitted traffic during cooldown")
		}
		time.Sleep(CircuitOpenFor)
		tracker.Record(provider, success, false)
		if probed, granted := tracker.Claim(provider); !probed || !granted {
			t.Fatalf("expected a half-open probe after cooldown, got probed=%v granted=%v", probed, granted)
		}
		tracker.Record(provider, success, false)
		if _, granted := tracker.Claim(provider); granted {
			t.Fatal("late success admitted traffic alongside the probe")
		}
		tracker.ReleaseProbe(provider)
		if probed, granted := tracker.Claim(provider); !probed || !granted {
			t.Fatal("late success bypassed the replacement probe")
		}
		tracker.Record(provider, success, true)
		if probed, granted := tracker.Claim(provider); probed || !granted {
			t.Fatal("successful probe did not restore ordinary traffic")
		}
	})
}

func TestDynamicThresholdsAndLiveReload(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		const lowQPS, highQPS = "flaky", "busy"
		tracker := NewTracker(time.Now)
		var busyThreshold atomic.Int64
		busyThreshold.Store(8)

		tracker.SetPolicyLookup(func(providerID string) routing.EffectiveHealthPolicy {
			if providerID == lowQPS {
				return routing.EffectiveHealthPolicy{
					FailureThreshold:   2,
					FailureWindow:      60 * time.Second,
					CircuitOpenFor:     120 * time.Second,
					RateLimitCooldown:  15 * time.Second,
					MaxCooldown:        90 * time.Second,
					CredentialCooldown: 120 * time.Second,
				}
			}
			return routing.EffectiveHealthPolicy{
				FailureThreshold:   int(busyThreshold.Load()),
				FailureWindow:      10 * time.Second,
				CircuitOpenFor:     5 * time.Second,
				RateLimitCooldown:  5 * time.Second,
				MaxCooldown:        30 * time.Second,
				CredentialCooldown: 30 * time.Second,
			}
		})

		fail := events.AttemptFact{Class: "upstream_server"}

		// Low-QPS provider trips after 2 failures within 60s and stays open for 120s.
		tracker.Record(lowQPS, fail, false)
		if tracker.Open(lowQPS) {
			t.Fatal("low-QPS provider opened after 1 failure")
		}
		time.Sleep(45 * time.Second)
		tracker.Record(lowQPS, fail, false)
		if !tracker.Open(lowQPS) {
			t.Fatal("low-QPS provider did not open after 2 failures within 60s window")
		}
		select {
		case change := <-tracker.changes:
			if change.provider != lowQPS || change.until.Sub(time.Now()) != 120*time.Second {
				t.Fatalf("unexpected fleet circuit change: %+v", change)
			}
		default:
			t.Fatal("expected fleet circuit change on trip")
		}
		time.Sleep(119 * time.Second)
		if !tracker.Open(lowQPS) {
			t.Fatal("low-QPS circuit closed before 120s open duration")
		}
		time.Sleep(time.Second)
		if tracker.Open(lowQPS) {
			t.Fatal("low-QPS circuit remained open past 120s")
		}

		// High-QPS provider allows >5 failures (8) before opening, proving dynamic tracking.
		for range 7 {
			tracker.Record(highQPS, fail, false)
		}
		if tracker.Open(highQPS) {
			t.Fatal("high-QPS provider opened before reaching threshold 8")
		}
		// Expire failures outside the 10s window.
		time.Sleep(11 * time.Second)
		tracker.Record(highQPS, fail, false)
		if tracker.Open(highQPS) {
			t.Fatal("expired failures should not count toward threshold")
		}

		// Live snapshot reload lowers threshold to 3; 2 more failures trip immediately.
		busyThreshold.Store(3)
		tracker.Record(highQPS, fail, false)
		if tracker.Open(highQPS) {
			t.Fatal("high-QPS opened at 2/3")
		}
		tracker.Record(highQPS, fail, false)
		if !tracker.Open(highQPS) {
			t.Fatal("high-QPS did not open at 3/3 after live reload")
		}
		time.Sleep(5 * time.Second)
		if tracker.Open(highQPS) {
			t.Fatal("high-QPS circuit stayed open past 5s custom open duration")
		}
	})
}

type stubGrants struct {
	gen int64
}

func (s stubGrants) GrantGeneration(string) int64    { return s.gen }
func (s stubGrants) CredentialRefused(string, int64) {}

func TestCoordinatorAppliesEffectiveCooldowns(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		const provider = "custom"
		credID := "cred-1"
		slot := &routing.Slot{ID: "slot-1", CredentialID: &credID}

		coord := New(time.Now, stubGrants{gen: 1}, nil, slog.New(slog.DiscardHandler))
		coord.SetPolicyLookup(func(string) routing.EffectiveHealthPolicy {
			return routing.EffectiveHealthPolicy{
				FailureThreshold:   5,
				FailureWindow:      30 * time.Second,
				CircuitOpenFor:     30 * time.Second,
				RateLimitCooldown:  15 * time.Second,
				MaxCooldown:        45 * time.Second,
				CredentialCooldown: 90 * time.Second,
			}
		})

		// Rate-limit without Retry-After uses custom RateLimitCooldown (15s).
		coord.SkipSiblings(context.Background(), provider, slot, 1, Failure{Class: string(upstream.RateLimit)})
		time.Sleep(14 * time.Second)
		if !coord.CoolingDown(provider, slot.ID) {
			t.Fatal("rate-limit cooldown ended before custom 15s default")
		}
		time.Sleep(time.Second)
		if coord.CoolingDown(provider, slot.ID) {
			t.Fatal("rate-limit cooldown lasted past custom 15s default")
		}

		// Rate-limit with excessive Retry-After is capped at custom MaxCooldown (45s).
		coord.SkipSiblings(context.Background(), provider, slot, 1, Failure{Class: string(upstream.RateLimit), RetryAfter: 5 * time.Minute})
		time.Sleep(44 * time.Second)
		if !coord.CoolingDown(provider, slot.ID) {
			t.Fatal("capped rate-limit cooldown ended before custom 45s cap")
		}
		time.Sleep(time.Second)
		if coord.CoolingDown(provider, slot.ID) {
			t.Fatal("capped rate-limit cooldown lasted past custom 45s cap")
		}

		// Credential failure uses custom CredentialCooldown (90s), even when > MaxCooldown (45s).
		coord.SkipSiblings(context.Background(), provider, slot, 1, Failure{Class: string(upstream.Credential)})
		credKey := credentialKey(slot, 1)
		time.Sleep(89 * time.Second)
		if !coord.CoolingDown(provider, credKey) {
			t.Fatal("credential cooldown ended before custom 90s duration")
		}
		time.Sleep(time.Second)
		if coord.CoolingDown(provider, credKey) {
			t.Fatal("credential cooldown lasted past custom 90s duration")
		}
	})
}
