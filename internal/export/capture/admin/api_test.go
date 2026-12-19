package admin

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/domain/problem"
)

func TestCreateRejectsInvalidProjectIDBeforeDB(t *testing.T) {
	t.Parallel()
	api := &API{}
	req := httptest.NewRequest(http.MethodPost, "/api/v1/observability/capture-policies", strings.NewReader(`{"project_id":"not-a-uuid"}`))
	req.Header.Set("Content-Type", "application/json")
	_, err := api.create(req, authz.Principal{AllProjects: true})
	var p *problem.Problem
	if !errors.As(err, &p) || p.Status != http.StatusUnprocessableEntity || p.Field != "project_id" {
		t.Fatalf("got error %v, want 422 validation_failed on project_id", err)
	}
}
