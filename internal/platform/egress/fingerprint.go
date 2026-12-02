package egress

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"sync/atomic"
	"time"

	utls "github.com/refraction-networking/utls"

	"github.com/tyk-swe/olp/internal/domain/ptr"
	"github.com/tyk-swe/olp/internal/platform/httpwire"
)

type FingerprintProfile string

const (
	ProfileDefault           FingerprintProfile = ""
	ProfileClaudeCodeNodeTLS FingerprintProfile = "claude-code-node-tls"
	ProfileChromeAuto        FingerprintProfile = "chrome-auto"
	ProfileHTTP1Strict       FingerprintProfile = "http1-strict"
)

func (p FingerprintProfile) Valid() bool {
	switch p {
	case ProfileDefault, ProfileClaudeCodeNodeTLS, ProfileChromeAuto, ProfileHTTP1Strict:
		return true
	default:
		return false
	}
}

type FingerprintConfig struct {
	Profile            FingerprintProfile
	HeaderOrder        httpwire.RequestHeaderOrder
	HeaderOrderKey     string
	DisableCompression bool
	RawRedirects       bool
}

const defaultSessionCacheCapacity = 32

type preparedConnection struct {
	policy                Policy
	dialer                connectionDialer
	roots                 *x509.CertPool
	certificate           *tls.Certificate
	options               *ConnectionOptions
	responseHeaderTimeout time.Duration
	tlsTimeout            time.Duration
}

func (p Policy) prepareConnection(options *ConnectionOptions, secret []byte, defaultResponseHeaderTimeout time.Duration) (preparedConnection, error) {
	if err := p.ValidateConnection(options); err != nil {
		return preparedConnection{}, err
	}
	if defaultResponseHeaderTimeout < 0 {
		return preparedConnection{}, errors.New("default response header timeout must not be negative")
	}
	if options == nil {
		options = &ConnectionOptions{}
	}
	if options.CredentialID != "" && len(secret) == 0 {
		return preparedConnection{}, errors.New("network credential could not be resolved")
	}
	credentials, certificate, err := parseConnectionSecret(secret)
	if err != nil {
		return preparedConnection{}, err
	}
	credentials.ClientCertificatePEM = ""
	credentials.ClientKeyPEM = ""
	if credentials.ProxyUsername != "" && options.ProxyURL == "" {
		return preparedConnection{}, errors.New("proxy credentials require a configured proxy")
	}
	var roots *x509.CertPool
	if options.TrustRootsPEM != "" {
		roots, err = connectionRoots(options.TrustRootsPEM)
		if err != nil {
			return preparedConnection{}, err
		}
	}
	tlsConfig := &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: roots}
	if certificate != nil {
		tlsConfig.Certificates = []tls.Certificate{*certificate}
	}
	connectTimeout := milliseconds(options.ConnectTimeoutMS, 5*time.Second)
	tlsTimeout := milliseconds(options.TLSHandshakeTimeoutMS, 5*time.Second)
	policy := Policy{
		AllowedNetworks: append([]netip.Prefix(nil), p.AllowedNetworks...),
		PlainHTTPHosts:  append([]string(nil), p.PlainHTTPHosts...),
	}
	dial := connectionDialer{
		policy:         policy,
		targetPolicy:   policy,
		connectTimeout: connectTimeout,
		tlsTimeout:     tlsTimeout,
		roots:          roots,
		credentials:    credentials,
		targetTLS:      tlsConfig,
	}
	if options.ProxyURL != "" {
		dial.proxy, err = policy.connectionProxy(options.ProxyURL)
		if err != nil {
			return preparedConnection{}, err
		}
		if dial.proxy.Scheme == "socks5" && credentials.ProxyUsername != "" && (len(credentials.ProxyUsername) > 255 || len(credentials.ProxyPassword) < 1 || len(credentials.ProxyPassword) > 255) {
			return preparedConnection{}, errors.New("SOCKS5 username and password must each contain 1 to 255 bytes")
		}
	}
	return preparedConnection{
		policy:                policy,
		dialer:                dial,
		roots:                 roots,
		certificate:           certificate,
		options:               options,
		responseHeaderTimeout: milliseconds(options.ResponseHeaderTimeoutMS, defaultResponseHeaderTimeout),
		tlsTimeout:            tlsTimeout,
	}, nil
}

