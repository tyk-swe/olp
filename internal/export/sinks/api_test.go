package sinks

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/tyk-swe/olp/internal/access"
	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/domain/ids"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/platform/secrets"
)

func TestReplacingSinkRequiresEnabled(t *testing.T) {
	t.Parallel()
	r := httptest.NewRequest(http.MethodPut, "/", strings.NewReader(`{"name":"sink","destination":"http://127.0.0.1/hook","streams":["requests"]}`))
	r.Header.Set("Content-Type", "application/json")
	r.SetPathValue("sink_id", ids.New())
	_, err := NewAPI(new(access.Server), loopbackPolicy(), secrets.SecretStore{}).update(r, authz.Principal{})
	if got, ok := errors.AsType[*problem.Problem](err); !ok || got.Status != http.StatusUnprocessableEntity || got.Field != "enabled" {
		t.Fatalf("replacement without enabled: %v, want HTTP 422 on enabled", err)
	}
}
