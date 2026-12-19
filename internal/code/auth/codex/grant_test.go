package codex

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/tyk-swe/olp/plugin/abi"
)

func TestAdapterGrantCallsSetAuthenticClientHeaders(t *testing.T) {
	t.Parallel()

	now := time.Now().UTC()
	jwtToken := buildToken(t, map[string]any{
		"exp": now.Add(time.Hour).Unix(),
		"https://api.openai.com/auth": map[string]any{
			"chatgpt_account_id": "acct_01",
			"chatgpt_user_id":    "user_01",
		},
	})

	var captured []abi.HTTPRequest
	adapter := Adapter{
		Fetch: func(_ context.Context, req abi.HTTPRequest) (abi.HTTPResponse, error) {
			captured = append(captured, req)
			switch {
			case strings.HasSuffix(req.URL, "/api/accounts/deviceauth/usercode"):
				return abi.HTTPResponse{Status: http.StatusOK, Body: []byte(`{"device_auth_id":"dev_1","user_code":"ABCD-EFGH","interval":"5"}`)}, nil
			case strings.HasSuffix(req.URL, "/api/accounts/deviceauth/token"):
				return abi.HTTPResponse{Status: http.StatusOK, Body: []byte(`{"authorization_code":"code_1","code_verifier":"verifier_1"}`)}, nil
			case strings.HasSuffix(req.URL, "/oauth/token"):
				raw, _ := json.Marshal(tokenResponse{AccessToken: jwtToken, RefreshToken: "rt_1", IDToken: jwtToken})
				return abi.HTTPResponse{Status: http.StatusOK, Body: raw}, nil
			default:
				t.Fatalf("unexpected URL: %s", req.URL)
				return abi.HTTPResponse{}, nil
			}
		},
	}

	authz, err := adapter.StartGrant(context.Background(), abi.GrantStart{Profile: ProfileID})
	if err != nil {
		t.Fatalf("StartGrant error: %v", err)
	}
	grant, err := adapter.PollGrant(context.Background(), abi.GrantPoll{Profile: ProfileID, Session: authz.Session})
	if err != nil {
		t.Fatalf("PollGrant error: %v", err)
	}
	if _, err := adapter.RefreshGrant(context.Background(), abi.GrantRefresh{Profile: ProfileID, RefreshToken: grant.RefreshToken, Facts: grant.Facts}); err != nil {
		t.Fatalf("RefreshGrant error: %v", err)
	}

	if len(captured) != 4 {
		t.Fatalf("expected 4 HTTP requests, got %d", len(captured))
	}
	wantRefreshUA := AuthUserAgentForPrincipal(Identity{Account: "acct_01", User: "user_01"}.Principal())
	for i, req := range captured {
		headers := http.Header(req.Header)
		ua := headers.Get("User-Agent")
		orig := headers.Get("Originator")
		wantUA := codexAuthUserAgent
		if i == 3 {
			wantUA = wantRefreshUA
			var payload map[string]string
			if err := json.Unmarshal(req.Body, &payload); err != nil {
				t.Fatalf("unmarshal refresh body: %v", err)
			}
			if payload["scope"] != "openid profile email" {
				t.Fatalf("refresh scope = %q, want openid profile email", payload["scope"])
			}
		}
		if ua != wantUA || strings.Contains(ua, "Go-http-client") {
			t.Fatalf("invalid User-Agent on %s: got %q want %q", req.URL, ua, wantUA)
		}
		if orig != codexAuthOriginator {
			t.Fatalf("unexpected Originator on %s: %q", req.URL, orig)
		}
		if accept := headers.Get("Accept"); accept != "application/json" {
			t.Fatalf("unexpected Accept on %s: %q", req.URL, accept)
		}
	}
}

