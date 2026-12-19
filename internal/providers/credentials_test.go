package providers

import (
	"errors"
	"testing"

	"github.com/tyk-swe/olp/internal/domain/problem"
)

func TestDefaultSlotSelection(t *testing.T) {
	t.Parallel()

	for name, slots := range map[string][]slotRow{
		"no slots":   nil,
		"no default": {{ID: "slot-1"}, {ID: "slot-2"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			slot, err := defaultSlot(slots)
			if slot != nil {
				t.Fatalf("slot = %+v, want nil", slot)
			}
			problem, ok := errors.AsType[*problem.Problem](err)
			if !ok || problem.Status != 422 || problem.Code != "credential_required" {
				t.Fatalf("err = %#v, want 422 credential_required", err)
			}
		})
	}

	t.Run("returns default slot when present", func(t *testing.T) {
		t.Parallel()
		slots := []slotRow{{ID: "slot-1", Default: false}, {ID: "slot-2", Default: true}}
		slot, err := defaultSlot(slots)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if slot == nil || slot.ID != "slot-2" {
			t.Fatalf("slot = %+v, want slot-2", slot)
		}
	})
}
