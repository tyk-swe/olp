package admin

import (
	"errors"
	"net/http"
	"testing"

	"github.com/tyk-swe/olp/internal/access"
	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/domain/problem"
)

func TestAPIRegister(t *testing.T) {
	api := &API{Access: &access.Server{}}
	api.Register(http.NewServeMux())
}

func strPtr(s string) *string { return &s }

func TestParseExportBodyFilters(t *testing.T) {
	t.Run("enforces ReadPayloads when search is provided", func(t *testing.T) {
		p := authz.Principal{
			User:        authz.User{ID: "u1", Role: "viewer", Active: true},
			Kind:        "user",
			AllProjects: true,
		}
		_, err := parseExportBodyFilters(createRequestExportFilters{
			Search: strPtr("secret"),
		}, p)
		var prob *problem.Problem
		if !errors.As(err, &prob) {
			t.Fatalf("expected *problem.Problem, got %T (%v)", err, err)
		}
		if prob.Status != http.StatusForbidden {
			t.Fatalf("status = %d, want 403", prob.Status)
		}
	})

	t.Run("enforces project scope for project-restricted principal", func(t *testing.T) {
		allowedProj := "11111111-1111-1111-1111-111111111111"
		otherProj := "22222222-2222-2222-2222-222222222222"
		p := authz.Principal{
			User:        authz.User{ID: "u2", Role: "operator", Active: true},
			Kind:        "user",
			AllProjects: false,
			Projects: map[string]string{
				allowedProj: "operator",
			},
		}
		_, err := parseExportBodyFilters(createRequestExportFilters{
			ProjectID: strPtr(otherProj),
		}, p)
		var prob *problem.Problem
		if !errors.As(err, &prob) {
			t.Fatalf("expected *problem.Problem, got %T (%v)", err, err)
		}
		if prob.Status != http.StatusNotFound {
			t.Fatalf("status = %d, want 404", prob.Status)
		}

		filters, err := parseExportBodyFilters(createRequestExportFilters{
			ProjectID: strPtr(allowedProj),
		}, p)
		if err != nil {
			t.Fatalf("unexpected error for allowed project: %v", err)
		}
		if filters.ProjectID == nil || *filters.ProjectID != allowedProj {
			t.Fatalf("project_id = %v, want %s", filters.ProjectID, allowedProj)
		}
	})

	t.Run("rejects invalid status_code and timestamps", func(t *testing.T) {
		p := authz.Principal{User: authz.User{ID: "u1", Role: "admin", Active: true}, Kind: "user", AllProjects: true}
		badStatus := 999
		if _, err := parseExportBodyFilters(createRequestExportFilters{StatusCode: &badStatus}, p); err == nil {
			t.Fatalf("expected error for status_code 999")
		}
		if _, err := parseExportBodyFilters(createRequestExportFilters{StartedAfter: strPtr("not-a-timestamp")}, p); err == nil {
			t.Fatalf("expected error for invalid started_after")
		}
	})
}
