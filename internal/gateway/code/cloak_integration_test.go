package code

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/tls"
	"encoding/pem"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/tyk-swe/olp/internal/code"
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

func TestCodexAndAntigravityWireHTTP1UTLSAndHeaderOrder(t *testing.T) {
	t.Parallel()

	// Reuse httptest's self-signed localhost cert for a raw TLS listener that
	// advertises both h2 and http/1.1 and captures raw ClientHello metadata
	// plus the exact wire order of HTTP/1.1 request headers.
	certSrv := httptest.NewTLSServer(http.NewServeMux())
	cert := certSrv.TLS.Certificates[0]
	rootsPEM := string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: certSrv.Certificate().Raw}))
	certSrv.Close()

	type capturedWireRequest struct {
		offeredALPN    []string
		negotiatedALPN string
		hasGREASE      bool
		requestLine    string
		headerNames    []string
	}

	isGREASE := func(v uint16) bool {
		return (v&0x0f0f) == 0x0a0a && (v>>8) == (v&0xff)
	}

	startWireTLSServer := func(t *testing.T) (string, <-chan capturedWireRequest) {
		t.Helper()
		var (
			mu          sync.Mutex
			offeredALPN []string
			hasGREASE   bool
		)
		tlsCfg := &tls.Config{
			Certificates: []tls.Certificate{cert},
			NextProtos:   []string{"h2", "http/1.1"},
			GetConfigForClient: func(hello *tls.ClientHelloInfo) (*tls.Config, error) {
				mu.Lock()
				offeredALPN = slices.Clone(hello.SupportedProtos)
				hasGREASE = slices.ContainsFunc(hello.CipherSuites, isGREASE)
				mu.Unlock()
				return nil, nil
			},
		}
		ln, err := tls.Listen("tcp", "127.0.0.1:0", tlsCfg)
		if err != nil {
			t.Fatalf("tls.Listen: %v", err)
		}
		t.Cleanup(func() { _ = ln.Close() })

		ch := make(chan capturedWireRequest, 4)
		go func() {
			for {
				conn, err := ln.Accept()
				if err != nil {
					return
				}
				go func(c net.Conn) {
					defer func() { _ = c.Close() }()
					tc, ok := c.(*tls.Conn)
					if !ok {
						return
					}
					if err := tc.Handshake(); err != nil {
						return
					}
					mu.Lock()
					alpn := slices.Clone(offeredALPN)
					grease := hasGREASE
					mu.Unlock()

					br := bufio.NewReader(tc)
					reqLine, err := br.ReadString('\n')
					if err != nil {
						return
					}
					var names []string
					for {
						line, err := br.ReadString('\n')
						if err != nil {
							return
						}
						trimmed := strings.TrimRight(line, "\r\n")
						if trimmed == "" {
							break
						}
						if name, _, ok := strings.Cut(trimmed, ":"); ok {
							names = append(names, name)
						}
					}
					ch <- capturedWireRequest{
						offeredALPN:    alpn,
						negotiatedALPN: tc.ConnectionState().NegotiatedProtocol,
						hasGREASE:      grease,
						requestLine:    strings.TrimRight(reqLine, "\r\n"),
						headerNames:    names,
					}
					_, _ = io.WriteString(tc, "HTTP/1.1 200 OK\r\nContent-Length: 2\r\nConnection: close\r\n\r\nok")
				}(conn)
			}
		}()
		return "https://" + ln.Addr().String(), ch
	}

	loopback := egress.Policy{AllowedNetworks: []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")}}
	netOpts := &egress.ConnectionOptions{TrustRootsPEM: rootsPEM}

	tests := []struct {
		name       string
		fp         egress.FingerprintConfig
		method     string
		path       string
		body       string
		headers    http.Header
		wantPrefix []string
	}{
		{
			name:   "codex http responses",
			fp:     fingerprintConfig(code.AdapterCodex, cloak.ProfileCodexCLI, cloak.CodexWireHeaderOrder, true),
			method: http.MethodPost,
			path:   "/responses",
			body:   `{"model":"gpt-5"}`,
			headers: http.Header{
				"X-Codex-Turn-State":  {"ts-1"},
				"X-Codex-Window-Id":   {"sess-1:0"},
				"X-Client-Request-Id": {"sess-1"},
				"Thread-Id":           {"sess-1"},
				"Session-Id":          {"sess-1"},
				"Content-Type":        {"application/json"},
				"Accept-Encoding":     {"zstd,gzip"},
				"Accept":              {"text/event-stream"},
				"User-Agent":          {"codex-tui/0.180.0"},
				"Originator":          {"codex-tui"},
				"Chatgpt-Account-Id":  {"acct-1"},
				"Authorization":       {"Bearer codex-token"},
			},
			wantPrefix: []string{
				"Host",
				"Authorization",
				"Chatgpt-Account-Id",
				"Originator",
				"User-Agent",
				"Accept",
				"Accept-Encoding",
				"Content-Type",
				"Session-Id",
				"Thread-Id",
				"X-Client-Request-Id",
				"X-Codex-Window-Id",
				"X-Codex-Turn-State",
				"Content-Length",
			},
		},
		{
			name:   "codex websocket upgrade",
			fp:     codeWebSocketFingerprintConfig(code.AdapterCodex),
			method: http.MethodGet,
			path:   "/responses",
			headers: http.Header{
				"Session-Id":            {"sess-ws"},
				"Openai-Beta":           {"responses_websockets=2026-02-06"},
				"User-Agent":            {"codex-tui/0.180.0"},
				"Originator":            {"codex-tui"},
				"Chatgpt-Account-Id":    {"acct-1"},
				"Authorization":         {"Bearer codex-token"},
				"Sec-WebSocket-Key":     {"dGhlIHNhbXBsZSBub25jZQ=="},
				"Sec-WebSocket-Version": {"13"},
				"Upgrade":               {"websocket"},
				"Connection":            {"Upgrade"},
			},
			wantPrefix: []string{
				"Host",
				"Connection",
				"Upgrade",
				"Sec-WebSocket-Version",
				"Sec-WebSocket-Key",
				"Authorization",
				"Chatgpt-Account-Id",
				"Originator",
				"User-Agent",
				"Openai-Beta",
				"Session-Id",
			},
		},
		{
			name:   "antigravity http streamGenerateContent",
			fp:     fingerprintConfig(code.AdapterAntigravity, cloak.ProfileAntigravity, cloak.AntigravityWireHeaderOrder, true),
			method: http.MethodPost,
			path:   "/v1internal:streamGenerateContent?alt=sse",
			body:   `{"project":"p"}`,
			headers: http.Header{
				"X-Goog-User-Project": {"my-project"},
				"Accept-Encoding":     {"gzip"},
				"Accept":              {"text/event-stream"},
				"Content-Type":        {"application/json"},
				"User-Agent":          {code.AntigravityUserAgent},
				"Authorization":       {"Bearer ag-token"},
			},
			wantPrefix: []string{
				"Host",
				"Authorization",
				"User-Agent",
				"Content-Type",
				"Accept",
				"Accept-Encoding",
				"X-Goog-User-Project",
				"Content-Length",
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			baseURL, capturedCh := startWireTLSServer(t)

			client, err := loopback.FingerprintClient(
				"wire-"+tc.name,
				tc.fp,
				egress.WithConnectionOptions(netOpts),
				egress.WithResponseHeaderTimeout(5*time.Second),
			)
			if err != nil {
				t.Fatalf("FingerprintClient: %v", err)
			}
			t.Cleanup(client.CloseIdleConnections)

			var bodyReader io.Reader
			if tc.body != "" {
				bodyReader = strings.NewReader(tc.body)
			}
			req, err := http.NewRequestWithContext(t.Context(), tc.method, baseURL+tc.path, bodyReader)
			if err != nil {
				t.Fatalf("NewRequest: %v", err)
			}
			req.Header = tc.headers.Clone()

			resp, err := client.Do(req)
			if err != nil {
				t.Fatalf("client.Do: %v", err)
			}
			_, _ = io.ReadAll(resp.Body)
			_ = resp.Body.Close()

			select {
			case got := <-capturedCh:
				if !slices.Equal(got.offeredALPN, []string{"http/1.1"}) {
					t.Fatalf("ClientHello ALPN = %v, want [http/1.1]", got.offeredALPN)
				}
				if got.negotiatedALPN != "http/1.1" {
					t.Fatalf("negotiated ALPN = %q, want http/1.1", got.negotiatedALPN)
				}
				if !got.hasGREASE {
					t.Fatal("ClientHello lacked GREASE cipher suite; expected uTLS Chrome ClientHello instead of stock Go crypto/tls")
				}
				if !strings.HasSuffix(got.requestLine, " HTTP/1.1") {
					t.Fatalf("request line = %q, want HTTP/1.1", got.requestLine)
				}
				if !slices.Equal(got.headerNames, tc.wantPrefix) {
					t.Fatalf("wire header order = %v, want %v", got.headerNames, tc.wantPrefix)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("timed out waiting for wire request capture")
			}
		})
	}
}
