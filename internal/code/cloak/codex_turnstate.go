package cloak

import (
	"net/http"
	"strings"
	"sync"
	"time"
)

const (
	turnStateTTL        = 2 * time.Hour
	turnStateMaxEntries = 4096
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

func newTurnStateStore() *turnStateStore {
	return &turnStateStore{
		now:     time.Now,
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
