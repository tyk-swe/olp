package antigravity

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net/http"
	"net/url"
	"strings"
	"time"

	"golang.org/x/oauth2"

	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/plugin/abi"
)

type Adapter struct {
	Fetch func(context.Context, abi.HTTPRequest) (abi.HTTPResponse, error)
}

type session struct {
	ClientID string `json:"client_id"`
	Verifier string `json:"verifier"`
	State    string `json:"state"`
}

type refreshAuthorization struct {
	ClientID     string `json:"client_id"`
	ClientSecret string `json:"client_secret"`
	Token        string `json:"refresh_token"`
}

func configuration(clientID, secret string) oauth2.Config {
	return oauth2.Config{
		ClientID: clientID, ClientSecret: secret, RedirectURL: RedirectURI,
		Endpoint: oauth2.Endpoint{AuthURL: Issuer + "/o/oauth2/v2/auth", TokenURL: TokenEndpoint, AuthStyle: oauth2.AuthStyleInParams},
		Scopes:   []string{"openid", "https://www.googleapis.com/auth/userinfo.email", "https://www.googleapis.com/auth/userinfo.profile", "https://www.googleapis.com/auth/cloud-platform", "https://www.googleapis.com/auth/cclog", "https://www.googleapis.com/auth/experimentsandconfigs"},
	}
}

func (a Adapter) StartGrant(_ context.Context, start abi.GrantStart) (abi.GrantAuthorization, error) {
	cid := start.Options["client_id"]
	if start.Profile != ProfileID || !clientID(cid) {
		return abi.GrantAuthorization{}, invalid()
	}
	state := session{ClientID: cid, Verifier: oauth2.GenerateVerifier(), State: oauth2.GenerateVerifier()}
	encoded, err := json.Marshal(state)
	if err != nil {
		return abi.GrantAuthorization{}, invalid()
	}
	config := configuration(state.ClientID, "")
	return abi.GrantAuthorization{Session: string(encoded), URL: config.AuthCodeURL(state.State, oauth2.AccessTypeOffline, oauth2.ApprovalForce, oauth2.S256ChallengeOption(state.Verifier))}, nil
}

func (a Adapter) ExchangeGrant(ctx context.Context, exchange abi.GrantExchange) (abi.Grant, error) {
	var state session
	var input struct {
		Callback string `json:"callback_url"`
		Secret   string `json:"client_secret"`
	}
	cid := exchange.Options["client_id"]
	if exchange.Profile != ProfileID || len(exchange.Session) > 16<<10 || len(exchange.Input) > 16<<10 || json.Unmarshal([]byte(exchange.Session), &state) != nil || json.Unmarshal([]byte(exchange.Input), &input) != nil || state.ClientID != cid || !clientID(state.ClientID) || len(state.Verifier) < 43 || len(state.State) < 43 || !credential(input.Secret) {
		return abi.Grant{}, invalid()
	}
	callback, err := url.Parse(input.Callback)
	if err != nil || callback.Scheme+"://"+callback.Host+callback.Path != RedirectURI || callback.User != nil || callback.Fragment != "" {
		return abi.Grant{}, invalid()
	}
	query, err := url.ParseQuery(callback.RawQuery)
	if err != nil || len(query["state"]) != 1 || query.Get("state") != state.State {
		return abi.Grant{}, &abi.Error{Code: abi.CodeStateMismatch, Message: "The callback belongs to a different enrollment."}
	}
	if len(query["code"]) != 1 || !credential(query.Get("code")) || query.Get("error") != "" || len(query["iss"]) > 1 || query.Get("iss") != "" && query.Get("iss") != Issuer {
		return abi.Grant{}, invalid()
	}
	config := configuration(state.ClientID, input.Secret)
	token, err := config.Exchange(a.oauthContext(ctx), query.Get("code"), oauth2.VerifierOption(state.Verifier))
	if err != nil {
		return abi.Grant{}, authorizationFailure(err)
	}
	return a.grant(ctx, token, refreshAuthorization{ClientID: state.ClientID, ClientSecret: input.Secret, Token: token.RefreshToken}, nil)
}

func (a Adapter) RefreshGrant(ctx context.Context, refresh abi.GrantRefresh) (abi.Grant, error) {
	var authorization refreshAuthorization
	cid := refresh.Options["client_id"]
	if refresh.Profile != ProfileID || len(refresh.RefreshToken) > 16<<10 || json.Unmarshal([]byte(refresh.RefreshToken), &authorization) != nil || authorization.ClientID != cid || !clientID(authorization.ClientID) || !credential(authorization.ClientSecret) || !credential(authorization.Token) || Principal(refresh.Facts["subject"], refresh.Facts["project_id"]) == "" {
		return abi.Grant{}, invalid()
	}
	config := configuration(authorization.ClientID, authorization.ClientSecret)
	token, err := config.TokenSource(a.oauthContext(ctx), &oauth2.Token{RefreshToken: authorization.Token}).Token()
	if err != nil {
		return abi.Grant{}, authorizationFailure(err)
	}
	grant, err := a.grant(ctx, token, refreshAuthorization{ClientID: authorization.ClientID, ClientSecret: authorization.ClientSecret, Token: token.RefreshToken}, refresh.Facts)
	if err != nil {
		return abi.Grant{}, err
	}
	if !maps.Equal(grant.Facts, refresh.Facts) {
		return abi.Grant{}, &abi.Error{Code: abi.CodeInvalidGrant, Message: "The refreshed authorization names a different subject or project. Enroll again."}
	}
	return grant, nil
}

