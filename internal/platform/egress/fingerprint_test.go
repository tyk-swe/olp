package egress

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"encoding/pem"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	utls "github.com/refraction-networking/utls"
)

func serverTrustRootsPEM(t *testing.T, srv *httptest.Server) string {
	t.Helper()
	cert := srv.Certificate()
	if cert == nil {
		t.Fatal("test server has no certificate")
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: cert.Raw}))
}

func TestClaudeCodeNodeClientHelloSpecShape(t *testing.T) {
	spec := ClaudeCodeNodeClientHelloSpec()
	if len(spec.CipherSuites) != 17 {
		t.Fatalf("expected 17 cipher suites, got %d", len(spec.CipherSuites))
	}
	if len(spec.Extensions) == 0 {
		t.Fatal("expected extensions")
	}
	if _, ok := spec.Extensions[len(spec.Extensions)-1].(*utls.UtlsPreSharedKeyExtension); !ok {
		t.Fatalf("last extension must be UtlsPreSharedKeyExtension, got %T", spec.Extensions[len(spec.Extensions)-1])
	}
	var alpn []string
	var curves []utls.CurveID
	var hasPadding bool
	for _, ext := range spec.Extensions {
		switch e := ext.(type) {
		case *utls.ALPNExtension:
			alpn = e.AlpnProtocols
		case *utls.SupportedCurvesExtension:
			curves = e.Curves
		case *utls.UtlsPaddingExtension:
			hasPadding = true
		}
	}
	if len(alpn) != 1 || alpn[0] != "http/1.1" {
		t.Fatalf("expected ALPN [http/1.1], got %v", alpn)
	}
	wantCurves := []utls.CurveID{utls.X25519, utls.CurveP256, utls.CurveP384}
	if len(curves) != len(wantCurves) || curves[0] != wantCurves[0] || curves[1] != wantCurves[1] || curves[2] != wantCurves[2] {
		t.Fatalf("expected curves %v, got %v", wantCurves, curves)
	}
	if !hasPadding {
		t.Fatal("expected BoringPaddingStyle UtlsPaddingExtension")
	}
}

func TestFingerprintProfilesRoundTripAndSSRF(t *testing.T) {
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Proto", r.Proto)
		_, _ = io.WriteString(w, "ok")
	}))
	srv.EnableHTTP2 = true
	srv.StartTLS()
	t.Cleanup(srv.Close)

	rootsPEM := serverTrustRootsPEM(t, srv)
	loopback := Policy{AllowedNetworks: []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")}}
	netOpts := &ConnectionOptions{TrustRootsPEM: rootsPEM}

	for _, tc := range []struct {
		name      string
		profile   FingerprintProfile
		wantProto string
	}{
		{"default", ProfileDefault, "HTTP/2.0"},
		{"claude-node-tls", ProfileClaudeCodeNodeTLS, "HTTP/1.1"},
		{"chrome-auto-h2", ProfileChromeAuto, "HTTP/2.0"},
		{"http1-strict", ProfileHTTP1Strict, "HTTP/1.1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client, err := loopback.FingerprintClient(
				"acct-"+tc.name,
				FingerprintConfig{Profile: tc.profile},
				WithConnectionOptions(netOpts),
				WithResponseHeaderTimeout(5*time.Second),
			)
			if err != nil {
				t.Fatalf("FingerprintClient(%s): %v", tc.profile, err)
			}
			resp, err := client.Get(srv.URL + "/v1/messages")
			if err != nil {
				t.Fatalf("GET failed: %v", err)
			}
			body, _ := io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			if string(body) != "ok" {
				t.Fatalf("body = %q, want ok", body)
			}
			if got := resp.Header.Get("X-Proto"); got != tc.wantProto {
				t.Fatalf("proto = %q, want %q", got, tc.wantProto)
			}

			// Verify SSRF block when policy does not allow loopback.
			blockedClient, err := (Policy{Strict: true}).FingerprintClient(
				"acct-blocked-"+tc.name,
				FingerprintConfig{Profile: tc.profile},
				WithConnectionOptions(netOpts),
			)
			if err != nil {
				t.Fatalf("blocked FingerprintClient: %v", err)
			}
			blockedResp, err := blockedClient.Get(srv.URL + "/v1/messages")
			if blockedResp != nil {
				_ = blockedResp.Body.Close()
			}
			if !errors.Is(err, ErrUnsafeDestination) {
				t.Fatalf("expected ErrUnsafeDestination for loopback without policy exception, got %v", err)
			}
		})
	}
}

