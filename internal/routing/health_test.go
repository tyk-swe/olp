package routing

import (
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/tyk-swe/olp/internal/connectors"
	"github.com/tyk-swe/olp/internal/connectors/config"
)

func TestResolveHealthPolicyInheritance(t *testing.T) {
	t.Parallel()
	defaults := DefaultHealthPolicy()
	if defaults.FailureThreshold != 5 ||
		defaults.FailureWindow != 30*time.Second ||
		defaults.CircuitOpenFor != 30*time.Second ||
		defaults.RateLimitCooldown != 10*time.Second ||
		defaults.MaxCooldown != 60*time.Second ||
		defaults.CredentialCooldown != 60*time.Second {
		t.Fatalf("unexpected built-in defaults: %+v", defaults)
	}

	threshold10 := 10
	window45 := int64(45)
	open15 := int64(15)
	rate20 := int64(20)
	max120 := int64(120)
	cred90 := int64(90)
	install := &HealthPolicy{
		FailureThreshold:          &threshold10,
		FailureWindowSeconds:      &window45,
		CircuitOpenSeconds:        &open15,
		RateLimitCooldownSeconds:  &rate20,
		MaxCooldownSeconds:        &max120,
		CredentialCooldownSeconds: &cred90,
	}

	inherited := ResolveHealthPolicy(install, nil)
	if inherited.FailureThreshold != 10 ||
		inherited.FailureWindow != 45*time.Second ||
		inherited.CircuitOpenFor != 15*time.Second ||
		inherited.RateLimitCooldown != 20*time.Second ||
		inherited.MaxCooldown != 120*time.Second ||
		inherited.CredentialCooldown != 90*time.Second {
		t.Fatalf("unexpected inherited policy: %+v", inherited)
	}

	threshold2 := 2
	open180 := int64(180)
	override := &HealthPolicy{
		FailureThreshold:   &threshold2,
		CircuitOpenSeconds: &open180,
	}
	merged := ResolveHealthPolicy(install, override)
	if merged.FailureThreshold != 2 ||
		merged.FailureWindow != 45*time.Second ||
		merged.CircuitOpenFor != 180*time.Second ||
		merged.RateLimitCooldown != 20*time.Second ||
		merged.MaxCooldown != 120*time.Second ||
		merged.CredentialCooldown != 90*time.Second {
		t.Fatalf("unexpected merged policy: %+v", merged)
	}

	if got := merged.CooldownDuration(0); got != 20*time.Second {
		t.Fatalf("CooldownDuration(0) = %v, want 20s", got)
	}
	if got := merged.CooldownDuration(50 * time.Second); got != 50*time.Second {
		t.Fatalf("CooldownDuration(50s) = %v, want 50s", got)
	}
	if got := merged.CooldownDuration(5 * time.Minute); got != 120*time.Second {
		t.Fatalf("CooldownDuration(5m) = %v, want 120s cap", got)
	}

	// Rate limit default is also capped by MaxCooldown if MaxCooldown is smaller.
	smallCap := EffectiveHealthPolicy{RateLimitCooldown: 90 * time.Second, MaxCooldown: 30 * time.Second}
	if got := smallCap.CooldownDuration(0); got != 30*time.Second {
		t.Fatalf("CooldownDuration(0) with smaller cap = %v, want 30s", got)
	}
}

