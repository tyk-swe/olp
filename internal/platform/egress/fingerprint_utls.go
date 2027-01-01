package egress

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	utls "github.com/refraction-networking/utls"
	"golang.org/x/net/http2"

	"github.com/tyk-swe/olp/internal/domain/ptr"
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

func antigravityHTTP1ClientHelloSpec() *utls.ClientHelloSpec {
	return chromeHTTP1ClientHelloSpec()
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

type h2DialCall struct {
	done      chan struct{}
	err       error
	isH1      bool
	preDialed *preDialedConn
	waiters   int
	completed bool
}

type chromeAutoRoundTripper struct {
	prep     preparedConnection
	cfg      FingerprintConfig
	sessions utls.ClientSessionCache
	plain    *http.Transport
	h1       *http.Transport
	h2       *http2.Transport

	mu      sync.Mutex
	h2Conns map[string][]*http2.ClientConn
	h2Dials map[string]*h2DialCall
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
		h2Conns:  make(map[string][]*http2.ClientConn),
		h2Dials:  make(map[string]*h2DialCall),
		h1Hosts:  make(map[string]bool),
	}
	h1.DialTLSContext = func(ctx context.Context, network, address string) (net.Conn, error) {
		if holder, ok := ctx.Value(preDialedConnKey{}).(*preDialedConn); ok && holder != nil {
			if pre := holder.conn.Swap(nil); pre != nil {
				return httpwire.NewOrderedRequestConn(pre, cfg.HeaderOrder), nil
			}
		}
		uconn, err := dialUTLS(ctx, prep, network, address, sessions, utls.HelloCustom, chromeHTTP1ClientHelloSpec)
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
	if req.Close {
		uconn, err := dialUTLS(req.Context(), t.prep, "tcp", addr, t.sessions, utls.HelloChrome_Auto, nil)
		if err != nil {
			return nil, err
		}
		return t.roundTripConn(req, addr, uconn)
	}
	refusedRetries := 0
	for {
		if err := req.Context().Err(); err != nil {
			return nil, err
		}
		cc, isH1, call := t.acquireH2ConnOrDial(addr)
		if cc != nil {
			resp, err := t.roundTripH2(cc, req)
			if err == nil {
				return resp, nil
			}
			t.handleH2Error(addr, cc, true)
			if refusedRetries < 5 {
				if nextReq, ok := retryableH2Error(req, err); ok {
					refusedRetries++
					req = nextReq
					timer := time.NewTimer(time.Duration(refusedRetries) * time.Millisecond)
					select {
					case <-timer.C:
					case <-req.Context().Done():
						timer.Stop()
						return nil, req.Context().Err()
					}
					continue
				}
			}
			return nil, err
		}
		if isH1 {
			return t.h1.RoundTrip(req)
		}
		select {
		case <-call.done:
			var preDialed *utls.UConn
			if call.isH1 && call.preDialed != nil {
				preDialed = call.preDialed.conn.Swap(nil)
			}
			t.releaseDialWaiter(call)
			if call.err != nil {
				return nil, call.err
			}
			if call.isH1 {
				if preDialed != nil {
					return t.roundTripPreDialedH1(req, preDialed)
				}
				return t.h1.RoundTrip(req)
			}
		case <-req.Context().Done():
			t.releaseDialWaiter(call)
			return nil, req.Context().Err()
		}
	}
}

func retryableH2Error(req *http.Request, err error) (*http.Request, bool) {
	if err == nil {
		return nil, false
	}
	// http2.ClientConn.RoundTrip can return errClientConnUnusable before writing
	// any request bytes (e.g. when a peer's initial SETTINGS frame lowers
	// MaxConcurrentStreams after ReserveNewRequest). Safe to retry directly.
	if err.Error() == "http2: client conn not usable" {
		return req, true
	}
	retryable := err.Error() == "http2: Transport received Server's graceful shutdown GOAWAY"
	if !retryable {
		var streamErr http2.StreamError
		retryable = errors.As(err, &streamErr) && streamErr.Code == http2.ErrCodeRefusedStream
	}
	if !retryable {
		return nil, false
	}
	if req.Body == nil || req.Body == http.NoBody {
		return req, true
	}
	if req.GetBody == nil {
		return nil, false
	}
	body, getErr := req.GetBody()
	if getErr != nil {
		return nil, false
	}
	cloned := req.Clone(req.Context())
	cloned.Body = body
	return cloned, true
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
		return t.roundTripPreDialedH1(req, uconn)
	default:
		_ = uconn.Close()
		return nil, fmt.Errorf("egress: unsupported negotiated protocol %q", proto)
	}
}

