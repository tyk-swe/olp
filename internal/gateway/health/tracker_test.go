package health

import (
	"slices"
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

func TestHalfOpenProbeIsReleasedOnlyByItsOwnCompletion(t *testing.T) {
	const provider = "provider"
	for _, test := range []struct {
		name       string
		probeClass string
		wantOpen   bool
	}{
		{"success closes the circuit", events.ClassSuccess, false},
		{"failure reopens the circuit", "upstream_server", true},
	} {
		t.Run(test.name, func(t *testing.T) {
			clock := time.Date(2026, time.March, 10, 12, 0, 0, 0, time.UTC)
			tracker := NewTracker(func() time.Time { return clock })
			for range circuitFailures {
				tracker.Record(provider, events.AttemptFact{Class: "upstream_server"}, false)
			}
			if !tracker.Open(provider) {
				t.Fatal("repeated failures did not open the circuit")
			}
			clock = clock.Add(CircuitOpenFor)
			if probed, granted := tracker.Claim(provider); !probed || !granted {
				t.Fatalf("recovering circuit refused its probe: probed=%v granted=%v", probed, granted)
			}
			for _, unrelated := range []string{"rate_limit", "upstream_server"} {
				tracker.Record(provider, events.AttemptFact{Class: unrelated}, false)
				if _, granted := tracker.Claim(provider); granted {
					t.Fatalf("in-flight %s completion admitted a second probe", unrelated)
				}
			}
			tracker.Record(provider, events.AttemptFact{Class: test.probeClass}, true)
			if open := tracker.Open(provider); open != test.wantOpen {
				t.Fatalf("open after probe = %v, want %v", open, test.wantOpen)
			}
		})
	}
}

func TestCircuitCountsFailuresInASlidingWindow(t *testing.T) {
	const provider = "provider"
	for _, test := range []struct {
		name            string
		lastFailure     time.Duration
		resetBeforeLast bool
		wantOpen        bool
	}{
		{"oldest expired", 32 * time.Second, false, true},
		{"exactly 30 seconds", 56 * time.Second, false, true},
		{"just over 30 seconds", 56*time.Second + time.Nanosecond, false, false},
		{"success resets the window", 32 * time.Second, true, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			start := time.Unix(0, 0)
			now := start
			tracker := NewTracker(func() time.Time { return now })
			failure := events.AttemptFact{Class: "upstream_server"}
			for _, second := range []time.Duration{0, 26, 27, 28, 31} {
				now = start.Add(second * time.Second)
				tracker.Record(provider, failure, false)
				if tracker.Open(provider) {
					t.Fatalf("circuit opened with fewer than five recent failures at %ds", second)
				}
			}
			if test.resetBeforeLast {
				tracker.Record(provider, events.AttemptFact{Class: events.ClassSuccess}, false)
			}
			now = start.Add(test.lastFailure)
			tracker.Record(provider, failure, false)
			if open := tracker.Open(provider); open != test.wantOpen {
				t.Fatalf("open at %v = %v, want %v", test.lastFailure, open, test.wantOpen)
			}
		})
	}
}

func TestFleetPublishCooldownUpdatesAndClearsLocalMirrorImmediately(t *testing.T) {
	now := time.Date(2026, 4, 1, 12, 0, 0, 0, time.UTC)
	fleet := NewFleet(func() time.Time { return now })
	fleet.synced.Store(true)
	fleet.PublishCooldown("cred:1", now.Add(time.Minute))
	if !fleet.Cooling("cred:1") {
		t.Fatal("expected cred:1 to be cooling immediately after PublishCooldown")
	}
	fleet.PublishCooldown("cred:1", time.Time{})
	if fleet.Cooling("cred:1") {
		t.Fatal("expected cred:1 cooldown to clear immediately on zero PublishCooldown")
	}
}

type rotatingGrants struct {
	current int64
	refused []int64
}

func (g *rotatingGrants) GrantGeneration(string) int64 { return g.current }
func (g *rotatingGrants) CredentialRefused(_ string, generation int64) {
	g.refused = append(g.refused, generation)
}

func TestRotatingGrantCooldownFollowsTheRefusedGeneration(t *testing.T) {
	t.Parallel()
	grants := &rotatingGrants{current: 1}
	h := New(time.Now, grants, nil, nil)
	slot := &routing.Slot{ID: "primary", CredentialID: new("credential")}
	other := &routing.Slot{ID: "backup", CredentialID: new("credential")}
	failure := Failure{Class: string(upstream.Credential), Dispatched: true}
	if h.SkipSiblings(t.Context(), "provider", slot, 1, failure) || !h.Cooling(t.Context(), "provider", other) {
		t.Fatal("sibling using the same credential was allowed after a refusal")
	}
	grants.current++
	if h.Cooling(t.Context(), "provider", other) {
		t.Fatal("replacement inherited old cooldown")
	}
	h.SkipSiblings(t.Context(), "provider", slot, 2, failure)
	h.GrantRefreshed("provider", "credential")
	if !h.Cooling(t.Context(), "provider", slot) {
		t.Fatal("delayed refresh cleared a newer refusal")
	}
	h.SkipSiblings(t.Context(), "provider", slot, 2, Failure{Class: string(upstream.Credential), Dispatched: true, CallerCredential: true})
	if !slices.Equal(grants.refused, []int64{1, 2}) {
		t.Fatalf("caller-paid failure refreshed managed credentials: %v", grants.refused)
	}
}
