package focus

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/domain/problem"
)

func TestDatasetsRejectsInvalidExportSinkIDBeforeDB(t *testing.T) {
	t.Parallel()
	api := &API{}
	req := httptest.NewRequest(http.MethodGet, "/api/v1/observability/sinks/not-a-uuid/focus-datasets", nil)
	req.SetPathValue("export_sink_id", "not-a-uuid")
	_, err := api.datasets(req, authz.Principal{AllProjects: true})
	var p *problem.Problem
	if !errors.As(err, &p) || p.Status != http.StatusBadRequest || p.Code != "invalid_identifier" {
		t.Fatalf("got error %v, want 400 invalid_identifier", err)
	}
}