func TestHealthPolicyValidation(t *testing.T) {
	t.Parallel()
	minT, maxT := MinFailureThreshold, MaxFailureThreshold
	minD, maxD := int64(MinHealthDurationSeconds), int64(MaxHealthDurationSeconds)
	valid := &HealthPolicy{
		FailureThreshold:          &minT,
		FailureWindowSeconds:      &maxD,
		CircuitOpenSeconds:        &minD,
		RateLimitCooldownSeconds:  &minD,
		MaxCooldownSeconds:        &maxD,
		CredentialCooldownSeconds: &maxD,
	}
	if err := valid.Validate("health_policy"); err != nil {
		t.Fatalf("valid boundary policy rejected: %v", err)
	}
	validMax := &HealthPolicy{FailureThreshold: &maxT}
	if err := validMax.Validate("health_policy"); err != nil {
		t.Fatalf("valid max threshold rejected: %v", err)
	}
	if (&HealthPolicy{}).Configured() != nil {
		t.Fatal("empty HealthPolicy should normalize to nil")
	}

	zero := 0
	tooHighT := MaxFailureThreshold + 1
	zero64 := int64(0)
	neg64 := int64(-5)
	tooHighD := int64(MaxHealthDurationSeconds + 1)

	cases := []struct {
		name      string
		policy    *HealthPolicy
		wantField string
	}{
		{"zero threshold", &HealthPolicy{FailureThreshold: &zero}, "p.failure_threshold"},
		{"threshold above max", &HealthPolicy{FailureThreshold: &tooHighT}, "p.failure_threshold"},
		{"zero window", &HealthPolicy{FailureWindowSeconds: &zero64}, "p.failure_window_seconds"},
		{"negative open", &HealthPolicy{CircuitOpenSeconds: &neg64}, "p.circuit_open_seconds"},
		{"rate limit above max", &HealthPolicy{RateLimitCooldownSeconds: &tooHighD}, "p.rate_limit_cooldown_seconds"},
		{"zero max cooldown", &HealthPolicy{MaxCooldownSeconds: &zero64}, "p.max_cooldown_seconds"},
		{"cred cooldown above max", &HealthPolicy{CredentialCooldownSeconds: &tooHighD}, "p.credential_cooldown_seconds"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := tc.policy.Validate("p")
			var ve *ValidationError
			if !errors.As(err, &ve) || ve.Field != tc.wantField {
				t.Fatalf("Validate() = %v, want ValidationError on %q", err, tc.wantField)
			}
		})
	}
}

func TestSnapshotHealthPolicyDigestCloneAndView(t *testing.T) {
	t.Parallel()
	providerID := uuid.NewString()
	base := &Snapshot{
		Generation: Generation{ID: uuid.NewString(), Ordinal: 1},
		Providers: map[string]Provider{
			providerID: {
				ID:         providerID,
				Name:       "primary",
				RevisionID: uuid.NewString(),
				Enabled:    true,
				Identity: config.Identity[string]{
					Kind:            connectors.KindOpenAICompatible,
					ProfileID:       "compatible-chat",
					ProfileRevision: connectors.ProfileRevision,
					Endpoint:        "https://example.invalid/v1",
					AuthMode:        connectors.AuthAPIKey,
				},
			},
		},
		Routes: map[string]Route{},
	}
	d1, err := base.Digest()
	if err != nil {
		t.Fatal(err)
	}

	installThreshold := 8
	providerOpen := int64(90)
	updated := base.Clone()
	updated.HealthDefaults = &HealthPolicy{FailureThreshold: &installThreshold}
	p := updated.Providers[providerID]
	p.HealthPolicy = &HealthPolicy{CircuitOpenSeconds: &providerOpen}
	updated.Providers[providerID] = p

	if err := updated.Compile(); err != nil {
		t.Fatalf("Compile() failed: %v", err)
	}
	d2, err := updated.Digest()
	if err != nil {
		t.Fatal(err)
	}
	if d1 == d2 {
		t.Fatal("Digest did not change when HealthDefaults / Provider.HealthPolicy changed")
	}

	view := updated.ReadOnly()
	// Mutate original snapshot pointers to verify Clone isolation.
	*updated.HealthDefaults.FailureThreshold = 99
	*updated.Providers[providerID].HealthPolicy.CircuitOpenSeconds = 999

	eff := view.EffectiveHealthPolicy(providerID)
	if eff.FailureThreshold != 8 || eff.CircuitOpenFor != 90*time.Second || eff.FailureWindow != 30*time.Second {
		t.Fatalf("EffectiveHealthPolicy = %+v, want threshold=8 open=90s window=30s", eff)
	}
	unknown := view.EffectiveHealthPolicy("other-provider")
	if unknown.FailureThreshold != 8 || unknown.CircuitOpenFor != 30*time.Second {
		t.Fatalf("unknown provider EffectiveHealthPolicy = %+v, want inherited threshold=8 open=30s", unknown)
	}
}
