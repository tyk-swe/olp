package providers

import (
	"errors"
	"net/http/httptest"
	"testing"

	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/domain/problem"
)

func TestInventoryRejectsInvalidProviderID(t *testing.T) {
	t.Parallel()

	for _, target := range []string{
		"/api/v1/provider-models?provider_id=not-a-uuid",
		"/api/v1/provider-models?provider_id=12345",
	} {
		r := httptest.NewRequest("GET", target, nil)
		_, err := (&Server{}).inventory(r, authz.Principal{})
		if p, ok := errors.AsType[*problem.Problem](err); !ok || p.Status != 400 || p.Code != "invalid_query" {
			t.Fatalf("expected 400 invalid_query for %s, got %v", target, err)
		}
	}
}
