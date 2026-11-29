package destination

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/access/httpkit"
	"github.com/tyk-swe/olp/internal/domain/problem"
)

func TestInvalidExportSinkIDReturnsBadRequestBeforeDB(t *testing.T) {
	t.Parallel()
	api := &API{}
	handlers := []struct {
		name    string
		method  string
		body    string
		handler func(*http.Request, authz.Principal) (httpkit.Reply, error)
	}{
		{"detail", http.MethodGet, "", api.detail},
		{"update", http.MethodPatch, `{}`, api.update},
		{"delete", http.MethodDelete, "", api.delete},
		{"gaps", http.MethodGet, "", api.gaps},
	}
	for _, tc := range handlers {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			req := httptest.NewRequest(tc.method, "/api/v1/observability/sinks/not-a-uuid", strings.NewReader(tc.body))
			if tc.body != "" {
				req.Header.Set("Content-Type", "application/json")
			}
			req.SetPathValue("export_sink_id", "not-a-uuid")
			_, err := tc.handler(req, authz.Principal{AllProjects: true})
			var p *problem.Problem
			if !errors.As(err, &p) || p.Status != http.StatusBadRequest || p.Code != "invalid_identifier" {
				t.Fatalf("got error %v, want 400 invalid_identifier", err)
			}
		})
	}
}

func TestCreateRejectsInvalidProjectIDBeforeDB(t *testing.T) {
	t.Parallel()
	api := &API{}
	req := httptest.NewRequest(http.MethodPost, "/api/v1/observability/sinks", strings.NewReader(`{"project_id":"not-a-uuid"}`))
	req.Header.Set("Content-Type", "application/json")
	_, err := api.create(req, authz.Principal{AllProjects: true})
	var p *problem.Problem
	if !errors.As(err, &p) || p.Status != http.StatusUnprocessableEntity || p.Field != "project_id" {
		t.Fatalf("got error %v, want 422 validation_failed on project_id", err)
	}
}
