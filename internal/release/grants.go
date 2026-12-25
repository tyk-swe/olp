package release

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"sync"

	"github.com/jackc/pgx/v5"
	"github.com/tyk-swe/olp/internal/connectors"
	"github.com/tyk-swe/olp/internal/platform/database"
	"github.com/tyk-swe/olp/internal/platform/secrets"
	"github.com/tyk-swe/olp/internal/routing"
)

type credentialBroker struct {
	keys                *secrets.KeyRing
	mounted             map[string]MountedProvider
	external            externalCredentials
	externalSecrets     ExternalSecrets
	grantRefreshed      func(providerID, credentialID string)
	requestGrantRefresh func(ctx context.Context, credentialID string, generation int64) error
	grantRefresh        sync.Mutex
	credentialMu        sync.RWMutex

	// grants holds what the manager serves for the installed release's
	// credential versions with grants, and refreshRequested the generation
	// whose access token each asked workers to refresh early.
	grants           map[string]servedGrant
	refreshRequested map[string]int64
	// refreshedGrants holds the refreshed grants, by credential version and
	// provider, that the notifier telling GrantRefreshed has yet to tell of;
	// it is non-nil while the notifier runs.
	refreshedGrants map[string]string
}

// servedGrant is what a gateway serves for the grant beneath a credential
// version: the version's secret, which holds the grant's current access
// token, as of the grant's generation.
type servedGrant struct {
	generation int64
	secret     []byte
}

// refreshGrants reloads the secrets of the installed release's credential
// versions whose grants workers refreshed since the last poll. A refresh
// advances its grant's generation, so a poll compares generations and reads
// only the secrets that changed, without a new release or an authority
// reload. Only providers that authenticate with a grant have grants, so a
// release without any reads nothing. It tells GrantRefreshed of each
// refreshed grant, apart from the poll.
func (m *Manager) refreshGrants(ctx context.Context) error {
	m.grantRefresh.Lock()
	defer m.grantRefresh.Unlock()
	if m.keys == nil {
		// Mounted gateways refuse credentials that have grants.
		return nil
	}
	installed := m.release.Load()
	providers := grantProviders(installed.Snapshot())
	if len(providers) == 0 {
		m.serveGrants(installed, nil)
		return nil
	}
	tx, err := m.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return fmt.Errorf("grants: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	m.credentialMu.RLock()
	known := m.grants
	m.credentialMu.RUnlock()
	served, err := m.readGrants(ctx, tx, providers, known)
	if err != nil {
		return err
	}
	refreshed := advancedGrants(providers, known, served)
	if !m.serveGrants(installed, served) {
		return nil
	}
	for credentialID, providerID := range refreshed {
		m.log.Info("grant access token reloaded", "provider_id", providerID, "credential_id", credentialID, "generation", served[credentialID].generation)
	}
	m.grantsRefreshed(refreshed)
	return nil
}

// grantProviders names exactly the grant membership of a serving snapshot.
// Both installation and rotation polling use this set; historical credentials
// outside it retain the database fallback in Secret.
func grantProviders(snapshot *routing.View) map[string]string {
	providers := map[string]string{}
	for _, provider := range snapshot.Providers() {
		if provider.AuthMode != connectors.AuthGrant {
			continue
		}
		for _, slot := range provider.Slots {
			if slot.CredentialID != nil {
				providers[*slot.CredentialID] = provider.ID
			}
		}
	}
	return providers
}

// readGrants reads token bytes and their generations in the caller's coherent
// database snapshot. Unchanged generations borrow the live cache's immutable
// bytes. Installation borrows that cache too, and builds a complete seed for
// its own membership without decrypting unchanged tokens.
func (m *Manager) readGrants(ctx context.Context, q database.Queryer, providers map[string]string, known map[string]servedGrant) (map[string]servedGrant, error) {
	generations, err := ReadGrantGenerations(ctx, q, slices.Collect(maps.Keys(providers)))
	if err != nil {
		return nil, fmt.Errorf("grants: %w", err)
	}
	served := make(map[string]servedGrant, len(generations))
	var toRead []string
	for credentialID, generation := range generations {
		previous, ok := known[credentialID]
		if ok && previous.generation >= generation {
			served[credentialID] = previous
			continue
		}
		toRead = append(toRead, credentialID)
	}
	if len(toRead) == 0 {
		return served, nil
	}
	loaded, err := m.keys.ReadBatch(ctx, q, m.installation, toRead, secrets.ProviderCredential)
	if err != nil {
		return nil, fmt.Errorf("grants: %w", err)
	}
	for _, credentialID := range toRead {
		secret, ok := loaded[credentialID]
		if !ok {
			return nil, fmt.Errorf("grant of credential %s: %w", credentialID, pgx.ErrNoRows)
		}
		served[credentialID] = servedGrant{generation: generations[credentialID], secret: secret}
	}
	return served, nil
}

func advancedGrants(providers map[string]string, known, served map[string]servedGrant) map[string]string {
	refreshed := map[string]string{}
	for credentialID, grant := range served {
		if previous, ok := known[credentialID]; ok && previous.generation < grant.generation {
			refreshed[credentialID] = providers[credentialID]
		}
	}
	return refreshed
}

// grantsRefreshed tells GrantRefreshed of the grants a poll found refreshed,
// by credential version and provider, apart from the poll: ending a cooldown
// in the shared store may wait on it. One notifier at a time tells of them,
// and of those later polls find until it is done, so a slow store holds up
// no poll and gathers no goroutines.
func (m *Manager) grantsRefreshed(refreshed map[string]string) {
	if m.grantRefreshed == nil || len(refreshed) == 0 {
		return
	}
	m.credentialMu.Lock()
	idle := m.refreshedGrants == nil
	if idle {
		m.refreshedGrants = map[string]string{}
	}
	maps.Copy(m.refreshedGrants, refreshed)
	m.credentialMu.Unlock()
	if idle {
		m.launch(func(context.Context) { m.tellRefreshedGrants() })
	}
}

// tellRefreshedGrants tells GrantRefreshed of refreshed grants until none is
// left to tell of.
func (m *Manager) tellRefreshedGrants() {
	for {
		m.credentialMu.Lock()
		pending := m.refreshedGrants
		if len(pending) == 0 {
			m.refreshedGrants = nil
			m.credentialMu.Unlock()
			return
		}
		m.refreshedGrants = map[string]string{}
		m.credentialMu.Unlock()
		for credentialID, providerID := range pending {
			m.grantRefreshed(providerID, credentialID)
		}
	}
}

func (m *Manager) serveGrants(installed *Release, served map[string]servedGrant) bool {
	m.credentialMu.Lock()
	defer m.credentialMu.Unlock()
	if installed != m.release.Load() {
		return false
	}
	m.serveGrantsLocked(served)
	return true
}

func (b *credentialBroker) serveGrantsLocked(served map[string]servedGrant) {
	b.grants = served
	maps.DeleteFunc(b.refreshRequested, func(credentialID string, generation int64) bool {
		return served[credentialID].generation != generation
	})
}

// grantSecret returns the secret the manager serves for a credential version
// with a grant: the one holding the grant's current access token.
func (b *credentialBroker) grantSecret(credentialID string) (servedGrant, bool) {
	b.credentialMu.RLock()
	defer b.credentialMu.RUnlock()
	grant, ok := b.grants[credentialID]
	return grant, ok
}

// GrantGeneration returns the generation currently served by this gateway,
// or zero for a credential without a served grant.
func (m *Manager) GrantGeneration(credentialID string) int64 {
	grant, _ := m.grantSecret(credentialID)
	return grant.generation
}

// ReadGrantGenerations reads the generations of the named credentials' grants.
// Static credentials are absent and therefore have generation zero.
func ReadGrantGenerations(ctx context.Context, q database.Queryer, credentials []string) (map[string]int64, error) {
	generations := map[string]int64{}
	if len(credentials) == 0 {
		return generations, nil
	}
	rows, err := q.Query(ctx, "SELECT credential_id::text,generation FROM olp.provider_grants WHERE credential_id=ANY($1::uuid[])", credentials)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var credentialID string
		var generation int64
		if err = rows.Scan(&credentialID, &generation); err != nil {
			return nil, err
		}
		generations[credentialID] = generation
	}
	return generations, rows.Err()
}

