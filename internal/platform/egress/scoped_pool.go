package egress

import (
	"errors"
	"net/http"
	"reflect"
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

	mu     sync.Mutex
	recent lruMap[scopedPoolEntry]
}

type scopedPoolEntry struct {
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
		recent:   newLRUMap[scopedPoolEntry](capacity),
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
	key := scopedPoolKey(scopeKey, p.policy, cfg, resolved)
	p.mu.Lock()
	if entry, ok := p.recent.get(key); ok {
		p.mu.Unlock()
		return entry.client, nil
	}
	p.mu.Unlock()
	transport, err := p.policy.newFingerprintTransport(cfg, resolved)
	if err != nil {
		return nil, err
	}
	client := transport.client()
	p.mu.Lock()
	if existing, ok := p.recent.get(key); ok {
		p.mu.Unlock()
		transport.retire()
		return existing.client, nil
	}
	evicted, hadEvicted := p.recent.put(key, scopedPoolEntry{
		scopeKey:  scopeKey,
		client:    client,
		transport: transport,
	}, p.capacity)
	p.mu.Unlock()
	if hadEvicted {
		evicted.transport.retire()
	}
	return client, nil
}

func (p *ScopedTransportPool) EvictScope(scopeKey string) {
	if p == nil || scopeKey == "" {
		return
	}
	var retired []*fingerprintTransport
	p.mu.Lock()
	for node := p.recent.head; node != nil; {
		next := node.next
		if node.value.scopeKey == scopeKey {
			retired = append(retired, node.value.transport)
			p.recent.remove(node)
		}
		node = next
	}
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
	for node := p.recent.head; node != nil; node = node.next {
		if node.value.scopeKey == scopeKey {
			matched = append(matched, node.value.transport)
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
	retired := p.recent.clearAll()
	p.mu.Unlock()
	for _, entry := range retired {
		entry.transport.retire()
	}
}

func validateScopeKey(scopeKey string) error {
	if scopeKey == "" || len(scopeKey) > 1024 || strings.TrimSpace(scopeKey) != scopeKey || strings.ContainsAny(scopeKey, "\r\n\x00") {
		return errors.New("transport scope key must be a nonempty opaque identity of at most 1024 bytes")
	}
	return nil
}

func scopedPoolKey(scopeKey string, policy Policy, cfg FingerprintConfig, opts clientOptions) [32]byte {
	var orderPtr uintptr
	if cfg.HeaderOrder != nil && cfg.HeaderOrderKey == "" {
		orderPtr = reflect.ValueOf(cfg.HeaderOrder).Pointer()
	}
	w := newCacheKeyHasher()
	w.writeString(scopeKey)
	w.writePolicy(policy)
	w.writeString(string(cfg.Profile))
	w.writeString(cfg.HeaderOrderKey)
	w.writeUint64(uint64(orderPtr))
	w.writeBool(cfg.DisableCompression)
	w.writeBool(cfg.RawRedirects)
	w.writeConnectionOptions(opts.connectionOptions)
	secretDigest := digestSecret(opts.secret)
	w.writeBytes(secretDigest[:])
	w.writeUint64(uint64(opts.responseHeaderTimeout))
	w.writeUint64(uint64(opts.sessionCacheCapacity))
	return w.sum()
}
