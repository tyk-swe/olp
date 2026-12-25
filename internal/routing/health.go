package routing

import (
	"fmt"
	"time"

	"github.com/tyk-swe/olp/internal/domain/ptr"
)

// Defaults and bounds for circuit-breaker and cooldown settings.
const (
	DefaultFailureThreshold          = 5
	DefaultFailureWindowSeconds      = 30
	DefaultCircuitOpenSeconds        = 30
	DefaultRateLimitCooldownSeconds  = 10
	DefaultMaxCooldownSeconds        = 60
	DefaultCredentialCooldownSeconds = 60

	MinFailureThreshold      = 1
	MaxFailureThreshold      = 1000
	MinHealthDurationSeconds = 1
	MaxHealthDurationSeconds = 3600
)

// HealthPolicy defines optional circuit-breaker and cooldown overrides.
// Any nil field inherits from installation defaults or built-in defaults.
type HealthPolicy struct {
	FailureThreshold          *int   `json:"failure_threshold,omitempty"`
	FailureWindowSeconds      *int64 `json:"failure_window_seconds,omitempty"`
	CircuitOpenSeconds        *int64 `json:"circuit_open_seconds,omitempty"`
	RateLimitCooldownSeconds  *int64 `json:"rate_limit_cooldown_seconds,omitempty"`
	MaxCooldownSeconds        *int64 `json:"max_cooldown_seconds,omitempty"`
	CredentialCooldownSeconds *int64 `json:"credential_cooldown_seconds,omitempty"`
}

// EffectiveHealthPolicy is the resolved, validated circuit-breaker and cooldown
// policy for a single provider.
type EffectiveHealthPolicy struct {
	FailureThreshold   int
	FailureWindow      time.Duration
	CircuitOpenFor     time.Duration
	RateLimitCooldown  time.Duration
	MaxCooldown        time.Duration
	CredentialCooldown time.Duration
}

// DefaultHealthPolicy returns the built-in default health policy.
func DefaultHealthPolicy() EffectiveHealthPolicy {
	return EffectiveHealthPolicy{
		FailureThreshold:   DefaultFailureThreshold,
		FailureWindow:      DefaultFailureWindowSeconds * time.Second,
		CircuitOpenFor:     DefaultCircuitOpenSeconds * time.Second,
		RateLimitCooldown:  DefaultRateLimitCooldownSeconds * time.Second,
		MaxCooldown:        DefaultMaxCooldownSeconds * time.Second,
		CredentialCooldown: DefaultCredentialCooldownSeconds * time.Second,
	}
}

// ResolveHealthPolicy merges built-in defaults, optional installation defaults,
// and optional per-provider overrides into an effective policy.
func ResolveHealthPolicy(defaults, override *HealthPolicy) EffectiveHealthPolicy {
	effective := DefaultHealthPolicy()
	applyHealthPolicy(&effective, defaults)
	applyHealthPolicy(&effective, override)
	return effective
}

func applyHealthPolicy(dst *EffectiveHealthPolicy, src *HealthPolicy) {
	if src == nil {
		return
	}
	if src.FailureThreshold != nil {
		dst.FailureThreshold = *src.FailureThreshold
	}
	if src.FailureWindowSeconds != nil {
		dst.FailureWindow = time.Duration(*src.FailureWindowSeconds) * time.Second
	}
	if src.CircuitOpenSeconds != nil {
		dst.CircuitOpenFor = time.Duration(*src.CircuitOpenSeconds) * time.Second
	}
	if src.RateLimitCooldownSeconds != nil {
		dst.RateLimitCooldown = time.Duration(*src.RateLimitCooldownSeconds) * time.Second
	}
	if src.MaxCooldownSeconds != nil {
		dst.MaxCooldown = time.Duration(*src.MaxCooldownSeconds) * time.Second
	}
	if src.CredentialCooldownSeconds != nil {
		dst.CredentialCooldown = time.Duration(*src.CredentialCooldownSeconds) * time.Second
	}
}

// CooldownDuration bounds how long one rate-limit rejection sidelines a slot.
// An upstream that named no delay gets the default wait (capped by MaxCooldown),
// and one that named a longer delay is bounded by MaxCooldown.
func (p EffectiveHealthPolicy) CooldownDuration(retryAfter time.Duration) time.Duration {
	if retryAfter <= 0 {
		return min(p.RateLimitCooldown, p.MaxCooldown)
	}
	return min(retryAfter, p.MaxCooldown)
}

// Configured returns nil when no override field is set.
func (p *HealthPolicy) Configured() *HealthPolicy {
	if p == nil {
		return nil
	}
	if p.FailureThreshold == nil &&
		p.FailureWindowSeconds == nil &&
		p.CircuitOpenSeconds == nil &&
		p.RateLimitCooldownSeconds == nil &&
		p.MaxCooldownSeconds == nil &&
		p.CredentialCooldownSeconds == nil {
		return nil
	}
	return p
}

// Clone returns a deep copy of the policy.
func (p *HealthPolicy) Clone() *HealthPolicy {
	if p == nil {
		return nil
	}
	return &HealthPolicy{
		FailureThreshold:          ptr.Clone(p.FailureThreshold),
		FailureWindowSeconds:      ptr.Clone(p.FailureWindowSeconds),
		CircuitOpenSeconds:        ptr.Clone(p.CircuitOpenSeconds),
		RateLimitCooldownSeconds:  ptr.Clone(p.RateLimitCooldownSeconds),
		MaxCooldownSeconds:        ptr.Clone(p.MaxCooldownSeconds),
		CredentialCooldownSeconds: ptr.Clone(p.CredentialCooldownSeconds),
	}
}

// Validate checks every set field against its allowed range.
func (p *HealthPolicy) Validate(field string) error {
	if p == nil {
		return nil
	}
	if p.FailureThreshold != nil && (*p.FailureThreshold < MinFailureThreshold || *p.FailureThreshold > MaxFailureThreshold) {
		return invalidValue(field+".failure_threshold", fmt.Sprintf("Use a failure threshold between %d and %d.", MinFailureThreshold, MaxFailureThreshold))
	}
	durationChecks := []struct {
		name  string
		value *int64
	}{
		{"failure_window_seconds", p.FailureWindowSeconds},
		{"circuit_open_seconds", p.CircuitOpenSeconds},
		{"rate_limit_cooldown_seconds", p.RateLimitCooldownSeconds},
		{"max_cooldown_seconds", p.MaxCooldownSeconds},
		{"credential_cooldown_seconds", p.CredentialCooldownSeconds},
	}
	for _, check := range durationChecks {
		if check.value != nil && (*check.value < MinHealthDurationSeconds || *check.value > MaxHealthDurationSeconds) {
			return invalidValue(field+"."+check.name, fmt.Sprintf("Use a duration between %d and %d seconds.", MinHealthDurationSeconds, MaxHealthDurationSeconds))
		}
	}
	return nil
}
