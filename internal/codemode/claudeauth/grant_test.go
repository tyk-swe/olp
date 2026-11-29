package claudeauth

import (
	"context"
	"encoding/json"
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
	for _, req := range captured {
		h := http.Header(req.Header)
		if ua := h.Get("User-Agent"); ua != claudeAuthUserAgent || strings.Contains(ua, "Go-http-client") {
			t.Fatalf("unexpected User-Agent on %s: %q", req.URL, ua)
		}
		if req.URL == ProfileURL {
			if h.Get("Anthropic-Version") != claudeAPIVersion || h.Get("Anthropic-Beta") != OAuthBeta {
				t.Fatalf("missing Anthropic headers on profile call: %v", h)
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
	if gotHeader.Get("User-Agent") != claudeAuthUserAgent || gotHeader.Get("Anthropic-Beta") != OAuthBeta {
		t.Fatalf("import Verify missing authentic headers: %v", gotHeader)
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
