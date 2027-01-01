package codex

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"maps"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/tyk-swe/olp/plugin/abi"
)

// Adapter uses the plugin host's origin-restricted, redirect-free HTTP capability.
type Adapter struct {
	Fetch func(context.Context, abi.HTTPRequest) (abi.HTTPResponse, error)
}

func (Adapter) Manifest() abi.Manifest { return Manifest() }

type deviceSession struct {
	DeviceID string `json:"device_auth_id"`
	UserCode string `json:"user_code"`
}

func (a Adapter) StartGrant(ctx context.Context, start abi.GrantStart) (abi.GrantAuthorization, error) {
	if start.Profile != ProfileID {
		return abi.GrantAuthorization{}, invalid()
	}
	var issued struct {
		DeviceID string `json:"device_auth_id"`
		UserCode string `json:"user_code"`
		Usercode string `json:"usercode"`
		Interval string `json:"interval"`
	}
	err := a.jsonCall(ctx, "/api/accounts/deviceauth/usercode", map[string]string{"client_id": ClientID}, &issued, false, codexAuthUserAgent)
	if err != nil {
		return abi.GrantAuthorization{}, err
	}
	if issued.UserCode == "" {
		issued.UserCode = issued.Usercode
	}
	interval := int64(5)
	if issued.Interval != "" {
		interval, err = strconv.ParseInt(strings.TrimSpace(issued.Interval), 10, 64)
	}
	if err != nil || interval < 1 || interval > 300 || !identifier(issued.DeviceID) || !identifier(issued.UserCode) || len(issued.UserCode) > 64 {
		return abi.GrantAuthorization{}, invalid()
	}
	state, _ := json.Marshal(deviceSession{DeviceID: issued.DeviceID, UserCode: issued.UserCode})
	return abi.GrantAuthorization{Session: string(state), Device: &abi.DeviceAuthorization{
		VerificationURL: Issuer + "/codex/device", UserCode: issued.UserCode, Interval: interval, ExpiresIn: 15 * 60,
	}}, nil
}

func (Adapter) ExchangeGrant(context.Context, abi.GrantExchange) (abi.Grant, error) {
	return abi.Grant{}, &abi.Error{Code: abi.CodeInvalidRequest, Message: "Approve the device code upstream and poll this enrollment; no callback or token is accepted."}
}

func (a Adapter) PollGrant(ctx context.Context, poll abi.GrantPoll) (abi.Grant, error) {
	var state deviceSession
	if poll.Profile != ProfileID || len(poll.Session) > 16<<10 || json.Unmarshal([]byte(poll.Session), &state) != nil || !identifier(state.DeviceID) || !identifier(state.UserCode) {
		return abi.Grant{}, invalid()
	}
	var issued struct {
		Code     string `json:"authorization_code"`
		Verifier string `json:"code_verifier"`
	}
	if err := a.jsonCall(ctx, "/api/accounts/deviceauth/token", state, &issued, true, codexAuthUserAgent); err != nil {
		return abi.Grant{}, err
	}
	if issued.Code == "" || issued.Verifier == "" {
		return abi.Grant{}, invalid()
	}
	form := url.Values{"grant_type": {"authorization_code"}, "code": {issued.Code}, "redirect_uri": {Issuer + "/deviceauth/callback"}, "client_id": {ClientID}, "code_verifier": {issued.Verifier}}
	var tokens tokenResponse
	if err := a.call(ctx, "/oauth/token", "application/x-www-form-urlencoded", []byte(form.Encode()), &tokens, false, codexAuthUserAgent); err != nil {
		return abi.Grant{}, err
	}
	if tokens.IDToken == "" || tokens.RefreshToken == "" {
		return abi.Grant{}, invalid()
	}
	return tokens.grant(time.Now())
}

func (a Adapter) RefreshGrant(ctx context.Context, refresh abi.GrantRefresh) (abi.Grant, error) {
	if refresh.Profile != ProfileID || refresh.RefreshToken == "" || len(refresh.RefreshToken) > 16<<10 {
		return abi.Grant{}, invalid()
	}
	ua := codexAuthUserAgent
	if acc, usr := refresh.Facts["account_id"], refresh.Facts["user_id"]; acc != "" && usr != "" {
		ua = AuthUserAgentForPrincipal(Identity{Account: acc, User: usr}.Principal())
	}
	var tokens tokenResponse
	if err := a.jsonCall(ctx, "/oauth/token", map[string]string{
		"grant_type":    "refresh_token",
		"refresh_token": refresh.RefreshToken,
		"client_id":     ClientID,
		"scope":         "openid profile email",
	}, &tokens, false, ua); err != nil {
		return abi.Grant{}, err
	}
	grant, err := tokens.grant(time.Now())
	if err == nil && !maps.Equal(grant.Facts, refresh.Facts) {
		return abi.Grant{}, &abi.Error{Code: abi.CodeInvalidGrant, Message: "Refreshed Codex authorization names a different account or user; enroll again."}
	}
	return grant, err
}