func (a Adapter) grant(ctx context.Context, token *oauth2.Token, authorization refreshAuthorization, existingFacts map[string]string) (abi.Grant, error) {
	if !credential(token.AccessToken) || !strings.EqualFold(token.TokenType, "Bearer") || !credential(authorization.Token) || token.Expiry.IsZero() || !token.Expiry.After(time.Now()) {
		return abi.Grant{}, invalid()
	}
	encoded, err := json.Marshal(authorization)
	if err != nil || len(encoded) > 16<<10 {
		return abi.Grant{}, invalid()
	}
	identity, err := a.identityForSubject(ctx, token.AccessToken, existingFacts["subject"])
	if err != nil {
		if existingPrincipal := Principal(existingFacts["subject"], existingFacts["project_id"]); existingPrincipal != "" && isTransientError(err) {
			return abi.Grant{AccessToken: token.AccessToken, RefreshToken: string(encoded), ExpiresIn: int64(time.Until(token.Expiry).Seconds()), Principal: existingPrincipal, Facts: maps.Clone(existingFacts)}, nil
		}
		return abi.Grant{}, err
	}
	return abi.Grant{AccessToken: token.AccessToken, RefreshToken: string(encoded), ExpiresIn: int64(time.Until(token.Expiry).Seconds()), Principal: identity.principal, Facts: identity.facts}, nil
}

type verifiedIdentity struct {
	principal string
	facts     map[string]string
}

const (
	antigravityAuthUserAgent = "antigravity/hub/2.40.0 (aidev_client; os_type=darwin; arch=arm64; cl=1042482837)"
	loadCodeAssistBody       = `{"metadata":{"ideType":"ANTIGRAVITY"},"mode":"FULL_ELIGIBILITY_CHECK"}`
)

func (a Adapter) identity(ctx context.Context, accessToken string) (verifiedIdentity, error) {
	return a.identityForSubject(ctx, accessToken, "")
}

func (a Adapter) identityForSubject(ctx context.Context, accessToken, expectedSubject string) (verifiedIdentity, error) {
	profile, err := a.fetchJSON(ctx, abi.HTTPRequest{
		Method: http.MethodGet,
		URL:    UserInfoEndpoint,
		Header: map[string][]string{
			"Authorization": {"Bearer " + accessToken},
			"User-Agent":    {antigravityAuthUserAgent},
		},
	})
	if err != nil {
		return verifiedIdentity{}, err
	}
	subjectValue, _ := profile.Root().Lookup("sub")
	subject, _ := subjectValue.Text()
	if subjectValue.Kind() != oif.String || !identifier(subject) {
		return verifiedIdentity{}, invalid()
	}
	if expectedSubject != "" && subject != expectedSubject {
		return verifiedIdentity{}, &abi.Error{Code: abi.CodeInvalidGrant, Message: "The refreshed authorization names a different subject. Enroll again."}
	}
	project, err := a.fetchJSON(ctx, abi.HTTPRequest{
		Method: http.MethodPost,
		URL:    ProjectEndpoint,
		Header: map[string][]string{
			"Authorization": {"Bearer " + accessToken},
			"Content-Type":  {"application/json"},
			"User-Agent":    {antigravityAuthUserAgent},
		},
		Body: []byte(loadCodeAssistBody),
	})
	if err != nil {
		return verifiedIdentity{}, err
	}
	projectValue, _ := project.Root().Lookup("cloudaicompanionProject")
	projectID := projectIdentifier(projectValue)
	principal := Principal(subject, projectID)
	if principal == "" {
		return verifiedIdentity{}, invalid()
	}
	return verifiedIdentity{principal: principal, facts: map[string]string{"subject": subject, "project_id": projectID}}, nil
}

func projectIdentifier(value oif.Value) string {
	if text, ok := value.Text(); ok {
		return text
	}
	identifier, _ := value.Lookup("id")
	text, _ := identifier.Text()
	return text
}

