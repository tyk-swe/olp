package claude

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/tyk-swe/olp/plugin/abi"
)

func TestAdapterGrantFlowSetsAuthenticHeaders(t *testing.T) {
	t.Parallel()

	accountUUID := "11111111-2222-3333-4444-555555555555"
	orgUUID := "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee"

	var captured []abi.HTTPRequest
	adapter := Adapter{
		Fetch: func(_ context.Context, req abi.HTTPRequest) (abi.HTTPResponse, error) {
			captured = append(captured, req)
			switch req.URL {
			case TokenURL:
				return abi.HTTPResponse{
					Status: http.StatusOK,
					Body:   []byte(`{"access_token":"sk-ant-oat01-token","refresh_token":"sk-ant-ort01-refresh","token_type":"Bearer","expires_in":3600}`),
				}, nil
			case ProfileURL:
				return abi.HTTPResponse{
					Status: http.StatusOK,
					Body:   []byte(`{"account":{"uuid":"` + accountUUID + `"},"organization":{"uuid":"` + orgUUID + `"}}`),
				}, nil
			default:
				t.Fatalf("unexpected URL: %s", req.URL)
				return abi.HTTPResponse{}, nil
			}
		},
	}

	start, err := adapter.StartGrant(context.Background(), abi.GrantStart{Profile: ProfileID})
	if err != nil {
		t.Fatalf("StartGrant error: %v", err)
	}
	parsedURL, err := url.Parse(start.URL)
	if err != nil {
		t.Fatalf("parse start URL: %v", err)
	}
	state := parsedURL.Query().Get("state")
	if scope := parsedURL.Query().Get("scope"); !strings.Contains(scope, "org:create_api_key") || !strings.Contains(scope, "user:inference") {
		t.Fatalf("unexpected authorize scope: %q", scope)
	}

	grant, err := adapter.ExchangeGrant(context.Background(), abi.GrantExchange{
		Profile: ProfileID,
		Session: start.Session,
		Input:   "authcode123#" + state,
	})
	if err != nil {
		t.Fatalf("ExchangeGrant error: %v", err)
	}
	if grant.Principal != Principal(grant.Facts) {
		t.Fatalf("principal mismatch: %q vs %q", grant.Principal, Principal(grant.Facts))
	}

	if _, err := adapter.RefreshGrant(context.Background(), abi.GrantRefresh{
		Profile:      ProfileID,
		RefreshToken: grant.RefreshToken,
		Facts:        grant.Facts,
	}); err != nil {
		t.Fatalf("RefreshGrant error: %v", err)
	}

	if len(captured) != 4 {
		t.Fatalf("expected 4 HTTP requests, got %d", len(captured))
	}
	for i, req := range captured {
		h := http.Header(req.Header)
		if ua := h.Get("User-Agent"); ua != claudeOAuthUserAgent || strings.Contains(ua, "Go-http-client") {
			t.Fatalf("unexpected User-Agent on %s: %q", req.URL, ua)
		}
		if h.Get("Accept") != claudeOAuthAccept || h.Get("Content-Type") != "application/json" {
			t.Fatalf("unexpected Axios headers on %s: %v", req.URL, h)
		}
		if req.URL == ProfileURL {
			if h.Get("Cache-Control") != "no-cache" || h.Get("Anthropic-Version") != "" || h.Get("Anthropic-Beta") != "" {
				t.Fatalf("unexpected profile headers: %v", h)
			}
		}
		if i == 2 {
			var refreshBody map[string]string
			if err := json.Unmarshal(req.Body, &refreshBody); err != nil {
				t.Fatalf("unmarshal refresh body: %v", err)
			}
			if _, hasScope := refreshBody["scope"]; hasScope {
				t.Fatalf("refresh request unexpectedly included scope: %v", refreshBody)
			}
		}
	}
}