type tokenResponse struct {
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token"`
	IDToken      string `json:"id_token"`
}

func (t tokenResponse) grant(now time.Time) (abi.Grant, error) {
	i, err := TokenIdentity(t.AccessToken, now)
	if err != nil {
		return abi.Grant{}, invalid()
	}
	if t.IDToken != "" {
		id, err := TokenIdentity(t.IDToken, now)
		if err != nil || id.Principal() != i.Principal() {
			return abi.Grant{}, invalid()
		}
	}
	if len(t.RefreshToken) > 16<<10 || strings.ContainsAny(t.RefreshToken, "\r\n\x00") {
		return abi.Grant{}, invalid()
	}
	return abi.Grant{AccessToken: t.AccessToken, RefreshToken: t.RefreshToken, Principal: i.Principal(), Facts: i.Facts(), ExpiresIn: i.ExpiresAt.Unix() - now.Unix()}, nil
}

func (a Adapter) jsonCall(ctx context.Context, path string, input, output any, pending bool, userAgent string) error {
	body, err := json.Marshal(input)
	if err != nil {
		return invalid()
	}
	return a.call(ctx, path, "application/json", body, output, pending, userAgent)
}

const (
	codexAuthVersion    = "0.179.0"
	codexAuthOriginator = "codex-tui"
	codexAuthUserAgent  = codexAuthOriginator + "/" + codexAuthVersion + " (Mac OS 26.5.2; arm64) iTerm.app/3.6.11 (" + codexAuthOriginator + "; " + codexAuthVersion + ")"
)

var codexAuthUserAgents = []string{
	codexAuthUserAgent,
	codexAuthOriginator + "/" + codexAuthVersion + " (Mac OS 26.5.2; arm64) Ghostty/1.2.3 (" + codexAuthOriginator + "; " + codexAuthVersion + ")",
	codexAuthOriginator + "/" + codexAuthVersion + " (Mac OS 26.4.1; arm64) WezTerm/20250601 (" + codexAuthOriginator + "; " + codexAuthVersion + ")",
	codexAuthOriginator + "/" + codexAuthVersion + " (Mac OS 26.5.2; arm64) Apple_Terminal/455 (" + codexAuthOriginator + "; " + codexAuthVersion + ")",
	codexAuthOriginator + "/" + codexAuthVersion + " (Mac OS 26.4.1; arm64) kitty/0.41.1 (" + codexAuthOriginator + "; " + codexAuthVersion + ")",
	codexAuthOriginator + "/" + codexAuthVersion + " (Ubuntu 26.4.0; x86_64) kitty/0.41.1 (" + codexAuthOriginator + "; " + codexAuthVersion + ")",
	codexAuthOriginator + "/" + codexAuthVersion + " (Ubuntu 26.4.0; x86_64) alacritty/0.15.1 (" + codexAuthOriginator + "; " + codexAuthVersion + ")",
	codexAuthOriginator + "/" + codexAuthVersion + " (Ubuntu 26.4.0; arm64) tmux/3.5a (" + codexAuthOriginator + "; " + codexAuthVersion + ")",
}

// AuthUserAgentForPrincipal mirrors internal/code.CodexTUIUserAgentForAccount
// so OAuth token refreshes and gateway inference requests emit the exact same
// deterministic per-account client profile without importing internal/code into
// the WASI plugin module.
func AuthUserAgentForPrincipal(principal string) string {
	trimmed := strings.TrimSpace(principal)
	if trimmed == "" {
		return codexAuthUserAgent
	}
	sum := sha256.Sum256([]byte("olp-codex-ua\x00" + trimmed))
	idx := binary.BigEndian.Uint64(sum[:8]) % uint64(len(codexAuthUserAgents))
	return codexAuthUserAgents[idx]
}

