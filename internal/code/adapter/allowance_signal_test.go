package adapter_test

import (
	"testing"

	"github.com/tyk-swe/olp/internal/code"
	"github.com/tyk-swe/olp/internal/code/adapter"
	codexauth "github.com/tyk-swe/olp/internal/code/auth/codex"
	"github.com/tyk-swe/olp/internal/code/plans"
)

func TestAllowanceSignalMarksMiniMaxProfilesUnqualified(t *testing.T) {
	for _, profile := range []string{plans.MiniMaxProfile, plans.MiniMaxCNProfile} {
		vendor, ok := adapter.ForConnection("plugin", "grant", profile)
		if !ok || vendor.Adapter != code.AdapterMiniMaxPlan {
			t.Fatalf("profile %q must resolve to the MiniMax adapter", profile)
		}
		signal, ok := adapter.AllowanceSignalForProfile("plugin", "grant", profile)
		if !ok || signal.Signal != adapter.AllowanceSignalRemainsUnqualified {
			t.Fatalf("profile %q signal = %+v ok=%v, want unqualified", profile, signal, ok)
		}
		if signal.ActiveQualified {
			t.Fatalf("profile %q must not qualify for an active allowance read", profile)
		}
	}
}

func TestAllowanceSignalNamesCodexProvenAndOthersUnproven(t *testing.T) {
	codex, ok := adapter.AllowanceSignalForProfile("plugin", "grant", codexauth.ProfileID)
	if !ok || codex.Signal != adapter.AllowanceSignalProven || codex.ActiveQualified {
		t.Fatalf("codex signal = %+v ok=%v, want passive proven and active unqualified", codex, ok)
	}
	glm, ok := adapter.AllowanceSignalForProfile("plugin", "grant", plans.ZAIProfile)
	if !ok || glm.Signal != adapter.AllowanceSignalNone || glm.ActiveQualified {
		t.Fatalf("glm signal = %+v ok=%v, want none and unqualified", glm, ok)
	}
	if _, ok := adapter.AllowanceSignalForProfile("plugin", "grant", "unknown-profile"); ok {
		t.Fatal("unknown profile must have no signal entry")
	}
}
