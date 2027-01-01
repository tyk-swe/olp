package egress

import (
	"context"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"sync"
	"sync/atomic"
	"testing"
	"time"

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
		{"chrome-http1", ProfileChromeHTTP1, "HTTP/1.1"},
		{"antigravity-http1", ProfileAntigravityHTTP1, "HTTP/1.1"},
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

func runConcurrentBurst(client *http.Client, url string, n int) ([]string, error) {
	start := make(chan struct{})
	protos := make([]string, n)
	errs := make([]error, n)
	var wg sync.WaitGroup
	wg.Add(n)
	for i := range n {
		go func(idx int) {
			defer wg.Done()
			<-start
			resp, err := client.Get(url)
			if err != nil {
				errs[idx] = err
				return
			}
			body, readErr := io.ReadAll(resp.Body)
			closeErr := resp.Body.Close()
			if readErr != nil {
				errs[idx] = readErr
				return
			}
			if closeErr != nil {
				errs[idx] = closeErr
				return
			}
			if string(body) != "ok" {
				errs[idx] = fmt.Errorf("unexpected body %q", body)
				return
			}
			protos[idx] = resp.Header.Get("X-Proto")
		}(i)
	}
	close(start)
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			return protos, err
		}
	}
	return protos, nil
}

func TestProfileChromeAutoColdBurstCoalescesToSingleH2Conn(t *testing.T) {
	const burstSize = 32
	var (
		newConns    atomic.Int64
		closedConns atomic.Int64
		inFlight    atomic.Int64
		allArrived  = make(chan struct{})
		once        sync.Once
	)
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if inFlight.Add(1) == burstSize {
			once.Do(func() { close(allArrived) })
		}
		select {
		case <-allArrived:
		case <-time.After(2 * time.Second):
		}
		w.Header().Set("X-Proto", r.Proto)
		_, _ = io.WriteString(w, "ok")
	}))
	srv.EnableHTTP2 = true
	srv.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		switch state {
		case http.StateNew:
			newConns.Add(1)
		case http.StateClosed:
			closedConns.Add(1)
		}
	}
	srv.StartTLS()
	t.Cleanup(srv.Close)

	loopback := Policy{AllowedNetworks: []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")}}
	client, err := loopback.FingerprintClient(
		"chrome-cold-burst",
		FingerprintConfig{Profile: ProfileChromeAuto},
		WithConnectionOptions(&ConnectionOptions{TrustRootsPEM: serverTrustRootsPEM(t, srv)}),
		WithResponseHeaderTimeout(5*time.Second),
	)
	if err != nil {
		t.Fatalf("FingerprintClient: %v", err)
	}
	t.Cleanup(client.CloseIdleConnections)

	protos, err := runConcurrentBurst(client, srv.URL+"/v1/responses", burstSize)
	if err != nil {
		t.Fatalf("cold burst failed: %v", err)
	}
	for i, proto := range protos {
		if proto != "HTTP/2.0" {
			t.Fatalf("request %d proto = %q, want HTTP/2.0", i, proto)
		}
	}
	if got := newConns.Load(); got != 1 {
		t.Fatalf("cold burst opened %d connections, want 1", got)
	}
	if got := closedConns.Load(); got != 0 {
		t.Fatalf("cold burst closed %d connections, want 0", got)
	}
}

