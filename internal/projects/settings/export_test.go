package settings

import (
	"testing"

	"github.com/tyk-swe/olp/internal/usage/reports"
)

func TestExportSettingsDeniedFieldsCatalog(t *testing.T) {
	all := reports.AllExportFields()
	if len(all) == 0 {
		t.Fatal("expected non-empty export field catalog")
	}
	normalized, err := reports.ValidateDeniedFields([]string{"input", "output", "end_user_digest"})
	if err != nil {
		t.Fatalf("ValidateDeniedFields: %v", err)
	}
	if len(normalized) != 3 {
		t.Fatalf("expected 3 normalized fields, got %v", normalized)
	}
}
