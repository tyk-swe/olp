package health

import (
	"testing"
	"testing/synctest"
	"time"

	"github.com/tyk-swe/olp/internal/gateway/events"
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
