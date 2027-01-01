package keys

import (
	"context"
	"errors"
	"testing"

	"github.com/tyk-swe/olp/internal/platform/worker"
)

func TestRotatorRequiresSecretStoreForSealedHandoff(t *testing.T) {
	t.Parallel()
	rotator := Rotator{}
	if _, err := rotator.RotateTx(context.Background(), nil, RotationRequest{KeyID: "k1", OverlapSeconds: 60, SealForClaim: true}); !errors.Is(err, ErrSecretStoreRequired) {
		t.Fatalf("RotateTx without secret store err = %v, want ErrSecretStoreRequired", err)
	}
	if _, err := rotator.ClaimRotatedSecret(context.Background(), nil, "k1", "e1", "l1", nil); !errors.Is(err, ErrSecretStoreRequired) {
		t.Fatalf("ClaimRotatedSecret without secret store err = %v, want ErrSecretStoreRequired", err)
	}
}

func TestRotationWorkerPassFailsClosedWithoutDeps(t *testing.T) {
	t.Parallel()
	w := &RotationWorker{}
	outcome, work := w.Pass(context.Background())
	if outcome != worker.OutcomeFailure || work {
		t.Fatalf("Pass without deps = (%v, %v), want (OutcomeFailure, false)", outcome, work)
	}
}
