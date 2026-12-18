package egress

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	utls "github.com/refraction-networking/utls"
	"golang.org/x/net/http2"

	"github.com/tyk-swe/olp/internal/platform/httpwire"
)

func ClaudeCodeNodeClientHelloSpec() *utls.ClientHelloSpec {
	return &utls.ClientHelloSpec{
		CipherSuites: []uint16{
			utls.TLS_AES_128_GCM_SHA256,
			utls.TLS_AES_256_GCM_SHA384,
			utls.TLS_CHACHA20_POLY1305_SHA256,
			utls.TLS_ECDHE_ECDSA_WITH_AES_128_GCM_SHA256,
			utls.TLS_ECDHE_RSA_WITH_AES_128_GCM_SHA256,
			utls.TLS_ECDHE_ECDSA_WITH_AES_256_GCM_SHA384,
			utls.TLS_ECDHE_RSA_WITH_AES_256_GCM_SHA384,
			utls.TLS_ECDHE_ECDSA_WITH_CHACHA20_POLY1305_SHA256,
			utls.TLS_ECDHE_RSA_WITH_CHACHA20_POLY1305_SHA256,
			utls.TLS_ECDHE_ECDSA_WITH_AES_128_CBC_SHA,
			utls.TLS_ECDHE_RSA_WITH_AES_128_CBC_SHA,
			utls.TLS_ECDHE_ECDSA_WITH_AES_256_CBC_SHA,
			utls.TLS_ECDHE_RSA_WITH_AES_256_CBC_SHA,
			utls.TLS_RSA_WITH_AES_128_GCM_SHA256,
			utls.TLS_RSA_WITH_AES_256_GCM_SHA384,
			utls.TLS_RSA_WITH_AES_128_CBC_SHA,
			utls.TLS_RSA_WITH_AES_256_CBC_SHA,
		},
		CompressionMethods: []uint8{0},
		Extensions: []utls.TLSExtension{
			&utls.SNIExtension{},
			&utls.ExtendedMasterSecretExtension{},
			&utls.RenegotiationInfoExtension{Renegotiation: utls.RenegotiateOnceAsClient},
			&utls.SupportedCurvesExtension{Curves: []utls.CurveID{utls.X25519, utls.CurveP256, utls.CurveP384}},
			&utls.SupportedPointsExtension{SupportedPoints: []byte{0}},
			&utls.SessionTicketExtension{},
			&utls.ALPNExtension{AlpnProtocols: []string{"http/1.1"}},
			&utls.StatusRequestExtension{},
			&utls.SignatureAlgorithmsExtension{SupportedSignatureAlgorithms: []utls.SignatureScheme{
				utls.ECDSAWithP256AndSHA256,
				utls.PSSWithSHA256,
				utls.PKCS1WithSHA256,
				utls.ECDSAWithP384AndSHA384,
				utls.PSSWithSHA384,
				utls.PKCS1WithSHA384,
				utls.PSSWithSHA512,
				utls.PKCS1WithSHA512,
				utls.PKCS1WithSHA1,
			}},
			&utls.SCTExtension{},
			&utls.KeyShareExtension{KeyShares: []utls.KeyShare{{Group: utls.X25519}}},
			&utls.PSKKeyExchangeModesExtension{Modes: []uint8{utls.PskModeDHE}},
			&utls.SupportedVersionsExtension{Versions: []uint16{utls.VersionTLS13, utls.VersionTLS12}},
			&utls.UtlsPaddingExtension{GetPaddingLen: utls.BoringPaddingStyle},
			// RFC 8446 4.2.11 requires pre_shared_key to be the last extension.
			&utls.UtlsPreSharedKeyExtension{},
		},
	}
}

func chromeHTTP1ClientHelloSpec() *utls.ClientHelloSpec {
	spec, err := utls.UTLSIdToSpec(utls.HelloChrome_Auto)
	if err != nil {
		return nil
	}
	for _, ext := range spec.Extensions {
		if alpn, ok := ext.(*utls.ALPNExtension); ok {
			alpn.AlpnProtocols = []string{"http/1.1"}
		}
	}
	return &spec
}

