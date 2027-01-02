package release

import (
	"context"
	"crypto/hmac"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	goruntime "runtime"
	"sync"
	"sync/atomic"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/tyk-swe/olp/internal/connectors"
	"github.com/tyk-swe/olp/internal/guardrails"
	"github.com/tyk-swe/olp/internal/guardrails/credential"
	"github.com/tyk-swe/olp/internal/platform/database"
	"github.com/tyk-swe/olp/internal/platform/secrets"
	"github.com/tyk-swe/olp/internal/routing"
)

type releaseInstaller struct {
	release                atomic.Pointer[Release]
	desired                atomic.Int64
	installing             chan struct{}
	failed                 atomic.Int64
	replica                replicaProgress
	prepareGuardrailPlugin func(context.Context, string) (func(), error)
	syncSharedQuotas       func(ctx context.Context, previous, next *routing.View, skippedGroupIDs ...string) error
	instanceID             string
	publishMu              sync.Mutex
}

func (m *Manager) refreshRelease(ctx context.Context) error {
	select {
	case m.installing <- struct{}{}:
		defer func() { <-m.installing }()
	case <-ctx.Done():
		return ctx.Err()
	}
	var id, digest, installation string
	var sequence int64
	var raw []byte
	err := m.runtimeReadPool().QueryRow(ctx, "SELECT r.id::text,r.sequence,r.sha256,r.snapshot,i.id::text FROM olp.runtime_releases r CROSS JOIN olp.installation i WHERE i.singleton AND r.sequence > $1 ORDER BY r.sequence DESC LIMIT 1", m.release.Load().Sequence).Scan(&id, &sequence, &digest, &raw, &installation)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("release: %w", err)
	}
	if installation != m.installation {
		return errors.New("runtime release database belongs to another installation")
	}
	if sequence > m.desired.Load() {
		m.desired.Store(sequence)
		signal(m.statusChanged)
	}
	defer signal(m.statusChanged)
	candidate, err := m.install(ctx, id, sequence, digest, raw)
	if err != nil {
		return m.installFailure(sequence, err)
	}
	installed, err := m.publishRelease(ctx, candidate)
	if err != nil {
		return m.installFailure(sequence, err)
	}
	if installed {
		m.failed.Store(0)
		release := candidate.release
		m.log.Info("release installed", "sequence", sequence, "sha256", digest, "providers", release.Snapshot().ProviderCount(), "routes", release.Snapshot().RouteCount())
	}
	return nil
}

func (m *Manager) installFailure(sequence int64, err error) error {
	m.failed.Store(sequence)
	return fmt.Errorf("release %d not installed: %w", sequence, err)
}

// ReadPublished reads the exact committed input to installation. Simulation
// must not reconstruct that release from independently edited live tables.
func ReadPublished(ctx context.Context, tx pgx.Tx) (*routing.Snapshot, error) {
	var raw []byte
	var digest string
	var sequence int64
	if err := tx.QueryRow(ctx, "SELECT sequence,sha256,snapshot FROM olp.runtime_releases ORDER BY sequence DESC LIMIT 1").Scan(&sequence, &digest, &raw); err != nil {
		return nil, err
	}
	snapshot, err := decodeSnapshot(raw, digest)
	if err != nil {
		return nil, err
	}
	if snapshot.Generation.Ordinal != sequence {
		return nil, errors.New("snapshot sequence mismatch")
	}
	return snapshot, nil
}

func decodeSnapshot(raw []byte, digest string) (*routing.Snapshot, error) {
	snapshot := &routing.Snapshot{}
	if err := json.Unmarshal(raw, snapshot); err != nil {
		return nil, err
	}
	if snapshot.Providers == nil {
		snapshot.Providers = map[string]routing.Provider{}
	}
	if snapshot.Routes == nil {
		snapshot.Routes = map[string]routing.Route{}
	}
	if err := snapshot.Compile(); err != nil {
		return nil, err
	}
	computed, err := snapshot.Digest()
	if err != nil {
		return nil, err
	}
	if !hmac.Equal([]byte(computed), []byte(digest)) {
		return nil, errors.New("snapshot digest mismatch")
	}
	return snapshot, nil
}

func (m *Manager) install(ctx context.Context, id string, sequence int64, digest string, raw []byte) (*releaseCandidate, error) {
	snapshot, err := decodeSnapshot(raw, digest)
	if err != nil {
		return nil, err
	}
	release := &Release{ID: id, Sequence: sequence, Digest: digest, snapshot: snapshot.ReadOnly(), credentials: map[string][]byte{}}
	m.credentialMu.RLock()
	candidate := &releaseCandidate{release: release, baseSequence: m.release.Load().Sequence}
	knownGrants := m.grants
	m.credentialMu.RUnlock()
	refs, versions := snapshot.GuardrailDependencies()
	if err := m.readReleaseMaterial(ctx, snapshot, candidate, knownGrants, refs); err != nil {
		return nil, err
	}
	if err := m.prepareDependencies(ctx, candidate, versions); err != nil {
		return nil, err
	}
	return candidate, nil
}

