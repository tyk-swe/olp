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

func TestAllowClientOptOutCreateAndUpdate(t *testing.T) {
	t.Parallel()
	defaults := (createRequest{}).settings(nil)
	if !defaults.AllowClientOptOut {
		t.Fatal("createRequest.settings defaulted AllowClientOptOut to false, want true")
	}

	disabled := false
	locked := (createRequest{AllowClientOptOut: &disabled}).settings(nil)
	if locked.AllowClientOptOut {
		t.Fatal("createRequest.settings ignored explicit AllowClientOptOut=false")
	}

	kept := (updateRequest{}).apply(locked)
	if kept.AllowClientOptOut {
		t.Fatal("empty updateRequest changed AllowClientOptOut from false to true")
	}

	enabled := true
	reopened := (updateRequest{AllowClientOptOut: &enabled}).apply(locked)
	if !reopened.AllowClientOptOut {
		t.Fatal("updateRequest failed to set AllowClientOptOut to true")
	}

	if (updateRequest{Enabled: &disabled, AllowClientOptOut: &disabled}).disablesOnly() {
		t.Fatal("disablesOnly returned true when allow_client_opt_out was also patched")
	}
}
