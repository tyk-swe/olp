package consumer

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/release"
)

type authenticatorFunc func(string) (*authority.Authority, error)

func (f authenticatorFunc) Authenticate(secret string) (*authority.Authority, error) {
	return f(secret)
}

type contextAuthenticatorStub struct {
	gotCtx      context.Context
	gotSecret   string
	usedContext bool
	authority   *authority.Authority
	err         error
}

func (s *contextAuthenticatorStub) Authenticate(secret string) (*authority.Authority, error) {
	s.gotSecret = secret
	return s.authority, s.err
}

func (s *contextAuthenticatorStub) AuthenticateContext(ctx context.Context, secret string) (*authority.Authority, error) {
	s.usedContext = true
	s.gotCtx = ctx
	s.gotSecret = secret
	return s.authority, s.err
}

func TestMissingKeyExplainsBearerAuthorization(t *testing.T) {
	t.Parallel()
	r := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	_, failure := Authenticate(nil, r, "", "inference", nil, time.Now())
	if failure == nil || failure.Message != "Provide an API key as a Bearer token in the Authorization header." {
		t.Fatalf("missing key response = %+v", failure)
	}
}

func TestPausedKeyRefusalYieldsToRevocation(t *testing.T) {
	now := time.Now()
	key := func(revoked, paused *time.Time) *authority.Authority {
		return &authority.Authority{ID: "key", RevokedAt: revoked, PausedAt: paused, Policy: authority.KeyPolicy{Scopes: []string{"inference"}}}
	}
	for _, test := range []struct {
		name      string
		authority *authority.Authority
		err       error
		status    int
		code      string
	}{
		{name: "active key", authority: key(nil, nil)},
		{name: "paused key", authority: key(nil, &now), status: http.StatusForbidden, code: "api_key_paused"},
		{name: "paused delegating agent", err: release.ErrPausedKey, status: http.StatusForbidden, code: "api_key_paused"},
		{name: "revoked while paused", authority: key(&now, &now), status: http.StatusUnauthorized, code: "invalid_api_key"},
	} {
		t.Run(test.name, func(t *testing.T) {
			auth := authenticatorFunc(func(string) (*authority.Authority, error) { return test.authority, test.err })
			_, failure := Authenticate(auth, httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil), "olp_key_secret", "inference", nil, now)
			if test.status == 0 && failure != nil {
				t.Fatalf("active key refused: %+v", failure)
			}
			if test.status != 0 && (failure == nil || failure.Status != test.status || failure.Code != test.code) {
				t.Fatalf("failure = %+v, want %d %s", failure, test.status, test.code)
			}
		})
	}
}

func TestAuthenticateUsesContextAuthenticator(t *testing.T) {
	t.Parallel()
	type ctxKey struct{}
	now := time.Now()
	reqCtx := context.WithValue(t.Context(), ctxKey{}, "req-ctx")
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil).WithContext(reqCtx)
	stub := &contextAuthenticatorStub{
		authority: &authority.Authority{
			ID:     "workload-key",
			Policy: authority.KeyPolicy{Scopes: []string{"inference"}},
		},
	}

	got, failure := Authenticate(stub, req, "eyJhbGciOiJFZERTQSJ9.payload.sig", "inference", nil, now)
	if failure != nil {
		t.Fatalf("unexpected failure: %+v", failure)
	}
	if !stub.usedContext {
		t.Fatal("expected AuthenticateContext to be called")
	}
	if stub.gotCtx != reqCtx {
		t.Fatalf("got ctx %v, want request context", stub.gotCtx)
	}
	if stub.gotSecret != "eyJhbGciOiJFZERTQSJ9.payload.sig" {
		t.Fatalf("got secret %q, want workload token", stub.gotSecret)
	}
	if got.ID != "workload-key" {
		t.Fatalf("got authority ID %q, want workload-key", got.ID)
	}
}
