package connection

import (
	"errors"
	"testing"

	"github.com/tyk-swe/olp/internal/connectors"
	"github.com/tyk-swe/olp/internal/connectors/config"
	"github.com/tyk-swe/olp/internal/platform/egress"
	"github.com/tyk-swe/olp/internal/routing"
)

func TestHealthPolicyPreparationAndRoundTrip(t *testing.T) {
	t.Parallel()
	threshold := 3
	open := int64(120)
	endpoint := "https://example.invalid/v1"
	policy := Policy{Egress: &egress.Policy{Strict: true}}

	cfg := Configuration{
		Identity: config.Identity[*string]{
			Kind:            connectors.KindOpenAICompatible,
			ProfileID:       "compatible-chat",
			ProfileRevision: connectors.ProfileRevision,
			AuthMode:        connectors.AuthAPIKey,
			Endpoint:        &endpoint,
		},
		Options: Options{
			HealthPolicy: &routing.HealthPolicy{
				FailureThreshold:   &threshold,
				CircuitOpenSeconds: &open,
			},
		},
	}

	prepared, err := Prepare(t.Context(), policy, cfg)
	if err != nil {
		t.Fatalf("Prepare() rejected valid health_policy: %v", err)
	}
	served, err := prepared.Document().Serving()
	if err != nil {
		t.Fatalf("Serving() failed: %v", err)
	}
	if served.Options.HealthPolicy == nil ||
		*served.Options.HealthPolicy.FailureThreshold != 3 ||
		*served.Options.HealthPolicy.CircuitOpenSeconds != 120 {
		t.Fatalf("Serving() lost health_policy: %+v", served.Options.HealthPolicy)
	}

	roundTripped := FromProvider(routing.Provider{
		Identity:     served.Identity,
		Options:      served.Options.Options,
		HealthPolicy: served.Options.HealthPolicy,
	})
	if roundTripped.Options.HealthPolicy == nil || *roundTripped.Options.HealthPolicy.FailureThreshold != 3 {
		t.Fatalf("FromProvider() lost health_policy: %+v", roundTripped.Options.HealthPolicy)
	}

	// Empty policy normalizes to nil.
	cfg.Options.HealthPolicy = &routing.HealthPolicy{}
	emptyPrepared, err := Prepare(t.Context(), policy, cfg)
	if err != nil {
		t.Fatalf("Prepare() rejected empty health_policy: %v", err)
	}
	if emptyPrepared.Document().Options.HealthPolicy != nil {
		t.Fatalf("empty health_policy was not normalized to nil: %+v", emptyPrepared.Document().Options.HealthPolicy)
	}

	// Out-of-range value returns a field-level ValidationError.
	bad := 0
	cfg.Options.HealthPolicy = &routing.HealthPolicy{FailureThreshold: &bad}
	_, err = Prepare(t.Context(), policy, cfg)
	var ve *routing.ValidationError
	if !errors.As(err, &ve) || ve.Field != "configuration.options.health_policy.failure_threshold" {
		t.Fatalf("Prepare() error = %v, want ValidationError on configuration.options.health_policy.failure_threshold", err)
	}
}