func TestParseAndVerifyCredentialImport(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 11, 29, 0, 0, 0, 0, time.UTC)
	payload, _ := json.Marshal(map[string]any{
		"claudeAiOauth": map[string]any{
			"accessToken":  "sk-ant-oat01-import",
			"refreshToken": "sk-ant-ort01-import",
			"expiresAt":    now.Add(time.Hour).UnixMilli(),
			"scopes":       []string{"user:profile", "user:inference"},
			"clientId":     ClientID,
		},
	})
	imp, err := ParseCredentialImport(string(payload), now)
	if err != nil {
		t.Fatalf("ParseCredentialImport error: %v", err)
	}

	var gotHeader http.Header
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotHeader = r.Header.Clone()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"account":{"uuid":"11111111-2222-3333-4444-555555555555"},"organization":{"uuid":"aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee"}}`))
	}))
	defer srv.Close()

	client := srv.Client()
	client.Transport = rewriteTransport{base: client.Transport, target: srv.URL}
	refresh, err := imp.Verify(context.Background(), client)
	if err != nil {
		t.Fatalf("Verify error: %v", err)
	}
	if refresh.Profile != ProfileID || refresh.RefreshToken != "sk-ant-ort01-import" {
		t.Fatalf("unexpected refresh result: %+v", refresh)
	}
	if gotHeader.Get("User-Agent") != claudeOAuthUserAgent || gotHeader.Get("Accept") != claudeOAuthAccept || gotHeader.Get("Cache-Control") != "no-cache" || gotHeader.Get("Anthropic-Beta") != "" {
		t.Fatalf("import Verify unexpected headers: %v", gotHeader)
	}

	var refreshRequestBody map[string]string
	adapter := Adapter{
		Fetch: func(_ context.Context, req abi.HTTPRequest) (abi.HTTPResponse, error) {
			switch req.URL {
			case TokenURL:
				if err := json.Unmarshal(req.Body, &refreshRequestBody); err != nil {
					t.Fatalf("unmarshal import refresh body: %v", err)
				}
				return abi.HTTPResponse{
					Status: http.StatusOK,
					Body:   []byte(`{"access_token":"sk-ant-oat01-refreshed","refresh_token":"sk-ant-ort01-refreshed","token_type":"Bearer","expires_in":3600}`),
				}, nil
			case ProfileURL:
				return abi.HTTPResponse{
					Status: http.StatusOK,
					Body:   []byte(`{"account":{"uuid":"11111111-2222-3333-4444-555555555555"},"organization":{"uuid":"aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee"}}`),
				}, nil
			default:
				t.Fatalf("unexpected URL: %s", req.URL)
				return abi.HTTPResponse{}, nil
			}
		},
	}
	refreshed, err := adapter.RefreshGrant(context.Background(), refresh)
	if err != nil {
		t.Fatalf("RefreshGrant after import error: %v", err)
	}
	if _, hasScope := refreshRequestBody["scope"]; hasScope {
		t.Fatalf("two-scope import refresh must omit scope, got %v", refreshRequestBody)
	}
	if refreshed.Principal != Principal(refresh.Facts) {
		t.Fatalf("refreshed principal = %q, want %q", refreshed.Principal, Principal(refresh.Facts))
	}
}

type rewriteTransport struct {
	base   http.RoundTripper
	target string
}

func (rt rewriteTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	cloned := req.Clone(req.Context())
	u, err := url.Parse(rt.target)
	if err != nil {
		return nil, err
	}
	cloned.URL.Scheme = u.Scheme
	cloned.URL.Host = u.Host
	return rt.base.RoundTrip(cloned)
}

func TestRefreshGrantClassifiesRefusals(t *testing.T) {
	refresh := abi.GrantRefresh{
		Profile: ProfileID, RefreshToken: "refresh-token",
	}
	for _, tc := range []struct{ body, want string }{
		{`{"error":"INVALID_GRANT"}`, abi.CodeInvalidGrant},
		{`{"error":{"code":"Invalid_Grant"}}`, abi.CodeInvalidGrant},
		{`{"error":{"type":"INVALID_GRANT"}}`, abi.CodeInvalidGrant},
		{`{"error":{"message":"invalid_grant"}}`, "claude_authorization_failed"},
	} {
		adapter := Adapter{Fetch: func(context.Context, abi.HTTPRequest) (abi.HTTPResponse, error) {
			return abi.HTTPResponse{Status: 400, Body: []byte(tc.body)}, nil
		}}
		_, err := adapter.RefreshGrant(t.Context(), refresh)
		if reported, ok := errors.AsType[*abi.Error](err); !ok || reported.Code != tc.want {
			t.Errorf("refresh with %s returned %v, want %s", tc.body, err, tc.want)
		}
	}
}