func TestProfileClaudeCodeNodeTLSAppliesWireHeaderOrderAndCasing(t *testing.T) {
	// Capture the raw HTTP/1.1 wire header lines directly after TLS termination.
	tmpSrv := httptest.NewTLSServer(http.NotFoundHandler())
	cert := tmpSrv.TLS.Certificates[0]
	rootsPEM := serverTrustRootsPEM(t, tmpSrv)
	tmpSrv.Close()

	ln, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{Certificates: []tls.Certificate{cert}})
	if err != nil {
		t.Fatalf("tls.Listen: %v", err)
	}
	t.Cleanup(func() { _ = ln.Close() })

	wireHeaders := make(chan string, 1)
	go func() {
		conn, acceptErr := ln.Accept()
		if acceptErr != nil {
			return
		}
		defer func() { _ = conn.Close() }()
		reader := bufio.NewReader(conn)
		var buf bytes.Buffer
		for {
			line, readErr := reader.ReadString('\n')
			if readErr != nil {
				return
			}
			buf.WriteString(line)
			if line == "\r\n" {
				break
			}
		}
		wireHeaders <- buf.String()
		_, _ = io.WriteString(conn, "HTTP/1.1 200 OK\r\nContent-Length: 2\r\nConnection: close\r\n\r\nok")
	}()

	loopback := Policy{AllowedNetworks: []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")}}
	order := func(_, _ string) []string {
		return []string{"Accept", "X-Stainless-OS", "anthropic-beta", "x-app", "Host"}
	}
	client, err := loopback.FingerprintClient(
		"claude-acct-1",
		FingerprintConfig{
			Profile:            ProfileClaudeCodeNodeTLS,
			HeaderOrder:        order,
			DisableCompression: true,
		},
		WithConnectionOptions(&ConnectionOptions{TrustRootsPEM: rootsPEM}),
		WithResponseHeaderTimeout(5*time.Second),
	)
	if err != nil {
		t.Fatalf("FingerprintClient: %v", err)
	}
	req, err := http.NewRequest(http.MethodPost, "https://"+ln.Addr().String()+"/v1/messages", strings.NewReader(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("X-App", "cli")
	req.Header.Set("Anthropic-Beta", "claude-code-20250219")
	req.Header.Set("X-Stainless-Os", "MacOS")
	req.Header.Set("Accept", "application/json")

	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("Do: %v", err)
	}
	_, _ = io.ReadAll(resp.Body)
	_ = resp.Body.Close()

	raw := <-wireHeaders
	wantSeq := "Accept: application/json\r\nX-Stainless-OS: MacOS\r\nanthropic-beta: claude-code-20250219\r\nx-app: cli\r\nHost: "
	if !strings.Contains(raw, wantSeq) {
		t.Fatalf("wire header order/casing mismatch:\ngot:\n%s\nwant substring:\n%s", raw, wantSeq)
	}
}

func TestScopedTransportPoolIsolatesScopesAndSupportsEviction(t *testing.T) {
	var (
		mu       sync.Mutex
		connIDs  = map[string]int{}
		nextConn atomic.Int64
	)
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		id, ok := connIDs[r.RemoteAddr]
		if !ok {
			id = int(nextConn.Add(1))
			connIDs[r.RemoteAddr] = id
		}
		mu.Unlock()
		w.Header().Set("X-Conn-Id", string(rune('0'+id)))
		_, _ = io.WriteString(w, r.RemoteAddr)
	}))
	srv.StartTLS()
	t.Cleanup(srv.Close)

	rootsPEM := serverTrustRootsPEM(t, srv)
	loopback := Policy{AllowedNetworks: []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")}}
	pool := NewScopedTransportPool(loopback, 4)
	t.Cleanup(pool.CloseIdleConnections)

	fetchAddr := func(scope string) string {
		t.Helper()
		client, err := pool.Client(
			scope,
			FingerprintConfig{Profile: ProfileHTTP1Strict},
			WithConnectionOptions(&ConnectionOptions{TrustRootsPEM: rootsPEM}),
			WithResponseHeaderTimeout(5*time.Second),
		)
		if err != nil {
			t.Fatalf("pool.Client(%s): %v", scope, err)
		}
		resp, err := client.Get(srv.URL)
		if err != nil {
			t.Fatalf("GET(%s): %v", scope, err)
		}
		body, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		return string(body)
	}

	addrA1 := fetchAddr("account-a")
	addrA2 := fetchAddr("account-a")
	addrB1 := fetchAddr("account-b")
	if addrA1 != addrA2 {
		t.Fatalf("expected same scope to reuse TCP socket: %s vs %s", addrA1, addrA2)
	}
	if addrA1 == addrB1 {
		t.Fatalf("distinct scopes shared TCP socket %s", addrA1)
	}

	// EvictHost on account-a forces a fresh socket for account-a without disrupting account-b.
	host, _, _ := net.SplitHostPort(strings.TrimPrefix(srv.URL, "https://"))
	pool.EvictHost("account-a", host)
	addrA3 := fetchAddr("account-a")
	addrB2 := fetchAddr("account-b")
	if addrA3 == addrA1 {
		t.Fatalf("EvictHost did not force fresh socket for account-a: still %s", addrA3)
	}
	if addrB2 != addrB1 {
		t.Fatalf("EvictHost on account-a unexpectedly disrupted account-b: %s -> %s", addrB1, addrB2)
	}
}

