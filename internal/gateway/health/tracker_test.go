package health

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	"github.com/tyk-swe/olp/internal/gateway/events"
	"github.com/tyk-swe/olp/internal/limits/fleet"
	"github.com/tyk-swe/olp/internal/limits/scripts"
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

type circuitStore map[string]any

func (c circuitStore) Do(_ context.Context, args ...string) (any, error) {
	switch args[0] {
	case "HSET":
		c[args[2]] = args[3]
	case "HDEL":
		delete(c, args[2])
	case "HGETALL":
		return map[string]any(c), nil
	case "ZRANGEBYSCORE":
		return []any{}, nil
	}
	return int64(1), nil
}

func (circuitStore) Pipeline(context.Context, ...[]string) ([]any, error) {
	return nil, nil
}

func TestFleetResetReopensLocalTraffic(t *testing.T) {
	t.Parallel()
	const provider = "11111111-1111-1111-1111-111111111111"
	const credential = "credential:ambient"
	now := time.Now()
	clock := func() time.Time { return now }
	tracker, mirror := NewTracker(clock), NewFleet(clock)
	runner, err := scripts.NewRunner(circuitStore{}, "test")
	if err != nil {
		t.Fatal(err)
	}
	shared := fleet.New(runner)
	ctx := t.Context()
	fail := func() {
		for range circuitFailures {
			tracker.Record(provider, events.AttemptFact{Class: "upstream_server"}, false)
		}
		tracker.Cooldown(provider, credential, 30*time.Second)
	}
	fail()
	tracker.Cooldown("other", credential, 30*time.Second)
	if _, granted := tracker.Claim(provider); granted {
		t.Fatal("expected original local circuit to reject traffic")
	}
	now = now.Add(time.Second)
	if err := shared.PublishCircuit(ctx, provider, time.Time{}); err != nil {
		t.Fatal(err)
	}
	if err := shared.ClearProviderCooldowns(ctx, provider, now); err != nil {
		t.Fatal(err)
	}
	mirror.poll(ctx, tracker, shared, time.Second)
	if probed, granted := tracker.Claim(provider); !granted || probed || tracker.CoolingDown(provider, credential) {
		t.Fatal("fleet reset did not restore ordinary traffic on the gateway that opened the circuit")
	}
	if !tracker.CoolingDown("other", credential) {
		t.Fatal("reset cleared another provider's cooldown")
	}
	now = now.Add(time.Second)
	fail()
	mirror.poll(ctx, tracker, shared, time.Second)
	if !tracker.Open(provider) || !tracker.CoolingDown(provider, credential) {
		t.Fatal("re-reading an old reset cleared newer local failures")
	}
}
