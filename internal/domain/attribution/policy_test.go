package attribution

import (
	"errors"
	"maps"
	"strconv"
	"testing"

	"github.com/tyk-swe/olp/internal/domain/problem"
)

func TestValidatePolicyReturnsProblemOnInvalidInput(t *testing.T) {
	t.Parallel()
	if err := ValidatePolicy(nil); err != nil {
		t.Fatalf("ValidatePolicy(nil) = %v, want nil", err)
	}
	valid := Policy{Required: []string{"team"}, Defaults: map[string]string{"env": "prod"}}
	if err := ValidatePolicy(&valid); err != nil {
		t.Fatalf("ValidatePolicy(valid) = %v, want nil", err)
	}
	invalid := Policy{Required: []string{DelegationPairKey}}
	err := ValidatePolicy(&invalid)
	got, ok := errors.AsType[*problem.Problem](err)
	if !ok || got.Status != 422 || got.Code != "validation_failed" || got.Field != "attribution_policy" {
		t.Fatalf("ValidatePolicy(invalid) = %#v, want 422 validation_failed on attribution_policy", err)
	}
}

func TestResolveCombinesAuthorityPolicies(t *testing.T) {
	t.Parallel()
	project := Policy{Required: []string{"region", "team"}, Defaults: map[string]string{"env": "prod"}}
	key := Policy{Required: []string{"service"}, Defaults: map[string]string{"team": "platform"}}
	labels := map[string]string{"env": "prod", "region": "west", "service": "worker"}
	want := map[string]string{"env": "prod", "region": "west", "service": "worker", "team": "platform"}
	got, err := Resolve(labels, project, key)
	if err != nil || !maps.Equal(got, want) {
		t.Fatalf("Resolve = %v, %v, want %v", got, err, want)
	}
	if _, added := labels["team"]; added {
		t.Fatal("Resolve added a default to the caller's labels")
	}

	full := maps.Clone(labels)
	for i := 0; len(full) < MaxKeys; i++ {
		full["_scope/"+strconv.Itoa(i)] = "a + b@example.org/team"
	}
	for _, tc := range []struct {
		name, reason string
		labels       map[string]string
		key          Policy
	}{
		{
			name:   "conflicting authority pins",
			reason: "conflicting_defaults",
			labels: map[string]string{"region": "west", "service": "worker"},
			key:    Policy{Defaults: map[string]string{"env": "stage", "team": "platform"}},
		},
		{
			name:   "caller overrides a pin",
			reason: "pinned_attribution_override",
			labels: map[string]string{"env": "stage", "region": "west", "service": "worker"},
			key:    key,
		},
		{
			name:   "missing project requirement",
			reason: "missing_attribution",
			labels: map[string]string{"service": "worker"},
			key:    key,
		},
		{
			name:   "missing key requirement",
			reason: "missing_attribution",
			labels: map[string]string{"region": "west"},
			key:    key,
		},
		{
			name:   "combined labels exceed the limit",
			reason: "too_many_keys",
			labels: full,
			key:    key,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := Resolve(tc.labels, project, tc.key)
			failure, ok := errors.AsType[*Error](err)
			if got != nil || !ok || failure.Reason != tc.reason {
				t.Fatalf("Resolve = %v, %v, want refusal %q", got, err, tc.reason)
			}
		})
	}
}
