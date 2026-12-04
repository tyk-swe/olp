// Build as a WASI reactor:
// GOOS=wasip1 GOARCH=wasm CGO_ENABLED=0 go build -trimpath -buildvcs=false -buildmode=c-shared -o plugin.wasm .
package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"

	"github.com/tyk-swe/olp/plugin"
)

const (
	api           = "https://api.example.com/v1"
	tokenEndpoint = "https://login.example.com/oauth2/token"
	clientsPage   = "https://login.example.com/clients"
	scope         = "inference"
)

var fetch = plugin.Fetch

type clientCredentials struct{}

func init() { plugin.Register(clientCredentials{}) }

func main() {}

func (clientCredentials) Manifest() plugin.Manifest {
	return plugin.Manifest{
		Name:        "oauth-client-credentials",
		Version:     "0.1.0",
		Description: "Chat Completions with access tokens from the OAuth 2.0 client credentials grant.",
		Origins:     []string{"https://api.example.com", "https://login.example.com"},
		Profiles: []plugin.Profile{{
			ID: "client-credentials-chat", Label: "Chat Completions, OAuth client", Dialect: "openai-chat",
			Grant:   &plugin.GrantAuthentication{Input: plugin.GrantInputSecret},
			Hosting: plugin.Hosting{Address: api, Headers: map[string]string{"Authorization": "Bearer {credential}"}},
		}},
	}
}

func (clientCredentials) StartGrant(context.Context, plugin.GrantStart) (plugin.GrantAuthorization, error) {
	return plugin.GrantAuthorization{URL: clientsPage}, nil
}

func (clientCredentials) ExchangeGrant(ctx context.Context, exchange plugin.GrantExchange) (plugin.Grant, error) {
	return issue(ctx, strings.TrimSpace(exchange.Input))
}

func (clientCredentials) RefreshGrant(ctx context.Context, refresh plugin.GrantRefresh) (plugin.Grant, error) {
	grant, err := issue(ctx, refresh.RefreshToken)
	grant.RefreshToken = ""
	return grant, err
}

func issue(ctx context.Context, credentials string) (plugin.Grant, error) {
	id, secret, ok := strings.Cut(credentials, ":")
	if !ok || id == "" || secret == "" {
		return plugin.Grant{}, &plugin.Error{Code: plugin.CodeInvalidRequest, Message: "Paste the client credentials as CLIENT_ID:CLIENT_SECRET."}
	}
	form := url.Values{"grant_type": {"client_credentials"}}
	if scope != "" {
		form.Set("scope", scope)
	}
	basic := base64.StdEncoding.EncodeToString([]byte(url.QueryEscape(id) + ":" + url.QueryEscape(secret)))
	response, err := fetch(ctx, plugin.HTTPRequest{
		Method: http.MethodPost, URL: tokenEndpoint, Body: []byte(form.Encode()),
		Header: map[string][]string{"Authorization": {"Basic " + basic}, "Content-Type": {"application/x-www-form-urlencoded"}, "Accept": {"application/json"}},
	})
	if err != nil {
		return plugin.Grant{}, err
	}
	var token struct {
		AccessToken string `json:"access_token"`
		ExpiresIn   int64  `json:"expires_in"`
		Error       string `json:"error"`
	}
	_ = json.Unmarshal(response.Body, &token)
	switch {
	case token.Error == "invalid_client" || token.Error == "unauthorized_client" || response.Status == http.StatusUnauthorized:
		return plugin.Grant{}, &plugin.Error{Code: plugin.CodeInvalidGrant, Message: "The authorization server refused the client credentials."}
	case response.Status != http.StatusOK || token.AccessToken == "":
		return plugin.Grant{}, &plugin.Error{Code: plugin.CodeInternal, Message: "The authorization server issued no access token."}
	}
	return plugin.Grant{AccessToken: token.AccessToken, RefreshToken: credentials, ExpiresIn: token.ExpiresIn, Principal: id}, nil
}
