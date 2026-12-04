// Build as a WASI reactor:
// GOOS=wasip1 GOARCH=wasm CGO_ENABLED=0 go build -trimpath -buildvcs=false -buildmode=c-shared -o plugin.wasm .
package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"

	"github.com/tyk-swe/olp/plugin"
)

const (
	api              = "https://api.example.com/v1"
	tokenEndpoint    = "https://iam.example.com/identity/token"
	keysPage         = "https://iam.example.com/api-keys"
	subjectTokenType = "urn:example:params:oauth:token-type:api-key"
)

var fetch = plugin.Fetch

type tokenExchange struct{}

func init() { plugin.Register(tokenExchange{}) }

func main() {}

func (tokenExchange) Manifest() plugin.Manifest {
	return plugin.Manifest{
		Name:        "token-exchange",
		Version:     "0.1.0",
		Description: "Chat Completions with bearer tokens exchanged for an API key.",
		Origins:     []string{"https://api.example.com", "https://iam.example.com"},
		Profiles: []plugin.Profile{{
			ID: "token-exchange-chat", Label: "Chat Completions, exchanged token", Dialect: "openai-chat",
			Grant:   &plugin.GrantAuthentication{Input: plugin.GrantInputSecret},
			Hosting: plugin.Hosting{Address: api, Headers: map[string]string{"Authorization": "Bearer {credential}"}},
		}},
	}
}

func (tokenExchange) StartGrant(context.Context, plugin.GrantStart) (plugin.GrantAuthorization, error) {
	return plugin.GrantAuthorization{URL: keysPage}, nil
}

func (tokenExchange) ExchangeGrant(ctx context.Context, exchange plugin.GrantExchange) (plugin.Grant, error) {
	return exchangeKey(ctx, strings.TrimSpace(exchange.Input))
}

func (tokenExchange) RefreshGrant(ctx context.Context, refresh plugin.GrantRefresh) (plugin.Grant, error) {
	grant, err := exchangeKey(ctx, refresh.RefreshToken)
	grant.RefreshToken = ""
	return grant, err
}

func exchangeKey(ctx context.Context, key string) (plugin.Grant, error) {
	if key == "" {
		return plugin.Grant{}, &plugin.Error{Code: plugin.CodeInvalidRequest, Message: "Paste the API key."}
	}
	form := url.Values{
		"grant_type":           {"urn:ietf:params:oauth:grant-type:token-exchange"},
		"subject_token":        {key},
		"subject_token_type":   {subjectTokenType},
		"requested_token_type": {"urn:ietf:params:oauth:token-type:access_token"},
	}
	response, err := fetch(ctx, plugin.HTTPRequest{
		Method: http.MethodPost, URL: tokenEndpoint, Body: []byte(form.Encode()),
		Header: map[string][]string{"Content-Type": {"application/x-www-form-urlencoded"}, "Accept": {"application/json"}},
	})
	if err != nil {
		return plugin.Grant{}, err
	}
	var token struct {
		AccessToken string `json:"access_token"`
		ExpiresIn   int64  `json:"expires_in"`
		Account     string `json:"account"`
		Error       string `json:"error"`
	}
	_ = json.Unmarshal(response.Body, &token)
	switch {
	case token.Error == "invalid_grant" || token.Error == "invalid_request" && response.Status == http.StatusBadRequest || response.Status == http.StatusUnauthorized:
		return plugin.Grant{}, &plugin.Error{Code: plugin.CodeInvalidGrant, Message: "The authorization server refused the API key."}
	case response.Status != http.StatusOK || token.AccessToken == "":
		return plugin.Grant{}, &plugin.Error{Code: plugin.CodeInternal, Message: "The authorization server issued no access token."}
	}
	principal := token.Account
	if principal == "" {
		digest := sha256.Sum256([]byte(key))
		principal = "key-" + hex.EncodeToString(digest[:8])
	}
	return plugin.Grant{AccessToken: token.AccessToken, RefreshToken: key, ExpiresIn: token.ExpiresIn, Principal: principal}, nil
}
