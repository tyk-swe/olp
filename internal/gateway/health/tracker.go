package health

import (
	"sync"
	"sync/atomic"
	"time"

	"github.com/tyk-swe/olp/internal/gateway/events"
	"github.com/tyk-swe/olp/internal/routing"
)

const (
	circuitFailures    = routing.DefaultFailureThreshold
	circuitWindow      = routing.DefaultFailureWindowSeconds * time.Second
	CircuitOpenFor     = routing.DefaultCircuitOpenSeconds * time.Second
	CredentialCooldown = routing.DefaultCredentialCooldownSeconds * time.Second
	rateLimitCooldown  = routing.DefaultRateLimitCooldownSeconds * time.Second
	maxCooldown        = routing.DefaultMaxCooldownSeconds * time.Second
)

// PolicyLookup resolves the effective circuit-breaker and cooldown policy for a
// provider ID from the active runtime snapshot.
type PolicyLookup func(providerID string) routing.EffectiveHealthPolicy

// Tracker keeps in-memory provider circuit state and credential slot
// cooldowns.
type Tracker struct {
	mu           sync.RWMutex
	providers    map[string]*providerHealth
	now          func() time.Time
	policyLookup atomic.Pointer[PolicyLookup]
	// changes carries circuit transitions to the fleet.
	changes chan circuitChange
}

type providerHealth struct {
	failureTimes  []time.Time
	openUntil     time.Time
	openUntilNano atomic.Int64
	probing       atomic.Bool
	cooldowns     map[string]time.Time
}

func NewTracker(now func() time.Time) *Tracker {
	return &Tracker{providers: map[string]*providerHealth{}, now: now, changes: make(chan circuitChange, 64)}
}

// SetPolicyLookup configures a dynamic lookup for per-provider health policies.
// Passing nil restores the built-in default policy for all providers.
func (h *Tracker) SetPolicyLookup(lookup PolicyLookup) {
	if lookup == nil {
		h.policyLookup.Store(nil)
		return
	}
	h.policyLookup.Store(&lookup)
}

func (h *Tracker) effectivePolicy(providerID string) routing.EffectiveHealthPolicy {
	if lookup := h.policyLookup.Load(); lookup != nil && *lookup != nil {
		return (*lookup)(providerID)
	}
	return routing.DefaultHealthPolicy()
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
	duration := h.effectivePolicy(providerID).CooldownDuration(d)
	h.CooldownFor(providerID, slotID, duration)
}

// CooldownFor records an already-resolved cooldown duration for a credential or slot.
func (h *Tracker) CooldownFor(providerID, slotID string, d time.Duration) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.provider(providerID).cooldowns[slotID] = h.now().Add(d)
}

// EndCooldown ends a credential slot's cooldown before it runs out.
func (h *Tracker) EndCooldown(providerID, slotID string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	delete(h.provider(providerID).cooldowns, slotID)
}

// CooldownDuration bounds how long one rejection sidelines a credential slot
// using the default health policy.
func CooldownDuration(d time.Duration) time.Duration {
	return routing.DefaultHealthPolicy().CooldownDuration(d)
}

// Record folds one attempt into the circuit. probe says
// the attempt holds the half-open probe, which only its own completion releases.
func (h *Tracker) Record(providerID string, fact events.AttemptFact, probe bool) {
	if !probe && fact.Class == "success" {
		h.mu.RLock()
		p := h.providers[providerID]
		clean := p == nil || (len(p.failureTimes) == 0 && p.openUntilNano.Load() == 0 && len(p.cooldowns) == 0)
		h.mu.RUnlock()
		if clean {
			return
		}
	}
	policy := h.effectivePolicy(providerID)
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
		p.resetFailures(policy.FailureThreshold)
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
		p.setOpenUntil(now.Add(policy.CircuitOpenFor))
		p.resetFailures(policy.FailureThreshold)
		h.publish(providerID, p.openUntil)
		return
	}
	expired := 0
	for expired < len(p.failureTimes) && now.Sub(p.failureTimes[expired]) > policy.FailureWindow {
		expired++
	}
	if expired > 0 {
		remaining := copy(p.failureTimes, p.failureTimes[expired:])
		p.failureTimes = p.failureTimes[:remaining]
	}
	p.failureTimes = append(p.failureTimes, now)
	if len(p.failureTimes) >= policy.FailureThreshold {
		p.setOpenUntil(now.Add(policy.CircuitOpenFor))
		p.resetFailures(policy.FailureThreshold)
		h.publish(providerID, p.openUntil)
	}
}

func (p *providerHealth) resetFailures(threshold int) {
	if cap(p.failureTimes) > threshold {
		p.failureTimes = nil
		return
	}
	p.failureTimes = p.failureTimes[:0]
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