// CredentialRefused tells the manager that the upstream refused a credential
// version's secret of the dispatched generation. It asks workers to refresh
// its grant early; the request runs apart from the caller. Credentials outside
// the release's grant poll, including code-only credentials, carry generations
// read with their secrets from the database. RequestRefresh checks those
// generations against the database too. Stale generations and versions that
// may no longer serve, such as one whose grant lapsed, are not refreshed.
func (m *Manager) CredentialRefused(credentialID string, generation int64) {
	if m.requestGrantRefresh == nil || m.Eligibility(credentialID) != routing.Eligible {
		return
	}
	m.credentialMu.Lock()
	grant, ok := m.grants[credentialID]
	if generation < 1 || ok && generation != grant.generation {
		m.credentialMu.Unlock()
		return
	}
	requested := m.refreshRequested[credentialID] == generation
	if !requested {
		m.refreshRequested[credentialID] = generation
	}
	m.credentialMu.Unlock()
	if requested {
		return
	}
	m.launch(func(ctx context.Context) {
		ctx, cancel := context.WithTimeout(ctx, PollInterval)
		defer cancel()
		if err := m.requestGrantRefresh(ctx, credentialID, generation); err != nil {
			m.log.Warn("grant refresh not requested", "credential_id", credentialID, "error", err)
			// A later refusal asks again.
			m.credentialMu.Lock()
			if m.refreshRequested[credentialID] == generation {
				delete(m.refreshRequested, credentialID)
			}
			m.credentialMu.Unlock()
		}
	})
}
