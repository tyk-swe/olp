package antigravity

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

func TestAdapterGrantFlowSetsAuthenticHeadersAndLoadCodeAssistMetadata(t *testing.T) {
	t.Parallel()

	const testClientID = "1234567890.apps.googleusercontent.com"
	var captured []abi.HTTPRequest

	adapter := Adapter{
		Fetch: func(_ context.Context, req abi.HTTPRequest) (abi.HTTPResponse, error) {
			captured = append(captured, req)
			switch req.URL {
			case TokenEndpoint:
				return abi.HTTPResponse{
					Status: http.StatusOK,
					Body:   []byte(`{"access_token":"ya29.test-access","refresh_token":"1//test-refresh","token_type":"Bearer","expires_in":3600}`),
				}, nil
			case UserInfoEndpoint:
				return abi.HTTPResponse{
					Status: http.StatusOK,
					Body:   []byte(`{"sub":"google-sub-123"}`),
				}, nil
			case ProjectEndpoint:
				return abi.HTTPResponse{
					Status: http.StatusOK,
					Body:   []byte(`{"cloudaicompanionProject":"project-xyz"}`),
				}, nil
			default:
				t.Fatalf("unexpected URL: %s", req.URL)
				return abi.HTTPResponse{}, nil
			}
		},
	}

	opts := map[string]string{"client_id": testClientID}
	start, err := adapter.StartGrant(context.Background(), abi.GrantStart{Profile: ProfileID, Options: opts})
	if err != nil {
		t.Fatalf("StartGrant error: %v", err)
	}
	parsedURL, err := url.Parse(start.URL)
	if err != nil {
		t.Fatalf("parse start URL: %v", err)
	}
	state := parsedURL.Query().Get("state")

	exchangeInput, _ := json.Marshal(map[string]string{
		"callback_url":  RedirectURI + "?code=auth-code-1&state=" + state,
		"client_secret": "GOCSPX-secret-1",
	})
	grant, err := adapter.ExchangeGrant(context.Background(), abi.GrantExchange{
		Profile: ProfileID,
		Options: opts,
		Session: start.Session,
		Input:   string(exchangeInput),
	})
	if err != nil {
		t.Fatalf("ExchangeGrant error: %v", err)
	}
	if grant.Principal != Principal("google-sub-123", "project-xyz") {
		t.Fatalf("unexpected principal: %q", grant.Principal)
	}

	if _, err := adapter.RefreshGrant(context.Background(), abi.GrantRefresh{
		Profile:      ProfileID,
		Options:      opts,
		RefreshToken: grant.RefreshToken,
		Facts:        grant.Facts,
	}); err != nil {
		t.Fatalf("RefreshGrant error: %v", err)
	}

	if len(captured) != 6 {
		t.Fatalf("expected 6 HTTP requests, got %d", len(captured))
	}
	for _, req := range captured {
		h := http.Header(req.Header)
		if ua := h.Get("User-Agent"); ua != antigravityAuthUserAgent || strings.Contains(ua, "Go-http-client") {
			t.Fatalf("unexpected User-Agent on %s: %q", req.URL, ua)
		}
		if req.URL == ProjectEndpoint {
			if h.Get("X-Goog-Api-Client") != "" {
				t.Fatalf("unexpected legacy X-Goog-Api-Client on loadCodeAssist: %v", h)
			}
			if !strings.Contains(string(req.Body), `"ideType":"ANTIGRAVITY"`) || !strings.Contains(string(req.Body), `"mode":"FULL_ELIGIBILITY_CHECK"`) {
				t.Fatalf("loadCodeAssist unexpected body: %s", req.Body)
			}
		}
	}
}

func TestParseAndVerifyCredentialImport(t *testing.T) {
	t.Parallel()

	const testClientID = "1234567890.apps.googleusercontent.com"
	now := time.Date(2026, 11, 29, 0, 0, 0, 0, time.UTC)
	payload, _ := json.Marshal(map[string]any{
		"type":          "antigravity",
		"access_token":  "ya29.import",
		"refresh_token": "1//import-refresh",
		"client_id":     testClientID,
		"client_secret": "GOCSPX-import",
		"project_id":    "project-xyz",
		"expired":       now.Add(time.Hour).Format(time.RFC3339),
	})
	imp, err := ParseCredentialImport(string(payload), testClientID, now)
	if err != nil {
		t.Fatalf("ParseCredentialImport error: %v", err)
	}

	var loadHeaders http.Header
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.Contains(r.URL.Path, "userinfo") {
			_, _ = w.Write([]byte(`{"sub":"google-sub-123"}`))
			return
		}
		loadHeaders = r.Header.Clone()
		_, _ = w.Write([]byte(`{"cloudaicompanionProject":"project-xyz"}`))
	}))
	defer srv.Close()

	client := srv.Client()
	client.Transport = hostRewriteTransport{base: client.Transport, target: srv.URL}
	refresh, err := imp.Verify(context.Background(), client)
	if err != nil {
		t.Fatalf("Verify error: %v", err)
	}
	if refresh.Facts["project_id"] != "project-xyz" || refresh.Facts["subject"] != "google-sub-123" {
		t.Fatalf("unexpected facts: %+v", refresh.Facts)
	}
	if loadHeaders.Get("User-Agent") != antigravityAuthUserAgent || loadHeaders.Get("X-Goog-Api-Client") != "" {
		t.Fatalf("import Verify unexpected headers: %v", loadHeaders)
	}
}

type hostRewriteTransport struct {
	base   http.RoundTripper
	target string
}

func (rt hostRewriteTransport) RoundTrip(req *http.Request) (*http.Response, error) {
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
		Profile:      ProfileID,
		Options:      map[string]string{"client_id": "1234567890.apps.googleusercontent.com"},
		RefreshToken: `{"client_id":"1234567890.apps.googleusercontent.com","client_secret":"secret","refresh_token":"refresh"}`,
		Facts:        map[string]string{"subject": "google-sub-123", "project_id": "project-xyz"},
	}
	for _, tc := range []struct{ body, want string }{
		{`{"error":"refresh_token_revoked"}`, abi.CodeInvalidGrant},
		{`{"error":"invalid_rapt"}`, abi.CodeInvalidGrant},
		{`{"error":"invalid_client"}`, abi.CodeInvalidGrant},
		{`{"error":"temporarily_unavailable"}`, abi.CodeHTTPFailed},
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
