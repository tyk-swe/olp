package connection

import (
	"encoding/json"
	"errors"
	"testing"

	"github.com/tyk-swe/olp/internal/routing"
)

func TestHealthPolicyPrepareAndNormalization(t *testing.T) {
	t.Parallel()

	base := func(override *routing.HealthPolicyOverride) Configuration {
		return openAI(Options{
			Options:      providerOptions{Models: map[string]json.RawMessage{"gpt-4o": json.RawMessage(`{}`)}},
			HealthPolicy: override,
		})
	}

	// Empty override normalizes to nil.
	emptyPrepared, err := prepare(t, base(&routing.HealthPolicyOverride{}))
	if err != nil {
		t.Fatalf("empty health_policy rejected: %v", err)
	}
	if emptyPrepared.Document().Options.HealthPolicy != nil {
		t.Fatalf("expected empty health_policy to normalize to nil, got %+v", emptyPrepared.Document().Options.HealthPolicy)
	}

	// Valid partial override round-trips through Serving and FromProvider.
	prepared, err := prepare(t, base(&routing.HealthPolicyOverride{
		FailureThreshold:   new(2),
		CircuitOpenSeconds: new(int64(120)),
	}))
	if err != nil {
		t.Fatalf("valid health_policy rejected: %v", err)
	}
	served, err := prepared.Document().Serving()
	if err != nil {
		t.Fatalf("serving: %v", err)
	}
	if served.Options.HealthPolicy == nil || *served.Options.HealthPolicy.FailureThreshold != 2 || *served.Options.HealthPolicy.CircuitOpenSeconds != 120 {
		t.Fatalf("unexpected served health_policy: %+v", served.Options.HealthPolicy)
	}
	back := FromProvider(routing.Provider{HealthPolicy: served.Options.HealthPolicy})
	if back.Options.HealthPolicy == nil || *back.Options.HealthPolicy.FailureThreshold != 2 {
		t.Fatalf("FromProvider lost health_policy: %+v", back.Options.HealthPolicy)
	}

	// Invalid override fails with field-level ValidationError.
	_, err = prepare(t, base(&routing.HealthPolicyOverride{
		FailureThreshold: new(0),
	}))
	var ve *routing.ValidationError
	if !errors.As(err, &ve) || ve.Field != "configuration.options.health_policy.failure_threshold" {
		t.Fatalf("expected field validation error for failure_threshold, got %v", err)
	}
}
