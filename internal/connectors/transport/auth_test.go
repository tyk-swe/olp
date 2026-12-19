package transport

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/tyk-swe/olp/internal/connectors"
	"github.com/tyk-swe/olp/internal/platform/egress"
)

func unset(string) string { return "" }

const credential = "sk-fixture-credential-0123456789"

func upstreamRequest(t *testing.T, target string) *http.Request {
	t.Helper()
	return httptest.NewRequest(http.MethodPost, target, strings.NewReader(`{"input":"hello"}`))
}

func sent(r *http.Request) string {
	var out strings.Builder
	out.WriteString(r.URL.String())
	if err := r.Header.Write(&out); err != nil {
		panic(err)
	}
	return out.String()
}

func TestApplyRefusesCredentialsItCannotSendSafely(t *testing.T) {
	auth := NewAuth(&egress.Policy{}, unset)
	aws := connectors.Config{Kind: "bedrock", AuthMode: "static", ProfileID: "bedrock-converse", ProfileRevision: connectors.ProfileRevision, CloudRegion: "us-east-1"}
	cases := map[string]struct {
		config connectors.Config
		secret string
	}{
		"an empty API key":                      {connectors.Config{Kind: "openai", AuthMode: "api_key", ProfileID: "openai-chat", ProfileRevision: connectors.ProfileRevision}, ""},
		"an API key that ends its header":       {connectors.Config{Kind: "openai", AuthMode: "api_key", ProfileID: "openai-chat", ProfileRevision: connectors.ProfileRevision}, credential + "\r\nX-Forged: 1"},
		"an API key with a NUL":                 {connectors.Config{Kind: "anthropic", AuthMode: "api_key", ProfileID: "anthropic-messages", ProfileRevision: connectors.ProfileRevision}, credential + "\x00"},
		"an auth mode nobody implements":        {connectors.Config{Kind: "openai", AuthMode: "telepathy", ProfileID: "openai-chat", ProfileRevision: connectors.ProfileRevision}, credential},
		"no auth mode":                          {connectors.Config{Kind: "openai", ProfileID: "openai-chat", ProfileRevision: connectors.ProfileRevision}, credential},
		"headers missing a declared name":       {connectors.Config{Kind: "openai", AuthMode: "headers", ProfileID: "openai-chat", ProfileRevision: connectors.ProfileRevision, CredentialHeaders: []string{"X-Tenant-Key"}}, `{"X-Other":"x"}`},
		"AWS keys with an unknown field":        {aws, `{"access_key_id":"AKIDFIXTURE000000001","secret_access_key":"` + credential + `","role":"admin"}`},
		"AWS keys followed by more data":        {aws, `{"access_key_id":"AKIDFIXTURE000000001","secret_access_key":"` + credential + `"}{}`},
		"an AWS key too short to be one":        {aws, `{"access_key_id":"AKID","secret_access_key":"` + credential + `"}`},
		"an AWS key with a space in it":         {aws, `{"access_key_id":"AKIDFIXTURE 00000001","secret_access_key":"` + credential + `"}`},
		"a caller using the gateway's AWS role": {connectors.Config{Kind: "bedrock", AuthMode: "default_chain", ProfileID: "bedrock-converse", ProfileRevision: connectors.ProfileRevision, CloudRegion: "us-east-1", CredentialSource: "caller"}, ""},
		"a caller using the gateway's identity": {connectors.Config{Kind: "azure_openai", AuthMode: "azure_default", ProfileID: "azure-v1-chat", ProfileRevision: connectors.ProfileRevision, CredentialSource: "caller"}, ""},
		"a caller credential on a plugin":       {connectors.Config{Kind: connectors.KindPlugin, AuthMode: "api_key", CredentialSource: "caller"}, credential},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			request := upstreamRequest(t, "https://upstream.example/v1/responses")
			_, err := auth.Apply(t.Context(), request, c.config, []byte(c.secret), nil)
			if !errors.Is(err, connectors.ErrCredentialRejected) || !errors.Is(err, connectors.ErrAuthentication) {
				t.Fatalf("got %v, want a rejected credential", err)
			}
			if strings.Contains(sent(request), credential) || request.Header.Get("Authorization") != "" || request.Header.Get("X-Forged") != "" {
				t.Fatalf("the refused request still carries a credential: %v", request.Header)
			}
		})
	}
}
