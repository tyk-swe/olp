package health

import (
	"context"
	"io"
	"log/slog"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/tyk-swe/olp/internal/gateway/events"
	"github.com/tyk-swe/olp/internal/platform/upstream"
	"github.com/tyk-swe/olp/internal/routing"
)

type stubGrants struct{}

func (stubGrants) GrantGeneration(string) int64    { return 1 }
func (stubGrants) CredentialRefused(string, int64) {}

func TestTrackerDynamicThresholdsAndLiveReload(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var current atomic.Pointer[routing.View]
		setSnapshot := func(s *routing.Snapshot) { current.Store(s.ReadOnly()) }

		install := routing.DefaultHealthPolicy()
		install.FailureThreshold = 8 // Higher than old compile-time constant 5.
		install.FailureWindowSeconds = 40
		install.CircuitOpenSeconds = 20

		setSnapshot(&routing.Snapshot{
			InstallationHealthPolicy: &install,
			Providers: map[string]routing.Provider{
				"high-qps": {ID: "high-qps"},
				"flaky": {
					ID: "flaky",
					HealthPolicy: &routing.HealthPolicyOverride{
						FailureThreshold:     new(2),
						FailureWindowSeconds: new(int64(60)),
						CircuitOpenSeconds:   new(int64(120)),
					},
				},
			},
		})

		tracker := NewTracker(time.Now)
		tracker.SetPolicyResolver(func(providerID string) routing.HealthPolicy {
			return current.Load().EffectiveHealthPolicy(providerID)
		})

		fail := events.AttemptFact{Class: "upstream_server"}

		// high-qps inherits threshold 8: 7 failures do not open circuit, 8th does.
		for range 7 {
			tracker.Record("high-qps", fail, false)
		}
		if tracker.Open("high-qps") {
			t.Fatal("high-qps opened before reaching dynamic threshold 8")
		}
		tracker.Record("high-qps", fail, false)
		if !tracker.Open("high-qps") {
			t.Fatal("high-qps did not open on 8th failure")
		}
		// Fleet change should carry openUntil = now + 20s.
		change := <-tracker.changes
		if change.provider != "high-qps" || change.until.Sub(time.Now()) != 20*time.Second {
			t.Fatalf("unexpected fleet change for high-qps: %+v", change)
		}

		// flaky overrides to 2 failures in 60s, open for 120s.
		tracker.Record("flaky", fail, false)
		time.Sleep(45 * time.Second) // Past default 30s window, within 60s override window.
		tracker.Record("flaky", fail, false)
		if !tracker.Open("flaky") {
			t.Fatal("flaky did not open on 2nd failure within 60s window")
		}
		change = <-tracker.changes
		if change.provider != "flaky" || change.until.Sub(time.Now()) != 120*time.Second {
			t.Fatalf("unexpected fleet change for flaky: %+v", change)
		}
		time.Sleep(119 * time.Second)
		if !tracker.Open("flaky") {
			t.Fatal("flaky closed before 120s open duration elapsed")
		}
		time.Sleep(time.Second)
		if tracker.Open("flaky") {
			t.Fatal("flaky stayed open past 120s open duration")
		}

		// Live reload: remove flaky override -> inherits installation default (8 failures).
		setSnapshot(&routing.Snapshot{
			InstallationHealthPolicy: &install,
			Providers:                map[string]routing.Provider{"flaky": {ID: "flaky"}},
		})
		// Complete half-open probe cleanly.
		if probed, granted := tracker.Claim("flaky"); !probed || !granted {
			t.Fatalf("expected half-open probe, got probed=%v granted=%v", probed, granted)
		}
		tracker.Record("flaky", events.AttemptFact{Class: events.ClassSuccess}, true)
		<-tracker.changes // closed notification
		for range 2 {
			tracker.Record("flaky", fail, false)
		}
		if tracker.Open("flaky") {
			t.Fatal("flaky still tripped after 2 failures after override was cleared")
		}
	})
}

func TestCoordinatorEffectiveCooldownOverrides(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		credID := "cred-1"
		slot := &routing.Slot{ID: "slot-1", CredentialID: &credID}

		coord := New(time.Now, stubGrants{}, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
		coord.SetPolicyResolver(func(providerID string) routing.HealthPolicy {
			if providerID == "custom" {
				return routing.HealthPolicy{
					FailureThreshold:          5,
					FailureWindowSeconds:      30,
					CircuitOpenSeconds:        30,
					RateLimitCooldownSeconds:  25,
					MaxCooldownSeconds:        45,
					CredentialCooldownSeconds: 180, // Intentionally > MaxCooldownSeconds.
				}
			}
			return routing.DefaultHealthPolicy()
		})

		// Rate limit without Retry-After uses provider's RateLimitCooldownSeconds (25s).
		coord.SkipSiblings(context.Background(), "custom", slot, 1, Failure{Class: string(upstream.RateLimit)})
		time.Sleep(24 * time.Second)
		if !coord.CoolingDown("custom", slot.ID) {
			t.Fatal("rate-limit cooldown ended before custom 25s default")
		}
		time.Sleep(time.Second)
		if coord.CoolingDown("custom", slot.ID) {
			t.Fatal("rate-limit cooldown lasted past custom 25s default")
		}

		// Rate limit with large Retry-After caps at provider's MaxCooldownSeconds (45s).
		coord.SkipSiblings(context.Background(), "custom", slot, 1, Failure{Class: string(upstream.RateLimit), RetryAfter: 10 * time.Minute})
		time.Sleep(44 * time.Second)
		if !coord.CoolingDown("custom", slot.ID) {
			t.Fatal("capped rate-limit cooldown ended before custom 45s cap")
		}
		time.Sleep(time.Second)
		if coord.CoolingDown("custom", slot.ID) {
			t.Fatal("capped rate-limit cooldown lasted past custom 45s cap")
		}

		// Credential refusal uses CredentialCooldownSeconds (180s) without clamping to MaxCooldownSeconds (45s).
		coord.SkipSiblings(context.Background(), "custom", slot, 1, Failure{Class: string(upstream.Credential)})
		time.Sleep(179 * time.Second)
		if !coord.CoolingDown("custom", credentialKey(slot, 1)) {
			t.Fatal("credential cooldown was clamped or ended before 180s")
		}
		time.Sleep(time.Second)
		if coord.CoolingDown("custom", credentialKey(slot, 1)) {
			t.Fatal("credential cooldown lasted past 180s")
		}
	})
}
