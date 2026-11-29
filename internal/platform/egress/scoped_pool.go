package egress

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"sync"
	"time"
)

type clientOptions struct {
	connectionOptions     *ConnectionOptions
	secret                []byte
	responseHeaderTimeout time.Duration
	sessionCacheCapacity  int
}

type ClientOption func(*clientOptions)

func WithConnectionOptions(options *ConnectionOptions) ClientOption {
	return func(o *clientOptions) {
		o.connectionOptions = options
	}
}

func WithNetworkSecret(secret []byte) ClientOption {
	return func(o *clientOptions) {
		o.secret = secret
	}
}

func WithResponseHeaderTimeout(timeout time.Duration) ClientOption {
	return func(o *clientOptions) {
		o.responseHeaderTimeout = timeout
	}
}

func WithSessionCacheCapacity(capacity int) ClientOption {
	return func(o *clientOptions) {
		o.sessionCacheCapacity = capacity
	}
}

func applyClientOptions(opts []ClientOption) clientOptions {
	var resolved clientOptions
	for _, opt := range opts {
		if opt != nil {
			opt(&resolved)
		}
	}
	return resolved
}

func (p Policy) FingerprintClient(scopeKey string, cfg FingerprintConfig, opts ...ClientOption) (*http.Client, error) {
	if err := validateScopeKey(scopeKey); err != nil {
		return nil, err
	}
	transport, err := p.newFingerprintTransport(cfg, applyClientOptions(opts))
	if err != nil {
		return nil, err
	}
	return transport.client(), nil
}

// ScopedTransportPool caches fingerprint-aware transports per credential/account
// scope so distinct scopes never share TCP sockets or TLS session tickets.
type ScopedTransportPool struct {
	policy   Policy
	capacity int

	mu      sync.Mutex
	entries []scopedPoolEntry
}

type scopedPoolEntry struct {
	key       [32]byte
	scopeKey  string
	client    *http.Client
	transport *fingerprintTransport
}

func NewScopedTransportPool(policy Policy, capacity int) *ScopedTransportPool {
	if capacity < 1 || capacity > 4096 {
		panic("scoped transport pool capacity must be between 1 and 4096")
	}
	return &ScopedTransportPool{
		policy:   policy,
		capacity: capacity,
	}
}

func (p *ScopedTransportPool) Client(scopeKey string, cfg FingerprintConfig, opts ...ClientOption) (*http.Client, error) {
	if p == nil {
		return nil, errors.New("scoped transport pool is unavailable")
	}
	if err := validateScopeKey(scopeKey); err != nil {
		return nil, err
	}
	resolved := applyClientOptions(opts)
	key, err := scopedPoolKey(scopeKey, p.policy, cfg, resolved)
	if err != nil {
		return nil, err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if idx := slices.IndexFunc(p.entries, func(e scopedPoolEntry) bool { return e.key == key }); idx >= 0 {
		entry := p.entries[idx]
		p.entries = append(slices.Delete(p.entries, idx, idx+1), entry)
		return entry.client, nil
	}
	transport, err := p.policy.newFingerprintTransport(cfg, resolved)
	if err != nil {
		return nil, err
	}
	client := transport.client()
	p.entries = append(p.entries, scopedPoolEntry{
		key:       key,
		scopeKey:  scopeKey,
		client:    client,
		transport: transport,
	})
	if len(p.entries) > p.capacity {
		p.entries[0].transport.retire()
		p.entries = slices.Delete(p.entries, 0, 1)
	}
	return client, nil
}

func (p *ScopedTransportPool) EvictScope(scopeKey string) {
	if p == nil || scopeKey == "" {
		return
	}
	var retired []*fingerprintTransport
	p.mu.Lock()
	kept := p.entries[:0]
	for _, entry := range p.entries {
		if entry.scopeKey == scopeKey {
			retired = append(retired, entry.transport)
			continue
		}
		kept = append(kept, entry)
	}
	p.entries = kept
	p.mu.Unlock()
	for _, tr := range retired {
		tr.retire()
	}
}

func (p *ScopedTransportPool) EvictHost(scopeKey, host string) {
	if p == nil || scopeKey == "" {
		return
	}
	var matched []*fingerprintTransport
	p.mu.Lock()
	for _, entry := range p.entries {
		if entry.scopeKey == scopeKey {
			matched = append(matched, entry.transport)
		}
	}
	p.mu.Unlock()
	for _, tr := range matched {
		tr.evictHost(host)
	}
}

func (p *ScopedTransportPool) CloseIdleConnections() {
	if p == nil {
		return
	}
	p.mu.Lock()
	entries := p.entries
	p.entries = nil
	p.mu.Unlock()
	for _, entry := range entries {
		entry.transport.retire()
	}
}

func validateScopeKey(scopeKey string) error {
	if scopeKey == "" || len(scopeKey) > 1024 || strings.TrimSpace(scopeKey) != scopeKey || strings.ContainsAny(scopeKey, "\r\n\x00") {
		return errors.New("transport scope key must be a nonempty opaque identity of at most 1024 bytes")
	}
	return nil
}

func scopedPoolKey(scopeKey string, policy Policy, cfg FingerprintConfig, opts clientOptions) ([32]byte, error) {
	var orderPtr uintptr
	if cfg.HeaderOrder != nil && cfg.HeaderOrderKey == "" {
		orderPtr = reflect.ValueOf(cfg.HeaderOrder).Pointer()
	}
	doc, err := json.Marshal(struct {
		Scope                 string
		Policy                Policy
		Profile               FingerprintProfile
		HeaderOrderKey        string
		HeaderOrderPtr        uintptr
		DisableCompression    bool
		RawRedirects          bool
		Options               *ConnectionOptions
		SecretDigest          [32]byte
		ResponseHeaderTimeout time.Duration
		SessionCacheCapacity  int
	}{
		Scope:                 scopeKey,
		Policy:                policy,
		Profile:               cfg.Profile,
		HeaderOrderKey:        cfg.HeaderOrderKey,
		HeaderOrderPtr:        orderPtr,
		DisableCompression:    cfg.DisableCompression,
		RawRedirects:          cfg.RawRedirects,
		Options:               opts.connectionOptions,
		SecretDigest:          sha256.Sum256(opts.secret),
		ResponseHeaderTimeout: opts.responseHeaderTimeout,
		SessionCacheCapacity:  opts.sessionCacheCapacity,
	})
	if err != nil {
		return [32]byte{}, errors.New("invalid scoped transport pool configuration")
	}
	return sha256.Sum256(doc), nil
}
