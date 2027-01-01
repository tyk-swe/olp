package codex

import (
	"context"
	"encoding/json"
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
