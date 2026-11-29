package attribution

import (
	"errors"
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