func dialUTLS(
	ctx context.Context,
	prep preparedConnection,
	network, address string,
	sessions utls.ClientSessionCache,
	helloID utls.ClientHelloID,
	specFn func() *utls.ClientHelloSpec,
) (*utls.UConn, error) {
	ctx, release := connectionRequestContext(ctx)
	defer release()
	raw, err := prep.dialer.DialContext(ctx, network, address)
	if err != nil {
		return nil, err
	}
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		_ = raw.Close()
		return nil, errors.New("provider TLS address is invalid")
	}
	tlsCfg := &utls.Config{
		MinVersion:                         utls.VersionTLS12,
		ServerName:                         host,
		RootCAs:                            prep.roots,
		ClientSessionCache:                 sessions,
		OmitEmptyPsk:                       true,
		PreferSkipResumptionOnNilExtension: true,
	}
	if prep.certificate != nil {
		tlsCfg.Certificates = []utls.Certificate{{
			Certificate: prep.certificate.Certificate,
			PrivateKey:  prep.certificate.PrivateKey,
			Leaf:        prep.certificate.Leaf,
		}}
	}
	uconn := utls.UClient(raw, tlsCfg, helloID)
	if specFn != nil {
		spec := specFn()
		if spec == nil {
			_ = uconn.Close()
			return nil, errors.New("egress: build uTLS preset failed")
		}
		if err := uconn.ApplyPreset(spec); err != nil {
			_ = uconn.Close()
			return nil, fmt.Errorf("egress: apply uTLS preset: %w", err)
		}
	}
	handshakeCtx, cancel := context.WithTimeout(ctx, prep.tlsTimeout)
	defer cancel()
	if err := uconn.HandshakeContext(handshakeCtx); err != nil {
		_ = uconn.Close()
		return nil, err
	}
	return uconn, nil
}

type preDialedConnKey struct{}

type preDialedConn struct {
	conn atomic.Pointer[utls.UConn]
}

type chromeAutoRoundTripper struct {
	prep     preparedConnection
	cfg      FingerprintConfig
	sessions utls.ClientSessionCache
	plain    *http.Transport
	h1       *http.Transport
	h2       *http2.Transport

	mu      sync.Mutex
	h2Conns map[string]*http2.ClientConn
	h1Hosts map[string]bool
}

func newChromeAutoRoundTripper(prep preparedConnection, cfg FingerprintConfig, sessions utls.ClientSessionCache) *chromeAutoRoundTripper {
	plain := baseHTTPTransport(prep, cfg, false)
	plain.DialContext = wrapOrderedDial(prep.dialer.DialContext, cfg.HeaderOrder)
	h1 := baseHTTPTransport(prep, cfg, false)
	h1.TLSNextProto = map[string]func(string, *tls.Conn) http.RoundTripper{}
	h2 := &http2.Transport{
		DisableCompression: cfg.DisableCompression,
		IdleConnTimeout:    milliseconds(prep.options.IdleConnTimeoutMS, 90*time.Second),
	}
	rt := &chromeAutoRoundTripper{
		prep:     prep,
		cfg:      cfg,
		sessions: sessions,
		plain:    plain,
		h1:       h1,
		h2:       h2,
		h2Conns:  make(map[string]*http2.ClientConn),
		h1Hosts:  make(map[string]bool),
	}
	h1.DialTLSContext = func(ctx context.Context, network, address string) (net.Conn, error) {
		if holder, ok := ctx.Value(preDialedConnKey{}).(*preDialedConn); ok && holder != nil {
			if pre := holder.conn.Swap(nil); pre != nil {
				return httpwire.NewOrderedRequestConn(pre, cfg.HeaderOrder), nil
			}
		}
		uconn, err := dialUTLS(ctx, prep, network, address, sessions, utls.HelloChrome_Auto, nil)
		if err != nil {
			return nil, err
		}
		if proto := uconn.ConnectionState().NegotiatedProtocol; proto != "" && proto != "http/1.1" {
			_ = uconn.Close()
			rt.dropH1Host(address)
			return nil, fmt.Errorf("egress: unexpected ALPN %q on HTTP/1.1 transport", proto)
		}
		return httpwire.NewOrderedRequestConn(uconn, cfg.HeaderOrder), nil
	}
	return rt
}

func (t *chromeAutoRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	if strings.EqualFold(req.URL.Scheme, "http") {
		return t.plain.RoundTrip(req)
	}
	addr := hostPortForURL(req.URL)
	if !req.Close {
		if cc := t.cachedH2Conn(addr); cc != nil {
			resp, err := t.roundTripH2(cc, req)
			if err == nil {
				return resp, nil
			}
			t.handleH2Error(addr, cc, true)
			return nil, err
		}
		if t.isH1Host(addr) {
			return t.h1.RoundTrip(req)
		}
	}
	uconn, err := dialUTLS(req.Context(), t.prep, "tcp", addr, t.sessions, utls.HelloChrome_Auto, nil)
	if err != nil {
		return nil, err
	}
	return t.roundTripConn(req, addr, uconn)
}

