package egress

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestCheckIdentityURL(t *testing.T) {
	t.Parallel()
	for _, valid := range []string{
		"https://idp.example.com/.well-known/openid-configuration",
		"https://idp.example.com:8443/oauth2/v1/keys?v=1",
	} {
		if err := CheckIdentityURL(valid); err != nil {
			t.Errorf("CheckIdentityURL(%q) = %v, want nil", valid, err)
		}
	}
	for _, invalid := range []string{
		"",
		"ftp://idp.example.com",
		"https://user:pass@idp.example.com/jwks",
		"https://idp.example.com/jwks#frag",
		"https:///missing-host",
		"https://idp.example.com/" + strings.Repeat("a", 2048),
	} {
		if err := CheckIdentityURL(invalid); err == nil {
			t.Errorf("CheckIdentityURL(%q) = nil, want error", invalid)
		}
	}
}

func TestIdentityHTTPClientFollowsLocalRedirectUnlessStrict(t *testing.T) {
	mux := http.NewServeMux()
	mux.Handle("/", http.RedirectHandler("/jwks", http.StatusFound))
	mux.HandleFunc("/jwks", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	server := httptest.NewServer(mux)
	defer server.Close()
	response, err := IdentityHTTPClient().Get(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != http.StatusOK {
		t.Fatalf("got %d", response.StatusCode)
	}
	SetIdentityPolicy(Policy{Strict: true})
	defer SetIdentityPolicy(Policy{})
	if CheckIdentityURL(server.URL) == nil {
		t.Fatal("strict OIDC accepted local HTTP")
	}
}
