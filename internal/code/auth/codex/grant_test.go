package codex

import (
	"context"
	"encoding/json"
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
	for _, req := range captured {
		headers := http.Header(req.Header)
		ua := headers.Get("User-Agent")
		orig := headers.Get("Originator")
		if ua != codexAuthUserAgent || strings.Contains(ua, "Go-http-client") {
			t.Fatalf("invalid User-Agent on %s: %q", req.URL, ua)
		}
		if orig != codexAuthOriginator {
			t.Fatalf("unexpected Originator on %s: %q", req.URL, orig)
		}
		if accept := headers.Get("Accept"); accept != "application/json" {
			t.Fatalf("unexpected Accept on %s: %q", req.URL, accept)
		}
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
