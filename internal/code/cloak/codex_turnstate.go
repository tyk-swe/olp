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

type turnStateRecord struct {
	accountID string
	state     string
	updatedAt time.Time
}

type turnStateStore struct {
	mu      sync.Mutex
	now     func() time.Time
	byTurn  map[string]turnStateRecord
	byState map[string]turnStateRecord
}

func newTurnStateStoreWithClock(clock func() time.Time) *turnStateStore {
	if clock == nil {
		clock = time.Now
	}
	return &turnStateStore{
		now:     clock,
		byTurn:  make(map[string]turnStateRecord),
		byState: make(map[string]turnStateRecord),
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
	now := s.clock()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.byTurn == nil {
		s.byTurn = make(map[string]turnStateRecord)
	}
	if s.byState == nil {
		s.byState = make(map[string]turnStateRecord)
	}
	if len(s.byState) >= turnStateMaxEntries || len(s.byTurn) >= turnStateMaxEntries {
		s.evictLocked(now)
	}
	rec := turnStateRecord{accountID: accountID, state: state, updatedAt: now}
	s.byState[state] = rec
	if sessionID != "" {
		s.byTurn[accountID+"\x00"+sessionID] = rec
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
	now := s.clock()
	s.mu.Lock()
	defer s.mu.Unlock()
	key := accountID + "\x00" + sessionID
	rec, ok := s.byTurn[key]
	if !ok || now.Sub(rec.updatedAt) > turnStateTTL || !s.belongsToAccountLocked(accountID, rec.state, now) {
		delete(s.byTurn, key)
		return ""
	}
	rec.updatedAt = now
	s.byTurn[key] = rec
	return rec.state
}

func (s *turnStateStore) BelongsToAccount(accountID, state string) bool {
	if s == nil || accountID == "" || state == "" {
		return false
	}
	now := s.clock()
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.belongsToAccountLocked(accountID, state, now)
}

func (s *turnStateStore) belongsToAccountLocked(accountID, state string, now time.Time) bool {
	rec, ok := s.byState[state]
	if !ok || now.Sub(rec.updatedAt) > turnStateTTL {
		delete(s.byState, state)
		return false
	}
	return rec.accountID == accountID
}

func (s *turnStateStore) clock() time.Time {
	if s.now != nil {
		return s.now()
	}
	return time.Now()
}

func (s *turnStateStore) evictLocked(now time.Time) {
	for k, v := range s.byState {
		if now.Sub(v.updatedAt) > turnStateTTL {
			delete(s.byState, k)
		}
	}
	for k, v := range s.byTurn {
		if now.Sub(v.updatedAt) > turnStateTTL {
			delete(s.byTurn, k)
		}
	}
	if len(s.byState) >= turnStateMaxEntries {
		s.byState = make(map[string]turnStateRecord)
	}
	if len(s.byTurn) >= turnStateMaxEntries {
		s.byTurn = make(map[string]turnStateRecord)
	}
}

type sessionOwnerRecord struct {
	accountID string
	updatedAt time.Time
}

type sessionOwnerStore struct {
	mu      sync.Mutex
	now     func() time.Time
	entries map[string]sessionOwnerRecord
}

func newSessionOwnerStore(clock func() time.Time) *sessionOwnerStore {
	if clock == nil {
		clock = time.Now
	}
	return &sessionOwnerStore{
		now:     clock,
		entries: make(map[string]sessionOwnerRecord),
	}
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
	now := s.clock()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.entries == nil {
		s.entries = make(map[string]sessionOwnerRecord)
	}
	if len(s.entries) >= turnStateMaxEntries {
		s.evictLocked(now)
	}
	if rec, ok := s.entries[sessionID]; ok && now.Sub(rec.updatedAt) <= turnStateTTL && rec.accountID != accountID {
		return
	}
	s.entries[sessionID] = sessionOwnerRecord{accountID: accountID, updatedAt: now}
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
	now := s.clock()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.entries == nil {
		s.entries = make(map[string]sessionOwnerRecord)
	}
	if len(s.entries) >= turnStateMaxEntries {
		s.evictLocked(now)
	}
	if rec, ok := s.entries[sessionID]; ok && now.Sub(rec.updatedAt) <= turnStateTTL {
		if rec.accountID == accountID {
			rec.updatedAt = now
			s.entries[sessionID] = rec
			return sessionID, false
		}
		derived := uuid.NewSHA1(codexSessionNamespace, []byte(accountID+"\x00"+sessionID)).String()
		s.entries[derived] = sessionOwnerRecord{accountID: accountID, updatedAt: now}
		return derived, true
	}
	s.entries[sessionID] = sessionOwnerRecord{accountID: accountID, updatedAt: now}
	return sessionID, false
}

func (s *sessionOwnerStore) clock() time.Time {
	if s.now != nil {
		return s.now()
	}
	return time.Now()
}

func (s *sessionOwnerStore) evictLocked(now time.Time) {
	for k, v := range s.entries {
		if now.Sub(v.updatedAt) > turnStateTTL {
			delete(s.entries, k)
		}
	}
	if len(s.entries) >= turnStateMaxEntries {
		s.entries = make(map[string]sessionOwnerRecord)
	}
}

type zstdSuppressionCache struct {
	mu      sync.Mutex
	now     func() time.Time
	entries map[string]time.Time
}

func newZstdSuppressionCache(clock func() time.Time) *zstdSuppressionCache {
	if clock == nil {
		clock = time.Now
	}
	return &zstdSuppressionCache{
		now:     clock,
		entries: make(map[string]time.Time),
	}
}

func (c *zstdSuppressionCache) Record(upstreamKey string) {
	if c == nil {
		return
	}
	key := strings.TrimSpace(upstreamKey)
	if key == "" {
		return
	}
	now := c.clock()
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.entries == nil {
		c.entries = make(map[string]time.Time)
	}
	if len(c.entries) >= zstdRefusalMaxHosts {
		for k, exp := range c.entries {
			if !exp.After(now) {
				delete(c.entries, k)
			}
		}
		if len(c.entries) >= zstdRefusalMaxHosts {
			c.entries = make(map[string]time.Time)
		}
	}
	c.entries[key] = now.Add(zstdRefusalTTL)
}

func (c *zstdSuppressionCache) Suppressed(upstreamKey string) bool {
	if c == nil {
		return false
	}
	key := strings.TrimSpace(upstreamKey)
	if key == "" {
		return false
	}
	now := c.clock()
	c.mu.Lock()
	defer c.mu.Unlock()
	exp, ok := c.entries[key]
	if !ok {
		return false
	}
	if !exp.After(now) {
		delete(c.entries, key)
		return false
	}
	return true
}

func (c *zstdSuppressionCache) clock() time.Time {
	if c.now != nil {
		return c.now()
	}
	return time.Now()
}
