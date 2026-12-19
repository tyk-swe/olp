package admin_test

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/code"
	"github.com/tyk-swe/olp/internal/code/admin"
	"github.com/tyk-swe/olp/internal/domain/problem"
)

func TestListUsesPrincipalProjectFilter(t *testing.T) {
	const allowed = "0192cf87-d4ab-7f2e-a8b1-c2d3e4f50601"
	const other = "0192cf87-d4ab-7f2e-a8b1-c2d3e4f50602"
	principal := authz.Principal{Projects: map[string]string{allowed: "developer"}}

	cases := []struct {
		name      string
		projectID string
		status    int
		field     string
	}{
		{"invalid uuid", "not-a-uuid", http.StatusUnprocessableEntity, "project_id"},
		{"uppercase out-of-scope project", strings.ToUpper(other), http.StatusNotFound, ""},
		{"out-of-scope project", other, http.StatusNotFound, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/api/v1/code-accounts?project_id="+tc.projectID, nil)
			_, err := admin.List(nil, req, principal, func(item struct{ ID string }) string { return item.ID }, "SELECT 1")
			var p *problem.Problem
			if !errors.As(err, &p) || p.Status != tc.status || p.Field != tc.field {
				t.Fatalf("got error %v, want status=%d field=%q", err, tc.status, tc.field)
			}
		})
	}
}

func TestCodeRouteNormalizesPaidRunnerID(t *testing.T) {
	const runner = "0192cf87-d4ab-7f2e-a8b1-c2d3e4f50601"
	route, err := (admin.CodeRouteInput{
		ProjectID: runner, PoolID: runner, Slug: "paid", Models: []string{"model"}, PaidParticipation: true,
		PaidTargets: map[string]code.PaidTarget{"model": {
			ProviderID: "0192cf87-d4ab-7f2e-a8b1-c2d3e4f50602", SlotID: "0192cf87-d4ab-7f2e-a8b1-c2d3e4f50603", RunnerID: strings.ToUpper(runner),
		}},
	}).Validated()
	if err != nil || route.PaidTargets["model"].RunnerID != runner {
		t.Fatalf("paid targets %v, error %v", route.PaidTargets, err)
	}
}
