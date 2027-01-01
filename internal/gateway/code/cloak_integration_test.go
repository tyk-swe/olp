package code

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha1"
	"encoding/hex"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/tyk-swe/olp/internal/code"
	"github.com/tyk-swe/olp/internal/code/adapter"
	"github.com/tyk-swe/olp/internal/code/auth/claude"
	"github.com/tyk-swe/olp/internal/code/cloak"
	"github.com/tyk-swe/olp/internal/code/sessions"
	providerconfig "github.com/tyk-swe/olp/internal/connectors/config"
	"github.com/tyk-swe/olp/internal/gateway/ingress"
	"github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/platform/concurrency"
	"github.com/tyk-swe/olp/internal/platform/egress"
	"github.com/tyk-swe/olp/internal/release"
	"github.com/tyk-swe/olp/internal/routing"
	"github.com/tyk-swe/olp/internal/usage/signals"
)

type fakeRuntime struct {
	rel          *release.Release
	refusedCreds []string
}

func (f *fakeRuntime) Release() *release.Release              { return f.rel }
func (f *fakeRuntime) RoutingInputs() *signals.Inputs         { return nil }
func (f *fakeRuntime) Eligibility(string) routing.Eligibility { return routing.Eligible }
func (f *fakeRuntime) Secret(context.Context, *release.Release, string) ([]byte, int64, error) {
	return nil, 0, nil
}
func (f *fakeRuntime) NetworkSecret(context.Context, *release.Release, string, string) ([]byte, error) {
	return nil, nil
}
func (f *fakeRuntime) CredentialRefused(credentialID string, _ int64) {
	f.refusedCreds = append(f.refusedCreds, credentialID)
}

func newTestForwarder(ledger Ledger, rt Runtime, now time.Time) *Forwarder {
	policy := &egress.Policy{
		AllowedNetworks: []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")},
		PlainHTTPHosts:  []string{"127.0.0.1"},
	}
	f := New(Dependencies{
		Services:      Services{Ledger: ledger},
		Runtime:       rt,
		Egress:        policy,
		Log:           slog.New(slog.NewTextHandler(io.Discard, nil)),
		Now:           func() time.Time { return now },
		HeaderTimeout: 5 * time.Second,
	})
	f.retrySleep = func(context.Context, time.Duration) error { return nil }
	return f
}

func gzipBytes(t *testing.T, plain []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	gw := gzip.NewWriter(&buf)
	if _, err := gw.Write(plain); err != nil {
		t.Fatalf("gzip write: %v", err)
	}
	if err := gw.Close(); err != nil {
		t.Fatalf("gzip close: %v", err)
	}
	return buf.Bytes()
}

type fakeCodeAuthorizer struct {
	auth code.Authorization
}

func (f fakeCodeAuthorizer) AuthorizeCode(context.Context, routing.Configuration, code.Account, code.Dispatch) (code.Authorization, error) {
	return f.auth, nil
}