func (t *chromeAutoRoundTripper) roundTripPreDialedH1(req *http.Request, uconn *utls.UConn) (*http.Response, error) {
	holder := &preDialedConn{}
	holder.conn.Store(uconn)
	defer func() {
		if unused := holder.conn.Swap(nil); unused != nil {
			_ = unused.Close()
		}
	}()
	reqWithConn := req.WithContext(context.WithValue(req.Context(), preDialedConnKey{}, holder))
	return t.h1.RoundTrip(reqWithConn)
}

func (t *chromeAutoRoundTripper) dialTimeout() time.Duration {
	timeout := t.prep.dialer.connectTimeout + t.prep.tlsTimeout
	if timeout <= 0 {
		return 10 * time.Second
	}
	return timeout
}

func (t *chromeAutoRoundTripper) maxH2ConnsPerHost() int {
	if t.prep.options != nil {
		return ptr.Or(t.prep.options.MaxConnsPerHost, 512)
	}
	return 512
}

func (t *chromeAutoRoundTripper) acquireH2ConnOrDial(addr string) (*http2.ClientConn, bool, *h2DialCall) {
	t.mu.Lock()
	selected, stale := t.cachedH2ConnLocked(addr)
	if selected != nil {
		t.mu.Unlock()
		shutdownH2Conns(stale)
		return selected, false, nil
	}
	if t.h1Hosts[addr] {
		t.mu.Unlock()
		shutdownH2Conns(stale)
		return nil, true, nil
	}
	call := t.h2Dials[addr]
	startDial := false
	if call == nil {
		call = &h2DialCall{done: make(chan struct{})}
		t.h2Dials[addr] = call
		startDial = true
	}
	call.waiters++
	t.mu.Unlock()

	shutdownH2Conns(stale)
	if startDial {
		go t.runH2Dial(addr, call)
	}
	return nil, false, call
}

func (t *chromeAutoRoundTripper) runH2Dial(addr string, call *h2DialCall) {
	dialCtx, cancel := context.WithTimeout(context.Background(), t.dialTimeout())
	defer cancel()

	uconn, err := dialUTLS(dialCtx, t.prep, "tcp", addr, t.sessions, utls.HelloChrome_Auto, nil)
	if err != nil {
		t.finishH2DialError(addr, call, err)
		return
	}

	switch proto := uconn.ConnectionState().NegotiatedProtocol; proto {
	case "h2":
		cc, err := t.h2.NewClientConn(uconn)
		if err != nil {
			_ = uconn.Close()
			t.finishH2DialError(addr, call, fmt.Errorf("egress: initialize HTTP/2 connection: %w", err))
			return
		}
		var evicted []*http2.ClientConn
		t.mu.Lock()
		active := t.h2Dials[addr] == call
		if active {
			delete(t.h2Dials, addr)
			evicted = t.storeH2ConnLocked(addr, cc)
		} else {
			evicted = []*http2.ClientConn{cc}
		}
		call.completed = true
		t.mu.Unlock()
		close(call.done)
		shutdownH2Conns(evicted)
	case "", "http/1.1":
		var closeConn *utls.UConn
		t.mu.Lock()
		active := t.h2Dials[addr] == call
		if active {
			delete(t.h2Dials, addr)
			t.h1Hosts[addr] = true
			call.isH1 = true
			if call.waiters > 0 {
				holder := &preDialedConn{}
				holder.conn.Store(uconn)
				call.preDialed = holder
			} else {
				closeConn = uconn
			}
		} else {
			closeConn = uconn
		}
		call.completed = true
		t.mu.Unlock()
		if closeConn != nil {
			_ = closeConn.Close()
		}
		close(call.done)
	default:
		_ = uconn.Close()
		t.finishH2DialError(addr, call, fmt.Errorf("egress: unsupported negotiated protocol %q", proto))
	}
}

func (t *chromeAutoRoundTripper) finishH2DialError(addr string, call *h2DialCall, err error) {
	t.mu.Lock()
	if t.h2Dials[addr] == call {
		delete(t.h2Dials, addr)
	}
	call.err = err
	call.completed = true
	t.mu.Unlock()
	close(call.done)
}

func (t *chromeAutoRoundTripper) releaseDialWaiter(call *h2DialCall) {
	var orphan *utls.UConn
	t.mu.Lock()
	call.waiters--
	if call.waiters == 0 && call.completed && call.preDialed != nil {
		orphan = call.preDialed.conn.Swap(nil)
	}
	t.mu.Unlock()
	if orphan != nil {
		_ = orphan.Close()
	}
}

