package workload

import (
	"context"
	"io"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	jose "github.com/go-jose/go-jose/v4"
	"golang.org/x/sync/singleflight"
)

const (
	softRefreshWindow = time.Minute
	maxCachedKeyAge   = 5 * time.Minute
	refreshBackoff    = 15 * time.Second
	fetchTimeout      = 8 * time.Second
)

// Cache uses an identity-egress client supplied by the composition root. Fetches
// are coalesced per issuer and URL, refresh after a minute, and never use token URLs.
// A failed refresh may use verified cached keys for at most five minutes.
type Cache struct {
	client   *http.Client
	issuers  sync.Map // map[string]*keyCache
	fetches  singleflight.Group
	sweeping atomic.Bool
}

type keySnapshot struct {
	url       string
	keys      map[string]jose.JSONWebKey
	fetched   time.Time
	attempted time.Time
}

type keyCache struct {
	// mu serializes writes to snap and is never held across a fetch; hot cache
	// hits read snap atomically without acquiring mu.
	mu       sync.Mutex
	snap     atomic.Pointer[keySnapshot]
	inFlight atomic.Int32
}

func NewCache(client *http.Client) *Cache {
	return &Cache{client: client}
}

func Fetch(ctx context.Context, client *http.Client, url string) (map[string]jose.JSONWebKey, error) {
	req, e := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if e != nil {
		return nil, ErrKeys
	}
	req.Header.Set("Accept", "application/json")
	response, e := client.Do(req)
	if e != nil {
		return nil, ErrKeys
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != 200 {
		return nil, ErrKeys
	}
	body, e := io.ReadAll(io.LimitReader(response.Body, (1<<20)+1))
	if e != nil || len(body) > 1<<20 {
		return nil, ErrKeys
	}
	return ParseKeys(body)
}

func (c *Cache) lookupEntry(id string, now time.Time) *keyCache {
	if v, ok := c.issuers.Load(id); ok {
		if entry, ok := v.(*keyCache); ok {
			return entry
		}
	}
	c.sweepStale(id, now)
	v, _ := c.issuers.LoadOrStore(id, &keyCache{})
	entry, ok := v.(*keyCache)
	if !ok {
		return &keyCache{}
	}
	return entry
}

func (c *Cache) sweepStale(excludeID string, now time.Time) {
	if !c.sweeping.CompareAndSwap(false, true) {
		return
	}
	defer c.sweeping.Store(false)
	c.issuers.Range(func(k, v any) bool {
		issuer, ok := k.(string)
		if !ok || issuer == excludeID {
			return true
		}
		candidate, ok := v.(*keyCache)
		if !ok {
			return true
		}
		snap := candidate.snap.Load()
		if snap == nil {
			return true
		}
		var stale bool
		if snap.keys != nil {
			stale = !snap.fetched.IsZero() && now.Sub(snap.fetched) >= maxCachedKeyAge
		} else {
			stale = !snap.attempted.IsZero() && now.Sub(snap.attempted) >= maxCachedKeyAge
		}
		if stale && candidate.inFlight.Load() == 0 {
			c.issuers.CompareAndDelete(issuer, candidate)
		}
		return true
	})
}

func (c *Cache) Keys(ctx context.Context, id, url, kid string, now time.Time) (map[string]jose.JSONWebKey, error) {
	entry := c.lookupEntry(id, now)
	snap := entry.snap.Load()
	if snap != nil && snap.url == url {
		if _, known := snap.keys[kid]; known {
			age := now.Sub(snap.fetched)
			if age < softRefreshWindow {
				return snap.keys, nil
			}
			// A caller whose key is cached and usable never waits on a fetch, its
			// own or another's: it answers from the cache while at most one refresh
			// runs apart from any request, so a stalled issuer delays no token.
			if age < maxCachedKeyAge {
				if now.Sub(snap.attempted) >= refreshBackoff {
					c.triggerRefresh(ctx, entry, id, url, now)
				}
				return snap.keys, nil
			}
		}
	} else {
		entry.mu.Lock()
		snap = entry.snap.Load()
		if snap == nil || snap.url != url {
			snap = &keySnapshot{url: url}
			entry.snap.Store(snap)
		}
		entry.mu.Unlock()
	}

	_, known := snap.keys[kid]
	if known && now.Sub(snap.fetched) < softRefreshWindow {
		return snap.keys, nil
	}
	if now.Sub(snap.attempted) >= refreshBackoff || entry.inFlight.Load() > 0 {
		if known && now.Sub(snap.fetched) < maxCachedKeyAge {
			if now.Sub(snap.attempted) >= refreshBackoff {
				c.triggerRefresh(ctx, entry, id, url, now)
			}
			return snap.keys, nil
		}
		if ctx.Err() != nil {
			return nil, ErrKeys
		}
		if err := c.waitRefresh(ctx, entry, id, url, now); err != nil {
			return nil, err
		}
	}

	snap = entry.snap.Load()
	if snap == nil || snap.url != url || snap.keys == nil || now.Sub(snap.fetched) >= maxCachedKeyAge {
		return nil, ErrKeys
	}
	return snap.keys, nil
}

func (c *Cache) triggerRefresh(ctx context.Context, entry *keyCache, id, url string, now time.Time) {
	if entry.inFlight.Load() > 0 {
		return
	}
	c.doRefresh(ctx, entry, id, url, now)
}

func (c *Cache) waitRefresh(ctx context.Context, entry *keyCache, id, url string, now time.Time) error {
	ch := c.doRefresh(ctx, entry, id, url, now)
	select {
	case <-ctx.Done():
		return ErrKeys
	case <-ch:
		return nil
	}
}

func (c *Cache) doRefresh(ctx context.Context, entry *keyCache, id, url string, now time.Time) <-chan singleflight.Result {
	key := id + "\x00" + url
	return c.fetches.DoChan(key, func() (any, error) {
		entry.inFlight.Add(1)
		defer entry.inFlight.Add(-1)
		fetchCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), fetchTimeout)
		defer cancel()
		entry.refresh(fetchCtx, c.client, url, now)
		return nil, nil
	})
}

// refresh fetches the key set unless another caller attempted it within the backoff window.
func (e *keyCache) refresh(ctx context.Context, client *http.Client, url string, now time.Time) {
	e.mu.Lock()
	cur := e.snap.Load()
	if cur == nil || cur.url != url || now.Sub(cur.attempted) < refreshBackoff {
		e.mu.Unlock()
		return
	}
	next := *cur
	next.attempted = now
	e.snap.Store(&next)
	e.mu.Unlock()

	keys, err := Fetch(ctx, client, url)
	if err != nil {
		return
	}

	e.mu.Lock()
	cur = e.snap.Load()
	if cur != nil && cur.url == url {
		updated := *cur
		updated.keys = keys
		updated.fetched = now
		e.snap.Store(&updated)
	}
	e.mu.Unlock()
}