type fingerprintTransport struct {
	policy       Policy
	base         http.RoundTripper
	rawRedirects bool
	sessions     *scopedSessionCache
	evictHostFn  func(host string)
	closeIdleFn  func()
	retired      atomic.Bool
}

func (p Policy) newFingerprintTransport(cfg FingerprintConfig, opts clientOptions) (*fingerprintTransport, error) {
	if !cfg.Profile.Valid() {
		return nil, fmt.Errorf("egress: unknown fingerprint profile %q", cfg.Profile)
	}
	prep, err := p.prepareConnection(opts.connectionOptions, opts.secret, opts.responseHeaderTimeout)
	if err != nil {
		return nil, err
	}
	cacheCap := opts.sessionCacheCapacity
	if cacheCap <= 0 {
		cacheCap = defaultSessionCacheCapacity
	}
	switch cfg.Profile {
	case ProfileClaudeCodeNodeTLS:
		return buildClaudeCodeNodeTransport(prep, cfg, cacheCap), nil
	case ProfileChromeAuto:
		return buildChromeAutoTransport(prep, cfg, cacheCap), nil
	case ProfileHTTP1Strict:
		return buildHTTP1StrictTransport(prep, cfg), nil
	default:
		return buildDefaultFingerprintTransport(prep, cfg), nil
	}
}

func buildDefaultFingerprintTransport(prep preparedConnection, cfg FingerprintConfig) *fingerprintTransport {
	tr := baseHTTPTransport(prep, cfg, true)
	tr.DialContext = wrapOrderedDial(prep.dialer.DialContext, cfg.HeaderOrder)
	tr.DialTLSContext = wrapOrderedDial(prep.dialer.DialTLSContext, cfg.HeaderOrder)
	return &fingerprintTransport{
		policy:       prep.policy,
		base:         tr,
		rawRedirects: cfg.RawRedirects,
		evictHostFn:  func(string) { tr.CloseIdleConnections() },
		closeIdleFn:  tr.CloseIdleConnections,
	}
}

func buildHTTP1StrictTransport(prep preparedConnection, cfg FingerprintConfig) *fingerprintTransport {
	tr := baseHTTPTransport(prep, cfg, false)
	tr.TLSNextProto = map[string]func(string, *tls.Conn) http.RoundTripper{}
	tr.DialContext = wrapOrderedDial(prep.dialer.DialContext, cfg.HeaderOrder)
	tr.DialTLSContext = wrapOrderedDial(prep.dialer.DialTLSContext, cfg.HeaderOrder)
	return &fingerprintTransport{
		policy:       prep.policy,
		base:         tr,
		rawRedirects: cfg.RawRedirects,
		evictHostFn:  func(string) { tr.CloseIdleConnections() },
		closeIdleFn:  tr.CloseIdleConnections,
	}
}

func buildClaudeCodeNodeTransport(prep preparedConnection, cfg FingerprintConfig, sessionCap int) *fingerprintTransport {
	sessions := newScopedSessionCache(sessionCap)
	tr := baseHTTPTransport(prep, cfg, false)
	tr.TLSNextProto = map[string]func(string, *tls.Conn) http.RoundTripper{}
	tr.DialContext = wrapOrderedDial(prep.dialer.DialContext, cfg.HeaderOrder)
	tr.DialTLSContext = func(ctx context.Context, network, address string) (net.Conn, error) {
		uconn, err := dialUTLS(ctx, prep, network, address, sessions, utls.HelloCustom, ClaudeCodeNodeClientHelloSpec)
		if err != nil {
			return nil, err
		}
		return httpwire.NewOrderedRequestConn(uconn, cfg.HeaderOrder), nil
	}
	return &fingerprintTransport{
		policy:       prep.policy,
		base:         tr,
		rawRedirects: cfg.RawRedirects,
		sessions:     sessions,
		evictHostFn: func(host string) {
			sessions.ClearHost(host)
			tr.CloseIdleConnections()
		},
		closeIdleFn: tr.CloseIdleConnections,
	}
}

