package cloak

import (
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
)

const (
	turnStateTTL        = 2 * time.Hour
	turnStateMaxEntries = 4096
	zstdRefusalTTL      = 30 * time.Minute
	zstdRefusalMaxHosts = 256
)

type ttlEntry[V any] struct {
	value     V
	expiresAt time.Time
}

type ttlMap[V any] struct {
	mu         sync.Mutex
	now        func() time.Time
	ttl        time.Duration
	maxEntries int
	entries    map[string]ttlEntry[V]
}

func newTTLMap[V any](clock func() time.Time, ttl time.Duration, maxEntries int) ttlMap[V] {
	if clock == nil {
		clock = time.Now
	}
	return ttlMap[V]{
		now:        clock,
		ttl:        ttl,
		maxEntries: maxEntries,
		entries:    make(map[string]ttlEntry[V]),
	}
}

func (m *ttlMap[V]) clock() time.Time {
	if m.now != nil {
		return m.now()
	}
	return time.Now()
}

func (m *ttlMap[V]) ensureLocked() {
	if m.entries == nil {
		m.entries = make(map[string]ttlEntry[V])
	}
}

func (m *ttlMap[V]) evictLocked(now time.Time) {
	if len(m.entries) < m.maxEntries {
		return
	}
	for k, e := range m.entries {
		if !e.expiresAt.After(now) {
			delete(m.entries, k)
		}
	}
	if len(m.entries) >= m.maxEntries {
		clear(m.entries)
	}
}

func (m *ttlMap[V]) getLocked(key string, now time.Time) (V, bool) {
	entry, ok := m.entries[key]
	if !ok || !entry.expiresAt.After(now) {
		delete(m.entries, key)
		var zero V
		return zero, false
	}
	return entry.value, true
}

func (m *ttlMap[V]) setLocked(key string, value V, now time.Time) {
	m.ensureLocked()
	m.evictLocked(now)
	m.entries[key] = ttlEntry[V]{value: value, expiresAt: now.Add(m.ttl)}
}

type turnStateRecord struct {
	accountID string
	state     string
}

type turnStateStore struct {
	mu      sync.Mutex
	byTurn  ttlMap[turnStateRecord]
	byState ttlMap[turnStateRecord]
}

func newTurnStateStoreWithClock(clock func() time.Time) *turnStateStore {
	return &turnStateStore{
		byTurn:  newTTLMap[turnStateRecord](clock, turnStateTTL, turnStateMaxEntries),
		byState: newTTLMap[turnStateRecord](clock, turnStateTTL, turnStateMaxEntries),
	}
}

func (s *turnStateStore) Capture(accountID, sessionID string, headers http.Header) {
	if s == nil || headers == nil {
		return
	}
	accountID = strings.TrimSpace(accountID)
	sessionID = strings.TrimSpace(sessionID)
	state := strings.TrimSpace(getHeaderCI(headers, "X-Codex-Turn-State"))
	if accountID == "" || state == "" {
		return
	}
	now := s.byState.clock()
	s.mu.Lock()
	defer s.mu.Unlock()
	rec := turnStateRecord{accountID: accountID, state: state}
	s.byState.setLocked(state, rec, now)
	if sessionID != "" {
		s.byTurn.setLocked(accountID+"\x00"+sessionID, rec, now)
	}
}

func (s *turnStateStore) Get(accountID, sessionID string) string {
	if s == nil {
		return ""
	}
	accountID = strings.TrimSpace(accountID)
	sessionID = strings.TrimSpace(sessionID)
	if accountID == "" || sessionID == "" {
		return ""
	}
	now := s.byTurn.clock()
	s.mu.Lock()
	defer s.mu.Unlock()
	key := accountID + "\x00" + sessionID
	rec, ok := s.byTurn.getLocked(key, now)
	if !ok || !s.belongsToAccountLocked(accountID, rec.state, now) {
		delete(s.byTurn.entries, key)
		return ""
	}
	s.byTurn.entries[key] = ttlEntry[turnStateRecord]{value: rec, expiresAt: now.Add(turnStateTTL)}
	return rec.state
}

func (s *turnStateStore) BelongsToAccount(accountID, state string) bool {
	if s == nil || accountID == "" || state == "" {
		return false
	}
	now := s.byState.clock()
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.belongsToAccountLocked(accountID, state, now)
}

func (s *turnStateStore) belongsToAccountLocked(accountID, state string, now time.Time) bool {
	rec, ok := s.byState.getLocked(state, now)
	return ok && rec.accountID == accountID
}

type sessionOwnerStore struct {
	data ttlMap[string]
}

func newSessionOwnerStore(clock func() time.Time) *sessionOwnerStore {
	return &sessionOwnerStore{data: newTTLMap[string](clock, turnStateTTL, turnStateMaxEntries)}
}

// Claim records sessionID as owned by accountID if no other active account
// already owns it, so upstream-confirmed turns keep their original session ID.
func (s *sessionOwnerStore) Claim(accountID, sessionID string) {
	if s == nil {
		return
	}
	accountID = strings.TrimSpace(accountID)
	sessionID = strings.TrimSpace(sessionID)
	if accountID == "" || sessionID == "" {
		return
	}
	now := s.data.clock()
	s.data.mu.Lock()
	defer s.data.mu.Unlock()
	if owner, ok := s.data.getLocked(sessionID, now); ok && owner != accountID {
		return
	}
	s.data.setLocked(sessionID, accountID, now)
}

// Isolate guarantees that a session identifier never gets sent upstream under
// two distinct Codex accounts. If sessionID is already bound to another
// account, it deterministically derives an account-scoped UUID instead.
func (s *sessionOwnerStore) Isolate(accountID, sessionID string) (string, bool) {
	if s == nil {
		return sessionID, false
	}
	accountID = strings.TrimSpace(accountID)
	sessionID = strings.TrimSpace(sessionID)
	if accountID == "" || sessionID == "" {
		return sessionID, false
	}
	now := s.data.clock()
	s.data.mu.Lock()
	defer s.data.mu.Unlock()
	if owner, ok := s.data.getLocked(sessionID, now); ok {
		if owner == accountID {
			s.data.entries[sessionID] = ttlEntry[string]{value: owner, expiresAt: now.Add(turnStateTTL)}
			return sessionID, false
		}
		derived := uuid.NewSHA1(codexSessionNamespace, []byte(accountID+"\x00"+sessionID)).String()
		s.data.setLocked(derived, accountID, now)
		return derived, true
	}
	s.data.setLocked(sessionID, accountID, now)
	return sessionID, false
}

type zstdSuppressionCache struct {
	data ttlMap[struct{}]
}

func newZstdSuppressionCache(clock func() time.Time) *zstdSuppressionCache {
	return &zstdSuppressionCache{data: newTTLMap[struct{}](clock, zstdRefusalTTL, zstdRefusalMaxHosts)}
}

func (c *zstdSuppressionCache) Record(upstreamKey string) {
	if c == nil {
		return
	}
	key := strings.TrimSpace(upstreamKey)
	if key == "" {
		return
	}
	now := c.data.clock()
	c.data.mu.Lock()
	defer c.data.mu.Unlock()
	c.data.setLocked(key, struct{}{}, now)
}

func (c *zstdSuppressionCache) Suppressed(upstreamKey string) bool {
	if c == nil {
		return false
	}
	key := strings.TrimSpace(upstreamKey)
	if key == "" {
		return false
	}
	now := c.data.clock()
	c.data.mu.Lock()
	defer c.data.mu.Unlock()
	_, ok := c.data.getLocked(key, now)
	return ok
}