func (a Adapter) fetchJSON(ctx context.Context, request abi.HTTPRequest) (oif.Document, error) {
	response, err := a.Fetch(ctx, request)
	if err != nil {
		return oif.Document{}, &abi.Error{Code: abi.CodeHTTPFailed, Message: "The authorization request did not complete."}
	}
	if response.Status != http.StatusOK {
		if response.Status == http.StatusUnauthorized {
			return oif.Document{}, &abi.Error{Code: abi.CodeInvalidGrant, Message: "The authorization server refused the grant. Enroll again."}
		}
		if response.Status == http.StatusTooManyRequests || (response.Status >= 500 && response.Status <= 599) || isCloudflareAuthChallenge(response.Status, response.Header, response.Body) {
			return oif.Document{}, &abi.Error{Code: abi.CodeSlowDown, Message: "The authorization endpoint is temporarily unavailable; backing off."}
		}
		return oif.Document{}, invalid()
	}
	if len(response.Body) > 64<<10 {
		return oif.Document{}, invalid()
	}
	document, err := oif.ParseJSON(response.Body, oif.Limits{})
	if err != nil || document.Root().Kind() != oif.Object {
		return oif.Document{}, invalid()
	}
	return document, nil
}

func (a Adapter) oauthContext(ctx context.Context) context.Context {
	return context.WithValue(ctx, oauth2.HTTPClient, &http.Client{Transport: tokenTransport{fetch: a.Fetch}})
}

type tokenTransport struct {
	fetch func(context.Context, abi.HTTPRequest) (abi.HTTPResponse, error)
}

func (t tokenTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	if request.URL.String() != TokenEndpoint || request.Method != http.MethodPost {
		return nil, invalid()
	}
	body, err := io.ReadAll(io.LimitReader(request.Body, 16<<10))
	if err != nil {
		return nil, invalid()
	}
	headers := request.Header.Clone()
	headers.Set("User-Agent", antigravityAuthUserAgent)
	response, err := t.fetch(request.Context(), abi.HTTPRequest{Method: request.Method, URL: request.URL.String(), Header: headers, Body: body})
	if err != nil {
		return nil, &abi.Error{Code: abi.CodeHTTPFailed, Message: "The authorization request did not complete."}
	}
	respHeader := http.Header(response.Header).Clone()
	if respHeader == nil {
		respHeader = http.Header{}
	}
	if respHeader.Get("Content-Type") == "" {
		respHeader.Set("Content-Type", "application/json")
	}
	return &http.Response{StatusCode: response.Status, Header: respHeader, Body: io.NopCloser(strings.NewReader(string(response.Body)))}, nil
}

func clientID(value string) bool {
	return identifier(value) && strings.HasSuffix(value, ".apps.googleusercontent.com")
}

func credential(value string) bool {
	return value != "" && len(value) <= 8<<10 && !strings.ContainsAny(value, "\r\n\x00")
}

func authorizationFailure(err error) error {
	if refusal, ok := errors.AsType[*oauth2.RetrieveError](err); ok {
		switch strings.ToLower(strings.TrimSpace(refusal.ErrorCode)) {
		case "invalid_grant", "invalid_client", "unauthorized_client", "invalid_rapt", "token_revoked", "refresh_token_revoked", "refresh_token_expired":
			return &abi.Error{Code: abi.CodeInvalidGrant, Message: "The authorization server refused the grant. Enroll again."}
		}
		if refusal.Response != nil {
			status := refusal.Response.StatusCode
			if status == http.StatusUnauthorized {
				return &abi.Error{Code: abi.CodeInvalidGrant, Message: "The authorization server refused the grant. Enroll again."}
			}
			if status == http.StatusTooManyRequests || (status >= 500 && status <= 599) || isCloudflareAuthChallenge(status, refusal.Response.Header, refusal.Body) {
				return &abi.Error{Code: abi.CodeSlowDown, Message: "The authorization endpoint is temporarily unavailable; backing off."}
			}
		}
	}
	return &abi.Error{Code: abi.CodeHTTPFailed, Message: "The authorization request did not complete."}
}

func isTransientError(err error) bool {
	reported, ok := errors.AsType[*abi.Error](err)
	return ok && (reported.Code == abi.CodeSlowDown || reported.Code == abi.CodeHTTPFailed)
}

func isCloudflareAuthChallenge(status int, headers map[string][]string, body []byte) bool {
	if status != http.StatusForbidden && status != http.StatusTooManyRequests {
		return false
	}
	for name, values := range headers {
		if strings.EqualFold(name, "Cf-Mitigated") && len(values) == 1 && strings.TrimSpace(values[0]) != "" {
			return true
		}
	}
	lower := strings.ToLower(string(body))
	if strings.Contains(lower, "challenge-platform") ||
		strings.Contains(lower, "__cf_chl_") ||
		strings.Contains(lower, "cf-browser-verification") {
		return true
	}
	if strings.Contains(lower, "cloudflare") && (strings.Contains(lower, "just a moment") ||
		strings.Contains(lower, "attention required") ||
		strings.Contains(lower, "enable javascript and cookies") ||
		(status == http.StatusTooManyRequests && strings.Contains(lower, "error 1015"))) {
		return true
	}
	return false
}

func invalid() error {
	return &abi.Error{Code: "antigravity_authorization_invalid", Message: "Antigravity authorization or verified subject/project evidence is unsupported. Enroll again."}
}
