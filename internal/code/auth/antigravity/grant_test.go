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

	"github.com/tyk-swe/olp/internal/code/identity"
	"github.com/tyk-swe/olp/plugin/abi"
)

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
	if loadHeaders.Get("User-Agent") != identity.AntigravityUserAgent || loadHeaders.Get("X-Goog-Api-Client") != "" {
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
