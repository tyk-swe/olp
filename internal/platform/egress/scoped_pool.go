package egress

import (
	"errors"
	"net/http"
	"reflect"
	"time"
)

type clientOptions struct {
	connectionOptions     *ConnectionOptions
	secret                []byte
	responseHeaderTimeout time.Duration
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
	if err := validateScopeKey(scopeKey, "transport scope key"); err != nil {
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
	policy Policy
	cache  retiringCache[scopedPoolEntry]
}

type scopedPoolEntry struct {
	scopeKey  string
	client    *http.Client
	transport *fingerprintTransport
}

func NewScopedTransportPool(policy Policy, capacity int) *ScopedTransportPool {
	return &ScopedTransportPool{
		policy: policy,
		cache:  newRetiringCache[scopedPoolEntry](capacity, "scoped transport pool"),
	}
}

func (p *ScopedTransportPool) Client(scopeKey string, cfg FingerprintConfig, opts ...ClientOption) (*http.Client, error) {
	if p == nil {
		return nil, errors.New("scoped transport pool is unavailable")
	}
	if err := validateScopeKey(scopeKey, "transport scope key"); err != nil {
		return nil, err
	}
	resolved := applyClientOptions(opts)
	key := scopedPoolKey(scopeKey, p.policy, cfg, resolved)
	entry, err := p.cache.getOrCreate(key, func() (scopedPoolEntry, error) {
		transport, err := p.policy.newFingerprintTransport(cfg, resolved)
		if err != nil {
			return scopedPoolEntry{}, err
		}
		return scopedPoolEntry{scopeKey: scopeKey, client: transport.client(), transport: transport}, nil
	}, func(entry scopedPoolEntry) {
		entry.transport.retire()
	})
	if err != nil {
		return nil, err
	}
	return entry.client, nil
}

func (p *ScopedTransportPool) EvictHost(scopeKey, host string) {
	if p == nil || scopeKey == "" {
		return
	}
	var matched []*fingerprintTransport
	p.cache.mu.Lock()
	for node := p.cache.recent.head; node != nil; node = node.next {
		if node.value.scopeKey == scopeKey {
			matched = append(matched, node.value.transport)
		}
	}
	p.cache.mu.Unlock()
	for _, tr := range matched {
		tr.evictHost(host)
	}
}

func (p *ScopedTransportPool) CloseIdleConnections() {
	if p == nil {
		return
	}
	p.cache.clearAll(func(entry scopedPoolEntry) { entry.transport.retire() })
}

func scopedPoolKey(scopeKey string, policy Policy, cfg FingerprintConfig, opts clientOptions) [32]byte {
	var orderPtr uintptr
	if cfg.HeaderOrder != nil && cfg.HeaderOrderKey == "" {
		orderPtr = reflect.ValueOf(cfg.HeaderOrder).Pointer()
	}
	var stack [256]byte
	w := cacheKeyHasher{buf: stack[:0]}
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
	return w.sum()
}