func buildChromeAutoTransport(prep preparedConnection, cfg FingerprintConfig, sessionCap int) *fingerprintTransport {
	sessions := newScopedSessionCache(sessionCap)
	rt := newChromeAutoRoundTripper(prep, cfg, sessions)
	return &fingerprintTransport{
		policy:       prep.policy,
		base:         rt,
		rawRedirects: cfg.RawRedirects,
		sessions:     sessions,
		evictHostFn: func(host string) {
			sessions.ClearHost(host)
			rt.evictHost(host)
		},
		closeIdleFn: rt.CloseIdleConnections,
	}
}

func baseHTTPTransport(prep preparedConnection, cfg FingerprintConfig, attemptH2 bool) *http.Transport {
	return &http.Transport{
		Proxy:                  nil,
		TLSClientConfig:        prep.dialer.targetTLS,
		TLSHandshakeTimeout:    prep.tlsTimeout,
		ResponseHeaderTimeout:  prep.responseHeaderTimeout,
		ExpectContinueTimeout:  time.Second,
		MaxResponseHeaderBytes: 32 << 10,
		IdleConnTimeout:        milliseconds(prep.options.IdleConnTimeoutMS, 90*time.Second),
		MaxIdleConns:           ptr.Or(prep.options.MaxIdleConns, 256),
		MaxIdleConnsPerHost:    ptr.Or(prep.options.MaxIdleConnsPerHost, 128),
		MaxConnsPerHost:        ptr.Or(prep.options.MaxConnsPerHost, 512),
		DisableCompression:     cfg.DisableCompression,
		ForceAttemptHTTP2:      attemptH2,
	}
}

func wrapOrderedDial(dial func(context.Context, string, string) (net.Conn, error), order httpwire.RequestHeaderOrder) func(context.Context, string, string) (net.Conn, error) {
	if order == nil {
		return dial
	}
	return func(ctx context.Context, network, address string) (net.Conn, error) {
		conn, err := dial(ctx, network, address)
		if err != nil {
			return nil, err
		}
		return httpwire.NewOrderedRequestConn(conn, order), nil
	}
}

func (t *fingerprintTransport) client() *http.Client {
	return &http.Client{Transport: t, CheckRedirect: t.checkRedirect}
}

func (t *fingerprintTransport) checkRedirect(*http.Request, []*http.Request) error {
	if t.rawRedirects {
		return http.ErrUseLastResponse
	}
	return ErrRedirect
}

func (t *fingerprintTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	if request.URL == nil || request.URL.Opaque != "" || request.URL.Fragment != "" {
		return nil, errors.New("provider request URL is invalid")
	}
	endpoint := *request.URL
	endpoint.RawQuery = ""
	endpoint.ForceQuery = false
	if _, err := t.policy.ValidateEndpoint(endpoint.String()); err != nil {
		return nil, err
	}
	request = request.WithContext(context.WithValue(request.Context(), connectionRequestContextKey{}, request.Context()))
	if t.retired.Load() {
		request.Close = true
	}
	response, err := t.base.RoundTrip(request)
	if err != nil {
		if t.retired.Load() {
			t.CloseIdleConnections()
		}
		return nil, err
	}
	if response.Body != nil {
		if duplex, ok := response.Body.(io.ReadWriteCloser); ok {
			response.Body = &retiringFingerprintDuplexBody{ReadWriteCloser: duplex, owner: t}
		} else {
			response.Body = &retiringFingerprintBody{ReadCloser: response.Body, owner: t}
		}
	}
	return response, nil
}

func (t *fingerprintTransport) CloseIdleConnections() {
	if t.closeIdleFn != nil {
		t.closeIdleFn()
	}
}

func (t *fingerprintTransport) evictHost(host string) {
	if t.evictHostFn != nil {
		t.evictHostFn(normalizeHost(host))
	}
}

func (t *fingerprintTransport) retire() {
	t.retired.Store(true)
	t.CloseIdleConnections()
}

type retiringFingerprintBody struct {
	io.ReadCloser
	owner *fingerprintTransport
}

func (b *retiringFingerprintBody) Close() error {
	err := b.ReadCloser.Close()
	if b.owner.retired.Load() {
		b.owner.CloseIdleConnections()
	}
	return err
}

type retiringFingerprintDuplexBody struct {
	io.ReadWriteCloser
	owner *fingerprintTransport
}

func (b *retiringFingerprintDuplexBody) Close() error {
	err := b.ReadWriteCloser.Close()
	if b.owner.retired.Load() {
		b.owner.CloseIdleConnections()
	}
	return err
}
