package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/url"
	"strconv"
	"strings"

	"github.com/tyk-swe/olp/plugin"
)

const (
	clientID = "olp-reference"
	redirect = "http://127.0.0.1:1455/callback"
)

type session struct {
	State    string `json:"state"`
	Verifier string `json:"verifier"`
}

func (reference) StartGrant(ctx context.Context, start plugin.GrantStart) (plugin.GrantAuthorization, error) {
	if start.Profile == deviceProfile {
		return startDeviceAuthorization(ctx)
	}
	s := session{State: random(), Verifier: random()}
	challenge := sha256.Sum256([]byte(s.Verifier))
	query := url.Values{
		"response_type": {"code"}, "client_id": {clientID}, "redirect_uri": {redirect}, "state": {s.State},
		"code_challenge": {base64.RawURLEncoding.EncodeToString(challenge[:])}, "code_challenge_method": {"S256"},
	}
	data, err := json.Marshal(s)
	return plugin.GrantAuthorization{URL: authority + "/authorize?" + query.Encode(), Session: string(data)}, err
}

func (reference) ExchangeGrant(ctx context.Context, exchange plugin.GrantExchange) (plugin.Grant, error) {
	var s session
	if err := json.Unmarshal([]byte(exchange.Session), &s); err != nil {
		return plugin.Grant{}, err
	}
	code, err := authorizationCode(exchange.Input, s.State)
	if err != nil {
		return plugin.Grant{}, err
	}
	return issue(ctx, url.Values{"grant_type": {"authorization_code"}, "code": {code}, "redirect_uri": {redirect}, "client_id": {clientID}, "code_verifier": {s.Verifier}}, upstream)
}

func (reference) RefreshGrant(ctx context.Context, refresh plugin.GrantRefresh) (plugin.Grant, error) {
	return issue(ctx, url.Values{"grant_type": {"refresh_token"}, "refresh_token": {refresh.RefreshToken}, "client_id": {clientID}}, refresh.Facts["api_base"])
}

func issue(ctx context.Context, form url.Values, apiBase string) (plugin.Grant, error) {
	var issued struct {
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
		ExpiresIn    int64  `json:"expires_in"`
		Account      string `json:"account"`
		APIBase      string `json:"api_base"`
	}
	if err := call(ctx, "POST", authority+"/token", form, "", &issued); err != nil {
		return plugin.Grant{}, err
	}
	var user struct {
		Subject string `json:"sub"`
	}
	if err := call(ctx, "GET", authority+"/userinfo", nil, issued.AccessToken, &user); err != nil {
		return plugin.Grant{}, err
	}
	if issued.APIBase == "" {
		issued.APIBase = apiBase
	}
	return plugin.Grant{
		AccessToken: issued.AccessToken, RefreshToken: issued.RefreshToken, ExpiresIn: issued.ExpiresIn,
		Principal: user.Subject, Facts: map[string]string{"account": issued.Account, "api_base": issued.APIBase},
	}, nil
}

func authorizationCode(input, state string) (string, error) {
	input = strings.TrimSpace(input)
	var code, returned string
	if callback, err := url.Parse(input); err == nil && callback.Scheme != "" {
		query := callback.Query()
		if refusal := query.Get("error"); refusal != "" {
			return "", &plugin.Error{Code: refusal, Message: "The authority did not authorize the account: " + query.Get("error_description")}
		}
		code, returned = query.Get("code"), query.Get("state")
	} else {
		code, returned, _ = strings.Cut(input, "#")
	}
	if returned != state {
		return "", &plugin.Error{Code: plugin.CodeStateMismatch, Message: "The pasted value answers another sign-in. Paste the one this sign-in returned."}
	}
	if code == "" {
		return "", &plugin.Error{Code: "invalid_input", Message: "Paste the callback URL, or the code the authority displayed."}
	}
	return code, nil
}

func call(ctx context.Context, method, address string, form url.Values, bearer string, reply any) error {
	request := plugin.HTTPRequest{Method: method, URL: address, Header: map[string][]string{"Accept": {"application/json"}}}
	if form != nil {
		request.Header["Content-Type"] = []string{"application/x-www-form-urlencoded"}
		request.Body = []byte(form.Encode())
	}
	if bearer != "" {
		request.Header["Authorization"] = []string{"Bearer " + bearer}
	}
	response, err := plugin.Fetch(ctx, request)
	if err != nil {
		return err
	}
	if response.Status != 200 {
		var refusal struct {
			Code        string `json:"error"`
			Description string `json:"error_description"`
		}
		if json.Unmarshal(response.Body, &refusal) == nil && refusal.Code != "" {
			return &plugin.Error{Code: refusal.Code, Message: "The authority refused: " + refusal.Description}
		}
		return &plugin.Error{Code: "authority_failed", Message: "The authority answered with status " + strconv.Itoa(response.Status) + "."}
	}
	return json.Unmarshal(response.Body, reply)
}

func random() string {
	var b [32]byte
	rand.Read(b[:])
	return base64.RawURLEncoding.EncodeToString(b[:])
}
