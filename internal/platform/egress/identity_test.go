package egress

import (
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
