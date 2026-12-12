package health

import (
	"sync"
	"sync/atomic"
	"time"

	"github.com/tyk-swe/olp/internal/gateway/events"
)

const (
	circuitFailures    = 5
	circuitWindow      = 30 * time.Second
	CircuitOpenFor     = 30 * time.Second
	CredentialCooldown = time.Minute
	rateLimitCooldown  = 10 * time.Second
	maxCooldown        = time.Minute
)

// Tracker keeps in-memory provider circuit state and credential slot
// cooldowns.
type Tracker struct {
	mu        sync.RWMutex
	providers map[string]*providerHealth
	now       func() time.Time
	// changes carries circuit transitions to the fleet.
	changes chan circuitChange
}

type providerHealth struct {
	failures      int
	failureTimes  [circuitFailures]time.Time
	openUntil     time.Time
	openUntilNano atomic.Int64
	probing       atomic.Bool
	cooldowns     map[string]time.Time
}

func NewTracker(now func() time.Time) *Tracker {
	return &Tracker{providers: map[string]*providerHealth{}, now: now, changes: make(chan circuitChange, 64)}
}

func (h *Tracker) provider(id string) *providerHealth {
	p := h.providers[id]
	if p == nil {
		p = &providerHealth{cooldowns: map[string]time.Time{}}
		h.providers[id] = p
	}
	return p
}

func (p *providerHealth) setOpenUntil(until time.Time) {
	p.openUntil = until
	if until.IsZero() {
		p.openUntilNano.Store(0)
	} else {
		p.openUntilNano.Store(until.UnixNano())
	}
}

func (p *providerHealth) isOpen(now time.Time) bool {
	if p == nil {
		return false
	}
	if p.probing.Load() {
		return true
	}
	until := p.openUntilNano.Load()
	return until != 0 && now.UnixNano() < until
}

// Open reports whether the provider circuit currently rejects attempts.
func (h *Tracker) Open(providerID string) bool {
	h.mu.RLock()
	p := h.providers[providerID]
	h.mu.RUnlock()
	if p == nil {
		return false
	}
	if p.probing.Load() {
		return true
	}
	until := p.openUntilNano.Load()
	return until != 0 && h.now().UnixNano() < until
}

// OpenCircuits counts providers whose circuit is open or half-open right now.
// It is the source of the olp_open_target_circuits metric.
func (h *Tracker) OpenCircuits() int64 {
	h.mu.RLock()
	defer h.mu.RUnlock()
	now := h.now()
	var count int64
	for _, p := range h.providers {
		if p.isOpen(now) {
			count++
		}
	}
	return count
}

// CoolingDown reports whether a credential slot is paused after a failure.
func (h *Tracker) CoolingDown(providerID, slotID string) bool {
	h.mu.RLock()
	p := h.providers[providerID]
	if p == nil || len(p.cooldowns) == 0 {
		h.mu.RUnlock()
		return false
	}
	until := p.cooldowns[slotID]
	h.mu.RUnlock()
	return !until.IsZero() && h.now().Before(until)
}

func (h *Tracker) Cooldown(providerID, slotID string, d time.Duration) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.provider(providerID).cooldowns[slotID] = h.now().Add(CooldownDuration(d))
}

// EndCooldown ends a credential slot's cooldown before it runs out.
func (h *Tracker) EndCooldown(providerID, slotID string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	delete(h.provider(providerID).cooldowns, slotID)
}

// CooldownDuration bounds how long one rejection sidelines a credential slot.
// An upstream that named no delay gets the default wait, and one that named an
// implausible delay is not believed past the cap: a slot that never comes back
// is a slot that silently shrinks the pool. The shared cooldown every replica
// reads is written for the same span as the local one.
func CooldownDuration(d time.Duration) time.Duration {
	if d <= 0 {
		return rateLimitCooldown
	}
	return min(d, maxCooldown)
}

// Record folds one attempt into the circuit. probe says
// the attempt holds the half-open probe, which only its own completion releases.
func (h *Tracker) Record(providerID string, fact events.AttemptFact, probe bool) {
	if !probe && fact.Class == "success" {
		h.mu.RLock()
		p := h.providers[providerID]
		clean := p == nil || (p.failures == 0 && p.openUntilNano.Load() == 0 && len(p.cooldowns) == 0)
		h.mu.RUnlock()
		if clean {
			return
		}
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	now := h.now()
	p := h.provider(providerID)
	if probe {
		p.probing.Store(false)
	}
	// Grant generations have separate cooldowns. Retire expired ones
	// even when a gateway missed intermediate refresh notifications.
	for key, until := range p.cooldowns {
		if !now.Before(until) {
			delete(p.cooldowns, key)
		}
	}
	if fact.LocalRefusal && fact.Class != events.ClassSuccess {
		return
	}
	switch fact.Class {
	case "success":
		p.failures = 0
		if probe && !p.openUntil.IsZero() {
			p.setOpenUntil(time.Time{})
			h.publish(providerID, p.openUntil)
		}
		return
	case "rate_limit":
		return
	case "upstream_server", "connect", "timeout", "protocol":
	case "ambiguous":
		// Ambiguity changes retry permission, not the evidence that the
		// connection or provider failed to produce a usable response. That
		// evidence counts for a strict interaction, and for traffic a plugin
		// carries, whose every failure after sending is ambiguous; other
		// side-effecting operations leave their ambiguous failures out.
		if fact.Interaction == nil {
			return
		}
	default:
		return
	}
	if probe {
		p.setOpenUntil(now.Add(CircuitOpenFor))
		p.failures = 0
		h.publish(providerID, p.openUntil)
		return
	}
	expired := 0
	for expired < p.failures && now.Sub(p.failureTimes[expired]) > circuitWindow {
		expired++
	}
	if expired > 0 {
		p.failures = copy(p.failureTimes[:], p.failureTimes[expired:p.failures])
	}
	p.failureTimes[p.failures] = now
	p.failures++
	if p.failures >= circuitFailures {
		p.setOpenUntil(now.Add(CircuitOpenFor))
		p.failures = 0
		h.publish(providerID, p.openUntil)
	}
}

// publish hands a circuit transition to the fleet without waiting: a full
// queue drops it, and the circuit still holds on this gateway.
func (h *Tracker) publish(providerID string, until time.Time) {
	select {
	case h.changes <- circuitChange{provider: providerID, until: until}:
	default:
	}
}

// Claim reserves the one half-open endpoint probe. The first return value
// reports whether the probe was acquired: Record releases it once the attempt
// lands, and ReleaseProbe returns it when a local step fails before dispatch.
// Credential-only outcomes release it in Record without charging an endpoint
// failure.
func (h *Tracker) Claim(id string) (probed, granted bool) {
	h.mu.RLock()
	p := h.providers[id]
	if p == nil || (!p.probing.Load() && p.openUntilNano.Load() == 0) {
		h.mu.RUnlock()
		return false, true
	}
	h.mu.RUnlock()
	h.mu.Lock()
	defer h.mu.Unlock()
	p = h.provider(id)
	if p.probing.Load() || h.now().Before(p.openUntil) {
		return false, false
	}
	probed = !p.openUntil.IsZero()
	if probed {
		p.probing.Store(true)
	}
	return probed, true
}

// ReleaseProbe returns a claimed half-open probe whose attempt was abandoned
// before dispatch, leaving the endpoint free for the next sibling.
func (h *Tracker) ReleaseProbe(id string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.provider(id).probing.Store(false)
}