func TestClaudeTransformedPreservesAcceptEncodingAndDecodesResponses(t *testing.T) {
	t.Parallel()

	const wantAcceptEncoding = "gzip, deflate, br, zstd"

	tests := []struct {
		name            string
		stream          bool
		contentType     string
		contentEncoding string
		upstreamBody    func(t *testing.T) []byte
		wantStatus      int
		wantContains    string
	}{
		{
			name:            "unary gzip",
			stream:          false,
			contentType:     "application/json",
			contentEncoding: "gzip",
			upstreamBody: func(t *testing.T) []byte {
				return gzipBytes(t, []byte(`{"id":"msg_1","type":"message","role":"assistant","model":"claude-sonnet-4-6","content":[{"type":"text","text":"hello"}],"stop_reason":"end_turn","usage":{"input_tokens":5,"output_tokens":3}}`))
			},
			wantStatus:   http.StatusOK,
			wantContains: `"model":"public-claude"`,
		},
		{
			name:            "streamed gzip",
			stream:          true,
			contentType:     "text/event-stream",
			contentEncoding: "gzip",
			upstreamBody: func(t *testing.T) []byte {
				sse := "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_2\",\"type\":\"message\",\"role\":\"assistant\",\"model\":\"claude-sonnet-4-6\",\"content\":[],\"usage\":{\"input_tokens\":5,\"output_tokens\":1}}}\n\n" +
					"event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":3}}\n\n" +
					"event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"
				return gzipBytes(t, []byte(sse))
			},
			wantStatus:   http.StatusOK,
			wantContains: `"model":"public-claude"`,
		},
		{
			name:            "unsupported encoding returns 502",
			stream:          false,
			contentType:     "application/json",
			contentEncoding: "bogus-encoding",
			upstreamBody: func(t *testing.T) []byte {
				return []byte(`raw-unrecognized-bytes`)
			},
			wantStatus: http.StatusBadGateway,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			var gotAcceptEncoding string
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				gotAcceptEncoding = r.Header.Get("Accept-Encoding")
				w.Header().Set("Content-Type", tc.contentType)
				w.Header().Set("Content-Encoding", tc.contentEncoding)
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write(tc.upstreamBody(t))
			}))
			defer upstream.Close()

			now := time.Date(2026, 11, 29, 3, 0, 0, 0, time.UTC)
			route := code.Route{
				ID:             "route-claude",
				ProjectID:      "project-1",
				Slug:           "claude-team",
				PoolID:         "pool-1",
				Enabled:        true,
				RevisionID:     "rev-1",
				Revision:       1,
				PublishedAt:    &now,
				Models:         []string{"claude-sonnet-4-6"},
				ModelRewriting: true,
				Aliases:        map[string]string{"public-claude": "claude-sonnet-4-6"},
			}
			cfg := routing.Configuration{
				Identity: providerconfig.Identity[string]{
					Kind:      "plugin",
					AuthMode:  "grant",
					ProfileID: claude.ProfileID,
					Endpoint:  upstream.URL,
				},
			}
			rel, err := release.NewRelease("", 0, &routing.Snapshot{
				Generation:      routing.Generation{ID: uuid.NewString()},
				CodeRoutes:      map[string]code.Route{route.Slug: route},
				CodeConnections: map[string]routing.Configuration{"rev-1:claude-provider": cfg},
			}, nil)
			if err != nil {
				t.Fatalf("NewRelease: %v", err)
			}

			key := codeKeyFixture{authority: authority.Authority{
				ID:        "key-1",
				ProjectID: &route.ProjectID,
				Policy:    authority.KeyPolicy{Scopes: []string{"inference"}},
			}}
			ledger := &fakeCodeLedger{admitPermit: sessions.Permit{
				Authority: key.authority,
				Account:   code.Account{ID: "acct-claude", ProviderID: "claude-provider", Principal: "principal-1", ProjectID: route.ProjectID, Enabled: true},
				Pin:       code.Pin{AccountID: "acct-claude", Principal: "principal-1", TargetModel: "claude-sonnet-4-6"},
				Binding:   code.Binding{ID: "bind-1", RootID: "root-1"},
				Attempt:   code.Attempt{ID: "attempt-1", AccountID: "acct-claude", BindingID: "bind-1", RouteRevisionID: "rev-1", Model: "claude-sonnet-4-6"},
			}}
			policy := &egress.Policy{
				AllowedNetworks: []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")},
				PlainHTTPHosts:  []string{"127.0.0.1"},
			}
			f := New(Dependencies{
				Services: Services{
					Ledger: ledger,
					Authorizer: fakeCodeAuthorizer{auth: code.Authorization{
						Principal: "principal-1",
						Headers:   http.Header{"Authorization": {"Bearer claude-token"}},
					}},
				},
				Runtime:       &fakeRuntime{rel: rel},
				Gate:          ingress.NewGate(key, concurrency.NewPool(4), nil, 0, func() time.Time { return now }),
				Egress:        policy,
				Log:           slog.New(slog.NewTextHandler(io.Discard, nil)),
				Now:           func() time.Time { return now },
				HeaderTimeout: 5 * time.Second,
			})
			mux := http.NewServeMux()
			f.Register(mux)

			reqBody := `{"model":"public-claude","max_tokens":16,"messages":[{"role":"user","content":"hi"}]}`
			if tc.stream {
				reqBody = `{"model":"public-claude","max_tokens":16,"stream":true,"messages":[{"role":"user","content":"hi"}]}`
			}
			req := httptest.NewRequest(http.MethodPost, "/code/claude-team/v1/messages", strings.NewReader(reqBody))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Authorization", "Bearer olp_test_key")

			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, req)

			if gotAcceptEncoding != wantAcceptEncoding {
				t.Fatalf("upstream Accept-Encoding = %q, want %q (status=%d body=%s)", gotAcceptEncoding, wantAcceptEncoding, rec.Code, rec.Body.String())
			}
			if rec.Code != tc.wantStatus {
				t.Fatalf("response status = %d, want %d (body=%s)", rec.Code, tc.wantStatus, rec.Body.String())
			}
			if tc.wantStatus == http.StatusOK {
				if ce := rec.Header().Get("Content-Encoding"); ce != "" {
					t.Fatalf("decoded response still had Content-Encoding = %q", ce)
				}
				if !strings.Contains(rec.Body.String(), tc.wantContains) {
					t.Fatalf("decoded body %q missing %q", rec.Body.String(), tc.wantContains)
				}
			}
		})
	}
}

