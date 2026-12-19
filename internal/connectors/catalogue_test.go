package connectors_test

import (
	"testing"

	"github.com/tyk-swe/olp/internal/connectors"
	"github.com/tyk-swe/olp/internal/domain/vendors"
)

func TestAPinnedProfileIsSelectedOnlyByItsVendor(t *testing.T) {
	t.Parallel()
	candidates := []string{""}
	for _, contract := range vendors.All() {
		candidates = append(candidates, contract.ID)
	}
	for _, p := range connectors.Profiles() {
		if p.Vendor() == "" {
			continue
		}
		if kind, _ := vendors.Kind(p.Vendor()); connectors.Kind(kind) != p.Kind {
			t.Errorf("%s requires %s, a vendor of kind %q, on kind %q", p.ID, p.Vendor(), kind, p.Kind)
		}
		for _, vendor := range candidates {
			c := connectors.Config{Kind: p.Kind, ProfileID: p.ID, ProfileRevision: p.Revision, AuthMode: p.Authentication[0], VendorID: vendor}
			if selected := c.ValidateProfile() == nil; selected != (vendor == p.Vendor()) {
				t.Errorf("%s selected by vendor %q = %t, and it requires %q", p.ID, vendor, selected, p.Vendor())
			}
		}
	}
}
