package release

import (
	"bytes"
	"context"
	"errors"
	"maps"
	"sync"
	"sync/atomic"
	"time"

	"github.com/tyk-swe/olp/internal/platform/database"
	"github.com/tyk-swe/olp/internal/platform/secrets/store"
)

const externalCredentialTTL = time.Minute

// The poll renews a value this long before it expires. That leaves a whole
// interval for the lookup while requests are still served the cached value.
const externalCredentialRefreshAhead = 2 * PollInterval
const maxExternalCredentials = 128

// ExternalSecrets is transport-only; all serving eligibility, pinned identity
// and cache decisions remain in Manager, the runtime credential source.
type ExternalSecrets interface {
	Resolve(context.Context, store.Reference) ([]byte, error)
}

type externalCredential struct {
	reference         store.Reference
	value             []byte
	expires, lastUsed time.Time
	loading           *externalLookup
	// failed records that the store did not resolve the reference and no cached
	// value remains. It withholds eligibility until a lookup succeeds; a value
	// that is pending or merely expired is resolved by whoever asks next.
	failed bool
}

// externalLookup is one pending store read. err is set before done closes.
type externalLookup struct {
	done chan struct{}
	err  error
}

type externalCredentials struct {
	mu        sync.Mutex
	entries   map[string]*externalCredential
	populated atomic.Bool
}

func (c *externalCredentials) failed(id string) bool {
	// Installations without external references need no cache lock on every
	// credential eligibility check.
	if !c.populated.Load() {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	entry := c.entries[id]
	return entry != nil && entry.failed
}

// readExternal returns the cached value, resolving it first when none is
// current. A positive ahead also renews a value expiring within that time. The
// lookup outlives ctx, which bounds only this caller's wait for it.
func (m *Manager) readExternal(ctx context.Context, id string, reference store.Reference, ahead time.Duration) ([]byte, error) {
	c := &m.external
	for {
		c.mu.Lock()
		if c.entries == nil {
			c.entries = map[string]*externalCredential{}
		}
		entry := c.entries[id]
		if entry != nil {
			if entry.reference != reference {
				c.mu.Unlock()
				return nil, ErrCredentialUnavailable
			}
			now := time.Now()
			entry.lastUsed = now
			current := len(entry.value) > 0 && now.Before(entry.expires)
			if current && (entry.loading != nil || now.Add(ahead).Before(entry.expires)) {
				value := bytes.Clone(entry.value)
				c.mu.Unlock()
				return value, nil
			}
			if len(entry.value) == 0 && now.Before(entry.expires) {
				c.mu.Unlock()
				return nil, ErrCredentialUnavailable
			}
		} else {
			if len(c.entries) >= maxExternalCredentials {
				oldestID := ""
				var oldest time.Time
				for key, value := range c.entries {
					if value.loading == nil && (oldestID == "" || value.lastUsed.Before(oldest)) {
						oldestID, oldest = key, value.lastUsed
					}
				}
				if oldestID == "" {
					c.mu.Unlock()
					return nil, ErrCredentialUnavailable
				}
				clear(c.entries[oldestID].value)
				delete(c.entries, oldestID)
			}
			entry = &externalCredential{reference: reference, lastUsed: time.Now()}
			c.entries[id] = entry
			c.populated.Store(true)
		}
		lookup := entry.loading
		if lookup == nil {
			lookup = &externalLookup{done: make(chan struct{})}
			if !m.launch(func(tasks context.Context) { m.lookupExternal(tasks, entry, lookup) }) {
				c.mu.Unlock()
				return nil, ErrCredentialUnavailable
			}
			entry.loading = lookup
		}
		c.mu.Unlock()
		select {
		case <-lookup.done:
			if lookup.err != nil {
				return nil, lookup.err
			}
		case <-ctx.Done():
			return nil, ErrCredentialUnavailable
		}
	}
}

// lookupExternal resolves entry's reference within one poll interval. No caller
// owns it, so a hung store is recorded even when every caller has given up.
func (m *Manager) lookupExternal(tasks context.Context, entry *externalCredential, lookup *externalLookup) {
	ctx, cancel := context.WithTimeout(tasks, PollInterval)
	defer cancel()
	var value []byte
	err := ErrCredentialUnavailable
	if m.externalSecrets != nil {
		value, err = m.externalSecrets.Resolve(ctx, entry.reference)
	}
	m.external.mu.Lock()
	defer m.external.mu.Unlock()
	if err == nil && len(value) > 0 && len(value) <= 64<<10 {
		clear(entry.value)
		entry.value = value
		entry.expires = time.Now().Add(externalCredentialTTL)
		entry.failed = false
	} else {
		clear(value)
		lookup.err = ErrCredentialUnavailable
		// A failed early renewal keeps the value until it expires.
		if !time.Now().Before(entry.expires) {
			clear(entry.value)
			entry.value = nil
			entry.expires = time.Now().Add(PollInterval)
			entry.failed = true
		}
	}
	entry.loading = nil
	close(lookup.done)
}

func readExternalReferences(ctx context.Context, q database.Queryer, ids []string) (map[string]store.Reference, error) {
	rows, err := q.Query(ctx, "SELECT id::text,external_reference FROM olp.provider_credentials WHERE id=ANY($1::uuid[]) AND external_reference IS NOT NULL", ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := map[string]store.Reference{}
	for rows.Next() {
		var id string
		var data []byte
		if err = rows.Scan(&id, &data); err != nil {
			return nil, err
		}
		reference, err := store.ParseReference(data)
		if err != nil {
			return nil, errors.New("invalid external credential metadata")
		}
		result[id] = reference
	}
	return result, rows.Err()
}

// externalSecret observes live authority again after potentially slow remote
// I/O. Cache population never overrides revocation or the freshness boundary.
func (m *Manager) externalSecret(ctx context.Context, id string, reference store.Reference) ([]byte, error) {
	value, err := m.readExternal(ctx, id, reference, 0)
	if err != nil {
		return nil, err
	}
	if err := m.eligible(id); err != nil {
		clear(value)
		return nil, err
	}
	return value, nil
}

func (m *Manager) refreshExternalCredentials(ctx context.Context) error {
	release := m.release.Load()
	references := map[string]store.Reference{}
	m.external.mu.Lock()
	for id, entry := range m.external.entries {
		references[id] = entry.reference
	}
	m.external.mu.Unlock()
	maps.Copy(references, release.references)
	return m.refreshReferences(ctx, references, externalCredentialRefreshAhead)
}

func (m *Manager) refreshReferences(ctx context.Context, references map[string]store.Reference, ahead time.Duration) error {
	// Bound outstanding lookups on a cold install. Keep warming independent
	// references on partial failure so retries can reuse successful reads.
	const parallelism = 8
	var wg sync.WaitGroup
	var failed atomic.Bool
	type lookup struct {
		id  string
		ref store.Reference
	}
	jobs := make(chan lookup)
	for range min(len(references), parallelism) {
		wg.Go(func() {
			for job := range jobs {
				if ctx.Err() != nil {
					return
				}
				value, err := m.readExternal(ctx, job.id, job.ref, ahead)
				clear(value)
				if err != nil {
					failed.Store(true)
				}
			}
		})
	}
send:
	for id, ref := range references {
		select {
		case jobs <- lookup{id, ref}:
		case <-ctx.Done():
			break send
		}
	}
	close(jobs)
	wg.Wait()
	if err := ctx.Err(); err != nil {
		return err
	}
	if failed.Load() {
		return ErrCredentialUnavailable
	}
	return nil
}
