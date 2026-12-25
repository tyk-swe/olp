package routing

import (
	"fmt"
	"time"

	"github.com/tyk-swe/olp/internal/domain/ptr"
)

// Defaults and bounds for circuit-breaker and cooldown health policies.
const (
	DefaultHealthFailureThreshold          = 5
	DefaultHealthFailureWindowSeconds      = 30
	DefaultHealthCircuitOpenSeconds        = 30
	DefaultHealthRateLimitCooldownSeconds  = 10
	DefaultHealthMaxCooldownSeconds        = 60
	DefaultHealthCredentialCooldownSeconds = 60

	MinHealthFailureThreshold = 1
	MaxHealthFailureThreshold = 1000
	MinHealthDurationSeconds  = 1
	MaxHealthDurationSeconds  = 3600
)

// HealthPolicy holds resolved circuit-breaker and cooldown thresholds for a
// provider or for installation-wide defaults.
type HealthPolicy struct {
	FailureThreshold          int   `json:"failure_threshold"`
	FailureWindowSeconds      int64 `json:"failure_window_seconds"`
	CircuitOpenSeconds        int64 `json:"circuit_open_seconds"`
	RateLimitCooldownSeconds  int64 `json:"rate_limit_cooldown_seconds"`
	MaxCooldownSeconds        int64 `json:"max_cooldown_seconds"`
	CredentialCooldownSeconds int64 `json:"credential_cooldown_seconds"`
}

// HealthPolicyOverride specifies optional per-provider circuit-breaker and
// cooldown overrides. Omitted fields inherit installation defaults.
type HealthPolicyOverride struct {
	FailureThreshold          *int   `json:"failure_threshold,omitempty"`
	FailureWindowSeconds      *int64 `json:"failure_window_seconds,omitempty"`
	CircuitOpenSeconds        *int64 `json:"circuit_open_seconds,omitempty"`
	RateLimitCooldownSeconds  *int64 `json:"rate_limit_cooldown_seconds,omitempty"`
	MaxCooldownSeconds        *int64 `json:"max_cooldown_seconds,omitempty"`
	CredentialCooldownSeconds *int64 `json:"credential_cooldown_seconds,omitempty"`
}

// DefaultHealthPolicy returns the built-in circuit-breaker and cooldown defaults.
func DefaultHealthPolicy() HealthPolicy {
	return HealthPolicy{
		FailureThreshold:          DefaultHealthFailureThreshold,
		FailureWindowSeconds:      DefaultHealthFailureWindowSeconds,
		CircuitOpenSeconds:        DefaultHealthCircuitOpenSeconds,
		RateLimitCooldownSeconds:  DefaultHealthRateLimitCooldownSeconds,
		MaxCooldownSeconds:        DefaultHealthMaxCooldownSeconds,
		CredentialCooldownSeconds: DefaultHealthCredentialCooldownSeconds,
	}
}

// Normalized fills any unset or out-of-range fields with built-in defaults.
func (p HealthPolicy) Normalized() HealthPolicy {
	out := p
	if out.FailureThreshold < MinHealthFailureThreshold || out.FailureThreshold > MaxHealthFailureThreshold {
		out.FailureThreshold = DefaultHealthFailureThreshold
	}
	if out.FailureWindowSeconds < MinHealthDurationSeconds || out.FailureWindowSeconds > MaxHealthDurationSeconds {
		out.FailureWindowSeconds = DefaultHealthFailureWindowSeconds
	}
	if out.CircuitOpenSeconds < MinHealthDurationSeconds || out.CircuitOpenSeconds > MaxHealthDurationSeconds {
		out.CircuitOpenSeconds = DefaultHealthCircuitOpenSeconds
	}
	if out.RateLimitCooldownSeconds < MinHealthDurationSeconds || out.RateLimitCooldownSeconds > MaxHealthDurationSeconds {
		out.RateLimitCooldownSeconds = DefaultHealthRateLimitCooldownSeconds
	}
	if out.MaxCooldownSeconds < MinHealthDurationSeconds || out.MaxCooldownSeconds > MaxHealthDurationSeconds {
		out.MaxCooldownSeconds = DefaultHealthMaxCooldownSeconds
	}
	if out.CredentialCooldownSeconds < MinHealthDurationSeconds || out.CredentialCooldownSeconds > MaxHealthDurationSeconds {
		out.CredentialCooldownSeconds = DefaultHealthCredentialCooldownSeconds
	}
	return out
}

// WithOverride returns a copy of p with any non-nil fields from override applied.
func (p HealthPolicy) WithOverride(override *HealthPolicyOverride) HealthPolicy {
	out := p.Normalized()
	if override == nil {
		return out
	}
	if override.FailureThreshold != nil {
		out.FailureThreshold = *override.FailureThreshold
	}
	if override.FailureWindowSeconds != nil {
		out.FailureWindowSeconds = *override.FailureWindowSeconds
	}
	if override.CircuitOpenSeconds != nil {
		out.CircuitOpenSeconds = *override.CircuitOpenSeconds
	}
	if override.RateLimitCooldownSeconds != nil {
		out.RateLimitCooldownSeconds = *override.RateLimitCooldownSeconds
	}
	if override.MaxCooldownSeconds != nil {
		out.MaxCooldownSeconds = *override.MaxCooldownSeconds
	}
	if override.CredentialCooldownSeconds != nil {
		out.CredentialCooldownSeconds = *override.CredentialCooldownSeconds
	}
	return out.Normalized()
}