func TestScopedTransportPoolEvictsLRUAndRejectsInvalidInputs(t *testing.T) {
	pool := NewScopedTransportPool(Policy{}, 2)
	t.Cleanup(pool.CloseIdleConnections)

	if _, err := pool.Client("", FingerprintConfig{}); err == nil {
		t.Fatal("expected error for empty scopeKey")
	}
	if _, err := pool.Client("acct", FingerprintConfig{Profile: "bogus"}); err == nil {
		t.Fatal("expected error for invalid fingerprint profile")
	}

	c1, err := pool.Client("s1", FingerprintConfig{Profile: ProfileClaudeCodeNodeTLS})
	if err != nil {
		t.Fatal(err)
	}
	c2, err := pool.Client("s2", FingerprintConfig{Profile: ProfileClaudeCodeNodeTLS})
	if err != nil {
		t.Fatal(err)
	}
	// Touch s1 so s2 becomes LRU.
	if got, _ := pool.Client("s1", FingerprintConfig{Profile: ProfileClaudeCodeNodeTLS}); got != c1 {
		t.Fatal("expected s1 client reuse")
	}
	if _, err := pool.Client("s3", FingerprintConfig{Profile: ProfileClaudeCodeNodeTLS}); err != nil {
		t.Fatal(err)
	}
	if got, _ := pool.Client("s1", FingerprintConfig{Profile: ProfileClaudeCodeNodeTLS}); got != c1 {
		t.Fatal("expected recently used s1 to remain cached")
	}
	if got, _ := pool.Client("s2", FingerprintConfig{Profile: ProfileClaudeCodeNodeTLS}); got == c2 {
		t.Fatal("expected LRU s2 to be evicted")
	}
}