func shutdownH2Conns(conns []*http2.ClientConn) {
	for _, cc := range conns {
		go func(conn *http2.ClientConn) { _ = conn.Shutdown(context.Background()) }(cc)
	}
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

func (t *chromeAutoRoundTripper) cachedH2ConnLocked(addr string) (*http2.ClientConn, []*http2.ClientConn) {
	conns := t.h2Conns[addr]
	if len(conns) == 0 {
		return nil, nil
	}
	var (
		selected *http2.ClientConn
		stale    []*http2.ClientConn
		kept     = conns[:0]
		knownMax uint32
	)
	for i, cc := range conns {
		st := cc.State()
		if st.Closed || st.Closing {
			stale = append(stale, cc)
			continue
		}
		kept = append(kept, cc)
		if st.MaxConcurrentStreams > 0 && (knownMax == 0 || st.MaxConcurrentStreams < knownMax) {
			knownMax = st.MaxConcurrentStreams
		}
		if knownMax > 0 && (st.MaxConcurrentStreams == 0 || st.MaxConcurrentStreams > knownMax) &&
			st.StreamsActive+st.StreamsReserved+st.StreamsPending >= int(knownMax) {
			continue
		}
		if cc.ReserveNewRequest() {
			selected = cc
			kept = append(kept, conns[i+1:]...)
			break
		}
	}
	if len(kept) == 0 {
		delete(t.h2Conns, addr)
	} else {
		clear(conns[len(kept):])
		t.h2Conns[addr] = kept
	}
	return selected, stale
}

func (t *chromeAutoRoundTripper) storeH2Conn(addr string, cc *http2.ClientConn) {
	t.mu.Lock()
	evicted := t.storeH2ConnLocked(addr, cc)
	t.mu.Unlock()
	shutdownH2Conns(evicted)
}

func (t *chromeAutoRoundTripper) storeH2ConnLocked(addr string, cc *http2.ClientConn) []*http2.ClientConn {
	conns := t.h2Conns[addr]
	var (
		evicted []*http2.ClientConn
		kept    = conns[:0]
		present bool
	)
	for _, existing := range conns {
		if existing == cc {
			present = true
			kept = append(kept, existing)
			continue
		}
		st := existing.State()
		if st.Closed || st.Closing {
			evicted = append(evicted, existing)
			continue
		}
		kept = append(kept, existing)
	}
	clear(conns[len(kept):])
	if !present {
		maxConns := t.maxH2ConnsPerHost()
		for len(kept) >= maxConns {
			evictIdx := 0
			for i, candidate := range kept {
				st := candidate.State()
				if st.StreamsActive == 0 && st.StreamsReserved == 0 {
					evictIdx = i
					break
				}
			}
			evicted = append(evicted, kept[evictIdx])
			kept = slices.Delete(kept, evictIdx, evictIdx+1)
		}
		kept = append(kept, cc)
	}
	t.h2Conns[addr] = kept
	return evicted
}

func (t *chromeAutoRoundTripper) handleH2Error(addr string, cc *http2.ClientConn, shared bool) {
	if !shared {
		_ = cc.Close()
		return
	}
	st := cc.State()
	if !st.Closed && !st.Closing {
		return
	}
	removed := false
	t.mu.Lock()
	conns := t.h2Conns[addr]
	for i, existing := range conns {
		if existing == cc {
			conns = slices.Delete(conns, i, i+1)
			removed = true
			break
		}
	}
	if removed {
		if len(conns) == 0 {
			delete(t.h2Conns, addr)
		} else {
			t.h2Conns[addr] = conns
		}
	}
	t.mu.Unlock()
	if removed {
		go func() { _ = cc.Shutdown(context.Background()) }()
	}
}

func (t *chromeAutoRoundTripper) evictHost(host string) {
	t.plain.CloseIdleConnections()
	t.h1.CloseIdleConnections()
	var evicted []*http2.ClientConn
	t.mu.Lock()
	for addr, conns := range t.h2Conns {
		if host == "" || normalizeHost(addr) == host {
			evicted = append(evicted, conns...)
			delete(t.h2Conns, addr)
		}
	}
	for addr := range t.h2Dials {
		if host == "" || normalizeHost(addr) == host {
			delete(t.h2Dials, addr)
		}
	}
	for addr := range t.h1Hosts {
		if host == "" || normalizeHost(addr) == host {
			delete(t.h1Hosts, addr)
		}
	}
	t.mu.Unlock()
	shutdownH2Conns(evicted)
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
			keys = slices.AppendSeq(keys, maps.Keys(hostKeys))
		}
		c.hosts = make(map[string]map[string]struct{})
	} else if hostKeys, ok := c.hosts[target]; ok {
		keys = slices.AppendSeq(keys, maps.Keys(hostKeys))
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
