package providers

import (
	"testing"

	"github.com/tyk-swe/olp/internal/platform/secrets"
	"github.com/tyk-swe/olp/internal/platform/secrets/store"
)

func TestSlotAcceptsAtMostOneCredentialSource(t *testing.T) {
	t.Parallel()

	versionID := "018f1f77-9823-7b8a-b847-3658e91e4d03"
	ref := secrets.External{Reference: store.Reference{Store: "gcp", SecretID: "projects/demo/secrets/api-key", Version: "1"}}
	cases := map[string]struct {
		slot   slotInput
		source secrets.Credential
	}{
		"existing version only":    {slot: slotInput{slotFields: slotFields{CredentialVersionID: &versionID}}},
		"pasted credential only":   {source: secrets.Sealed{Secret: "sk-secret"}},
		"external reference only":  {source: ref},
		"no credential adjustment": {},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if err := validateSlotCredentialSource(tc.slot, tc.source); err != nil {
				t.Fatalf("validateSlotCredentialSource returned unexpected error: %v", err)
			}
		})
	}
}