func TestProfileChromeAutoSaturatedH2MultiConnPool(t *testing.T) {
	const (
		maxStreams = 4
		burstSize  = 16
	)
	var (
		newConns    atomic.Int64
		closedConns atomic.Int64
		holdBurst   atomic.Bool
		inFlight    atomic.Int64
		releaseCh   atomic.Pointer[chan struct{}]
	)
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if holdBurst.Load() {
			ch := releaseCh.Load()
			if inFlight.Add(1) == burstSize {
				select {
				case <-*ch:
				default:
					close(*ch)
				}
			}
			select {
			case <-*ch:
			case <-time.After(3 * time.Second):
			}
		}
		w.Header().Set("X-Proto", r.Proto)
		_, _ = io.WriteString(w, "ok")
	}))
	srv.EnableHTTP2 = true
	srv.Config.HTTP2 = &http.HTTP2Config{MaxConcurrentStreams: maxStreams}
	srv.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		switch state {
		case http.StateNew:
			newConns.Add(1)
		case http.StateClosed:
			closedConns.Add(1)
		}
	}
	srv.StartTLS()
	t.Cleanup(srv.Close)

	loopback := Policy{AllowedNetworks: []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")}}
	client, err := loopback.FingerprintClient(
		"chrome-saturated",
		FingerprintConfig{Profile: ProfileChromeAuto},
		WithConnectionOptions(&ConnectionOptions{TrustRootsPEM: serverTrustRootsPEM(t, srv)}),
		WithResponseHeaderTimeout(5*time.Second),
	)
	if err != nil {
		t.Fatalf("FingerprintClient: %v", err)
	}
	t.Cleanup(client.CloseIdleConnections)

	// Warm up one connection so the client receives the server's MaxConcurrentStreams=4 SETTINGS.
	resp, err := client.Get(srv.URL + "/warmup")
	if err != nil {
		t.Fatalf("warmup GET: %v", err)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()

	// Burst 1: 16 concurrent requests under MaxConcurrentStreams=4 should scale to 4 connections total and close 0.
	ch1 := make(chan struct{})
	releaseCh.Store(&ch1)
	inFlight.Store(0)
	holdBurst.Store(true)
	protos1, err := runConcurrentBurst(client, srv.URL+"/burst1", burstSize)
	if err != nil {
		t.Fatalf("burst 1 failed: %v", err)
	}
	for i, proto := range protos1 {
		if proto != "HTTP/2.0" {
			t.Fatalf("burst 1 request %d proto = %q, want HTTP/2.0", i, proto)
		}
	}
	afterBurst1Conns := newConns.Load()
	if afterBurst1Conns != burstSize/maxStreams {
		t.Fatalf("after burst 1: new_conns = %d, want %d", afterBurst1Conns, burstSize/maxStreams)
	}
	if got := closedConns.Load(); got != 0 {
		t.Fatalf("after burst 1: closed_conns = %d, want 0", got)
	}

	// Burst 2: 16 concurrent requests should reuse all 4 pooled connections with 0 new dials and 0 closes.
	ch2 := make(chan struct{})
	releaseCh.Store(&ch2)
	inFlight.Store(0)
	protos2, err := runConcurrentBurst(client, srv.URL+"/burst2", burstSize)
	if err != nil {
		t.Fatalf("burst 2 failed: %v", err)
	}
	for i, proto := range protos2 {
		if proto != "HTTP/2.0" {
			t.Fatalf("burst 2 request %d proto = %q, want HTTP/2.0", i, proto)
		}
	}
	if got := newConns.Load() - afterBurst1Conns; got != 0 {
		t.Fatalf("burst 2 opened %d new connections, want 0", got)
	}
	if got := closedConns.Load(); got != 0 {
		t.Fatalf("after burst 2: closed_conns = %d, want 0", got)
	}
}

func TestProfileChromeAutoConcurrentHTTP11Fallback(t *testing.T) {
	const burstSize = 16
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Proto", r.Proto)
		_, _ = io.WriteString(w, "ok")
	}))
	t.Cleanup(srv.Close)

	loopback := Policy{AllowedNetworks: []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")}}
	client, err := loopback.FingerprintClient(
		"chrome-h1-concurrent",
		FingerprintConfig{Profile: ProfileChromeAuto},
		WithConnectionOptions(&ConnectionOptions{TrustRootsPEM: serverTrustRootsPEM(t, srv)}),
		WithResponseHeaderTimeout(5*time.Second),
	)
	if err != nil {
		t.Fatalf("FingerprintClient: %v", err)
	}
	t.Cleanup(client.CloseIdleConnections)

	protos, err := runConcurrentBurst(client, srv.URL+"/v1/responses", burstSize)
	if err != nil {
		t.Fatalf("concurrent HTTP/1.1 fallback burst failed: %v", err)
	}
	for i, proto := range protos {
		if proto != "HTTP/1.1" {
			t.Fatalf("request %d proto = %q, want HTTP/1.1", i, proto)
		}
	}

	// Follow-up request should continue using cached h1Host routing cleanly.
	resp, err := client.Get(srv.URL + "/v1/responses")
	if err != nil {
		t.Fatalf("follow-up GET: %v", err)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()
	if got := resp.Header.Get("X-Proto"); got != "HTTP/1.1" {
		t.Fatalf("follow-up proto = %q, want HTTP/1.1", got)
	}
}

func TestProfileChromeAutoEvictHostOnlyAffectsTargetHost(t *testing.T) {
	startH2Server := func(t *testing.T, network, addr string) (*httptest.Server, *atomic.Int64, *atomic.Int64) {
		t.Helper()
		ln, err := net.Listen(network, addr)
		if err != nil {
			t.Skipf("listen %s %s unavailable: %v", network, addr, err)
		}
		var newConns, closedConns atomic.Int64
		srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("X-Proto", r.Proto)
			_, _ = io.WriteString(w, "ok")
		}))
		srv.Listener = ln
		srv.EnableHTTP2 = true
		srv.Config.ConnState = func(_ net.Conn, state http.ConnState) {
			switch state {
			case http.StateNew:
				newConns.Add(1)
			case http.StateClosed:
				closedConns.Add(1)
			}
		}
		srv.StartTLS()
		t.Cleanup(srv.Close)
		return srv, &newConns, &closedConns
	}

	srvA, newConnsA, _ := startH2Server(t, "tcp4", "127.0.0.1:0")
	srvB, newConnsB, closedConnsB := startH2Server(t, "tcp6", "[::1]:0")

	policy := Policy{AllowedNetworks: []netip.Prefix{
		netip.MustParsePrefix("127.0.0.0/8"),
		netip.MustParsePrefix("::1/128"),
	}}
	pool := NewScopedTransportPool(policy, 8)
	t.Cleanup(pool.CloseIdleConnections)

	roots := serverTrustRootsPEM(t, srvA) + "\n" + serverTrustRootsPEM(t, srvB)
	client, err := pool.Client(
		"scope-evict",
		FingerprintConfig{Profile: ProfileChromeAuto},
		WithConnectionOptions(&ConnectionOptions{TrustRootsPEM: roots}),
		WithResponseHeaderTimeout(5*time.Second),
	)
	if err != nil {
		t.Fatalf("pool.Client: %v", err)
	}

	doGet := func(target string) {
		t.Helper()
		resp, err := client.Get(target)
		if err != nil {
			t.Fatalf("GET %s: %v", target, err)
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
		if got := resp.Header.Get("X-Proto"); got != "HTTP/2.0" {
			t.Fatalf("GET %s proto = %q, want HTTP/2.0", target, got)
		}
	}

	doGet(srvA.URL + "/one")
	doGet(srvB.URL + "/one")
	if newConnsA.Load() != 1 || newConnsB.Load() != 1 {
		t.Fatalf("initial conns: A=%d B=%d, want 1 and 1", newConnsA.Load(), newConnsB.Load())
	}

	pool.EvictHost("scope-evict", "127.0.0.1")

	doGet(srvA.URL + "/two")
	doGet(srvB.URL + "/two")
	if got := newConnsA.Load(); got != 2 {
		t.Fatalf("evicted host A new_conns = %d, want 2", got)
	}
	if got := newConnsB.Load(); got != 1 {
		t.Fatalf("unaffected host B new_conns = %d, want 1", got)
	}
	if got := closedConnsB.Load(); got != 0 {
		t.Fatalf("unaffected host B closed_conns = %d, want 0", got)
	}
}

