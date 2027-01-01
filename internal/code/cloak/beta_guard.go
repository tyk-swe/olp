package cloak

import (
	"maps"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
)

const (
	betaRefusalTTL             = 30 * time.Minute
	betaRefusalMaxUpstreamKeys = 256
	betaRefusalMaxTokensPerKey = 64
)

var (
	unexpectedBetasRe  = regexp.MustCompile("(?i)unexpected values?(?:\\(s\\))?\\s+((?:`[^`]+`[,\\s]*(?:and\\s+)?)+)for the\\s+`anthropic[-_]beta`")
	backquotedBetaRe   = regexp.MustCompile("`([^`]+)`")
	unsupportedBetasRe = regexp.MustCompile(`(?i)unsupported beta headers?(?:\(s\))?:\s*([a-z0-9][a-z0-9._-]*(?:\s*,\s*[a-z0-9][a-z0-9._-]*)*)`)
)

type betaSuppressionCache struct {
	mu              sync.Mutex
	clock           func() time.Time
	ttl             time.Duration
	maxKeys         int
	maxTokensPerKey int
	upstreams       ttlMap[*ttlMap[struct{}]]
}

func newBetaSuppressionCache(clock func() time.Time) *betaSuppressionCache {
	return newBetaSuppressionCacheWithConfig(clock, betaRefusalTTL, betaRefusalMaxUpstreamKeys, betaRefusalMaxTokensPerKey)
}

func newBetaSuppressionCacheWithConfig(clock func() time.Time, ttl time.Duration, maxKeys, maxTokensPerKey int) *betaSuppressionCache {
	if clock == nil {
		clock = time.Now
	}
	if ttl <= 0 {
		ttl = betaRefusalTTL
	}
	if maxKeys <= 0 {
		maxKeys = betaRefusalMaxUpstreamKeys
	}
	if maxTokensPerKey <= 0 {
		maxTokensPerKey = betaRefusalMaxTokensPerKey
	}
	return &betaSuppressionCache{
		clock:           clock,
		ttl:             ttl,
		maxKeys:         maxKeys,
		maxTokensPerKey: maxTokensPerKey,
		upstreams:       newTTLMap[*ttlMap[struct{}]](clock, ttl, maxKeys),
	}
}

func (c *betaSuppressionCache) now() time.Time {
	if c != nil && c.clock != nil {
		return c.clock()
	}
	return time.Now()
}

func (c *betaSuppressionCache) ensureLocked() {
	if c.ttl <= 0 {
		c.ttl = betaRefusalTTL
	}
	if c.maxKeys <= 0 {
		c.maxKeys = betaRefusalMaxUpstreamKeys
	}
	if c.maxTokensPerKey <= 0 {
		c.maxTokensPerKey = betaRefusalMaxTokensPerKey
	}
	if c.upstreams.entries == nil {
		c.upstreams = newTTLMap[*ttlMap[struct{}]](c.clock, c.ttl, c.maxKeys)
	}
}

func pruneExpiredTTLMap[V any](m *ttlMap[V], now time.Time) {
	for k, e := range m.entries {
		if !e.expiresAt.After(now) {
			delete(m.entries, k)
		}
	}
}

func evictOneEarliest[V any](m *ttlMap[V]) {
	var oldestKey string
	var oldestAt time.Time
	first := true
	for k, e := range m.entries {
		if first || e.expiresAt.Before(oldestAt) {
			oldestKey = k
			oldestAt = e.expiresAt
			first = false
		}
	}
	if !first {
		delete(m.entries, oldestKey)
	}
}

func (c *betaSuppressionCache) pruneUpstreamsLocked(now time.Time) {
	for k, entry := range c.upstreams.entries {
		if !entry.expiresAt.After(now) || entry.value == nil {
			delete(c.upstreams.entries, k)
			continue
		}
		pruneExpiredTTLMap(entry.value, now)
		if len(entry.value.entries) == 0 {
			delete(c.upstreams.entries, k)
		}
	}
}

