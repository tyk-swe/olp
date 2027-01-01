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

func TestRefreshGrantClassifiesTransientAndPermanentTokenErrors(t *testing.T) {
	t.Parallel()

	refresh := abi.GrantRefresh{
		Profile:      ProfileID,
		Options:      map[string]string{"client_id": "1234567890.apps.googleusercontent.com"},
		RefreshToken: `{"client_id":"1234567890.apps.googleusercontent.com","client_secret":"secret","refresh_token":"refresh"}`,
		Facts:        map[string]string{"subject": "google-sub-123", "project_id": "project-xyz"},
	}

	cases := []struct {
		name    string
		status  int
		headers map[string][]string
		body    string
		want    string
	}{
		{name: "429 rate limited", status: http.StatusTooManyRequests, body: `{"error":"rate_limit_exceeded"}`, want: abi.CodeSlowDown},
		{name: "500 internal error", status: http.StatusInternalServerError, body: `internal error`, want: abi.CodeSlowDown},
		{name: "502 bad gateway", status: http.StatusBadGateway, body: `<html>502</html>`, want: abi.CodeSlowDown},
		{name: "503 service unavailable", status: http.StatusServiceUnavailable, body: `{"error":"temporarily_unavailable"}`, want: abi.CodeSlowDown},
		{name: "504 gateway timeout", status: http.StatusGatewayTimeout, body: ``, want: abi.CodeSlowDown},
		{name: "403 cloudflare header", status: http.StatusForbidden, headers: map[string][]string{"Cf-Mitigated": {"challenge"}}, body: `blocked`, want: abi.CodeSlowDown},
		{name: "403 cloudflare html", status: http.StatusForbidden, body: `<html>Just a moment... Cloudflare</html>`, want: abi.CodeSlowDown},
		{name: "401 unauthorized", status: http.StatusUnauthorized, body: `{"error":"unauthorized"}`, want: abi.CodeInvalidGrant},
		{name: "400 invalid_grant", status: http.StatusBadRequest, body: `{"error":"invalid_grant"}`, want: abi.CodeInvalidGrant},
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

func TestRefreshGrantPreservesRotatedTokensOnTransientIdentityFailure(t *testing.T) {
	t.Parallel()

	const testClientID = "1234567890.apps.googleusercontent.com"
	existingFacts := map[string]string{"subject": "google-sub-123", "project_id": "project-xyz"}
	refresh := abi.GrantRefresh{
		Profile:      ProfileID,
		Options:      map[string]string{"client_id": testClientID},
		RefreshToken: `{"client_id":"` + testClientID + `","client_secret":"secret","refresh_token":"old-refresh"}`,
		Facts:        existingFacts,
	}

	cases := []struct {
		name            string
		failURL         string
		failResponse    abi.HTTPResponse
		failErr         error
		wantAccessToken string
	}{
		{
			name:            "userinfo 429",
			failURL:         UserInfoEndpoint,
			failResponse:    abi.HTTPResponse{Status: http.StatusTooManyRequests, Body: []byte(`rate limited`)},
			wantAccessToken: "ya29.rotated-1",
		},
		{
			name:            "userinfo 503",
			failURL:         UserInfoEndpoint,
			failResponse:    abi.HTTPResponse{Status: http.StatusServiceUnavailable, Body: []byte(`unavailable`)},
			wantAccessToken: "ya29.rotated-2",
		},
		{
			name:            "project 502",
			failURL:         ProjectEndpoint,
			failResponse:    abi.HTTPResponse{Status: http.StatusBadGateway, Body: []byte(`bad gateway`)},
			wantAccessToken: "ya29.rotated-3",
		},
		{
			name:            "project transport error",
			failURL:         ProjectEndpoint,
			failErr:         errors.New("EOF"),
			wantAccessToken: "ya29.rotated-4",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			adapter := Adapter{
				Fetch: func(_ context.Context, req abi.HTTPRequest) (abi.HTTPResponse, error) {
					switch req.URL {
					case TokenEndpoint:
						return abi.HTTPResponse{
							Status: http.StatusOK,
							Body:   []byte(`{"access_token":"` + tc.wantAccessToken + `","refresh_token":"rotated-refresh","token_type":"Bearer","expires_in":3600}`),
						}, nil
					case tc.failURL:
						return tc.failResponse, tc.failErr
					case UserInfoEndpoint:
						return abi.HTTPResponse{Status: http.StatusOK, Body: []byte(`{"sub":"google-sub-123"}`)}, nil
					case ProjectEndpoint:
						return abi.HTTPResponse{Status: http.StatusOK, Body: []byte(`{"cloudaicompanionProject":"project-xyz"}`)}, nil
					default:
						t.Fatalf("unexpected URL: %s", req.URL)
						return abi.HTTPResponse{}, nil
					}
				},
			}
			got, err := adapter.RefreshGrant(t.Context(), refresh)
			if err != nil {
				t.Fatalf("RefreshGrant failed on transient identity error: %v", err)
			}
			if got.AccessToken != tc.wantAccessToken {
				t.Fatalf("AccessToken = %q, want %q", got.AccessToken, tc.wantAccessToken)
			}
			var stored refreshAuthorization
			if err := json.Unmarshal([]byte(got.RefreshToken), &stored); err != nil {
				t.Fatalf("unmarshal stored refresh token: %v", err)
			}
			if stored.Token != "rotated-refresh" {
				t.Fatalf("stored refresh token = %q, want rotated-refresh", stored.Token)
			}
			if got.Principal != Principal("google-sub-123", "project-xyz") || got.Facts["subject"] != "google-sub-123" || got.Facts["project_id"] != "project-xyz" {
				t.Fatalf("existing verified facts not preserved: %+v", got)
			}
		})
	}
}

func TestRefreshGrantStillRejectsIdentityMismatchAndUnauthorized(t *testing.T) {
	t.Parallel()

	const testClientID = "1234567890.apps.googleusercontent.com"
	refresh := abi.GrantRefresh{
		Profile:      ProfileID,
		Options:      map[string]string{"client_id": testClientID},
		RefreshToken: `{"client_id":"` + testClientID + `","client_secret":"secret","refresh_token":"old-refresh"}`,
		Facts:        map[string]string{"subject": "google-sub-123", "project_id": "project-xyz"},
	}

	t.Run("subject mismatch cannot fall back during project outage", func(t *testing.T) {
		t.Parallel()
		adapter := Adapter{Fetch: func(_ context.Context, req abi.HTTPRequest) (abi.HTTPResponse, error) {
			switch req.URL {
			case TokenEndpoint:
				return abi.HTTPResponse{Status: http.StatusOK, Body: []byte(`{"access_token":"ya29.new","token_type":"Bearer","expires_in":3600}`)}, nil
			case UserInfoEndpoint:
				return abi.HTTPResponse{Status: http.StatusOK, Body: []byte(`{"sub":"different-subject"}`)}, nil
			default:
				t.Errorf("unexpected request after subject mismatch: %s", req.URL)
				return abi.HTTPResponse{Status: http.StatusServiceUnavailable}, nil
			}
		}}
		_, err := adapter.RefreshGrant(t.Context(), refresh)
		if reported, ok := errors.AsType[*abi.Error](err); !ok || reported.Code != abi.CodeInvalidGrant {
			t.Fatalf("expected invalid_grant on subject mismatch, got %v", err)
		}
	})

	t.Run("project mismatch returns invalid_grant", func(t *testing.T) {
		t.Parallel()
		adapter := Adapter{
			Fetch: func(_ context.Context, req abi.HTTPRequest) (abi.HTTPResponse, error) {
				switch req.URL {
				case TokenEndpoint:
					return abi.HTTPResponse{
						Status: http.StatusOK,
						Body:   []byte(`{"access_token":"ya29.new","refresh_token":"rotated-refresh","token_type":"Bearer","expires_in":3600}`),
					}, nil
				case UserInfoEndpoint:
					return abi.HTTPResponse{Status: http.StatusOK, Body: []byte(`{"sub":"google-sub-123"}`)}, nil
				case ProjectEndpoint:
					return abi.HTTPResponse{Status: http.StatusOK, Body: []byte(`{"cloudaicompanionProject":"different-project"}`)}, nil
				default:
					t.Fatalf("unexpected URL: %s", req.URL)
					return abi.HTTPResponse{}, nil
				}
			},
		}
		_, err := adapter.RefreshGrant(t.Context(), refresh)
		if reported, ok := errors.AsType[*abi.Error](err); !ok || reported.Code != abi.CodeInvalidGrant {
			t.Fatalf("expected invalid_grant on project mismatch, got %v", err)
		}
	})

	t.Run("userinfo 401 returns invalid_grant", func(t *testing.T) {
		t.Parallel()
		adapter := Adapter{
			Fetch: func(_ context.Context, req abi.HTTPRequest) (abi.HTTPResponse, error) {
				if req.URL == TokenEndpoint {
					return abi.HTTPResponse{
						Status: http.StatusOK,
						Body:   []byte(`{"access_token":"ya29.new","refresh_token":"rotated-refresh","token_type":"Bearer","expires_in":3600}`),
					}, nil
				}
				return abi.HTTPResponse{Status: http.StatusUnauthorized, Body: []byte(`unauthorized`)}, nil
			},
		}
		_, err := adapter.RefreshGrant(t.Context(), refresh)
		if reported, ok := errors.AsType[*abi.Error](err); !ok || reported.Code != abi.CodeInvalidGrant {
			t.Fatalf("expected invalid_grant on 401 userinfo, got %v", err)
		}
	})
}

func TestExchangeGrantRequiresIdentityVerification(t *testing.T) {
	t.Parallel()

	const testClientID = "1234567890.apps.googleusercontent.com"
	adapter := Adapter{
		Fetch: func(_ context.Context, req abi.HTTPRequest) (abi.HTTPResponse, error) {
			switch req.URL {
			case TokenEndpoint:
				return abi.HTTPResponse{
					Status: http.StatusOK,
					Body:   []byte(`{"access_token":"ya29.new","refresh_token":"1//new-refresh","token_type":"Bearer","expires_in":3600}`),
				}, nil
			case UserInfoEndpoint:
				return abi.HTTPResponse{Status: http.StatusOK, Body: []byte(`{"sub":"google-sub-123"}`)}, nil
			case ProjectEndpoint:
				return abi.HTTPResponse{Status: http.StatusServiceUnavailable, Body: []byte(`unavailable`)}, nil
			default:
				t.Fatalf("unexpected URL: %s", req.URL)
				return abi.HTTPResponse{}, nil
			}
		},
	}

	start, err := adapter.StartGrant(t.Context(), abi.GrantStart{
		Profile: ProfileID,
		Options: map[string]string{"client_id": testClientID},
	})
	if err != nil {
		t.Fatalf("StartGrant error: %v", err)
	}
	parsedURL, err := url.Parse(start.URL)
	if err != nil {
		t.Fatalf("parse start URL: %v", err)
	}
	input, _ := json.Marshal(map[string]string{
		"callback_url":  RedirectURI + "?code=auth-code-123&state=" + parsedURL.Query().Get("state"),
		"client_secret": "GOCSPX-secret",
	})
	_, err = adapter.ExchangeGrant(t.Context(), abi.GrantExchange{
		Profile: ProfileID,
		Options: map[string]string{"client_id": testClientID},
		Session: start.Session,
		Input:   string(input),
	})
	if reported, ok := errors.AsType[*abi.Error](err); !ok || reported.Code != abi.CodeSlowDown {
		t.Fatalf("ExchangeGrant on 503 project endpoint returned %v, want %s", err, abi.CodeSlowDown)
	}
}