func TestGatewayCloakRequestOpenCodeWorkingDirAndProjectPrecedence(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 11, 29, 3, 0, 0, 0, time.UTC)
	fwd := newTestForwarder(nil, &fakeRuntime{}, now)
	newAttempt := func(accountID string) *codeAttempt {
		return &codeAttempt{
			attemptSpec: attemptSpec{
				adapter:      code.AdapterOpenCodeGo,
				cloakProfile: cloak.ProfileOpenCodeCLI,
				forwarder:    fwd,
				permit: sessions.Permit{
					Account: code.Account{ID: accountID, Principal: "principal-" + accountID},
				},
				endpoint: adapter.Endpoint{Protocol: code.ProtocolChat, UpstreamPath: "v1/chat/completions"},
				model:    "minimax",
			},
		}
	}

	dirHash := func(dir string) string {
		sum := sha1.Sum([]byte("directory:" + dir))
		return hex.EncodeToString(sum[:])
	}

	// X-Opencode-Directory populates WorkingDir and hashes into X-Opencode-Project.
	reqDir := httptest.NewRequest(http.MethodPost, "/code/opencode/v1/chat/completions", nil)
	reqDir.Header.Set("X-Opencode-Directory", "  /srv/repo-alpha  ")
	cloakedDir, err := newAttempt("acct-1").cloakRequest(reqDir, codePayload{body: []byte(`{"model":"minimax","messages":[]}`)}, false, false)
	if err != nil {
		t.Fatalf("cloakRequest(dir) error: %v", err)
	}
	if got, want := cloakedDir.Headers.Get("X-Opencode-Project"), dirHash("/srv/repo-alpha"); got != want {
		t.Fatalf("X-Opencode-Project from X-Opencode-Directory = %q, want %q", got, want)
	}

	// Valid caller-supplied X-Opencode-Project takes precedence over X-Opencode-Directory.
	reqProj := httptest.NewRequest(http.MethodPost, "/code/opencode/v1/chat/completions", nil)
	reqProj.Header.Set("X-Opencode-Directory", "/srv/repo-alpha")
	reqProj.Header.Set("X-Opencode-Project", "caller-proj-123")
	cloakedProj, err := newAttempt("acct-1").cloakRequest(reqProj, codePayload{body: []byte(`{"model":"minimax","messages":[]}`)}, false, false)
	if err != nil {
		t.Fatalf("cloakRequest(project) error: %v", err)
	}
	if got := cloakedProj.Headers.Get("X-Opencode-Project"); got != "caller-proj-123" {
		t.Fatalf("X-Opencode-Project = %q, want %q", got, "caller-proj-123")
	}

	// Blank X-Opencode-Project falls back to X-Opencode-Directory.
	reqBlankProj := httptest.NewRequest(http.MethodPost, "/code/opencode/v1/chat/completions", nil)
	reqBlankProj.Header.Set("X-Opencode-Directory", "/srv/repo-beta")
	reqBlankProj.Header.Set("X-Opencode-Project", "   ")
	cloakedBlank, err := newAttempt("acct-1").cloakRequest(reqBlankProj, codePayload{body: []byte(`{"model":"minimax","messages":[]}`)}, false, false)
	if err != nil {
		t.Fatalf("cloakRequest(blank project) error: %v", err)
	}
	if got, want := cloakedBlank.Headers.Get("X-Opencode-Project"), dirHash("/srv/repo-beta"); got != want {
		t.Fatalf("X-Opencode-Project = %q, want %q", got, want)
	}

	// Omitting both headers isolates pooled accounts deterministically instead of hashing /workspace.
	reqEmpty := httptest.NewRequest(http.MethodPost, "/code/opencode/v1/chat/completions", nil)
	cloakedAcct1, err := newAttempt("acct-1").cloakRequest(reqEmpty, codePayload{body: []byte(`{"model":"minimax","messages":[]}`)}, false, false)
	if err != nil {
		t.Fatalf("cloakRequest(acct-1) error: %v", err)
	}
	cloakedAcct2, err := newAttempt("acct-2").cloakRequest(reqEmpty, codePayload{body: []byte(`{"model":"minimax","messages":[]}`)}, false, false)
	if err != nil {
		t.Fatalf("cloakRequest(acct-2) error: %v", err)
	}
	p1 := cloakedAcct1.Headers.Get("X-Opencode-Project")
	p2 := cloakedAcct2.Headers.Get("X-Opencode-Project")
	workspaceHash := dirHash("/workspace")
	if p1 == "" || p2 == "" || p1 == p2 || p1 == workspaceHash || p2 == workspaceHash {
		t.Fatalf("expected distinct non-/workspace per-account hashes, got p1=%q p2=%q workspace=%q", p1, p2, workspaceHash)
	}
}