type gatedAcceptListener struct {
	net.Listener
	onAccept func()
	gate     <-chan struct{}
	once     sync.Once
}

func (l *gatedAcceptListener) Accept() (net.Conn, error) {
	conn, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	return &gatedReadConn{Conn: conn, gate: l.gate, onRead: func() { l.once.Do(l.onAccept) }}, nil
}

type gatedReadConn struct {
	net.Conn
	gate   <-chan struct{}
	onRead func()
}

func (c *gatedReadConn) Read(b []byte) (int, error) {
	c.onRead()
	<-c.gate
	return c.Conn.Read(b)
}

func TestProfileChromeAutoWaiterCancelDoesNotAbortSharedDial(t *testing.T) {
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	dialStarted := make(chan struct{})
	releaseDial := make(chan struct{})
	var newConns atomic.Int64

	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Proto", r.Proto)
		_, _ = io.WriteString(w, "ok")
	}))
	srv.Listener = &gatedAcceptListener{
		Listener: ln,
		onAccept: func() { close(dialStarted) },
		gate:     releaseDial,
	}
	srv.EnableHTTP2 = true
	srv.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		if state == http.StateNew {
			newConns.Add(1)
		}
	}
	srv.StartTLS()
	t.Cleanup(func() {
		select {
		case <-releaseDial:
		default:
			close(releaseDial)
		}
		srv.Close()
	})

	loopback := Policy{AllowedNetworks: []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")}}
	client, err := loopback.FingerprintClient(
		"chrome-waiter-cancel",
		FingerprintConfig{Profile: ProfileChromeAuto},
		WithConnectionOptions(&ConnectionOptions{TrustRootsPEM: serverTrustRootsPEM(t, srv)}),
		WithResponseHeaderTimeout(5*time.Second),
	)
	if err != nil {
		t.Fatalf("FingerprintClient: %v", err)
	}
	t.Cleanup(client.CloseIdleConnections)

	ctxA, cancelA := context.WithCancel(context.Background())
	defer cancelA()
	errA := make(chan error, 1)
	go func() {
		req, reqErr := http.NewRequestWithContext(ctxA, http.MethodGet, srv.URL+"/a", nil)
		if reqErr != nil {
			errA <- reqErr
			return
		}
		resp, doErr := client.Do(req)
		if resp != nil {
			_ = resp.Body.Close()
		}
		errA <- doErr
	}()

	// Wait until the shared dial has reached TLS handshake on the server.
	select {
	case <-dialStarted:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for dial to start")
	}

	// Attach waiter B to the same in-flight dial.
	type result struct {
		proto string
		err   error
	}
	resB := make(chan result, 1)
	go func() {
		resp, doErr := client.Get(srv.URL + "/b")
		if doErr != nil {
			resB <- result{err: doErr}
			return
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
		resB <- result{proto: resp.Header.Get("X-Proto")}
	}()

	// Give waiter B a moment to attach to the in-flight dial call before canceling A.
	time.Sleep(25 * time.Millisecond)
	cancelA()

	// Waiter A must abort promptly with context.Canceled while the dial gate is still closed.
	select {
	case gotErr := <-errA:
		if !errors.Is(gotErr, context.Canceled) {
			t.Fatalf("waiter A error = %v, want context.Canceled", gotErr)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("waiter A did not return promptly after context cancellation")
	}

	// Release the dial; waiter B must succeed on the single shared dial.
	close(releaseDial)
	select {
	case got := <-resB:
		if got.err != nil {
			t.Fatalf("waiter B failed after waiter A canceled: %v", got.err)
		}
		if got.proto != "HTTP/2.0" {
			t.Fatalf("waiter B proto = %q, want HTTP/2.0", got.proto)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for waiter B")
	}

	if got := newConns.Load(); got != 1 {
		t.Fatalf("shared dial opened %d connections, want 1", got)
	}
}

func TestProfileChromeAutoH1FallbackNegotiatesHTTP11AgainstH2Server(t *testing.T) {
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Proto", r.Proto)
		_, _ = io.WriteString(w, "ok")
	}))
	srv.EnableHTTP2 = true
	srv.StartTLS()
	t.Cleanup(srv.Close)

	loopback := Policy{AllowedNetworks: []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")}}
	tr, err := loopback.newFingerprintTransport(
		FingerprintConfig{Profile: ProfileChromeAuto},
		clientOptions{
			connectionOptions:     &ConnectionOptions{TrustRootsPEM: serverTrustRootsPEM(t, srv)},
			responseHeaderTimeout: 5 * time.Second,
		},
	)
	if err != nil {
		t.Fatalf("newFingerprintTransport: %v", err)
	}
	t.Cleanup(tr.CloseIdleConnections)

	rt, ok := tr.base.(*chromeAutoRoundTripper)
	if !ok {
		t.Fatalf("transport base = %T, want *chromeAutoRoundTripper", tr.base)
	}
	// Simulate a host cached for HTTP/1.1 fallback when the upstream server advertises HTTP/2.
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL+"/v1/responses", nil)
	if err != nil {
		t.Fatalf("NewRequest: %v", err)
	}
	rt.markH1Host(hostPortForURL(req.URL))

	resp, err := tr.client().Do(req)
	if err != nil {
		t.Fatalf("HTTP/1.1 fallback against H2-capable server failed: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if string(body) != "ok" || resp.Header.Get("X-Proto") != "HTTP/1.1" {
		t.Fatalf("got body=%q proto=%q, want ok / HTTP/1.1", body, resp.Header.Get("X-Proto"))
	}
}

func TestHTTP1UTLSProfilesSpecAndConcurrentStreams(t *testing.T) {
	for _, tc := range []struct {
		name    string
		profile FingerprintProfile
		specFn  func() *utls.ClientHelloSpec
	}{
		{"chrome-http1", ProfileChromeHTTP1, chromeHTTP1ClientHelloSpec},
		{"antigravity-http1", ProfileAntigravityHTTP1, antigravityHTTP1ClientHelloSpec},
	} {
		t.Run(tc.name, func(t *testing.T) {
			spec := tc.specFn()
			if spec == nil {
				t.Fatal("expected non-nil ClientHelloSpec")
			}
			var alpn []string
			for _, ext := range spec.Extensions {
				if e, ok := ext.(*utls.ALPNExtension); ok {
					alpn = e.AlpnProtocols
				}
			}
			if len(alpn) != 1 || alpn[0] != "http/1.1" {
				t.Fatalf("ALPN = %v, want [http/1.1]", alpn)
			}

			srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("X-Proto", r.Proto)
				_, _ = io.WriteString(w, "ok")
			}))
			srv.EnableHTTP2 = true
			srv.StartTLS()
			t.Cleanup(srv.Close)

			loopback := Policy{AllowedNetworks: []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")}}
			client, err := loopback.FingerprintClient(
				"concurrent-"+tc.name,
				FingerprintConfig{Profile: tc.profile},
				WithConnectionOptions(&ConnectionOptions{TrustRootsPEM: serverTrustRootsPEM(t, srv)}),
				WithResponseHeaderTimeout(5*time.Second),
			)
			if err != nil {
				t.Fatalf("FingerprintClient: %v", err)
			}
			t.Cleanup(client.CloseIdleConnections)

			protos, err := runConcurrentBurst(client, srv.URL+"/stream", 16)
			if err != nil {
				t.Fatalf("concurrent HTTP/1.1 burst failed: %v", err)
			}
			for i, proto := range protos {
				if proto != "HTTP/1.1" {
					t.Fatalf("request %d proto = %q, want HTTP/1.1", i, proto)
				}
			}
		})
	}
}