func TestProfileChromeAutoFallsBackToHTTP11(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Proto", r.Proto)
		_, _ = io.WriteString(w, "h1-ok")
	}))
	t.Cleanup(srv.Close)

	loopback := Policy{AllowedNetworks: []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")}}
	client, err := loopback.FingerprintClient(
		"chrome-h1",
		FingerprintConfig{Profile: ProfileChromeAuto},
		WithConnectionOptions(&ConnectionOptions{TrustRootsPEM: serverTrustRootsPEM(t, srv)}),
		WithResponseHeaderTimeout(5*time.Second),
	)
	if err != nil {
		t.Fatalf("FingerprintClient: %v", err)
	}
	resp, err := client.Get(srv.URL + "/v1/responses")
	if err != nil {
		t.Fatalf("GET: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if string(body) != "h1-ok" || resp.Header.Get("X-Proto") != "HTTP/1.1" {
		t.Fatalf("got body=%q proto=%q, want h1-ok / HTTP/1.1", body, resp.Header.Get("X-Proto"))
	}
}

func TestScopedSessionCacheClearsOnlyTargetHost(t *testing.T) {
	cache := newScopedSessionCache(8)
	cache.Put("api.anthropic.com:443", &utls.ClientSessionState{})
	cache.Put("chatgpt.com:443", &utls.ClientSessionState{})

	if _, ok := cache.Get("api.anthropic.com:443"); !ok {
		t.Fatal("expected api.anthropic.com session cached")
	}
	cache.ClearHost("api.anthropic.com")
	if _, ok := cache.Get("api.anthropic.com:443"); ok {
		t.Fatal("expected api.anthropic.com session cleared")
	}
	if _, ok := cache.Get("chatgpt.com:443"); !ok {
		t.Fatal("expected chatgpt.com session preserved")
	}
}

func TestFingerprintClientPreservesDuplexBodyForWebSocketUpgrade(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer func() { _ = conn.CloseNow() }()
		typ, msg, err := conn.Read(r.Context())
		if err != nil {
			return
		}
		_ = conn.Write(r.Context(), typ, append([]byte("echo:"), msg...))
		_ = conn.Close(websocket.StatusNormalClosure, "done")
	}))
	t.Cleanup(srv.Close)

	loopback := Policy{AllowedNetworks: []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")}}
	client, err := loopback.FingerprintClient(
		"codex-ws-1",
		FingerprintConfig{Profile: ProfileHTTP1Strict},
		WithConnectionOptions(&ConnectionOptions{TrustRootsPEM: serverTrustRootsPEM(t, srv)}),
		WithResponseHeaderTimeout(5*time.Second),
	)
	if err != nil {
		t.Fatalf("FingerprintClient: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	wsURL := "wss://" + strings.TrimPrefix(srv.URL, "https://") + "/responses"
	conn, _, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{HTTPClient: client})
	if err != nil {
		t.Fatalf("websocket.Dial failed: %v", err)
	}
	defer func() { _ = conn.CloseNow() }()

	if err := conn.Write(ctx, websocket.MessageText, []byte("ping")); err != nil {
		t.Fatalf("websocket Write: %v", err)
	}
	_, reply, err := conn.Read(ctx)
	if err != nil {
		t.Fatalf("websocket Read: %v", err)
	}
	if string(reply) != "echo:ping" {
		t.Fatalf("websocket reply = %q, want echo:ping", reply)
	}
}

func TestProfileChromeHTTP1NegotiatesHTTP11AndSupportsWebSocket(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.EqualFold(r.Header.Get("Upgrade"), "websocket") {
			conn, err := websocket.Accept(w, r, nil)
			if err != nil {
				return
			}
			defer func() { _ = conn.CloseNow() }()
			typ, msg, err := conn.Read(r.Context())
			if err != nil {
				return
			}
			_ = conn.Write(r.Context(), typ, append([]byte("ws:"), msg...))
			_ = conn.Close(websocket.StatusNormalClosure, "done")
			return
		}
		w.Header().Set("X-Proto", r.Proto)
		_, _ = io.WriteString(w, "chrome-h1")
	}))
	t.Cleanup(srv.Close)

	loopback := Policy{AllowedNetworks: []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")}}
	client, err := loopback.FingerprintClient(
		"codex-ws-chrome",
		FingerprintConfig{Profile: ProfileChromeHTTP1},
		WithConnectionOptions(&ConnectionOptions{TrustRootsPEM: serverTrustRootsPEM(t, srv)}),
		WithResponseHeaderTimeout(5*time.Second),
	)
	if err != nil {
		t.Fatalf("FingerprintClient(ProfileChromeHTTP1): %v", err)
	}
	resp, err := client.Get(srv.URL + "/responses")
	if err != nil {
		t.Fatalf("GET: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if string(body) != "chrome-h1" || resp.Header.Get("X-Proto") != "HTTP/1.1" {
		t.Fatalf("got body=%q proto=%q, want chrome-h1 / HTTP/1.1", body, resp.Header.Get("X-Proto"))
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	wsURL := "wss://" + strings.TrimPrefix(srv.URL, "https://") + "/responses"
	conn, _, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{HTTPClient: client})
	if err != nil {
		t.Fatalf("websocket.Dial with ProfileChromeHTTP1 failed: %v", err)
	}
	defer func() { _ = conn.CloseNow() }()
	if err := conn.Write(ctx, websocket.MessageText, []byte("hello")); err != nil {
		t.Fatalf("websocket Write: %v", err)
	}
	_, reply, err := conn.Read(ctx)
	if err != nil {
		t.Fatalf("websocket Read: %v", err)
	}
	if string(reply) != "ws:hello" {
		t.Fatalf("websocket reply = %q, want ws:hello", reply)
	}
}

func TestChromeAutoClosesUnusedPreDialedHTTP11Conn(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "ok")
	}))
	t.Cleanup(srv.Close)

	loopback := Policy{AllowedNetworks: []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")}}
	tr, err := loopback.newFingerprintTransport(
		FingerprintConfig{Profile: ProfileChromeAuto},
		applyClientOptions([]ClientOption{
			WithConnectionOptions(&ConnectionOptions{TrustRootsPEM: serverTrustRootsPEM(t, srv)}),
			WithResponseHeaderTimeout(5 * time.Second),
		}),
	)
	if err != nil {
		t.Fatalf("newFingerprintTransport: %v", err)
	}
	rt, ok := tr.base.(*chromeAutoRoundTripper)
	if !ok {
		t.Fatalf("expected *chromeAutoRoundTripper, got %T", tr.base)
	}
	client := tr.client()
	resp, err := client.Get(srv.URL + "/first")
	if err != nil {
		t.Fatalf("first GET: %v", err)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()

	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL+"/second", nil)
	if err != nil {
		t.Fatal(err)
	}
	addr := hostPortForURL(req.URL)
	uconn, err := dialUTLS(req.Context(), rt.prep, "tcp", addr, rt.sessions, utls.HelloChrome_Auto, nil)
	if err != nil {
		t.Fatalf("dialUTLS: %v", err)
	}
	resp2, err := rt.roundTripConn(req, addr, uconn)
	if err != nil {
		t.Fatalf("roundTripConn: %v", err)
	}
	_, _ = io.Copy(io.Discard, resp2.Body)
	_ = resp2.Body.Close()

	if _, writeErr := uconn.Write([]byte("x")); writeErr == nil {
		_ = uconn.Close()
		t.Fatal("unused pre-dialed connection remained open after pooled reuse")
	}
}

