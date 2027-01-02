package pacing

import (
	"container/list"
	"crypto/sha256"
	"encoding/binary"
	"sync"
	"time"

	codemode "github.com/tyk-swe/olp/internal/code"
	codeadapter "github.com/tyk-swe/olp/internal/code/adapter"
)

const (
	CodexMaxEntries           = 4096
	CodexDecayTTL             = 15 * time.Minute
	CodexBaseGap              = 350 * time.Millisecond
	CodexJitterSpan           = 200 * time.Millisecond
	CodexMaxGap               = 4 * time.Second
	CodexCooldownMinBase      = 10 * time.Second
	CodexCooldownMaxEscalated = 15 * time.Minute
)

type codexPaceEntry struct {
	accountID    string
	lastDispatch time.Time
	lastFailure  time.Time
	streak       int
	counter      uint64
	elem         *list.Element
}

// CodexPacer enforces per-account dispatch spacing, deterministic jitter, and
// failure-streak cooldown escalation for Codex upstream requests across both
// inference and background allowance polling.
type CodexPacer struct {
	mu      sync.Mutex
	entries map[string]*codexPaceEntry
	order   list.List
}

func NewCodexPacer() *CodexPacer {
	return &CodexPacer{
		entries: make(map[string]*codexPaceEntry),
	}
}

func (p *CodexPacer) getOrCreateLocked(accountID string, now time.Time) *codexPaceEntry {
	if p.entries == nil {
		p.entries = make(map[string]*codexPaceEntry)
	}
	if entry, ok := p.entries[accountID]; ok {
		if entry.elem != nil {
			p.order.MoveToBack(entry.elem)
		}
		return entry
	}
	if len(p.entries) >= CodexMaxEntries {
		p.evictLocked(now)
	}
	entry := &codexPaceEntry{accountID: accountID}
	entry.elem = p.order.PushBack(entry)
	p.entries[accountID] = entry
	return entry
}

func (p *CodexPacer) ReserveDelay(accountID string, now time.Time) time.Duration {
	if p == nil || accountID == "" {
		return 0
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	entry := p.getOrCreateLocked(accountID, now)
	if !entry.lastFailure.IsZero() && now.Sub(entry.lastFailure) > CodexDecayTTL {
		entry.streak = 0
		entry.lastFailure = time.Time{}
	}
	entry.counter++
	gap := codexPacingGap(accountID, entry.counter, entry.streak)
	var delay time.Duration
	if !entry.lastDispatch.IsZero() {
		earliest := entry.lastDispatch.Add(gap)
		if now.Before(earliest) {
			delay = earliest.Sub(now)
			entry.lastDispatch = earliest
		} else {
			entry.lastDispatch = now
		}
	} else {
		entry.lastDispatch = now
	}
	return delay
}

func (p *CodexPacer) RecordSuccess(accountID string, now time.Time) {
	if p == nil || accountID == "" {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	entry, ok := p.entries[accountID]
	if !ok {
		return
	}
	entry.streak = 0
	entry.lastFailure = time.Time{}
	if entry.lastDispatch.Before(now) {
		entry.lastDispatch = now
	}
	if entry.elem != nil {
		p.order.MoveToBack(entry.elem)
	}
}

func (p *CodexPacer) RecordThrottle(accountID string, now, retryAt time.Time) {
	if p == nil || accountID == "" {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	entry := p.getOrCreateLocked(accountID, now)
	if !entry.lastFailure.IsZero() && now.Sub(entry.lastFailure) <= CodexDecayTTL {
		entry.streak++
	} else {
		entry.streak = 1
	}
	entry.lastFailure = now
	if retryAt.After(entry.lastDispatch) {
		entry.lastDispatch = retryAt
	}
}

func (p *CodexPacer) EscalateCooldown(accountID string, c codeadapter.Classification, now time.Time) codeadapter.Classification {
	if p == nil || accountID == "" {
		return c
	}
	if c.Class == codemode.CooldownQuota || c.Class == codemode.CooldownEntitlement || c.DeactivateCredential || c.RetryAt.IsZero() {
		return c
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	entry := p.getOrCreateLocked(accountID, now)
	if !entry.lastFailure.IsZero() && now.Sub(entry.lastFailure) <= CodexDecayTTL {
		entry.streak++
	} else {
		entry.streak = 1
	}
	entry.lastFailure = now
	if entry.streak < 2 {
		return c
	}
	base := max(c.RetryAt.Sub(now), CodexCooldownMinBase)
	shift := min(entry.streak-1, 4)
	scaled := min(base<<shift, CodexCooldownMaxEscalated)
	escalated := now.Add(scaled)
	if escalated.After(c.RetryAt) {
		c.RetryAt = escalated
	}
	if c.Class == codemode.CooldownRate || c.Envelope == "edge_cloudflare_challenge" {
		c.EvictEdgePool = true
	}
	return c
}

func (p *CodexPacer) evictLocked(now time.Time) {
	for elem := p.order.Front(); elem != nil; {
		next := elem.Next()
		entry, ok := elem.Value.(*codexPaceEntry)
		if !ok || entry == nil {
			p.order.Remove(elem)
			elem = next
			continue
		}
		lastSeen := entry.lastDispatch
		if entry.lastFailure.After(lastSeen) {
			lastSeen = entry.lastFailure
		}
		if !lastSeen.IsZero() && now.Sub(lastSeen) <= CodexDecayTTL {
			break
		}
		p.order.Remove(elem)
		delete(p.entries, entry.accountID)
		elem = next
	}
	for len(p.entries) >= CodexMaxEntries {
		elem := p.order.Front()
		if elem == nil {
			break
		}
		p.order.Remove(elem)
		if entry, ok := elem.Value.(*codexPaceEntry); ok && entry != nil {
			delete(p.entries, entry.accountID)
		}
	}
}

func codexPacingGap(accountID string, counter uint64, streak int) time.Duration {
	var buf [8]byte
	binary.BigEndian.PutUint64(buf[:], counter)
	h := sha256.New()
	h.Write([]byte("olp-codex-pace\x00"))
	h.Write([]byte(accountID))
	h.Write(buf[:])
	raw := binary.BigEndian.Uint64(h.Sum(nil)[:8])
	jitter := time.Duration(raw % uint64(CodexJitterSpan))
	gap := CodexBaseGap + jitter
	if streak > 0 {
		shift := min(streak, 4)
		gap <<= shift
		if gap > CodexMaxGap {
			gap = CodexMaxGap
		}
	}
	return gap
}
