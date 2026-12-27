package projects

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/access/httpkit"
	"github.com/tyk-swe/olp/internal/domain/attribution"
	"github.com/tyk-swe/olp/internal/domain/problem"
)

func newPolicyPutRequest(projectID, body string) *http.Request {
	req := httptest.NewRequest(http.MethodPut, "/api/v1/projects/"+projectID+"/policy", strings.NewReader(body))
	req.SetPathValue("project_id", projectID)
	return req
}

func assertProblem(t *testing.T, err error, wantStatus int, wantCode, wantField, wantDetail string) {
	t.Helper()
	if err == nil {
		t.Fatalf("expected error %q, got nil", wantCode)
	}
	var prob *problem.Problem
	if !errors.As(err, &prob) {
		t.Fatalf("expected *problem.Problem, got %T (%v)", err, err)
	}
	if prob.Status != wantStatus {
		t.Errorf("status = %d, want %d", prob.Status, wantStatus)
	}
	if prob.Code != wantCode {
		t.Errorf("code = %q, want %q", prob.Code, wantCode)
	}
	if prob.Field != wantField {
		t.Errorf("field = %q, want %q", prob.Field, wantField)
	}
	if prob.Detail != wantDetail {
		t.Errorf("detail = %q, want %q", prob.Detail, wantDetail)
	}
}

func TestDecodeProjectPolicyPut(t *testing.T) {
	const validUUID = "11111111-2222-3333-4444-555555555555"
	const invalidMsg = "The attribution policy is invalid."

	t.Run("valid policy JSON", func(t *testing.T) {
		req := newPolicyPutRequest(validUUID, `{"policy":{"required_attribution_keys":["team"],"attribution_defaults":{"env":"prod"}}}`)
		id, policy, err := decodeProjectPolicyPut[attribution.Policy](req, invalidMsg)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if id != validUUID {
			t.Errorf("id = %q, want %q", id, validUUID)
		}
		if policy == nil {
			t.Fatal("expected non-nil policy")
		}
		if len(policy.Required) != 1 || policy.Required[0] != "team" {
			t.Errorf("required = %v, want [team]", policy.Required)
		}
		if policy.Defaults["env"] != "prod" {
			t.Errorf("defaults = %v, want map[env:prod]", policy.Defaults)
		}
	})

	t.Run("explicit null clears policy", func(t *testing.T) {
		req := newPolicyPutRequest(validUUID, `{"policy":null}`)
		id, policy, err := decodeProjectPolicyPut[attribution.Policy](req, invalidMsg)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if id != validUUID {
			t.Errorf("id = %q, want %q", id, validUUID)
		}
		if policy != nil {
			t.Errorf("expected nil policy for explicit null, got %+v", policy)
		}
	})

	t.Run("missing policy field rejected before strict decode", func(t *testing.T) {
		req := newPolicyPutRequest(validUUID, `{}`)
		id, policy, err := decodeProjectPolicyPut[attribution.Policy](req, invalidMsg)
		if id != "" || policy != nil {
			t.Errorf("got (%q, %v), want empty id and nil policy", id, policy)
		}
		assertProblem(t, err, http.StatusUnprocessableEntity, "validation_failed", "policy", "A policy or explicit null is required.")
	})

	t.Run("unknown field rejected strictly with caller message", func(t *testing.T) {
		req := newPolicyPutRequest(validUUID, `{"policy":{"unexpected_field":true}}`)
		id, policy, err := decodeProjectPolicyPut[attribution.Policy](req, invalidMsg)
		if id != "" || policy != nil {
			t.Errorf("got (%q, %v), want empty id and nil policy", id, policy)
		}
		assertProblem(t, err, http.StatusUnprocessableEntity, "validation_failed", "policy", invalidMsg)
	})

	t.Run("wrong policy JSON type rejected with caller message", func(t *testing.T) {
		req := newPolicyPutRequest(validUUID, `{"policy":"not-an-object"}`)
		id, policy, err := decodeProjectPolicyPut[attribution.Policy](req, invalidMsg)
		if id != "" || policy != nil {
			t.Errorf("got (%q, %v), want empty id and nil policy", id, policy)
		}
		assertProblem(t, err, http.StatusUnprocessableEntity, "validation_failed", "policy", invalidMsg)
	})

	t.Run("invalid project_id rejected before body decoding", func(t *testing.T) {
		req := newPolicyPutRequest("not-a-uuid", `{invalid json`)
		id, policy, err := decodeProjectPolicyPut[attribution.Policy](req, invalidMsg)
		if id != "" || policy != nil {
			t.Errorf("got (%q, %v), want empty id and nil policy", id, policy)
		}
		assertProblem(t, err, http.StatusBadRequest, "invalid_identifier", "", "Use a valid UUID.")
	})

	t.Run("malformed JSON envelope returns decode error", func(t *testing.T) {
		req := newPolicyPutRequest(validUUID, `{invalid json`)
		id, policy, err := decodeProjectPolicyPut[attribution.Policy](req, invalidMsg)
		if id != "" || policy != nil {
			t.Errorf("got (%q, %v), want empty id and nil policy", id, policy)
		}
		if err == nil {
			t.Fatal("expected decode error for malformed JSON")
		}
		var prob *problem.Problem
		if !errors.As(err, &prob) {
			t.Fatalf("expected *problem.Problem, got %T (%v)", err, err)
		}
		if prob.Status != http.StatusBadRequest {
			t.Errorf("status = %d, want %d", prob.Status, http.StatusBadRequest)
		}
	})
}

func TestProjectPolicyPutHandlersErrorMessages(t *testing.T) {
	const validUUID = "11111111-2222-3333-4444-555555555555"
	srv := &Server{}

	cases := []struct {
		name           string
		handler        func(*http.Request, authz.Principal) (httpkit.Reply, error)
		invalidMessage string
	}{
		{
			name:           "attribution policy",
			handler:        srv.putProjectAttributionPolicy,
			invalidMessage: "The attribution policy is invalid.",
		},
		{
			name:           "end-user policy",
			handler:        srv.putProjectEndUserPolicy,
			invalidMessage: "The end-user policy is invalid.",
		},
		{
			name:           "self-service keys policy",
			handler:        srv.putProjectSelfServiceKeysPolicy,
			invalidMessage: "The self-service keys policy is invalid.",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name+"/invalid project_id", func(t *testing.T) {
			_, err := tc.handler(newPolicyPutRequest("bad-id", `{}`), authz.Principal{})
			assertProblem(t, err, http.StatusBadRequest, "invalid_identifier", "", "Use a valid UUID.")
		})
		t.Run(tc.name+"/missing policy", func(t *testing.T) {
			_, err := tc.handler(newPolicyPutRequest(validUUID, `{}`), authz.Principal{})
			assertProblem(t, err, http.StatusUnprocessableEntity, "validation_failed", "policy", "A policy or explicit null is required.")
		})
		t.Run(tc.name+"/unknown field", func(t *testing.T) {
			_, err := tc.handler(newPolicyPutRequest(validUUID, `{"policy":{"unknown_field":1}}`), authz.Principal{})
			assertProblem(t, err, http.StatusUnprocessableEntity, "validation_failed", "policy", tc.invalidMessage)
		})
	}
}