func TestGatewayCloakRequestKimiPerAccountIsolation(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 11, 29, 3, 0, 0, 0, time.UTC)
	fwd := newTestForwarder(nil, &fakeRuntime{}, now)
	hostname, _ := os.Hostname()
	hostname = strings.TrimSpace(hostname)

	cloakKimiAttempt := func(accountID string) cloak.CloakedRequest {
		t.Helper()
		attempt := &codeAttempt{
			attemptSpec: attemptSpec{
				adapter:      code.AdapterKimiCode,
				cloakProfile: cloak.ProfileKimiCode,
				forwarder:    fwd,
				permit: sessions.Permit{
					Account: code.Account{ID: accountID, Principal: "principal-" + accountID},
				},
				endpoint: adapter.Endpoint{Protocol: code.ProtocolChat, UpstreamPath: "v1/chat/completions"},
				model:    "kimi-k2",
			},
		}
		req := httptest.NewRequest(http.MethodPost, "/code/kimi/v1/chat/completions", nil)
		cloaked, err := attempt.cloakRequest(req, codePayload{body: []byte(`{"model":"kimi-k2","messages":[]}`)}, false, false)
		if err != nil {
			t.Fatalf("cloakRequest(kimi %s) error: %v", accountID, err)
		}
		return cloaked
	}

	firstA := cloakKimiAttempt("kimi-acct-a")
	secondA := cloakKimiAttempt("kimi-acct-a")
	firstB := cloakKimiAttempt("kimi-acct-b")

	for _, hdr := range []string{"X-Msh-Device-Name", "X-Msh-Device-Model", "X-Msh-Device-Id", "X-Msh-Os-Version"} {
		if firstA.Headers.Get(hdr) == "" {
			t.Fatalf("missing Kimi header %s", hdr)
		}
		if firstA.Headers.Get(hdr) != secondA.Headers.Get(hdr) {
			t.Fatalf("Kimi header %s not stable: %q vs %q", hdr, firstA.Headers.Get(hdr), secondA.Headers.Get(hdr))
		}
	}
	if firstA.Headers.Get("X-Msh-Device-Id") == firstB.Headers.Get("X-Msh-Device-Id") {
		t.Fatalf("distinct Kimi accounts shared X-Msh-Device-Id: %q", firstA.Headers.Get("X-Msh-Device-Id"))
	}
	if firstA.Headers.Get("X-Msh-Device-Name") == firstB.Headers.Get("X-Msh-Device-Name") {
		t.Fatalf("distinct Kimi accounts shared X-Msh-Device-Name: %q", firstA.Headers.Get("X-Msh-Device-Name"))
	}
	if _, err := uuid.Parse(firstA.Headers.Get("X-Msh-Device-Id")); err != nil {
		t.Fatalf("X-Msh-Device-Id %q is not a valid UUID: %v", firstA.Headers.Get("X-Msh-Device-Id"), err)
	}
	if hostname != "" && (firstA.Headers.Get("X-Msh-Device-Name") == hostname || firstB.Headers.Get("X-Msh-Device-Name") == hostname) {
		t.Fatalf("Kimi device name leaked gateway hostname %q", hostname)
	}
	if firstA.Headers.Get("X-Msh-Os-Version") == runtime.GOOS || firstB.Headers.Get("X-Msh-Os-Version") == runtime.GOOS {
		t.Fatalf("Kimi OS version leaked runtime.GOOS %q", runtime.GOOS)
	}
}