func (c *betaSuppressionCache) RecordRefusal(upstreamKey string, status int, errBody []byte) []string {
	if c == nil || status != http.StatusBadRequest || len(errBody) == 0 {
		return nil
	}
	upstreamKey = strings.TrimSpace(upstreamKey)
	if upstreamKey == "" {
		return nil
	}
	named := extractRefusedBetas(errBody)
	if len(named) == 0 {
		return nil
	}
	now := c.now()
	c.mu.Lock()
	defer c.mu.Unlock()
	c.ensureLocked()

	tokens, ok := c.upstreams.getLocked(upstreamKey, now)
	if !ok || tokens == nil {
		c.pruneUpstreamsLocked(now)
		for len(c.upstreams.entries) >= c.maxKeys {
			evictOneEarliest(&c.upstreams)
		}
		inner := newTTLMap[struct{}](c.clock, c.ttl, c.maxTokensPerKey)
		tokens = &inner
		c.upstreams.entries[upstreamKey] = ttlEntry[*ttlMap[struct{}]]{
			value:     tokens,
			expiresAt: now.Add(c.ttl),
		}
	} else {
		c.upstreams.entries[upstreamKey] = ttlEntry[*ttlMap[struct{}]]{
			value:     tokens,
			expiresAt: now.Add(c.ttl),
		}
	}

	var fresh []string
	for _, b := range named {
		if _, exists := tokens.getLocked(b, now); exists {
			tokens.entries[b] = ttlEntry[struct{}]{value: struct{}{}, expiresAt: now.Add(c.ttl)}
			continue
		}
		pruneExpiredTTLMap(tokens, now)
		for len(tokens.entries) >= c.maxTokensPerKey {
			evictOneEarliest(tokens)
		}
		tokens.ensureLocked()
		tokens.entries[b] = ttlEntry[struct{}]{value: struct{}{}, expiresAt: now.Add(c.ttl)}
		fresh = append(fresh, b)
	}
	return fresh
}

func (c *betaSuppressionCache) Suppressed(upstreamKey string) []string {
	if c == nil {
		return nil
	}
	upstreamKey = strings.TrimSpace(upstreamKey)
	if upstreamKey == "" {
		return nil
	}
	now := c.now()
	c.mu.Lock()
	defer c.mu.Unlock()
	tokens, ok := c.upstreams.getLocked(upstreamKey, now)
	if !ok || tokens == nil {
		return nil
	}
	pruneExpiredTTLMap(tokens, now)
	if len(tokens.entries) == 0 {
		delete(c.upstreams.entries, upstreamKey)
		return nil
	}
	return slices.Sorted(maps.Keys(tokens.entries))
}

func (c *betaSuppressionCache) Filter(upstreamKey string, betas []string) []string {
	if c == nil || upstreamKey == "" || len(betas) == 0 {
		return betas
	}
	now := c.now()
	c.mu.Lock()
	defer c.mu.Unlock()
	key := strings.TrimSpace(upstreamKey)
	tokens, ok := c.upstreams.getLocked(key, now)
	if !ok || tokens == nil {
		return betas
	}
	pruneExpiredTTLMap(tokens, now)
	if len(tokens.entries) == 0 {
		delete(c.upstreams.entries, key)
		return betas
	}
	out := make([]string, 0, len(betas))
	for _, b := range betas {
		trimmed := strings.TrimSpace(b)
		if trimmed != "" {
			if _, suppressed := tokens.entries[trimmed]; !suppressed {
				out = append(out, trimmed)
			}
		}
	}
	return out
}

func (c *betaSuppressionCache) ActiveCount() int {
	if c == nil {
		return 0
	}
	now := c.now()
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.upstreams.entries == nil {
		return 0
	}
	c.pruneUpstreamsLocked(now)
	total := 0
	for _, entry := range c.upstreams.entries {
		if entry.value != nil {
			total += len(entry.value.entries)
		}
	}
	return total
}

func (e *Engine) suppressedBetas(upstreamKey string) []string {
	if e == nil || e.betaGuard == nil {
		return nil
	}
	return e.betaGuard.Suppressed(upstreamKey)
}

// ExtractRefusedBetas parses refused Anthropic-Beta header tokens from an
// upstream 400 error response body.
func ExtractRefusedBetas(errBody []byte) []string {
	return extractRefusedBetas(errBody)
}

func extractRefusedBetas(errBody []byte) []string {
	var raw []string
	if m := unexpectedBetasRe.FindSubmatch(errBody); m != nil {
		for _, q := range backquotedBetaRe.FindAllSubmatch(m[1], -1) {
			raw = append(raw, string(q[1]))
		}
	} else if m := unsupportedBetasRe.FindSubmatch(errBody); m != nil {
		raw = strings.Split(string(m[1]), ",")
	}
	var out []string
	for _, b := range raw {
		b = strings.TrimSpace(b)
		if b != "" && !slices.Contains(out, b) {
			out = append(out, b)
		}
	}
	return out
}
