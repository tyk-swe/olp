package release

import (
	"bytes"
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"time"

	"github.com/tyk-swe/olp/internal/platform/database"
	"github.com/tyk-swe/olp/internal/platform/secrets/store"
)

const externalCredentialTTL = time.Minute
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
	loading           chan struct{}
}
type externalCredentials struct {
	mu        sync.Mutex
	entries   map[string]*externalCredential
	populated atomic.Bool
}

func (c *externalCredentials) available(id string) (known, available bool) {
	// Installations without external references need neither the cache lock nor
	// another clock read on every credential eligibility check.
	if !c.populated.Load() {
		return false, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	entry, known := c.entries[id]
	return known, known && len(entry.value) > 0 && time.Now().Before(entry.expires)
}

func (c *externalCredentials) read(ctx context.Context, resolver ExternalSecrets, id string, reference store.Reference) ([]byte, error) {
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
			entry.lastUsed = time.Now()
			if len(entry.value) > 0 && time.Now().Before(entry.expires) {
				value := bytes.Clone(entry.value)
				c.mu.Unlock()
				return value, nil
			}
			if len(entry.value) == 0 && time.Now().Before(entry.expires) {
				c.mu.Unlock()
				return nil, ErrCredentialUnavailable
			}
			if entry.loading != nil {
				wait := entry.loading
				c.mu.Unlock()
				select {
				case <-wait:
					continue
				case <-ctx.Done():
					return nil, ErrCredentialUnavailable
				}
			}
			clear(entry.value)
			entry.value = nil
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
		entry.loading = make(chan struct{})
		c.mu.Unlock()
		var value []byte
		var err error
		if resolver == nil {
			err = ErrCredentialUnavailable
		} else {
			value, err = resolver.Resolve(ctx, reference)
		}
		if len(value) == 0 || len(value) > 64<<10 {
			err = ErrCredentialUnavailable
		}
		c.mu.Lock()
		if err == nil {
			entry.value = bytes.Clone(value)
			entry.expires = time.Now().Add(externalCredentialTTL)
		} else {
			entry.expires = time.Now().Add(PollInterval)
		}
		close(entry.loading)
		entry.loading = nil
		c.mu.Unlock()
		if err != nil {
			clear(value)
			return nil, ErrCredentialUnavailable
		}
		return value, nil
	}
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
	value, err := m.external.read(ctx, m.externalSecrets, id, reference)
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
	for id, reference := range release.references {
		references[id] = reference
	}
	return m.refreshReferences(ctx, references)
}

func (m *Manager) refreshReferences(ctx context.Context, references map[string]store.Reference) error {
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
				value, err := m.external.read(ctx, m.externalSecrets, job.id, job.ref)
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
