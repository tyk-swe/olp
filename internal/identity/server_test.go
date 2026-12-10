package identity

import (
	"testing"

	"github.com/tyk-swe/olp/internal/platform/secrets"
)

func TestNewWithoutABootstrapSourceReportsNoTokenConfigured(t *testing.T) {
	token, configured := New(NewSessions(nil, secrets.SecretStore{}, nil), Config{}).accounts.bootstrap()
	if token != "" || configured {
		t.Fatalf("bootstrap() = %q, %v, want no token configured", token, configured)
	}
}
