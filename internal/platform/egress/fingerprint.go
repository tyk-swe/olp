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
	ProfileChromeHTTP1       FingerprintProfile = "chrome-http1"
	ProfileAntigravityHTTP1  FingerprintProfile = "antigravity-http1"
	ProfileHTTP1Strict       FingerprintProfile = "http1-strict"
)

func (p FingerprintProfile) Valid() bool {
	switch p {
	case ProfileDefault, ProfileClaudeCodeNodeTLS, ProfileChromeAuto, ProfileChromeHTTP1, ProfileAntigravityHTTP1, ProfileHTTP1Strict:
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

func (p Policy) prepareConnection(options *ConnectionOptions, secret []byte, defaultResponseHeaderTimeout time.Duration, destination Policy) (preparedConnection, error) {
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
	policy, target := p.clone(), destination.clone()
	dial := connectionDialer{
		policy:         policy,
		targetPolicy:   target,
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
		if target.Strict && dial.proxy.Scheme == "socks5h" {
			return preparedConnection{}, errStrictSocks5hUnsupported
		}
		if (dial.proxy.Scheme == "socks5" || dial.proxy.Scheme == "socks5h") && credentials.ProxyUsername != "" && (len(credentials.ProxyUsername) > 255 || len(credentials.ProxyPassword) < 1 || len(credentials.ProxyPassword) > 255) {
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
	prep, err := p.prepareConnection(opts.connectionOptions, opts.secret, opts.responseHeaderTimeout, p)
	if err != nil {
		return nil, err
	}
	switch cfg.Profile {
	case ProfileClaudeCodeNodeTLS:
		return buildHTTP1UTLSTransport(prep, cfg, defaultSessionCacheCapacity, ClaudeCodeNodeClientHelloSpec), nil
	case ProfileChromeAuto:
		return buildChromeAutoTransport(prep, cfg, defaultSessionCacheCapacity), nil
	case ProfileChromeHTTP1:
		return buildHTTP1UTLSTransport(prep, cfg, defaultSessionCacheCapacity, chromeHTTP1ClientHelloSpec), nil
	case ProfileAntigravityHTTP1:
		return buildHTTP1UTLSTransport(prep, cfg, defaultSessionCacheCapacity, antigravityHTTP1ClientHelloSpec), nil
	case ProfileHTTP1Strict:
		return buildStandardFingerprintTransport(prep, cfg, false), nil
	default:
		return buildStandardFingerprintTransport(prep, cfg, true), nil
	}
}

func buildStandardFingerprintTransport(prep preparedConnection, cfg FingerprintConfig, allowH2 bool) *fingerprintTransport {
	tr := baseHTTPTransport(prep, cfg, allowH2)
	if !allowH2 {
		tr.TLSNextProto = map[string]func(string, *tls.Conn) http.RoundTripper{}
	}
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

func buildHTTP1UTLSTransport(prep preparedConnection, cfg FingerprintConfig, sessionCap int, specFn func() *utls.ClientHelloSpec) *fingerprintTransport {
	sessions := newScopedSessionCache(sessionCap)
	tr := baseHTTPTransport(prep, cfg, false)
	tr.TLSNextProto = map[string]func(string, *tls.Conn) http.RoundTripper{}
	tr.DialContext = wrapOrderedDial(prep.dialer.DialContext, cfg.HeaderOrder)
	tr.DialTLSContext = func(ctx context.Context, network, address string) (net.Conn, error) {
		uconn, err := dialUTLS(ctx, prep, network, address, sessions, utls.HelloCustom, specFn)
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
	tr := &http.Transport{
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
	if prep.dialer.useEnvironmentProxy() {
		tr.Proxy = http.ProxyFromEnvironment
	}
	return tr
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

func (t *fingerprintTransport) checkRedirect(req *http.Request, via []*http.Request) error {
	if t.rawRedirects {
		return http.ErrUseLastResponse
	}
	return t.policy.checkRedirect(req, via)
}

func (t *fingerprintTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	request, err := prepareProviderRequest(t.policy, request)
	if err != nil {
		return nil, err
	}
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
		response.Body = wrapRetiringBody(response.Body, &t.retired, t.CloseIdleConnections)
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

func wrapRetiringBody(body io.ReadCloser, retired *atomic.Bool, closeIdle func()) io.ReadCloser {
	if duplex, ok := body.(io.ReadWriteCloser); ok {
		return &retiringDuplexBody{ReadWriteCloser: duplex, retired: retired, closeIdle: closeIdle}
	}
	return &retiringBody{ReadCloser: body, retired: retired, closeIdle: closeIdle}
}

type retiringBody struct {
	io.ReadCloser
	retired   *atomic.Bool
	closeIdle func()
}

func (b *retiringBody) Close() error {
	err := b.ReadCloser.Close()
	if b.retired.Load() {
		b.closeIdle()
	}
	return err
}

type retiringDuplexBody struct {
	io.ReadWriteCloser
	retired   *atomic.Bool
	closeIdle func()
}

func (b *retiringDuplexBody) Close() error {
	err := b.ReadWriteCloser.Close()
	if b.retired.Load() {
		b.closeIdle()
	}
	return err
}
