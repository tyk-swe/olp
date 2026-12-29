package routing

import (
	"errors"
	"testing"
	"time"
)

func TestHealthPolicyDefaultsAndInheritance(t *testing.T) {
	t.Parallel()

	defaults := DefaultHealthPolicy()
	if defaults.FailureThreshold != 5 ||
		defaults.FailureWindow() != 30*time.Second ||
		defaults.CircuitOpenDuration() != 30*time.Second ||
		defaults.CooldownDuration(0) != 10*time.Second ||
		defaults.CooldownDuration(2*time.Minute) != 60*time.Second ||
		defaults.CredentialCooldown() != 60*time.Second {
		t.Fatalf("unexpected default health policy: %+v", defaults)
	}

	install := HealthPolicy{
		FailureThreshold:          10,
		FailureWindowSeconds:      45,
		CircuitOpenSeconds:        20,
		RateLimitCooldownSeconds:  15,
		MaxCooldownSeconds:        90,
		CredentialCooldownSeconds: 120,
	}
	snapshot := &Snapshot{
		InstallationHealthPolicy: &install,
		Providers: map[string]Provider{
			"default-provider": {ID: "default-provider"},
			"partial-provider": {
				ID: "partial-provider",
				HealthPolicy: &HealthPolicyOverride{
					FailureThreshold:   new(2),
					CircuitOpenSeconds: new(int64(120)),
				},
			},
		},
	}
	view := snapshot.ReadOnly()

	gotDefault := view.EffectiveHealthPolicy("default-provider")
	if gotDefault != install {
		t.Fatalf("default-provider got %+v, want %+v", gotDefault, install)
	}

	gotPartial := view.EffectiveHealthPolicy("partial-provider")
	wantPartial := install
	wantPartial.FailureThreshold = 2
	wantPartial.CircuitOpenSeconds = 120
	if gotPartial != wantPartial {
		t.Fatalf("partial-provider got %+v, want %+v", gotPartial, wantPartial)
	}

	if gotUnknown := view.EffectiveHealthPolicy("unknown"); gotUnknown != install {
		t.Fatalf("unknown provider got %+v, want installation defaults %+v", gotUnknown, install)
	}

	// Nil InstallationHealthPolicy falls back to built-in defaults.
	legacyView := (&Snapshot{Providers: map[string]Provider{"p": {ID: "p"}}}).ReadOnly()
	if got := legacyView.EffectiveHealthPolicy("p"); got != defaults {
		t.Fatalf("legacy snapshot got %+v, want %+v", got, defaults)
	}
}

func TestHealthPolicyValidationBounds(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name      string
		override  HealthPolicyOverride
		wantField string
	}{
		{"threshold zero", HealthPolicyOverride{FailureThreshold: new(0)}, "health_policy.failure_threshold"},
		{"threshold too high", HealthPolicyOverride{FailureThreshold: new(1001)}, "health_policy.failure_threshold"},
		{"window zero", HealthPolicyOverride{FailureWindowSeconds: new(int64(0))}, "health_policy.failure_window_seconds"},
		{"window too high", HealthPolicyOverride{FailureWindowSeconds: new(int64(3601))}, "health_policy.failure_window_seconds"},
		{"open negative", HealthPolicyOverride{CircuitOpenSeconds: new(int64(-1))}, "health_policy.circuit_open_seconds"},
		{"open too high", HealthPolicyOverride{CircuitOpenSeconds: new(int64(3601))}, "health_policy.circuit_open_seconds"},
		{"rate limit zero", HealthPolicyOverride{RateLimitCooldownSeconds: new(int64(0))}, "health_policy.rate_limit_cooldown_seconds"},
		{"max cooldown too high", HealthPolicyOverride{MaxCooldownSeconds: new(int64(3601))}, "health_policy.max_cooldown_seconds"},
		{"credential cooldown zero", HealthPolicyOverride{CredentialCooldownSeconds: new(int64(0))}, "health_policy.credential_cooldown_seconds"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.override.Validate("health_policy")
			var ve *ValidationError
			if !errors.As(err, &ve) {
				t.Fatalf("expected ValidationError, got %v", err)
			}
			if ve.Field != tc.wantField {
				t.Fatalf("field = %q, want %q", ve.Field, tc.wantField)
			}
		})
	}

	valid := HealthPolicyOverride{
		FailureThreshold:          new(1000),
		FailureWindowSeconds:      new(int64(3600)),
		CircuitOpenSeconds:        new(int64(1)),
		RateLimitCooldownSeconds:  new(int64(1)),
		MaxCooldownSeconds:        new(int64(3600)),
		CredentialCooldownSeconds: new(int64(3600)),
	}
	if err := valid.Validate("health_policy"); err != nil {
		t.Fatalf("valid override rejected: %v", err)
	}
}

func TestHealthPolicyAffectsSnapshotDigestAndClone(t *testing.T) {
	t.Parallel()

	a := &Snapshot{
		Providers: map[string]Provider{"p": {ID: "p"}},
		Routes:    map[string]Route{},
	}
	b := a.Clone()
	install := DefaultHealthPolicy()
	install.FailureThreshold = 8
	b.InstallationHealthPolicy = &install

	da, err := a.Digest()
	if err != nil {
		t.Fatalf("digest a: %v", err)
	}
	db, err := b.Digest()
	if err != nil {
		t.Fatalf("digest b: %v", err)
	}
	if da == db {
		t.Fatal("changing InstallationHealthPolicy did not change Snapshot digest")
	}

	// Mutating clone must not affect original.
	cloned := b.Clone()
	cloned.InstallationHealthPolicy.FailureThreshold = 2
	if b.InstallationHealthPolicy.FailureThreshold != 8 {
		t.Fatal("mutating cloned InstallationHealthPolicy mutated original")
	}
}
