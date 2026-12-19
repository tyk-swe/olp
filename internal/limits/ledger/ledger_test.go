package ledger

import (
	"strings"
	"testing"

	"github.com/tyk-swe/olp/internal/limits"
)

func TestAddDeltaDoesNotEchoInvalidOwnerID(t *testing.T) {
	t.Parallel()
	const ownerID = "private-owner-value"
	_, err := AddDelta(t.Context(), nil, limits.OwnerKey, ownerID, Delta{Cost: "0", Charge: "0"})
	if err == nil || strings.Contains(err.Error(), ownerID) {
		t.Fatal("expected an invalid owner ID error without the original value")
	}
}
