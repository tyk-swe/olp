package egress

import (
	"net/http"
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
		"http://idp.example.com/.well-known/openid-configuration",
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

func TestIdentityHTTPClientRejectsPlainHTTPAndRedirects(t *testing.T) {
	t.Parallel()
	client := IdentityHTTPClient()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://idp.example.com/jwks", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := client.Do(req)
	if err == nil {
		_ = resp.Body.Close()
		t.Fatal("IdentityHTTPClient allowed plain HTTP request")
	}
	if err := client.CheckRedirect(req, nil); err == nil {
		t.Fatal("IdentityHTTPClient allowed HTTP redirect")
	}
}
