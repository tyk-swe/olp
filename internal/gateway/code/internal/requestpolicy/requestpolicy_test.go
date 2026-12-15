package requestpolicy

import (
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/tyk-swe/olp/internal/code"
	"github.com/tyk-swe/olp/internal/identity/authority"
)

func TestWorkloadRefresh(t *testing.T) {
	t.Parallel()
	verified := authority.Authority{
		WorkloadIssuerID: new("issuer"),
		WorkloadDigest:   "digest",
		WorkloadMapping:  "mapping",
		WorkloadRevision: "rev",
		EndUserDigest:    "user",
		ExpiresAt:        new(time.Unix(100, 0)),
	}
	fresh := authority.Authority{
		WorkloadIssuerID: new("issuer"),
		WorkloadDigest:   "digest",
		WorkloadMapping:  "mapping",
		WorkloadRevision: "rev",
		SnapshotID:       "fresh",
		Attribution:      map[string]string{"team": "blue"},
	}
	got, err := BindWorkload(fresh, verified)
	if err != nil || got.SnapshotID != "fresh" || got.Attribution["team"] != "blue" || got.EndUserDigest != "user" || !got.ExpiresAt.Equal(*verified.ExpiresAt) {
		t.Fatalf("refresh %+v %v", got, err)
	}
	for name, change := range map[string]func(*authority.Authority){
		"issuer":   func(a *authority.Authority) { a.WorkloadIssuerID = new("other") },
		"removed":  func(a *authority.Authority) { a.WorkloadIssuerID = nil },
		"digest":   func(a *authority.Authority) { a.WorkloadDigest = "other" },
		"mapping":  func(a *authority.Authority) { a.WorkloadMapping = "other" },
		"revision": func(a *authority.Authority) { a.WorkloadRevision = "other" },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			changed := fresh
			change(&changed)
			_, err := BindWorkload(changed, verified)
			if r := Refusal(err); r.Status != 409 || r.Code != "code_workload_changed" {
				t.Fatal(err)
			}
		})
	}
}

func TestSurfaceRefusals(t *testing.T) {
	t.Parallel()
	for status, kind := range map[int]string{401: "authentication_error", 403: "permission_error", 409: "invalid_request_error", 429: "code_mode_error"} {
		err := fmt.Errorf("internal detail: %w", code.Refuse(status, "code_parent_unresolved"))
		got := Error(httptest.NewRequest("POST", "/code/route/v1/messages", nil), err)
		if got.Status != status || got.Type != kind || !strings.Contains(got.Message, "parent conversation") {
			t.Fatalf("status %d got %+v", status, got)
		}
	}
	w := httptest.NewRecorder()
	WriteError(w, httptest.NewRequest("POST", "/v1/responses", nil), fmt.Errorf("private detail"))
	if w.Code != 503 || strings.Contains(w.Body.String(), "private") || !strings.Contains(w.Body.String(), "code_service_unavailable") {
		t.Fatal(w.Code, w.Body.String())
	}
}

func TestBusyAccountRetryHint(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		req := httptest.NewRequest("POST", "/v1/responses", nil)
		w := httptest.NewRecorder()
		retry := time.Now().Add(1500 * time.Millisecond)
		WriteError(w, req, &code.Refusal{Status: 429, Code: "code_account_busy", RetryAt: &retry})
		if w.Code != 429 || w.Header().Get("Retry-After") != "2" || !strings.Contains(w.Body.String(), "same conversation") {
			t.Fatal(w.Code, w.Header(), w.Body.String())
		}
	})
}