func (t *chromeAutoRoundTripper) roundTripH2(cc *http2.ClientConn, req *http.Request) (*http.Response, error) {
	timeout := t.prep.responseHeaderTimeout
	if timeout <= 0 {
		return cc.RoundTrip(req)
	}
	ctx, cancel := context.WithCancel(req.Context())
	var (
		mu       sync.Mutex
		done     bool
		timedOut bool
		timer    *time.Timer
	)
	traceCtx := httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{
		WroteRequest: func(info httptrace.WroteRequestInfo) {
			if info.Err != nil {
				return
			}
			mu.Lock()
			if !done && timer == nil {
				timer = time.AfterFunc(timeout, func() {
					mu.Lock()
					if done {
						mu.Unlock()
						return
					}
					done = true
					timedOut = true
					mu.Unlock()
					cancel()
				})
			}
			mu.Unlock()
		},
	})
	resp, err := cc.RoundTrip(req.WithContext(traceCtx))
	mu.Lock()
	alreadyTimedOut := timedOut
	done = true
	activeTimer := timer
	mu.Unlock()
	if activeTimer != nil {
		activeTimer.Stop()
	}
	if err != nil {
		cancel()
		if alreadyTimedOut && req.Context().Err() == nil {
			return nil, context.DeadlineExceeded
		}
		return nil, err
	}
	if alreadyTimedOut {
		_ = resp.Body.Close()
		cancel()
		if req.Context().Err() == nil {
			return nil, context.DeadlineExceeded
		}
		return nil, req.Context().Err()
	}
	resp.Body = &closingBody{ReadCloser: resp.Body, closeFn: func() error { cancel(); return nil }}
	return resp, nil
}

func (t *chromeAutoRoundTripper) roundTripConn(req *http.Request, addr string, uconn *utls.UConn) (*http.Response, error) {
	switch proto := uconn.ConnectionState().NegotiatedProtocol; proto {
	case "h2":
		cc, err := t.h2.NewClientConn(uconn)
		if err != nil {
			_ = uconn.Close()
			return nil, fmt.Errorf("egress: initialize HTTP/2 connection: %w", err)
		}
		if !req.Close {
			t.storeH2Conn(addr, cc)
		}
		resp, err := t.roundTripH2(cc, req)
		if err != nil {
			t.handleH2Error(addr, cc, !req.Close)
			return nil, err
		}
		if req.Close {
			resp.Body = &closingBody{ReadCloser: resp.Body, closeFn: cc.Close}
		}
		return resp, nil
	case "", "http/1.1":
		if !req.Close {
			t.markH1Host(addr)
		}
		holder := &preDialedConn{}
		holder.conn.Store(uconn)
		defer func() {
			if unused := holder.conn.Swap(nil); unused != nil {
				_ = unused.Close()
			}
		}()
		reqWithConn := req.WithContext(context.WithValue(req.Context(), preDialedConnKey{}, holder))
		return t.h1.RoundTrip(reqWithConn)
	default:
		_ = uconn.Close()
		return nil, fmt.Errorf("egress: unsupported negotiated protocol %q", proto)
	}
}

func (t *chromeAutoRoundTripper) isH1Host(addr string) bool {
	t.mu.Lock()
	ok := t.h1Hosts[addr]
	t.mu.Unlock()
	return ok
}

func (t *chromeAutoRoundTripper) markH1Host(addr string) {
	t.mu.Lock()
	t.h1Hosts[addr] = true
	t.mu.Unlock()
}

func (t *chromeAutoRoundTripper) dropH1Host(addr string) {
	t.mu.Lock()
	delete(t.h1Hosts, addr)
	t.mu.Unlock()
}

func (t *chromeAutoRoundTripper) cachedH2Conn(addr string) *http2.ClientConn {
	t.mu.Lock()
	cc := t.h2Conns[addr]
	if cc == nil {
		t.mu.Unlock()
		return nil
	}
	if !cc.CanTakeNewRequest() {
		delete(t.h2Conns, addr)
		t.mu.Unlock()
		go func() { _ = cc.Shutdown(context.Background()) }()
		return nil
	}
	t.mu.Unlock()
	return cc
}