func TestProfileChromeAutoH2ResponseHeaderTimeoutAndNoCachedPostRetry(t *testing.T) {
	var postCount atomic.Int32
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/stall":
			select {
			case <-r.Context().Done():
			case <-time.After(2 * time.Second):
			}
		case "/stream":
			w.WriteHeader(http.StatusOK)
			if flusher, ok := w.(http.Flusher); ok {
				flusher.Flush()
			}
			time.Sleep(120 * time.Millisecond)
			_, _ = io.WriteString(w, "stream-done")
		case "/post":
			n := postCount.Add(1)
			if n == 1 {
				_, _ = io.WriteString(w, "warm")
				return
			}
			panic(http.ErrAbortHandler)
		}
	}))
	srv.EnableHTTP2 = true
	srv.StartTLS()
	t.Cleanup(srv.Close)

	loopback := Policy{AllowedNetworks: []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")}}
	client, err := loopback.FingerprintClient(
		"chrome-h2-timeout",
		FingerprintConfig{Profile: ProfileChromeAuto},
		WithConnectionOptions(&ConnectionOptions{TrustRootsPEM: serverTrustRootsPEM(t, srv)}),
		WithResponseHeaderTimeout(60*time.Millisecond),
	)
	if err != nil {
		t.Fatalf("FingerprintClient: %v", err)
	}

	start := time.Now()
	resp, err := client.Get(srv.URL + "/stall")
	if resp != nil {
		_ = resp.Body.Close()
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("stalled H2 GET err = %v, want context.DeadlineExceeded", err)
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("stalled H2 GET took %v, expected prompt responseHeaderTimeout", elapsed)
	}

	streamResp, err := client.Get(srv.URL + "/stream")
	if err != nil {
		t.Fatalf("streaming H2 GET failed: %v", err)
	}
	streamBody, readErr := io.ReadAll(streamResp.Body)
	_ = streamResp.Body.Close()
	if readErr != nil || string(streamBody) != "stream-done" {
		t.Fatalf("streaming H2 body = (%q, %v), want (stream-done, nil)", streamBody, readErr)
	}

	warmResp, err := client.Post(srv.URL+"/post", "application/json", strings.NewReader(`{"n":1}`))
	if err != nil {
		t.Fatalf("warm H2 POST failed: %v", err)
	}
	_, _ = io.Copy(io.Discard, warmResp.Body)
	_ = warmResp.Body.Close()

	failResp, err := client.Post(srv.URL+"/post", "application/json", strings.NewReader(`{"n":2}`))
	if failResp != nil {
		_ = failResp.Body.Close()
	}
	if err == nil {
		t.Fatal("expected aborted cached H2 POST to fail")
	}
	if got := postCount.Load(); got != 2 {
		t.Fatalf("POST handler saw %d requests, want 2 (no silent redispatch on cached H2 error)", got)
	}
}

