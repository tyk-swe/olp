package research

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/tyk-swe/olp/internal/code"
	"github.com/tyk-swe/olp/internal/gateway/code/internal/requestpolicy"
	"github.com/tyk-swe/olp/internal/gateway/ingress"
	"github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/platform/secrets"
)

func TestResearchRPCFiltering(t *testing.T) {
	t.Parallel()
	raw := []byte(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"capabilities":{"roots":{},"sampling":{}},"clientInfo":{"name":"client"}}}`)
	cleaned, method, err := filterRequest(raw, "search")
	if err != nil ||
		method != "initialize" ||
		!strings.Contains(string(cleaned), `"capabilities":{}`) ||
		!strings.Contains(string(cleaned), `"clientInfo":{"name":"client"}`) {
		t.Fatal(string(cleaned), method, err)
	}
	for _, invalid := range []string{
		`[]`,
		`{"jsonrpc":"2.0","method":"tools/list"}`,
		`{"jsonrpc":"2.0","method":"notifications/progress","id":2}`,
		`{"jsonrpc":"2.0","method":"ping","id":true}`,
		`{"jsonrpc":"2.0","id":1,"method":"ping","result":{}}`,
	} {
		if _, _, err := filterRequest([]byte(invalid), "search"); !errors.Is(err, errProtocol) {
			t.Fatal(invalid, err)
		}
	}
	call := `{"jsonrpc":"2.0","id":"q","method":"tools/call","params":{"name":"webReader","arguments":{"native":1.00}}}`
	if got, _, err := filterRequest([]byte(call), "reader"); err != nil || string(got) != call {
		t.Fatal(string(got), err)
	}
	if _, _, err := filterRequest([]byte(call), "search"); err == nil {
		t.Fatal("accepted a tool from another service")
	}
	discovery := `{"jsonrpc":"2.0","id":1,"result":{"tools":[{"name":"webReader","inputSchema":{"custom":true}},{"name":"other"}],"nextCursor":"next"}}`
	for _, method := range []string{"tools/list", ""} {
		result, err := filterResponse([]byte(discovery), method, "reader")
		if err != nil ||
			strings.Contains(string(result), "other") ||
			!strings.Contains(string(result), `"inputSchema":{"custom":true}`) ||
			!strings.Contains(string(result), `"nextCursor":"next"`) {
			t.Fatal(string(result), err)
		}
	}
}

type sessionLedger struct {
	Ledger
	upstream string
	binding  code.ResearchSessionBinding
	deleted  bool
}

func (l *sessionLedger) CreateResearchSession(_ context.Context, b code.ResearchSessionBinding, upstream string) (string, error) {
	l.binding, l.upstream = b, upstream
	return "local", nil
}

func (l *sessionLedger) ResearchSession(_ context.Context, id string, b code.ResearchSessionBinding) (string, error) {
	if id != "local" || b != l.binding || l.deleted {
		return "", errors.New("unknown session")
	}
	return l.upstream, nil
}

func (l *sessionLedger) DeleteResearchSession(_ context.Context, id, key string) error {
	if id != "local" || key != l.binding.APIKeyID {
		return errors.New("wrong owner")
	}
	l.deleted = true
	return nil
}

func TestSessionAdmissionAndRetirement(t *testing.T) {
	t.Parallel()
	ledger := new(sessionLedger)
	h := New(Dependencies{Ledger: ledger})
	attempt := &researchAttempt{
		binding: code.ResearchSessionBinding{APIKeyID: "caller", AccountID: "account"},
		auth:    code.Authorization{Headers: http.Header{"Authorization": {"key"}}},
	}
	w := httptest.NewRecorder()
	post := httptest.NewRequest("POST", "/", nil)
	if _, _, _, err := h.resolveResearchSession(t.Context(), w, post, researchIngress{method: "tools/list"}, attempt); err == nil {
		t.Fatal("sessionless discovery")
	}
	id, err := h.applyResearchSessionResponse(t.Context(), w, post, researchIngress{method: "initialize"}, attempt, &http.Response{StatusCode: 200}, "")
	if err != nil || id != "local" || w.Header().Get("Mcp-Session-Id") != id || ledger.binding != attempt.binding {
		t.Fatal(id, err)
	}
	in := researchIngress{session: id}
	token, err := sealEventID(id, "cursor", "key")
	if err != nil {
		t.Fatal(err)
	}
	get := httptest.NewRequest("GET", "/", nil)
	get.Header.Set("Last-Event-Id", token)
	cursor, upstream, done, err := h.resolveResearchSession(t.Context(), w, get, in, attempt)
	if err != nil || cursor != "cursor" || upstream != "" || done {
		t.Fatal(cursor, upstream, done, err)
	}
	get.Header.Add("Last-Event-Id", token)
	if _, _, _, err := h.resolveResearchSession(t.Context(), w, get, in, attempt); err == nil {
		t.Fatal("ambiguous resume")
	}
	if _, err := h.applyResearchSessionResponse(t.Context(), w, get, in, attempt, &http.Response{StatusCode: 200, Header: http.Header{"Mcp-Session-Id": {"other"}}}, ""); err == nil {
		t.Fatal("upstream session changed")
	}
	_, _, done, err = h.resolveResearchSession(t.Context(), w, httptest.NewRequest("DELETE", "/", nil), in, attempt)
	if err != nil || !done || w.Code != 204 || !ledger.deleted {
		t.Fatal(done, w.Code, err)
	}
}

func TestResearchAdmissionBeforeDispatch(t *testing.T) {
	t.Parallel()
	h := New(Dependencies{MaxBodyBytes: 1024})
	const initialize = `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}`
	for _, tc := range []struct {
		session, media, body string
		status               int
	}{
		{"local", "application/json", initialize, 400},
		{"", "text/plain", initialize, 415},
		{"", "application/json", strings.Repeat("x", 1025), 413},
		{"", "application/json", `{"jsonrpc":"2.0","id":1,"method":"resources/list"}`, 403},
		{"", "application/json", `{"jsonrpc":"2.0","method":"initialize"}`, 400},
	} {
		r := httptest.NewRequest("POST", "/", strings.NewReader(tc.body))
		r.Header.Set("Content-Type", tc.media)
		body, _, err := h.readResearchBody(httptest.NewRecorder(), r, code.Route{}, "reader", tc.session)
		if err == nil || requestpolicy.Refusal(err).Status != tc.status || len(body) != 0 {
			t.Fatal(tc.status, string(body), err)
		}
	}
	r := httptest.NewRequest("GET", "https://gateway.invalid/", nil)
	r.Header.Add("Origin", "https://gateway.invalid")
	r.Header.Add("Origin", "https://other.invalid")
	if _, err := h.admitResearchRequest(httptest.NewRecorder(), r); requestpolicy.Refusal(err).Code != "code_research_origin_denied" {
		t.Fatal(err)
	}
}

type researchAuthFixture struct {
	auth authority.Authority
	key  *secrets.AuthKey
}

func (f researchAuthFixture) Authenticate(string) (*authority.Authority, error) {
	return &f.auth, nil
}

func (f researchAuthFixture) EndUserDigest(projectID *string, identifier string) string {
	return secrets.DigestEndUser(f.key, projectID, identifier)
}

type researchAuthorityLedger struct {
	Ledger
	digests []string
	fn      func(digest string) (authority.Authority, code.Account, error)
}

func (l *researchAuthorityLedger) AuthorizeResearch(_ context.Context, _ code.Route, _, _, endUserDigest string) (authority.Authority, code.Account, error) {
	l.digests = append(l.digests, endUserDigest)
	return l.fn(endUserDigest)
}

func TestResearchAuthorityEndUserEnforcement(t *testing.T) {
	t.Parallel()

	authKey := secrets.NewAuthKey([]byte("0123456789abcdef0123456789abcdef"), "inst-1")
	projectID := "11111111-2222-3333-4444-555555555555"
	headerSource := "header"
	aliceDigest := secrets.DigestEndUser(authKey, &projectID, "alice")
	blockedDigest := secrets.DigestEndUser(authKey, &projectID, "mallory")

	route := code.Route{
		ID:        "route-1",
		ProjectID: projectID,
		Tools:     &code.ResearchTools{AccountID: "acct-1", Services: []string{"search"}},
	}
	account := code.Account{ID: "acct-1", ProjectID: projectID}

	templates := authority.LimitTemplates{
		"pro": {RequestsPerMinute: new(int64(90))},
	}
	proTier := "pro"
	aliceEntry, err := authority.CompileProjectEndUserEntry(templates, &proTier, authority.AdmissionLimits{}, false)
	if err != nil {
		t.Fatal(err)
	}
	blockedEntry, err := authority.CompileProjectEndUserEntry(templates, &proTier, authority.AdmissionLimits{}, true)
	if err != nil {
		t.Fatal(err)
	}

	gate := ingress.NewGate(researchAuthFixture{key: authKey}, nil, nil, 0, time.Now)

	t.Run("passes EndUserDigest and preserves scoped limits", func(t *testing.T) {
		ledger := &researchAuthorityLedger{
			fn: func(digest string) (authority.Authority, code.Account, error) {
				return authority.Authority{
					ID:              "key-1",
					ProjectID:       &projectID,
					Policy:          authority.KeyPolicy{EndUserSource: &headerSource},
					ProjectEndUsers: authority.NewScopedProjectEndUsers(true, digest, &aliceEntry),
				}, account, nil
			},
		}
		h := New(Dependencies{Ledger: ledger, Gate: gate})
		req := httptest.NewRequest(http.MethodPost, "/", nil)
		req.Header.Set("X-OLP-End-User", "alice")
		verified := authority.Authority{
			ID:        "key-1",
			ProjectID: &projectID,
			Policy:    authority.KeyPolicy{EndUserSource: &headerSource},
		}.WithRequestContext(nil, aliceDigest)

		got, _, err := h.researchAuthority(req, route, "search", verified)
		if err != nil {
			t.Fatalf("researchAuthority failed: %v", err)
		}
		if len(ledger.digests) != 1 || ledger.digests[0] != aliceDigest {
			t.Fatalf("AuthorizeResearch digests = %v, want [%s]", ledger.digests, aliceDigest)
		}
		gotLimits := got.LimitsFor("code")
		if rpm := gotLimits.Policy(authority.ProjectUser).RequestsPerMinute; rpm == nil || *rpm != 90 {
			t.Fatalf("ProjectUser rpm = %v, want 90", rpm)
		}
	})

	t.Run("rejects blocked end user", func(t *testing.T) {
		ledger := &researchAuthorityLedger{
			fn: func(digest string) (authority.Authority, code.Account, error) {
				return authority.Authority{
					ID:              "key-1",
					ProjectID:       &projectID,
					Policy:          authority.KeyPolicy{EndUserSource: &headerSource},
					ProjectEndUsers: authority.NewScopedProjectEndUsers(true, digest, &blockedEntry),
				}, account, nil
			},
		}
		h := New(Dependencies{Ledger: ledger, Gate: gate})
		req := httptest.NewRequest(http.MethodPost, "/", nil)
		req.Header.Set("X-OLP-End-User", "mallory")
		verified := authority.Authority{
			ID:        "key-1",
			ProjectID: &projectID,
			Policy:    authority.KeyPolicy{EndUserSource: &headerSource},
		}.WithRequestContext(nil, blockedDigest)

		_, _, err := h.researchAuthority(req, route, "search", verified)
		refusal := requestpolicy.Refusal(err)
		if refusal == nil || refusal.Status != 403 || refusal.Code != "code_permission_denied" {
			t.Fatalf("blocked research user: got %v, want 403 code_permission_denied", err)
		}
	})

	t.Run("rejects EndUserSource==nil when scoped registry is active", func(t *testing.T) {
		ledger := &researchAuthorityLedger{
			fn: func(string) (authority.Authority, code.Account, error) {
				return authority.Authority{
					ID:              "key-1",
					ProjectID:       &projectID,
					ProjectEndUsers: authority.NewScopedProjectEndUsers(true, "", nil),
				}, account, nil
			},
		}
		h := New(Dependencies{Ledger: ledger, Gate: gate})
		req := httptest.NewRequest(http.MethodPost, "/", nil)
		verified := authority.Authority{ID: "key-1", ProjectID: &projectID}

		_, _, err := h.researchAuthority(req, route, "search", verified)
		refusal := requestpolicy.Refusal(err)
		if refusal == nil || refusal.Status != 400 || refusal.Code != "code_permission_denied" {
			t.Fatalf("EndUserSource==nil with active registry: got %v, want 400 code_permission_denied", err)
		}
	})

	t.Run("re-fetches scoped entry when IdentifyEndUser resolves new digest", func(t *testing.T) {
		ledger := &researchAuthorityLedger{
			fn: func(digest string) (authority.Authority, code.Account, error) {
				var entry *authority.ProjectEndUserEntry
				if digest == blockedDigest {
					entry = &blockedEntry
				}
				return authority.Authority{
					ID:              "key-1",
					ProjectID:       &projectID,
					Policy:          authority.KeyPolicy{EndUserSource: &headerSource},
					ProjectEndUsers: authority.NewScopedProjectEndUsers(true, digest, entry),
				}, account, nil
			},
		}
		h := New(Dependencies{Ledger: ledger, Gate: gate})
		req := httptest.NewRequest(http.MethodPost, "/", nil)
		req.Header.Set("X-OLP-End-User", "mallory")
		// Cached authority had empty digest (e.g. EndUserSource was newly configured).
		verified := authority.Authority{ID: "key-1", ProjectID: &projectID}

		_, _, err := h.researchAuthority(req, route, "search", verified)
		refusal := requestpolicy.Refusal(err)
		if refusal == nil || refusal.Status != 403 || refusal.Code != "code_permission_denied" {
			t.Fatalf("newly resolved blocked digest: got %v, want 403 code_permission_denied", err)
		}
		if len(ledger.digests) != 2 || ledger.digests[0] != "" || ledger.digests[1] != blockedDigest {
			t.Fatalf("AuthorizeResearch digests = %v, want [\"\" %s]", ledger.digests, blockedDigest)
		}
	})
}

func TestResearchUserAgentHeaders(t *testing.T) {
	t.Parallel()

	t.Run("researchUserAgent handles nil request and nil headers", func(t *testing.T) {
		if got := researchUserAgent(nil); got != code.OpenCodeUserAgent {
			t.Fatalf("researchUserAgent(nil) = %q, want %q", got, code.OpenCodeUserAgent)
		}
		if got := researchUserAgent(&http.Request{}); got != code.OpenCodeUserAgent {
			t.Fatalf("researchUserAgent(&http.Request{}) = %q, want %q", got, code.OpenCodeUserAgent)
		}
	})

	cases := []struct {
		name        string
		inboundUA   string
		authHeaders http.Header
		wantUA      string
	}{
		{
			name:      "empty User-Agent falls back to OpenCodeUserAgent",
			inboundUA: "",
			wantUA:    code.OpenCodeUserAgent,
		},
		{
			name:      "whitespace-only User-Agent falls back to OpenCodeUserAgent",
			inboundUA: "   \t  ",
			wantUA:    code.OpenCodeUserAgent,
		},
		{
			name:      "Go-http-client/1.1 is scrubbed",
			inboundUA: "Go-http-client/1.1",
			wantUA:    code.OpenCodeUserAgent,
		},
		{
			name:      "mixed-case go-http-client with whitespace is scrubbed",
			inboundUA: "  gO-hTtP-cLiEnT/2.0 ",
			wantUA:    code.OpenCodeUserAgent,
		},
		{
			name:      "custom caller User-Agent is preserved and trimmed",
			inboundUA: "  custom-mcp-client/1.2.3  ",
			wantUA:    "custom-mcp-client/1.2.3",
		},
		{
			name:        "auth headers User-Agent overrides inbound User-Agent",
			inboundUA:   "custom-mcp-client/1.2.3",
			authHeaders: http.Header{"User-Agent": {"provider-override/9.9"}, "Authorization": {"Bearer tok"}},
			wantUA:      "provider-override/9.9",
		},
		{
			name:        "auth headers User-Agent overrides scrubbed default",
			inboundUA:   "Go-http-client/1.1",
			authHeaders: http.Header{"User-Agent": {"provider-override/9.9"}},
			wantUA:      "provider-override/9.9",
		},
	}

	const target = "https://research.example.invalid/mcp"
	body := []byte(`{"jsonrpc":"2.0","id":1,"result":{}}`)

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			inbound := httptest.NewRequest(http.MethodPost, "/", nil)
			if tc.inboundUA != "" {
				inbound.Header.Set("User-Agent", tc.inboundUA)
			}
			inbound.Header.Set("Mcp-Protocol-Version", "2025-03-26")

			upstreamReq, err := buildResearchUpstreamRequest(t.Context(), inbound, target, body, tc.authHeaders, "", "upstream-sess")
			if err != nil {
				t.Fatalf("buildResearchUpstreamRequest failed: %v", err)
			}
			if got := upstreamReq.Header.Get("User-Agent"); got != tc.wantUA {
				t.Fatalf("upstream User-Agent = %q, want %q", got, tc.wantUA)
			}

			pingReq, err := buildResearchPingRequest(t.Context(), inbound, target, body, tc.authHeaders, "upstream-sess")
			if err != nil {
				t.Fatalf("buildResearchPingRequest failed: %v", err)
			}
			if got := pingReq.Header.Get("User-Agent"); got != tc.wantUA {
				t.Fatalf("ping User-Agent = %q, want %q", got, tc.wantUA)
			}
			if got := pingReq.Header.Get("Content-Type"); got != "application/json" {
				t.Fatalf("ping Content-Type = %q, want application/json", got)
			}
			if got := pingReq.Header.Get("Accept"); got != "application/json, text/event-stream" {
				t.Fatalf("ping Accept = %q, want application/json, text/event-stream", got)
			}
			if got := pingReq.Header.Get("Accept-Encoding"); got != "identity" {
				t.Fatalf("ping Accept-Encoding = %q, want identity", got)
			}
			if got := pingReq.Header.Get("Mcp-Session-Id"); got != "upstream-sess" {
				t.Fatalf("ping Mcp-Session-Id = %q, want upstream-sess", got)
			}
			if got := pingReq.Header.Get("Mcp-Protocol-Version"); got != "2025-03-26" {
				t.Fatalf("ping Mcp-Protocol-Version = %q, want 2025-03-26", got)
			}
		})
	}
}