func (t *chromeAutoRoundTripper) storeH2Conn(addr string, cc *http2.ClientConn) {
	t.mu.Lock()
	previous := t.h2Conns[addr]
	t.h2Conns[addr] = cc
	t.mu.Unlock()
	if previous != nil && previous != cc {
		go func() { _ = previous.Shutdown(context.Background()) }()
	}
}

func (t *chromeAutoRoundTripper) handleH2Error(addr string, cc *http2.ClientConn, shared bool) {
	if !shared {
		_ = cc.Close()
		return
	}
	if cc.CanTakeNewRequest() {
		return
	}
	t.mu.Lock()
	if t.h2Conns[addr] == cc {
		delete(t.h2Conns, addr)
	}
	t.mu.Unlock()
	go func() { _ = cc.Shutdown(context.Background()) }()
}

func (t *chromeAutoRoundTripper) evictHost(host string) {
	t.plain.CloseIdleConnections()
	t.h1.CloseIdleConnections()
	var evicted []*http2.ClientConn
	t.mu.Lock()
	for addr, cc := range t.h2Conns {
		if host == "" || normalizeHost(addr) == host {
			evicted = append(evicted, cc)
			delete(t.h2Conns, addr)
		}
	}
	for addr := range t.h1Hosts {
		if host == "" || normalizeHost(addr) == host {
			delete(t.h1Hosts, addr)
		}
	}
	t.mu.Unlock()
	for _, cc := range evicted {
		go func(conn *http2.ClientConn) { _ = conn.Shutdown(context.Background()) }(cc)
	}
}

func (t *chromeAutoRoundTripper) CloseIdleConnections() {
	t.evictHost("")
}

type closingBody struct {
	io.ReadCloser
	closeFn func() error
	once    sync.Once
	err     error
}

func (b *closingBody) Close() error {
	b.once.Do(func() {
		var bodyErr error
		if b.ReadCloser != nil {
			bodyErr = b.ReadCloser.Close()
		}
		b.err = joinClose(bodyErr, b.closeFn)
	})
	return b.err
}

func joinClose(bodyErr error, closeFn func() error) error {
	var connErr error
	if closeFn != nil {
		connErr = closeFn()
		if errors.Is(connErr, net.ErrClosed) {
			connErr = nil
		}
	}
	return errors.Join(bodyErr, connErr)
}

type scopedSessionCache struct {
	mu    sync.Mutex
	inner utls.ClientSessionCache
	hosts map[string]map[string]struct{}
}

func newScopedSessionCache(capacity int) *scopedSessionCache {
	return &scopedSessionCache{
		inner: utls.NewLRUClientSessionCache(capacity),
		hosts: make(map[string]map[string]struct{}),
	}
}

func (c *scopedSessionCache) Get(sessionKey string) (*utls.ClientSessionState, bool) {
	return c.inner.Get(sessionKey)
}

func (c *scopedSessionCache) Put(sessionKey string, cs *utls.ClientSessionState) {
	c.mu.Lock()
	host := normalizeHost(sessionKey)
	if cs == nil {
		if keys, ok := c.hosts[host]; ok {
			delete(keys, sessionKey)
			if len(keys) == 0 {
				delete(c.hosts, host)
			}
		}
	} else {
		keys, ok := c.hosts[host]
		if !ok {
			keys = make(map[string]struct{})
			c.hosts[host] = keys
		}
		keys[sessionKey] = struct{}{}
	}
	c.mu.Unlock()
	c.inner.Put(sessionKey, cs)
}

func (c *scopedSessionCache) ClearHost(host string) {
	target := normalizeHost(host)
	c.mu.Lock()
	var keys []string
	if target == "" {
		for _, hostKeys := range c.hosts {
			for key := range hostKeys {
				keys = append(keys, key)
			}
		}
		c.hosts = make(map[string]map[string]struct{})
	} else if hostKeys, ok := c.hosts[target]; ok {
		for key := range hostKeys {
			keys = append(keys, key)
		}
		delete(c.hosts, target)
	}
	c.mu.Unlock()
	for _, key := range keys {
		c.inner.Put(key, nil)
	}
}

func normalizeHost(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	if host, _, err := net.SplitHostPort(trimmed); err == nil {
		trimmed = host
	}
	return strings.ToLower(strings.Trim(trimmed, "[]"))
}

func hostPortForURL(u *url.URL) string {
	host := u.Hostname()
	port := u.Port()
	if port == "" {
		port = "443"
	}
	return net.JoinHostPort(host, port)
}
