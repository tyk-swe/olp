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
