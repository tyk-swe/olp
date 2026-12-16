package access

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/access/httpkit"
	"github.com/tyk-swe/olp/internal/platform/httpwire"
	"github.com/tyk-swe/olp/internal/platform/secrets"
)

type managementRecorder struct {
	*httptest.ResponseRecorder
}

func (managementRecorder) SetReadDeadline(time.Time) error { return nil }

func TestManagementNativeJSONFitsPlaygroundEnvelope(t *testing.T) {
	t.Parallel()
	native := `{"text":"` + strings.Repeat("&", 3<<20) + `"}`
	s := &Server{}
	handler := s.serve(routeOptions{maxBody: 65536, timeout: time.Second}, func(*http.Request) (httpkit.Reply, error) {
		return httpkit.Reply{
			Status:              http.StatusOK,
			Body:                map[string]any{"response": json.RawMessage(native), "response_raw": native},
			DisableHTMLEscaping: true,
		}, nil
	})
	res := managementRecorder{httptest.NewRecorder()}
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/v1/playground", nil)
	handler.ServeHTTP(res, req)
	if res.Code != http.StatusOK || res.Header().Get("Content-Type") != "application/json" {
		t.Fatalf("unexpected response: %d %s", res.Code, res.Header().Get("Content-Type"))
	}
	if size := res.Body.Len(); size > 32<<20 {
		t.Fatalf("management response exceeds the Playground envelope limit: %d bytes", size)
	}
	var response struct {
		Parsed json.RawMessage `json:"response"`
		Raw    string          `json:"response_raw"`
	}
	if err := json.Unmarshal(res.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if string(response.Parsed) != native || response.Raw != native {
		t.Fatal("management response changed native JSON")
	}
}

func TestConsumeRecentForwardsDigestAndRequiresConsumer(t *testing.T) {
	t.Parallel()
	auth := secrets.NewAuthKey(make([]byte, 32), "installation")
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/v1/test", nil)
	req.AddCookie(&http.Cookie{Name: RecentCookie, Value: "recent-token"})
	principal := authz.Principal{SessionID: "session-1"}

	unconfigured := New(Config{Auth: auth})
	if err := unconfigured.ConsumeRecent(req, nil, principal, "mfa_manage", "res-1"); err == nil {
		t.Fatal("unconfigured ConsumeRecent succeeded, want error")
	}

	var gotDigest []byte
	var gotSession, gotPurpose, gotResource string
	sentinel := errors.New("refused")
	configured := New(Config{
		Auth: auth,
		ConsumeRecent: func(_ context.Context, _ pgx.Tx, digest []byte, sessionID, purpose, resource string) error {
			gotDigest, gotSession, gotPurpose, gotResource = digest, sessionID, purpose, resource
			return sentinel
		},
	})
	if err := configured.ConsumeRecent(req, nil, principal, "mfa_manage", "res-1"); !errors.Is(err, sentinel) {
		t.Fatalf("ConsumeRecent err = %v, want %v", err, sentinel)
	}
	wantDigest := auth.Digest(secrets.RecentAuthDigest, "recent-token")
	if !bytes.Equal(gotDigest, wantDigest) || gotSession != "session-1" || gotPurpose != "mfa_manage" || gotResource != "res-1" {
		t.Fatalf("forwarded (%x, %q, %q, %q), want (%x, %q, %q, %q)", gotDigest, gotSession, gotPurpose, gotResource, wantDigest, "session-1", "mfa_manage", "res-1")
	}
}

func TestManagementWriteOrigin(t *testing.T) {
	t.Parallel()
	const origin = "https://console.test"
	s := &Server{Origin: origin}
	for _, tc := range []struct {
		session bool
		origin  string
		allowed bool
	}{
		{false, "", true},
		{true, "", false},
		{true, origin, true},
		{false, "https://other.test", false},
		{true, "https://other.test", false},
	} {
		r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/", nil)
		if tc.session {
			r.AddCookie(&http.Cookie{Name: SessionCookie, Value: "session"})
		}
		if tc.origin != "" {
			r.Header.Set("Origin", tc.origin)
		}
		err := s.checkBrowser(r, sameOrigin)
		if tc.allowed && err == nil {
			continue
		}
		if p, ok := httpkit.ProblemFor(err); tc.allowed || !ok || p.Status != 403 || p.Code != "origin_denied" {
			t.Fatalf("session %t, origin %q returned %v", tc.session, tc.origin, err)
		}
	}
}

func TestOptionalWritePrecondition(t *testing.T) {
	t.Parallel()
	for _, value := range []string{"", "*", "current", `"current"`, ` W/"current" `} {
		r := httptest.NewRequestWithContext(t.Context(), http.MethodPatch, "/", nil)
		r.Header.Set("If-Match", value)
		if err := httpkit.Match(r, "current"); err != nil {
			t.Errorf("If-Match %q returned %v", value, err)
		}
	}
	r := httptest.NewRequestWithContext(t.Context(), http.MethodPatch, "/", nil)
	r.Header.Set("If-Match", `W/"stale"`)
	if p, ok := httpkit.ProblemFor(httpkit.Match(r, "current")); !ok || p.Status != 412 || p.Code != "etag_mismatch" {
		t.Fatalf("stale If-Match returned %+v", p)
	}
}

func TestOptionalReplayKey(t *testing.T) {
	t.Parallel()
	s := &Server{}
	r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/", nil)
	claim, stored, err := s.replay(r, nil, authz.Principal{User: authz.User{ID: "actor"}}, nil)
	if err != nil || stored != nil {
		t.Fatalf("unkeyed request returned %+v, %v", stored, err)
	}
	if err := s.completeReplay(r, nil, claim, httpkit.OK("created")); err != nil {
		t.Fatal(err)
	}
	r.Header.Set("Idempotency-Key", strings.Repeat("x", 201))
	_, _, invalid := s.replay(r, nil, authz.Principal{}, nil)
	if p, ok := httpkit.ProblemFor(invalid); !ok || p.Status != 400 || p.Code != "idempotency_key_invalid" {
		t.Fatalf("oversized key returned %+v", p)
	}
}

func TestManagementJSONDelivery(t *testing.T) {
	t.Parallel()
	value := strings.Repeat("<&>", 600)
	mux := http.NewServeMux()
	s := &Server{}
	s.Public(mux, "GET /api/v1/branding", func(*http.Request) (httpkit.Reply, error) {
		return httpkit.Reply{Body: value, ETag: "version", DisableHTMLEscaping: true}, nil
	}, CachePublicRevalidate())
	request := func(method, match string) managementRecorder {
		req := httptest.NewRequestWithContext(t.Context(), method, "/api/v1/branding", nil)
		req.Header.Set("Accept-Encoding", "gzip, br")
		req.Header.Set("If-None-Match", match)
		res := managementRecorder{httptest.NewRecorder()}
		mux.ServeHTTP(res, req)
		if res.Header().Get("Cache-Control") != "public, no-cache" || res.Header().Get("ETag") != `"version"` || res.Header().Get("Vary") != "Accept-Encoding" {
			t.Fatalf("unexpected cache headers %v", res.Header())
		}
		return res
	}
	get := request("GET", `"old"`)
	size := strconv.Itoa(get.Body.Len())
	decoded, err := httpwire.Decode(get.Body, "br", 8192)
	if get.Code != 200 || get.Header().Get("Content-Length") != size || get.Header().Get("Content-Encoding") != "br" || err != nil || string(decoded) != strconv.Quote(value)+"\n" {
		t.Fatalf("unexpected GET response %d %v, decode error %v", get.Code, get.Header(), err)
	}
	head := request("HEAD", "")
	if head.Code != 200 || head.Body.Len() != 0 || head.Header().Get("Content-Encoding") != "br" || head.Header().Get("Content-Length") != size {
		t.Fatalf("unexpected HEAD response %d %v", head.Code, head.Header())
	}
	for _, method := range []string{"GET", "HEAD"} {
		res := request(method, `"old", W/"version"`)
		if res.Code != 304 || res.Body.Len() != 0 {
			t.Errorf("%s got %d with %d bytes", method, res.Code, res.Body.Len())
		}
	}
	private := s.serve(options(nil), func(*http.Request) (httpkit.Reply, error) {
		return httpkit.Detail("live-usage", "config-etag"), nil
	})
	req := httptest.NewRequestWithContext(t.Context(), "GET", "/api/v1/providers/p/credential-slots", nil)
	req.Header.Set("If-None-Match", `"config-etag"`)
	res := managementRecorder{httptest.NewRecorder()}
	private.ServeHTTP(res, req)
	if res.Code != 200 || res.Header().Get("Cache-Control") != "no-store" || res.Body.String() != "\"live-usage\"\n" {
		t.Fatalf("authenticated ETag GET must not return 304: got %d %v %q", res.Code, res.Header(), res.Body.String())
	}
}

func TestManagementCompressionExclusions(t *testing.T) {
	t.Parallel()
	s := &Server{}
	value := strings.Repeat("secret", 256)
	for _, tc := range []struct {
		method string
		reply  httpkit.Reply
		opts   []RouteOption
	}{
		{"GET", httpkit.Reply{Body: value, CSRF: "token"}, nil},
		{"GET", httpkit.Reply{Body: value, Cookies: []*http.Cookie{{Name: "session", Value: "token"}}}, nil},
		{"GET", httpkit.OK(value), []RouteOption{NoCompress()}},
		{"POST", httpkit.Detail(value, "version"), nil},
	} {
		handler := s.serve(options(tc.opts), func(*http.Request) (httpkit.Reply, error) { return tc.reply, nil })
		req := httptest.NewRequestWithContext(t.Context(), tc.method, "/", nil)
		req.Header.Set("Accept-Encoding", "br, gzip")
		req.Header.Set("If-None-Match", "*")
		res := managementRecorder{httptest.NewRecorder()}
		handler.ServeHTTP(res, req)
		if res.Code != 200 || res.Header().Get("Cache-Control") != "no-store" || res.Header().Get("Content-Encoding") != "" || res.Body.String() != strconv.Quote(value)+"\n" {
			t.Errorf("unexpected %s response %d %v", tc.method, res.Code, res.Header())
		}
	}
}