type slowChunkReader struct {
	chunks []string
	delay  time.Duration
	index  int
}

func (r *slowChunkReader) Read(p []byte) (int, error) {
	if r.index >= len(r.chunks) {
		return 0, io.EOF
	}
	if r.index > 0 {
		time.Sleep(r.delay)
	}
	n := copy(p, r.chunks[r.index])
	r.index++
	return n, nil
}

func TestProfileChromeAutoH2SlowUploadAndConcurrentStreamIsolation(t *testing.T) {
	stallEntered := make(chan string, 1)
	concurrentEntered := make(chan struct{})
	releaseConcurrent := make(chan struct{})
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(releaseConcurrent) }) }
	t.Cleanup(release)

	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/upload":
			body, err := io.ReadAll(r.Body)
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			_, _ = w.Write(body)
		case "/stall":
			stallEntered <- r.RemoteAddr
			select {
			case <-r.Context().Done():
			case <-time.After(2 * time.Second):
			}
		case "/concurrent":
			w.Header().Set("X-Remote", r.RemoteAddr)
			w.WriteHeader(http.StatusOK)
			if flusher, ok := w.(http.Flusher); ok {
				flusher.Flush()
			}
			close(concurrentEntered)
			<-releaseConcurrent
			_, _ = io.WriteString(w, "concurrent-ok")
		case "/remote":
			w.Header().Set("X-Remote", r.RemoteAddr)
			_, _ = io.WriteString(w, "ok")
		}
	}))
	srv.EnableHTTP2 = true
	srv.StartTLS()
	t.Cleanup(srv.Close)

	loopback := Policy{AllowedNetworks: []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")}}
	client, err := loopback.FingerprintClient(
		"chrome-h2-isolation",
		FingerprintConfig{Profile: ProfileChromeAuto},
		WithConnectionOptions(&ConnectionOptions{TrustRootsPEM: serverTrustRootsPEM(t, srv)}),
		WithResponseHeaderTimeout(80*time.Millisecond),
	)
	if err != nil {
		t.Fatalf("FingerprintClient: %v", err)
	}

	stallDone := make(chan error, 1)
	go func() {
		resp, reqErr := client.Get(srv.URL + "/stall")
		if resp != nil {
			_ = resp.Body.Close()
		}
		stallDone <- reqErr
	}()

	var stallRemote string
	select {
	case stallRemote = <-stallEntered:
	case reqErr := <-stallDone:
		t.Fatalf("initial /stall request exited before reaching server: %v", reqErr)
	}

	type concurrentResult struct {
		body   string
		remote string
		err    error
	}
	concurrentDone := make(chan concurrentResult, 1)
	go func() {
		resp, reqErr := client.Get(srv.URL + "/concurrent")
		if reqErr != nil {
			concurrentDone <- concurrentResult{err: reqErr}
			return
		}
		body, readErr := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		concurrentDone <- concurrentResult{body: string(body), remote: resp.Header.Get("X-Remote"), err: readErr}
	}()

	select {
	case <-concurrentEntered:
	case conc := <-concurrentDone:
		t.Fatalf("concurrent request exited before reaching server: %+v", conc)
	}

	stallErr := <-stallDone
	if !errors.Is(stallErr, context.DeadlineExceeded) {
		t.Fatalf("initial stalled H2 GET err = %v, want context.DeadlineExceeded", stallErr)
	}

	release()
	conc := <-concurrentDone
	if conc.err != nil || conc.body != "concurrent-ok" {
		t.Fatalf("concurrent H2 GET failed when peer stream timed out: %+v", conc)
	}
	if conc.remote != stallRemote {
		t.Fatalf("concurrent H2 GET used %q, expected same newly-established conn %q as initial request", conc.remote, stallRemote)
	}

	reuseResp, err := client.Get(srv.URL + "/remote")
	if err != nil {
		t.Fatalf("reuse H2 GET failed: %v", err)
	}
	_, _ = io.Copy(io.Discard, reuseResp.Body)
	_ = reuseResp.Body.Close()
	if reuseResp.Header.Get("X-Remote") != conc.remote {
		t.Fatalf("expected healthy H2 conn %q to remain cached after stream timeout, got %q", conc.remote, reuseResp.Header.Get("X-Remote"))
	}

	slowReq, err := http.NewRequestWithContext(t.Context(), http.MethodPost, srv.URL+"/upload", &slowChunkReader{
		chunks: []string{"part-1:", "part-2:", "part-3"},
		delay:  70 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	uploadResp, err := client.Do(slowReq)
	if err != nil {
		t.Fatalf("slow upload exceeding responseHeaderTimeout failed prematurely: %v", err)
	}
	uploadBody, err := io.ReadAll(uploadResp.Body)
	_ = uploadResp.Body.Close()
	if err != nil || string(uploadBody) != "part-1:part-2:part-3" {
		t.Fatalf("slow upload body = (%q, %v), want (part-1:part-2:part-3, nil)", uploadBody, err)
	}

	client.CloseIdleConnections()
	freshResp, err := client.Get(srv.URL + "/remote")
	if err != nil {
		t.Fatalf("fresh H2 GET after CloseIdleConnections failed: %v", err)
	}
	_, _ = io.Copy(io.Discard, freshResp.Body)
	_ = freshResp.Body.Close()
	if freshResp.Header.Get("X-Remote") == conc.remote {
		t.Fatalf("CloseIdleConnections did not retire cached H2 conn %q", conc.remote)
	}
}
