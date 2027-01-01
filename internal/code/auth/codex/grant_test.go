package codex

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/tyk-swe/olp/internal/code/identity"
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
	wantRefreshUA := identity.CodexTUIUserAgentForAccount(Identity{Account: "acct_01", User: "user_01"}.Principal())
	for i, req := range captured {
		headers := http.Header(req.Header)
		ua := headers.Get("User-Agent")
		orig := headers.Get("Originator")
		wantUA := identity.CodexTUIUserAgent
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
		if orig != identity.CodexTUIOriginator {
			t.Fatalf("unexpected Originator on %s: %q", req.URL, orig)
		}
		if accept := headers.Get("Accept"); accept != "application/json" {
			t.Fatalf("unexpected Accept on %s: %q", req.URL, accept)
		}
	}
}

func TestRefreshGrantClassifiesTransientAndPermanentErrors(t *testing.T) {
	t.Parallel()

	refresh := abi.GrantRefresh{
		Profile:      ProfileID,
		RefreshToken: "rt_1",
		Facts:        map[string]string{"account_id": "acct_01", "user_id": "user_01"},
	}

	cases := []struct {
		name    string
		status  int
		headers map[string][]string
		body    string
		want    string
	}{
		{name: "429 standard rate limit", status: http.StatusTooManyRequests, body: `{"error":"too_many_requests"}`, want: abi.CodeSlowDown},
		{name: "500 internal error", status: http.StatusInternalServerError, body: `internal error`, want: abi.CodeSlowDown},
		{name: "502 bad gateway", status: http.StatusBadGateway, body: `<html>502 Bad Gateway</html>`, want: abi.CodeSlowDown},
		{name: "503 service unavailable", status: http.StatusServiceUnavailable, body: `{"error":"server_error"}`, want: abi.CodeSlowDown},
		{name: "504 gateway timeout", status: http.StatusGatewayTimeout, body: ``, want: abi.CodeSlowDown},
		{name: "403 cloudflare challenge header", status: http.StatusForbidden, headers: map[string][]string{"Cf-Mitigated": {"challenge"}}, body: `blocked`, want: abi.CodeSlowDown},
		{name: "403 cloudflare challenge body", status: http.StatusForbidden, body: `<html>Just a moment... Cloudflare</html>`, want: abi.CodeSlowDown},
		{name: "401 unauthorized", status: http.StatusUnauthorized, body: `{"error":"unauthorized"}`, want: abi.CodeInvalidGrant},
		{name: "400 invalid_grant", status: http.StatusBadRequest, body: `{"error":"invalid_grant"}`, want: abi.CodeInvalidGrant},
		{name: "400 refresh_token_revoked", status: http.StatusBadRequest, body: `{"error":{"code":"refresh_token_revoked"}}`, want: abi.CodeInvalidGrant},
		{name: "400 access_denied during refresh", status: http.StatusBadRequest, body: `{"error":"access_denied"}`, want: abi.CodeInvalidGrant},
		{name: "400 unknown error", status: http.StatusBadRequest, body: `{"error":"unexpected_error"}`, want: "codex_authorization_failed"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			adapter := Adapter{
				Fetch: func(context.Context, abi.HTTPRequest) (abi.HTTPResponse, error) {
					return abi.HTTPResponse{Status: tc.status, Header: tc.headers, Body: []byte(tc.body)}, nil
				},
			}
			_, err := adapter.RefreshGrant(t.Context(), refresh)
			if reported, ok := errors.AsType[*abi.Error](err); !ok || reported.Code != tc.want {
				t.Fatalf("RefreshGrant(%d %s) returned %v, want %s", tc.status, tc.body, err, tc.want)
			}
		})
	}
}

func TestPollGrantClassifies5xxAsSlowDown(t *testing.T) {
	t.Parallel()

	adapter := Adapter{
		Fetch: func(context.Context, abi.HTTPRequest) (abi.HTTPResponse, error) {
			return abi.HTTPResponse{Status: http.StatusBadGateway, Body: []byte(`bad gateway`)}, nil
		},
	}
	_, err := adapter.PollGrant(t.Context(), abi.GrantPoll{
		Profile: ProfileID,
		Session: `{"device_auth_id":"dev_1","user_code":"ABCD-EFGH"}`,
	})
	if reported, ok := errors.AsType[*abi.Error](err); !ok || reported.Code != abi.CodeSlowDown {
		t.Fatalf("PollGrant(502) returned %v, want %s", err, abi.CodeSlowDown)
	}
}
