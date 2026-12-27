package health

import (
	"context"
	"log/slog"
	"maps"
	"sync"
	"sync/atomic"
	"time"

	"github.com/tyk-swe/olp/internal/limits/fleet"
)

// fleetPoll is how often a replica reads the fleet's circuits. Local
// transitions are published as they happen, so one reaches the fleet within
// one poll and one round trip.
const fleetPoll = 2 * time.Second

// circuitChange is one local circuit transition: open until a moment, or
// closed when the moment is zero.
type circuitChange struct {
	provider string
	until    time.Time
}

// Fleet holds the circuits the fleet and the active probes have opened,
// each until the moment it closes. A provider in it moves to the end of the
// attempt order rather than leaving it, so a fleet-wide false positive costs
// latency, never availability.
type cooldownChange struct {
	scope string
	until time.Time
}

type Fleet struct {
	open            atomic.Pointer[map[string]time.Time]
	cooldownMu      sync.Mutex
	cooldowns       atomic.Pointer[map[string]time.Time]
	cooldownChanges chan cooldownChange
	synced          atomic.Bool
	now             func() time.Time
}

func NewFleet(now func() time.Time) *Fleet {
	return &Fleet{now: now, cooldownChanges: make(chan cooldownChange, 64)}
}

// Marked reports whether any provider is marked, which keeps the check out
// of selection while the fleet is healthy.
func (f *Fleet) Marked() bool {
	open := f.open.Load()
	return open != nil && len(*open) > 0
}

// Unhealthy reports whether the fleet has an open circuit for the provider.
func (f *Fleet) Unhealthy(providerID string) bool {
	open := f.open.Load()
	if open == nil {
		return false
	}
	until, ok := (*open)[providerID]
	return ok && f.now().Before(until)
}

func (f *Fleet) MirroringCooldowns() bool {
	return f != nil && f.synced.Load()
}

func (f *Fleet) Cooling(scopes ...string) bool {
	if f == nil {
		return false
	}
	active := f.cooldowns.Load()
	if active == nil || len(*active) == 0 {
		return false
	}
	now := f.now()
	for _, scope := range scopes {
		if until, ok := (*active)[scope]; ok && now.Before(until) {
			return true
		}
	}
	return false
}

func (f *Fleet) PublishCooldown(scope string, until time.Time) {
	if f == nil || !f.synced.Load() {
		return
	}
	f.cooldownMu.Lock()
	prev := f.cooldowns.Load()
	var next map[string]time.Time
	if prev != nil {
		next = maps.Clone(*prev)
	} else {
		next = map[string]time.Time{}
	}
	if until.IsZero() {
		delete(next, scope)
	} else if existing, ok := next[scope]; !ok || until.After(existing) {
		next[scope] = until
	}
	f.cooldowns.Store(&next)
	f.cooldownMu.Unlock()
	select {
	case f.cooldownChanges <- cooldownChange{scope: scope, until: until}:
	default:
	}
}

// Follow shares the local circuit transitions with the fleet and follows the
// fleet's, until ctx ends. timeout bounds each round trip to the shared state.
func (f *Fleet) Follow(ctx context.Context, local *Tracker, shared *fleet.State, timeout time.Duration, log *slog.Logger) {
	ticker := time.NewTicker(fleetPoll)
	defer ticker.Stop()
	f.poll(ctx, local, shared, timeout)
	for {
		select {
		case <-ctx.Done():
			return
		case change := <-local.changes:
			call, cancel := context.WithTimeout(ctx, timeout)
			err := shared.PublishCircuit(call, change.provider, change.until)
			cancel()
			if err != nil {
				log.Warn("circuit transition not shared with the fleet", "provider_id", change.provider, "error", err.Error())
			}
		case change := <-f.cooldownChanges:
			call, cancel := context.WithTimeout(ctx, timeout)
			err := shared.PublishCooldown(call, change.scope, change.until)
			cancel()
			if err != nil {
				log.Warn("cooldown transition not shared with the fleet", "scope", change.scope, "error", err.Error())
			}
		case <-ticker.C:
			f.poll(ctx, local, shared, timeout)
		}
	}
}

// poll replaces the fleet's circuits with the shared state. An unreadable
// state forgets them: a stale mark would outlive its bound.
func (f *Fleet) poll(ctx context.Context, local *Tracker, shared *fleet.State, timeout time.Duration) {
	call, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	now := f.now()
	open, resets, err := shared.CircuitSnapshot(call, now)
	if err != nil {
		f.open.Store(nil)
		f.cooldowns.Store(nil)
		f.synced.Store(false)
		return
	}
	f.open.Store(&open)
	for provider, resetAt := range resets {
		local.applyReset(provider, resetAt)
	}
	cooldowns, err := shared.Cooldowns(call, now)
	if err != nil {
		f.cooldownMu.Lock()
		f.cooldowns.Store(nil)
		f.synced.Store(false)
		f.cooldownMu.Unlock()
		return
	}
	f.cooldownMu.Lock()
	f.cooldowns.Store(&cooldowns)
	f.synced.Store(true)
	f.cooldownMu.Unlock()
}
