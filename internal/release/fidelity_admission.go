package release

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/tyk-swe/olp/internal/routing"
)

const fidelityCacheTTL = 250 * time.Millisecond

type fidelityKey struct {
	id   string
	slug string
}

type fidelityCache struct {
	mu      sync.RWMutex
	gen     uint64
	entries map[fidelityKey]time.Time
}

func (c *fidelityCache) check(key fidelityKey, now time.Time) (bool, uint64) {
	c.mu.RLock()
	until, ok := c.entries[key]
	gen := c.gen
	c.mu.RUnlock()
	return ok && now.Before(until), gen
}

func (c *fidelityCache) allow(key fidelityKey, gen uint64, until time.Time) {
	c.mu.Lock()
	if c.gen == gen {
		if c.entries == nil {
			c.entries = map[fidelityKey]time.Time{}
		}
		c.entries[key] = until
	}
	c.mu.Unlock()
}

func (c *fidelityCache) invalidate() {
	c.mu.Lock()
	c.gen++
	clear(c.entries)
	c.mu.Unlock()
}

// CheckRouteFidelity fences a strict admission against the published route.
// Release installation is asynchronous and can fail independently of authority
// refresh. A last-known-good strict reader must not bypass a newer transformed
// revision's redaction policy. Requests admitted before publication retain their
// pinned contract; each new admission checks the database and fails closed.
func (m *Manager) CheckRouteFidelity(ctx context.Context, route routing.Route) error {
	if !route.Fidelity.Strict() {
		return nil
	}
	key := fidelityKey{id: route.ID, slug: route.Slug}
	canCache := m.listenerActive.Load()
	now := time.Now()
	hit, gen := m.fidelity.check(key, now)
	if canCache && hit {
		return nil
	}
	var allowed bool
	err := m.pool.QueryRow(ctx, `SELECT EXISTS (
 SELECT 1 FROM olp.routes r JOIN olp.route_revisions v ON v.id=r.latest_revision_id
 WHERE r.id=$1 AND r.slug=$2 AND r.state='active' AND v.fidelity->>'mode'='strict'
 )`, route.ID, route.Slug).Scan(&allowed)
	if err != nil {
		return err
	}
	if !allowed {
		m.fidelity.invalidate()
		return errors.New("published route no longer permits strict admission")
	}
	if canCache && m.listenerActive.Load() {
		m.fidelity.allow(key, gen, now.Add(fidelityCacheTTL))
	}
	return nil
}
