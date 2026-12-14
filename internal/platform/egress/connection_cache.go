package egress

import (
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"hash"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"
)

type lruNode[V any] struct {
	key        [32]byte
	value      V
	prev, next *lruNode[V]
}

type lruMap[V any] struct {
	entries    map[[32]byte]*lruNode[V]
	head, tail *lruNode[V]
}

func newLRUMap[V any](capacity int) lruMap[V] {
	return lruMap[V]{entries: make(map[[32]byte]*lruNode[V], min(capacity, 64))}
}

func (m *lruMap[V]) get(key [32]byte) (V, bool) {
	node, ok := m.entries[key]
	if !ok {
		var zero V
		return zero, false
	}
	m.moveToBack(node)
	return node.value, true
}

func (m *lruMap[V]) put(key [32]byte, value V, capacity int) (V, bool) {
	if m.entries == nil {
		m.entries = make(map[[32]byte]*lruNode[V])
	}
	node := &lruNode[V]{key: key, value: value, prev: m.tail}
	if m.tail != nil {
		m.tail.next = node
	} else {
		m.head = node
	}
	m.tail = node
	m.entries[key] = node
	if len(m.entries) > capacity && m.head != nil {
		oldest := m.head
		m.remove(oldest)
		return oldest.value, true
	}
	var zero V
	return zero, false
}

func (m *lruMap[V]) moveToBack(node *lruNode[V]) {
	if node == m.tail {
		return
	}
	if node.prev != nil {
		node.prev.next = node.next
	} else {
		m.head = node.next
	}
	if node.next != nil {
		node.next.prev = node.prev
	}
	node.prev = m.tail
	node.next = nil
	if m.tail != nil {
		m.tail.next = node
	} else {
		m.head = node
	}
	m.tail = node
}

func (m *lruMap[V]) remove(node *lruNode[V]) {
	if node.prev != nil {
		node.prev.next = node.next
	} else {
		m.head = node.next
	}
	if node.next != nil {
		node.next.prev = node.prev
	} else {
		m.tail = node.prev
	}
	node.prev, node.next = nil, nil
	delete(m.entries, node.key)
}

func (m *lruMap[V]) clearAll() []V {
	if len(m.entries) == 0 {
		return nil
	}
	values := make([]V, 0, len(m.entries))
	for node := m.head; node != nil; node = node.next {
		values = append(values, node.value)
	}
	clear(m.entries)
	m.head, m.tail = nil, nil
	return values
}

// ConnectionClientCache bounds the number of retained transport configurations.
// Each service owns one cache. Credential resolution and current revocation
// checks remain with the caller; a cached client is never credential authority.
// Cache keys retain digests only, not plaintext network credentials.
// Returned clients are shared and must not be mutated by callers.
type ConnectionClientCache struct {
	mu       sync.Mutex
	capacity int
	recent   lruMap[cachedConnection]
}

type cachedConnection struct {
	client    *http.Client
	transport *connectionTransport
}

// NewConnectionClientCache constructs a bounded cache. Capacity is a local
// service setting; invalid values are programmer errors, not provider input.
func NewConnectionClientCache(capacity int) *ConnectionClientCache {
	if capacity < 1 || capacity > 4096 {
		panic("connection client cache capacity must be between 1 and 4096")
	}
	return &ConnectionClientCache{
		capacity: capacity,
		recent:   newLRUMap[cachedConnection](capacity),
	}
}

// ClientScoped reuses a connection pool only within the caller's authority
// scope. The scope must include provider/tenant ownership, serving revision and
// credential principal identity as applicable; it must not contain secrets.
// Credential resolution and current revocation checks remain with the caller.
func (c *ConnectionClientCache) ClientScoped(scope string, policy Policy, options *ConnectionOptions, secret []byte, defaultResponseHeaderTimeout time.Duration) (*http.Client, error) {
	if scope == "" || len(scope) > 1024 || strings.TrimSpace(scope) != scope || strings.ContainsAny(scope, "\r\n\x00") {
		return nil, errors.New("connection client scope must be a nonempty opaque identity of at most 1024 bytes")
	}
	if c == nil {
		return nil, errors.New("connection client cache is unavailable")
	}
	key := connectionCacheKey(scope, policy, options, secret, defaultResponseHeaderTimeout)
	c.mu.Lock()
	if entry, ok := c.recent.get(key); ok {
		c.mu.Unlock()
		return entry.client, nil
	}
	c.mu.Unlock()
	transport, err := policy.newConnectionTransport(options, secret, defaultResponseHeaderTimeout, false, policy)
	if err != nil {
		return nil, err
	}
	client := transport.client()
	c.mu.Lock()
	if existing, ok := c.recent.get(key); ok {
		c.mu.Unlock()
		transport.retire()
		return existing.client, nil
	}
	evicted, hadEvicted := c.recent.put(key, cachedConnection{client: client, transport: transport}, c.capacity)
	c.mu.Unlock()
	if hadEvicted {
		evicted.transport.retire()
	}
	return client, nil
}