func (m *Manager) readReleaseMaterial(ctx context.Context, snapshot *routing.Snapshot, candidate *releaseCandidate, knownGrants map[string]servedGrant, refs []guardrails.CredentialRef) error {
	release := candidate.release
	if m.keys == nil {
		credentials, err := installMounted(snapshot, m.mounted)
		if err != nil {
			return err
		}
		release.credentials = credentials
		return nil
	}
	tx, err := m.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := m.readReleaseMaterialTx(ctx, tx, snapshot, candidate, knownGrants, refs); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (m *Manager) readReleaseMaterialTx(ctx context.Context, q database.Queryer, snapshot *routing.Snapshot, candidate *releaseCandidate, knownGrants map[string]servedGrant, refs []guardrails.CredentialRef) error {
	release := candidate.release
	if err := m.loadReleaseCredentials(ctx, q, snapshot, release); err != nil {
		return err
	}
	guardrailSecrets, err := credential.LoadBatch(ctx, q, m.keys, m.installation, refs)
	if err != nil {
		return err
	}
	maps.Copy(release.credentials, guardrailSecrets)
	candidate.grants, err = m.readGrants(ctx, q, grantProviders(release.Snapshot()), knownGrants)
	return err
}

func (m *Manager) loadReleaseCredentials(ctx context.Context, q database.Queryer, snapshot *routing.Snapshot, release *Release) error {
	type credentialRef struct {
		providerID   string
		credentialID string
	}
	var credentialIDs []string
	var networkRefs []credentialRef
	for _, provider := range snapshot.Providers {
		if provider.Network != nil && provider.Network.CredentialID != "" {
			networkRefs = append(networkRefs, credentialRef{providerID: provider.ID, credentialID: provider.Network.CredentialID})
		}
		for _, slot := range provider.Slots {
			if slot.CredentialID != nil {
				credentialIDs = append(credentialIDs, *slot.CredentialID)
			}
		}
	}
	var err error
	release.references, err = readExternalReferences(ctx, q, credentialIDs)
	if err != nil {
		return err
	}
	var slotRefs []credentialRef
	for _, provider := range snapshot.Providers {
		// Grant tokens rotate beneath the pinned credential version. Only
		// static credentials belong in the release's cache; Secret reads
		// grants from the poll or authority even after a newer publication.
		if provider.AuthMode == connectors.AuthGrant {
			continue
		}
		for _, slot := range provider.Slots {
			if slot.CredentialID == nil {
				continue
			}
			if _, external := release.references[*slot.CredentialID]; external {
				continue
			}
			slotRefs = append(slotRefs, credentialRef{providerID: provider.ID, credentialID: *slot.CredentialID})
		}
	}
	if len(networkRefs) > 0 {
		networkIDs := make([]string, 0, len(networkRefs))
		seenNetwork := make(map[string]struct{}, len(networkRefs))
		for _, ref := range networkRefs {
			if _, ok := seenNetwork[ref.credentialID]; !ok {
				seenNetwork[ref.credentialID] = struct{}{}
				networkIDs = append(networkIDs, ref.credentialID)
			}
		}
		rows, err := q.Query(ctx, "SELECT id::text, provider_id::text FROM olp.provider_network_credentials WHERE id=ANY($1::uuid[])", networkIDs)
		if err != nil {
			return err
		}
		owners := make(map[string]string, len(networkIDs))
		for rows.Next() {
			var id, owner string
			if err := rows.Scan(&id, &owner); err != nil {
				rows.Close()
				return err
			}
			owners[id] = owner
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		for _, ref := range networkRefs {
			if owner, ok := owners[ref.credentialID]; !ok || owner != ref.providerID {
				return fmt.Errorf("provider %s network credential unavailable", ref.providerID)
			}
		}
	}
	secretIDs := make([]string, 0, len(networkRefs)+len(slotRefs))
	for _, ref := range networkRefs {
		secretIDs = append(secretIDs, ref.credentialID)
	}
	for _, ref := range slotRefs {
		secretIDs = append(secretIDs, ref.credentialID)
	}
	loaded, err := m.keys.ReadBatch(ctx, q, m.installation, secretIDs, secrets.ProviderCredential)
	if err != nil {
		return err
	}
	for _, ref := range networkRefs {
		secret, ok := loaded[ref.credentialID]
		if !ok {
			return fmt.Errorf("provider %s network credential unavailable", ref.providerID)
		}
		release.credentials[ref.credentialID] = secret
	}
	for _, ref := range slotRefs {
		if _, done := release.credentials[ref.credentialID]; done {
			continue
		}
		secret, ok := loaded[ref.credentialID]
		if !ok {
			return fmt.Errorf("credential %s for provider %s: %w", ref.credentialID, ref.providerID, pgx.ErrNoRows)
		}
		release.credentials[ref.credentialID] = secret
	}
	return nil
}

func (m *Manager) prepareDependencies(ctx context.Context, candidate *releaseCandidate, versions []string) (err error) {
	defer func() {
		if err != nil {
			candidate.pins.close()
		}
	}()
	if len(versions) > 0 && m.prepareGuardrailPlugin == nil {
		return errors.New("guardrail plugin unavailable")
	}
	for _, version := range versions {
		unpin, failure := m.prepareGuardrailPlugin(ctx, version)
		if failure != nil {
			return fmt.Errorf("guardrail plugin could not be preloaded: %w", failure)
		}
		candidate.pins = append(candidate.pins, unpin)
	}
	return m.refreshReferences(ctx, candidate.release.references, 0)
}

// publishRelease advances release identity and its initial grant membership
// together. Grant polls keep making progress while installation performs remote
// I/O, but cannot publish old membership after this transition. A seed read
// before a concurrent rotation never replaces a newer cached token.
func (m *Manager) publishRelease(ctx context.Context, candidate *releaseCandidate) (installed bool, err error) {
	defer func() {
		if !installed {
			candidate.pins.close()
		}
	}()
	m.publishMu.Lock()
	defer m.publishMu.Unlock()
	current := m.release.Load()
	if err := ctx.Err(); err != nil {
		return false, err
	}
	if candidate.release.Sequence <= current.Sequence {
		return false, nil
	}
	// An intervening release may have pruned a newer observed generation of
	// a credential this candidate brings back. Retry preparation against that
	// release instead of resurrecting an older token or retaining old secrets.
	if len(candidate.grants) > 0 && candidate.baseSequence != current.Sequence {
		return false, nil
	}
	if m.syncSharedQuotas != nil {
		retiredGroupIDs, err := m.sharedQuotaRetirements(ctx, current.Sequence, candidate.release.Sequence)
		if err != nil {
			return false, err
		}
		if err := m.syncSharedQuotas(ctx, current.Snapshot(), candidate.release.Snapshot(), retiredGroupIDs...); err != nil {
			return false, err
		}
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}
	m.credentialMu.Lock()
	for credentialID, previous := range m.grants {
		if seeded, ok := candidate.grants[credentialID]; ok && previous.generation >= seeded.generation {
			candidate.grants[credentialID] = previous
		}
	}
	refreshed := advancedGrants(grantProviders(candidate.release.Snapshot()), m.grants, candidate.grants)
	m.serveGrantsLocked(candidate.grants)
	if len(candidate.pins) > 0 {
		goruntime.AddCleanup(candidate.release.snapshot, guardrailPluginPins.close, candidate.pins)
	}
	m.release.Store(candidate.release)
	m.credentialMu.Unlock()
	m.grantsRefreshed(refreshed)
	return true, nil
}

func (m *Manager) sharedQuotaRetirements(ctx context.Context, current, next int64) ([]string, error) {
	if next-current <= 1 {
		return nil, nil
	}
	rows, err := m.runtimeReadPool().Query(ctx, `
		SELECT DISTINCT project_id, group_name
		FROM olp.runtime_shared_quota_retirements
		WHERE sequence > $1 AND sequence <= $2`, current, next)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (string, error) {
		var project, group string
		if err := row.Scan(&project, &group); err != nil {
			return "", err
		}
		return routing.SharedTokenQuotaGroupID(project, group), nil
	})
}

const recordInstallStatusSQL = `INSERT INTO olp.runtime_install_status(gateway_instance,desired_generation,installed_generation,failed,authority_sequence)
 VALUES($1,$2,$3,$4,$5) ON CONFLICT(gateway_instance) DO UPDATE SET desired_generation=EXCLUDED.desired_generation,
 installed_generation=EXCLUDED.installed_generation,failed=EXCLUDED.failed,authority_sequence=EXCLUDED.authority_sequence,checked_at=now()`

const expireInstallStatusSQL = `DELETE FROM olp.runtime_install_status WHERE checked_at<now()-interval '1 day'`

func (m *Manager) recordInstallStatus(ctx context.Context) error {
	desired, installed, failed, authoritySequence := m.installStatus()
	_, err := m.pool.Exec(ctx, recordInstallStatusSQL, m.instanceID, desired, installed, failed, authoritySequence)
	return err
}

func (m *Manager) installStatus() (int64, int64, bool, int64) {
	failed := m.failed.Load()
	desired, installed := m.desired.Load(), m.release.Load().Sequence
	return desired, installed, desired > installed && failed == desired, m.currentAuthority().sequence
}

func ExpireInstallStatus(ctx context.Context, pool *pgxpool.Pool) error {
	_, err := pool.Exec(ctx, expireInstallStatusSQL)
	return err
}

// A release owns these cache references. Its GC cleanup can only run after
// the manager and all requests have stopped retaining the release.
type guardrailPluginPins []func()

func (p guardrailPluginPins) close() {
	for _, unpin := range p {
		if unpin != nil {
			unpin()
		}
	}
}