// Validate checks all fields of a resolved HealthPolicy against allowed bounds.
func (p HealthPolicy) Validate(field string) error {
	if p.FailureThreshold < MinHealthFailureThreshold || p.FailureThreshold > MaxHealthFailureThreshold {
		return invalidValue(field+".failure_threshold", fmt.Sprintf("Use an integer from %d to %d.", MinHealthFailureThreshold, MaxHealthFailureThreshold))
	}
	if err := validateHealthDuration(field+".failure_window_seconds", p.FailureWindowSeconds); err != nil {
		return err
	}
	if err := validateHealthDuration(field+".circuit_open_seconds", p.CircuitOpenSeconds); err != nil {
		return err
	}
	if err := validateHealthDuration(field+".rate_limit_cooldown_seconds", p.RateLimitCooldownSeconds); err != nil {
		return err
	}
	if err := validateHealthDuration(field+".max_cooldown_seconds", p.MaxCooldownSeconds); err != nil {
		return err
	}
	return validateHealthDuration(field+".credential_cooldown_seconds", p.CredentialCooldownSeconds)
}

// FailureWindow returns the sliding window for counting consecutive failures.
func (p HealthPolicy) FailureWindow() time.Duration {
	return time.Duration(p.Normalized().FailureWindowSeconds) * time.Second
}

// CircuitOpenDuration returns how long an opened circuit stays open.
func (p HealthPolicy) CircuitOpenDuration() time.Duration {
	return time.Duration(p.Normalized().CircuitOpenSeconds) * time.Second
}

// RateLimitCooldown returns the default cooldown when no Retry-After delay is given.
func (p HealthPolicy) RateLimitCooldown() time.Duration {
	return time.Duration(p.Normalized().RateLimitCooldownSeconds) * time.Second
}

// MaxCooldown returns the upper cap on a rate-limit cooldown duration.
func (p HealthPolicy) MaxCooldown() time.Duration {
	return time.Duration(p.Normalized().MaxCooldownSeconds) * time.Second
}

// CredentialCooldown returns the cooldown applied after a credential refusal.
func (p HealthPolicy) CredentialCooldown() time.Duration {
	return time.Duration(p.Normalized().CredentialCooldownSeconds) * time.Second
}

// CooldownDuration bounds a requested rate-limit cooldown delay using this policy.
func (p HealthPolicy) CooldownDuration(d time.Duration) time.Duration {
	resolved := p.Normalized()
	if d <= 0 {
		return time.Duration(resolved.RateLimitCooldownSeconds) * time.Second
	}
	return min(d, time.Duration(resolved.MaxCooldownSeconds)*time.Second)
}

// IsEmpty reports whether o sets no override fields.
func (o *HealthPolicyOverride) IsEmpty() bool {
	return o == nil || (o.FailureThreshold == nil &&
		o.FailureWindowSeconds == nil &&
		o.CircuitOpenSeconds == nil &&
		o.RateLimitCooldownSeconds == nil &&
		o.MaxCooldownSeconds == nil &&
		o.CredentialCooldownSeconds == nil)
}

// Clone returns a deep copy of o, or nil when o is nil.
func (o *HealthPolicyOverride) Clone() *HealthPolicyOverride {
	if o == nil {
		return nil
	}
	return &HealthPolicyOverride{
		FailureThreshold:          ptr.Clone(o.FailureThreshold),
		FailureWindowSeconds:      ptr.Clone(o.FailureWindowSeconds),
		CircuitOpenSeconds:        ptr.Clone(o.CircuitOpenSeconds),
		RateLimitCooldownSeconds:  ptr.Clone(o.RateLimitCooldownSeconds),
		MaxCooldownSeconds:        ptr.Clone(o.MaxCooldownSeconds),
		CredentialCooldownSeconds: ptr.Clone(o.CredentialCooldownSeconds),
	}
}

// Validate checks every set override field against allowed bounds.
func (o *HealthPolicyOverride) Validate(field string) error {
	if o == nil {
		return nil
	}
	if o.FailureThreshold != nil {
		if *o.FailureThreshold < MinHealthFailureThreshold || *o.FailureThreshold > MaxHealthFailureThreshold {
			return invalidValue(field+".failure_threshold", fmt.Sprintf("Use an integer from %d to %d.", MinHealthFailureThreshold, MaxHealthFailureThreshold))
		}
	}
	if o.FailureWindowSeconds != nil {
		if err := validateHealthDuration(field+".failure_window_seconds", *o.FailureWindowSeconds); err != nil {
			return err
		}
	}
	if o.CircuitOpenSeconds != nil {
		if err := validateHealthDuration(field+".circuit_open_seconds", *o.CircuitOpenSeconds); err != nil {
			return err
		}
	}
	if o.RateLimitCooldownSeconds != nil {
		if err := validateHealthDuration(field+".rate_limit_cooldown_seconds", *o.RateLimitCooldownSeconds); err != nil {
			return err
		}
	}
	if o.MaxCooldownSeconds != nil {
		if err := validateHealthDuration(field+".max_cooldown_seconds", *o.MaxCooldownSeconds); err != nil {
			return err
		}
	}
	if o.CredentialCooldownSeconds != nil {
		if err := validateHealthDuration(field+".credential_cooldown_seconds", *o.CredentialCooldownSeconds); err != nil {
			return err
		}
	}
	return nil
}

func validateHealthDuration(field string, seconds int64) error {
	if seconds < MinHealthDurationSeconds || seconds > MaxHealthDurationSeconds {
		return invalidValue(field, fmt.Sprintf("Use an integer from %d to %d seconds.", MinHealthDurationSeconds, MaxHealthDurationSeconds))
	}
	return nil
}