func TestAuthUserAgentForPrincipalAndErrorClassification(t *testing.T) {
	t.Parallel()

	if got := AuthUserAgentForPrincipal(""); got != codexAuthUserAgent {
		t.Fatalf("empty principal UA = %q, want %q", got, codexAuthUserAgent)
	}

	assertErrCode := func(t *testing.T, err error, want string) {
		t.Helper()
		var abiErr *abi.Error
		if !errors.As(err, &abiErr) || abiErr.Code != want {
			t.Fatalf("err = %v, want abi error code %q", err, want)
		}
	}

	for _, tc := range []struct {
		name   string
		status int
		header map[string][]string
		body   string
		want   string
	}{
		{"deactivated error object", 403, nil, `{"error":{"code":"account_deactivated","message":"Account deactivated"}}`, abi.CodeInvalidGrant},
		{"suspended detail object", 403, nil, `{"detail":{"code":"account_suspended","message":"Account suspended"}}`, abi.CodeInvalidGrant},
		{"refresh access_denied", 400, nil, `{"error":"access_denied"}`, abi.CodeInvalidGrant},
		{"token_revoked", 400, nil, `{"error":{"code":"token_revoked"}}`, abi.CodeInvalidGrant},
		{"refresh_token_revoked", 400, nil, `{"error":{"code":"refresh_token_revoked"}}`, abi.CodeInvalidGrant},
		{"explicit deactivated message", 403, nil, `{"detail":"Your account has been deactivated."}`, abi.CodeInvalidGrant},
		{"generic terms text stays transient", 403, nil, `{"error":{"message":"Please accept updated terms of service"}}`, "codex_authorization_failed"},
		{"cloudflare 403 slows down", 403, map[string][]string{"Cf-Mitigated": {"challenge"}}, `<html>Just a moment... Cloudflare</html>`, abi.CodeSlowDown},
		{"cloudflare 429 slows down", 429, nil, `<html>Error 1015 - Cloudflare</html>`, abi.CodeSlowDown},
	} {
		t.Run("refresh_"+tc.name, func(t *testing.T) {
			adapter := Adapter{Fetch: func(context.Context, abi.HTTPRequest) (abi.HTTPResponse, error) {
				return abi.HTTPResponse{Status: tc.status, Header: tc.header, Body: []byte(tc.body)}, nil
			}}
			_, err := adapter.RefreshGrant(context.Background(), abi.GrantRefresh{Profile: ProfileID, RefreshToken: "rt_1", Facts: map[string]string{"account_id": "a", "user_id": "u"}})
			assertErrCode(t, err, tc.want)
		})
	}

	session, _ := json.Marshal(deviceSession{DeviceID: "dev_1", UserCode: "ABCD-EFGH"})
	for _, tc := range []struct {
		name   string
		status int
		header map[string][]string
		body   string
		want   string
	}{
		{"429 slows down", 429, nil, `{}`, abi.CodeSlowDown},
		{"slow_down code", 400, nil, `{"error":"slow_down"}`, abi.CodeSlowDown},
		{"cloudflare 403 slows down", 403, map[string][]string{"Cf-Mitigated": {"challenge"}}, `blocked`, abi.CodeSlowDown},
		{"expired_token", 400, nil, `{"error":"expired_token"}`, abi.CodeExpiredToken},
		{"access_denied", 403, nil, `{"error":"access_denied"}`, abi.CodeAccessDenied},
		{"plain 403 stays pending", 403, nil, `{}`, abi.CodeAuthorizationPending},
	} {
		t.Run("poll_"+tc.name, func(t *testing.T) {
			adapter := Adapter{Fetch: func(context.Context, abi.HTTPRequest) (abi.HTTPResponse, error) {
				return abi.HTTPResponse{Status: tc.status, Header: tc.header, Body: []byte(tc.body)}, nil
			}}
			_, err := adapter.PollGrant(context.Background(), abi.GrantPoll{Profile: ProfileID, Session: string(session)})
			assertErrCode(t, err, tc.want)
		})
	}
}

func TestParseCredentialImportAcceptsProvenanceAndRejectsForeignIssuer(t *testing.T) {
	t.Parallel()

	now := time.Now().UTC()
	jwtToken := buildToken(t, map[string]any{
		"exp": now.Add(time.Hour).Unix(),
		"https://api.openai.com/auth": map[string]any{
			"chatgpt_account_id": "acct_01",
			"chatgpt_user_id":    "user_01",
		},
	})
	makePayload := func(issuer string) string {
		raw, err := json.Marshal(map[string]any{
			"auth_mode":      "chatgpt",
			"OPENAI_API_KEY": nil,
			"last_refresh":   now.Format(time.RFC3339Nano),
			"tokens": map[string]any{
				"access_token":   jwtToken,
				"refresh_token":  "rt_1",
				"id_token":       jwtToken,
				"account_id":     "acct_01",
				"login_owner_id": "owner_01",
				"oauth_provenance": map[string]any{
					"issuer":    issuer,
					"client_id": ClientID,
				},
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	imp, err := ParseCredentialImport(makePayload(Issuer), now)
	if err != nil {
		t.Fatalf("ParseCredentialImport valid error: %v", err)
	}
	if imp.RefreshRequest().Facts["account_id"] != "acct_01" {
		t.Fatalf("unexpected facts: %+v", imp.RefreshRequest().Facts)
	}

	if _, err := ParseCredentialImport(makePayload("https://evil.example"), now); err == nil {
		t.Fatal("expected foreign oauth_provenance issuer to be rejected")
	}
}