func (a Adapter) call(ctx context.Context, path, contentType string, body []byte, output any, pending bool, userAgent string) error {
	response, err := a.Fetch(ctx, abi.HTTPRequest{
		Method: "POST",
		URL:    Issuer + path,
		Header: map[string][]string{
			"Accept":       {"application/json"},
			"Content-Type": {contentType},
			"User-Agent":   {userAgent},
			"Originator":   {codexAuthOriginator},
		},
		Body: body,
	})
	if err != nil {
		return &abi.Error{Code: abi.CodeHTTPFailed, Message: "Codex authorization request did not complete."}
	}
	if response.Status != 200 {
		if isCloudflareAuthChallenge(response.Status, response.Header, response.Body) {
			return &abi.Error{Code: abi.CodeSlowDown, Message: "Codex authorization endpoint was rate-limited; backing off."}
		}
		errCode, errMessage := extractAuthError(response.Body)
		if pending {
			switch {
			case response.Status == 429 || errCode == "slow_down":
				return &abi.Error{Code: abi.CodeSlowDown, Message: "Codex device authorization is rate-limited; slowing down."}
			case errCode == "authorization_pending":
				return &abi.Error{Code: abi.CodeAuthorizationPending, Message: "Codex device authorization is pending."}
			case errCode == "expired_token" || errCode == "device_code_expired":
				return &abi.Error{Code: abi.CodeExpiredToken, Message: "Codex device authorization expired; enroll again."}
			case errCode == "access_denied":
				return &abi.Error{Code: abi.CodeAccessDenied, Message: "Codex device authorization was denied."}
			case response.Status == 403 || response.Status == 404:
				return &abi.Error{Code: abi.CodeAuthorizationPending, Message: "Codex device authorization is pending."}
			}
		}
		if response.Status == 429 || (response.Status >= 500 && response.Status <= 599) {
			return &abi.Error{Code: abi.CodeSlowDown, Message: "Codex authorization endpoint is temporarily unavailable; backing off."}
		}
		code := "codex_authorization_failed"
		if isPermanentCodexAuthError(errCode, errMessage, pending) || response.Status == 401 {
			code = abi.CodeInvalidGrant
		}
		return &abi.Error{Code: code, Message: "Codex authorization endpoint refused the request."}
	}
	if len(response.Body) > 64<<10 || json.Unmarshal(response.Body, output) != nil {
		return invalid()
	}
	return nil
}

func isPermanentCodexAuthError(errCode, errMessage string, pending bool) bool {
	if slices.Contains([]string{
		"invalid_grant",
		"refresh_token_expired",
		"refresh_token_reused",
		"refresh_token_invalidated",
		"refresh_token_revoked",
		"account_deactivated",
		"account_suspended",
		"account_banned",
		"user_deactivated",
		"deactivated_workspace",
		"workspace_deactivated",
		"org_deactivated",
		"token_revoked",
		"revoked_token",
	}, errCode) {
		return true
	}
	if !pending && errCode == "access_denied" {
		return true
	}
	return strings.Contains(errMessage, "account has been deactivated") ||
		strings.Contains(errMessage, "account is deactivated") ||
		strings.Contains(errMessage, "account suspended") ||
		strings.Contains(errMessage, "account has been suspended")
}

func isCloudflareAuthChallenge(status int, headers map[string][]string, body []byte) bool {
	if status != 403 && status != 429 {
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
		(status == 429 && strings.Contains(lower, "error 1015"))) {
		return true
	}
	return false
}

func extractAuthError(body []byte) (errCode, errMessage string) {
	if len(body) == 0 || len(body) > 64<<10 {
		return "", ""
	}
	var envelope struct {
		Error            json.RawMessage `json:"error"`
		ErrorDescription string          `json:"error_description"`
		Detail           json.RawMessage `json:"detail"`
		Code             string          `json:"code"`
		Message          string          `json:"message"`
	}
	if json.Unmarshal(body, &envelope) != nil {
		return "", ""
	}
	parseObj := func(raw json.RawMessage) (c, m string) {
		var str string
		if json.Unmarshal(raw, &str) == nil {
			return str, ""
		}
		var obj struct {
			Code    string `json:"code"`
			Type    string `json:"type"`
			Message string `json:"message"`
		}
		if json.Unmarshal(raw, &obj) == nil {
			if obj.Code != "" {
				return obj.Code, obj.Message
			}
			return obj.Type, obj.Message
		}
		return "", ""
	}
	if len(envelope.Error) > 0 {
		c, m := parseObj(envelope.Error)
		errCode, errMessage = c, m
	}
	if errMessage == "" && envelope.ErrorDescription != "" {
		errMessage = envelope.ErrorDescription
	}
	if len(envelope.Detail) > 0 {
		var detailStr string
		if json.Unmarshal(envelope.Detail, &detailStr) == nil {
			if errMessage == "" {
				errMessage = detailStr
			}
		} else {
			c, m := parseObj(envelope.Detail)
			if errCode == "" {
				errCode = c
			}
			if errMessage == "" {
				errMessage = m
			}
		}
	}
	if errCode == "" {
		errCode = envelope.Code
	}
	if errMessage == "" {
		errMessage = envelope.Message
	}
	return strings.ToLower(strings.TrimSpace(errCode)), strings.ToLower(strings.TrimSpace(errMessage))
}

func invalid() error {
	return &abi.Error{Code: "codex_authorization_invalid", Message: "Codex authorization response or identity is unsupported; enroll again."}
}