// CloseIdleConnections closes all retained idle pools and forgets their cache
// entries. Existing in-flight requests retain their transport until completion.
func (c *ConnectionClientCache) CloseIdleConnections() {
	if c == nil {
		return
	}
	c.mu.Lock()
	retired := c.recent.clearAll()
	c.mu.Unlock()
	for _, entry := range retired {
		entry.transport.retire()
	}
}

var (
	emptySecretDigest = sha256.Sum256(nil)
	pemDigestMu       sync.RWMutex
	pemDigests        = map[string][32]byte{}
)

func digestSecret(secret []byte) [32]byte {
	if len(secret) == 0 {
		return emptySecretDigest
	}
	return sha256.Sum256(secret)
}

func digestTrustRoots(pem string) [32]byte {
	pemDigestMu.RLock()
	sum, ok := pemDigests[pem]
	pemDigestMu.RUnlock()
	if ok {
		return sum
	}
	sum = sha256.Sum256([]byte(pem))
	pemDigestMu.Lock()
	if len(pemDigests) >= 256 {
		clear(pemDigests)
	}
	pemDigests[pem] = sum
	pemDigestMu.Unlock()
	return sum
}

func connectionCacheKey(scope string, policy Policy, options *ConnectionOptions, secret []byte, defaultResponseHeaderTimeout time.Duration) [32]byte {
	w := newCacheKeyHasher()
	w.writeString(scope)
	w.writePolicy(policy)
	w.writeConnectionOptions(options)
	secretDigest := digestSecret(secret)
	w.writeBytes(secretDigest[:])
	w.writeUint64(uint64(defaultResponseHeaderTimeout))
	return w.sum()
}

type cacheKeyHasher struct {
	h   hash.Hash
	buf [8]byte
}

func newCacheKeyHasher() cacheKeyHasher {
	return cacheKeyHasher{h: sha256.New()}
}

func (w *cacheKeyHasher) writeUint64(v uint64) {
	binary.LittleEndian.PutUint64(w.buf[:], v)
	_, _ = w.h.Write(w.buf[:])
}

func (w *cacheKeyHasher) writeBool(v bool) {
	if v {
		w.buf[0] = 1
	} else {
		w.buf[0] = 0
	}
	_, _ = w.h.Write(w.buf[:1])
}

func (w *cacheKeyHasher) writeBytes(b []byte) {
	_, _ = w.h.Write(b)
}

func (w *cacheKeyHasher) writeString(s string) {
	w.writeUint64(uint64(len(s)))
	_, _ = io.WriteString(w.h, s)
}

func (w *cacheKeyHasher) writeOptInt64(v *int64) {
	w.writeBool(v != nil)
	if v != nil {
		w.writeUint64(uint64(*v))
	}
}

func (w *cacheKeyHasher) writeOptInt(v *int) {
	w.writeBool(v != nil)
	if v != nil {
		w.writeUint64(uint64(*v))
	}
}

func (w *cacheKeyHasher) writePolicy(p Policy) {
	w.writeBool(p.Strict)
	w.writeUint64(uint64(len(p.AllowedNetworks)))
	for _, prefix := range p.AllowedNetworks {
		w.writeBool(prefix.IsValid())
		if prefix.IsValid() {
			addr := prefix.Addr()
			w.writeBool(addr.Is6())
			as16 := addr.As16()
			_, _ = w.h.Write(as16[:])
			w.writeString(addr.Zone())
			w.writeUint64(uint64(prefix.Bits()))
		}
	}
	w.writeUint64(uint64(len(p.PlainHTTPHosts)))
	for _, host := range p.PlainHTTPHosts {
		w.writeString(host)
	}
}

func (w *cacheKeyHasher) writeConnectionOptions(o *ConnectionOptions) {
	w.writeBool(o != nil)
	if o == nil {
		return
	}
	w.writeString(o.ProxyURL)
	if len(o.TrustRootsPEM) > 256 {
		pemSum := digestTrustRoots(o.TrustRootsPEM)
		w.writeBool(true)
		w.writeBytes(pemSum[:])
	} else {
		w.writeBool(false)
		w.writeString(o.TrustRootsPEM)
	}
	w.writeString(o.CredentialID)
	w.writeOptInt64(o.ConnectTimeoutMS)
	w.writeOptInt64(o.TLSHandshakeTimeoutMS)
	w.writeOptInt64(o.ResponseHeaderTimeoutMS)
	w.writeOptInt64(o.IdleConnTimeoutMS)
	w.writeOptInt(o.MaxIdleConns)
	w.writeOptInt(o.MaxIdleConnsPerHost)
	w.writeOptInt(o.MaxConnsPerHost)
}

func (w *cacheKeyHasher) sum() [32]byte {
	var out [32]byte
	w.h.Sum(out[:0])
	return out
}
