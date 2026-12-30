package release

import (
	"bytes"
	"cmp"
	"context"
	"crypto/hmac"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/identity/workload"
	"github.com/tyk-swe/olp/internal/platform/egress"
	"github.com/tyk-swe/olp/internal/platform/secrets"
	"github.com/tyk-swe/olp/internal/platform/secrets/store"
	"github.com/tyk-swe/olp/internal/routing"
	"github.com/tyk-swe/olp/internal/usage/completeness"
	"github.com/tyk-swe/olp/internal/usage/measurements"
	"github.com/tyk-swe/olp/internal/usage/signals"
)

// Production guarantees: authority is polled every five seconds and a read
// older than sixty seconds (measured monotonically from the read's start)
// stops new admissions. Releases are polled on the same cadence but installed
// independently, so key and credential revocation never wait on a release
// that a gateway cannot install.
const (
	installTimeout      = 30 * time.Second
	PollInterval        = 5 * time.Second
	AuthorityStaleAfter = 60 * time.Second
)

// Share admission errors with authenticators that do not load releases.
var (
	ErrStaleAuthority = authority.ErrStaleAuthority
	ErrInvalidKey     = authority.ErrInvalidKey
	ErrPausedKey      = authority.ErrPausedKey
)

// Release is one installed snapshot pinned for the lifetime of a request.
type Release struct {
	ID          string
	Sequence    int64
	Digest      string
	snapshot    *routing.View
	credentials map[string][]byte
	references  map[string]store.Reference
}

// releaseCandidate owns the state prepared before publication. Rotating grant
// seeds move into the manager's live credential cache, never the pinned release.
type releaseCandidate struct {
	release      *Release
	pins         guardrailPluginPins
	baseSequence int64
	grants       map[string]servedGrant
}

func NewRelease(id string, sequence int64, snapshot *routing.Snapshot, credentials map[string][]byte) (*Release, error) {
	if snapshot == nil {
		return nil, errors.New("snapshot is required")
	}
	frozen, err := snapshot.CompiledView()
	if err != nil {
		return nil, err
	}
	digest, err := frozen.Digest()
	if err != nil {
		return nil, err
	}
	owned := make(map[string][]byte, len(credentials))
	for id, secret := range credentials {
		owned[id] = bytes.Clone(secret)
	}
	return &Release{ID: id, Sequence: sequence, Digest: digest, snapshot: frozen, credentials: owned}, nil
}

func (r *Release) Snapshot() *routing.View {
	if r.snapshot == nil {
		return nil
	}
	view := *r.snapshot
	return &view
}

// Credential returns an independent plaintext credential for fixture setup.
// Serving paths ask the credential source, which borrows immutable bytes.
func (r *Release) Credential(id string) ([]byte, bool) {
	secret, ok := r.credential(id)
	return bytes.Clone(secret), ok
}

func (r *Release) credential(id string) ([]byte, bool) {
	if r == nil {
		return nil, false
	}
	secret, ok := r.credentials[id]
	return secret, ok
}

// AuthorityStatus is exposed for health reporting.
type AuthorityStatus struct {
	Loaded   bool
	ID       string
	Sequence int64
	ReadAt   time.Time
	Stale    bool
}

type ManagerConfig struct {
	Pool                   *pgxpool.Pool
	ReadPool               *pgxpool.Pool
	Installation           string
	Auth                   *secrets.AuthKey
	Keys                   *secrets.KeyRing
	Log                    *slog.Logger
	Hostname               string
	Region                 string
	CountTaskCallback      TaskCallbackCounter
	ExternalSecrets        ExternalSecrets
	Mounted                map[string]MountedProvider
	PrepareGuardrailPlugin func(context.Context, string) (func(), error)
	SyncSharedQuotas       func(ctx context.Context, previous, next *routing.View, skippedGroupIDs ...string) error
	RequestGrantRefresh    func(ctx context.Context, credentialID string, generation int64) error
	IdentityClient         *http.Client
}

type Manager struct {
	authorityCache
	credentialBroker
	releaseInstaller
	taskLifecycle

	pool              *pgxpool.Pool
	readPool          *pgxpool.Pool
	region            string
	installation      string
	auth              *secrets.AuthKey
	log               *slog.Logger
	taskStore         taskCapabilityDatabase
	countTaskCallback TaskCallbackCounter

	inputsMu sync.Mutex
	inputs   atomic.Pointer[measurements.Snapshot]
}

type taskLifecycle struct {
	authorityChanged chan struct{}
	releaseChanged   chan struct{}
	statusChanged    chan struct{}
	wg               sync.WaitGroup
	tasksMu          sync.Mutex
	taskCtx          context.Context
	cancelTask       context.CancelFunc
	started          bool
	stopping         bool
	waitStop         sync.Once
	stopped          chan struct{}
}

func NewManager(config ManagerConfig) *Manager {
	tasks, cancel := context.WithCancel(context.Background())
	m := &Manager{
		authorityCache: authorityCache{
			workloadKeys: workload.NewCache(cmp.Or(config.IdentityClient, egress.IdentityHTTPClient())),
		},
		credentialBroker: credentialBroker{
			keys:                config.Keys,
			externalSecrets:     config.ExternalSecrets,
			mounted:             cloneMounted(config.Mounted),
			requestGrantRefresh: config.RequestGrantRefresh,
			refreshRequested:    map[string]int64{},
		},
		releaseInstaller: releaseInstaller{
			installing:             make(chan struct{}, 1),
			instanceID:             completeness.GatewayInstance(config.Hostname),
			prepareGuardrailPlugin: config.PrepareGuardrailPlugin,
			syncSharedQuotas:       config.SyncSharedQuotas,
		},
		taskLifecycle: taskLifecycle{
			authorityChanged: make(chan struct{}, 1),
			releaseChanged:   make(chan struct{}, 1),
			statusChanged:    make(chan struct{}, 1),
			taskCtx:          tasks,
			cancelTask:       cancel,
			stopped:          make(chan struct{}),
		},
		pool:              config.Pool,
		readPool:          config.ReadPool,
		installation:      config.Installation,
		auth:              config.Auth,
		log:               config.Log,
		region:            config.Region,
		countTaskCallback: config.CountTaskCallback,
	}
	m.release.Store(emptyRelease())
	m.authority.Store(&authorityState{})
	return m
}

func (m *Manager) Region() string { return m.region }

func emptyRelease() *Release {
	return &Release{snapshot: (&routing.Snapshot{Providers: map[string]routing.Provider{}, Routes: map[string]routing.Route{}}).ReadOnly()}
}

func (m *Manager) Start(startup context.Context, grantRefreshed func(providerID, credentialID string)) error {
	if err := startup.Err(); err != nil {
		return err
	}
	m.tasksMu.Lock()
	if m.stopping || m.started {
		m.tasksMu.Unlock()
		return nil
	}
	m.started = true
	m.grantRefreshed = grantRefreshed
	m.wg.Add(1)
	m.tasksMu.Unlock()
	defer m.wg.Done()
	m.launch(m.listenForRuntimeChanges)
	initial, cancel := context.WithCancel(startup)
	stop := context.AfterFunc(m.taskCtx, cancel)
	err := m.Refresh(initial)
	stop()
	cancel()
	if startup.Err() != nil {
		m.cancelTask()
		return startup.Err()
	}
	if err != nil {
		m.log.Warn("runtime refresh failed", "error", err)
	}
	m.poll(m.authorityChanged, PollInterval, m.refreshAuthority)
	m.poll(m.releaseChanged, installTimeout, m.refreshRelease)
	m.poll(nil, PollInterval, m.refreshGrants)
	m.poll(nil, PollInterval, m.refreshInputs)
	m.poll(nil, PollInterval, m.refreshExternalCredentials)
	m.poll(m.statusChanged, PollInterval, m.recordInstallStatus)
	return nil
}

func signal(ch chan<- struct{}) {
	select {
	case ch <- struct{}{}:
	default:
	}
}

func (m *Manager) poll(changes <-chan struct{}, budget time.Duration, refresh func(context.Context) error) {
	m.launch(func(ctx context.Context) {
		ticker := time.NewTicker(PollInterval)
		defer ticker.Stop()
		var lastFailure string
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			case <-changes:
			}
			run, cancel := context.WithTimeout(ctx, budget)
			err := refresh(run)
			cancel()
			if err == nil {
				lastFailure = ""
				continue
			}
			if ctx.Err() == nil && lastFailure != err.Error() {
				m.log.Warn("runtime refresh failed", "error", err)
				lastFailure = err.Error()
			}
		}
	})
}

// StopContext cancels all manager-owned tasks, refuses new tasks, and joins
// them within the caller's drain budget. A timed-out callback remains explicit
// uncertainty; this method never extends the process shutdown deadline.
func (m *Manager) StopContext(ctx context.Context) error {
	m.tasksMu.Lock()
	if !m.stopping {
		m.stopping = true
		m.cancelTask()
	}
	m.tasksMu.Unlock()
	m.waitStop.Do(func() { go func() { m.wg.Wait(); close(m.stopped) }() })
	select {
	case <-m.stopped:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// launch registers ownership before a task starts, including grant refresh
// requests initiated by serving handlers during drain.
func (t *taskLifecycle) launch(task func(context.Context)) bool {
	t.tasksMu.Lock()
	defer t.tasksMu.Unlock()
	if t.stopping {
		return false
	}
	t.wg.Go(func() { task(t.taskCtx) })
	return true
}

// Refresh gives each independent freshness obligation its own polling budget.
// A slow release installation or remote secret cannot consume authority,
// grant, or measurement refresh time. Each state publisher rejects regressions.
func (m *Manager) Refresh(ctx context.Context) error {
	err := m.refreshObligations(ctx, m.refreshAuthority, m.refreshGrants, m.refreshInputs, m.refreshExternalCredentials)
	status, cancel := context.WithTimeout(ctx, PollInterval)
	defer cancel()
	return errors.Join(err, m.recordInstallStatus(status))
}

func (m *Manager) refreshObligations(ctx context.Context, obligations ...func(context.Context) error) error {
	errs := make([]error, len(obligations)+1)
	var wg sync.WaitGroup
	wg.Go(func() {
		run, cancel := context.WithTimeout(ctx, installTimeout)
		defer cancel()
		errs[len(obligations)] = m.refreshRelease(run)
	})
	for i, obligation := range obligations {
		wg.Go(func() {
			run, cancel := context.WithTimeout(ctx, PollInterval)
			defer cancel()
			errs[i] = obligation(run)
		})
	}
	wg.Wait()
	return errors.Join(errs...)
}

func (m *Manager) Release() *Release {
	return new(*m.release.Load())
}

// EndUserDigest derives a project-scoped identity without retaining the identifier.
func (m *Manager) EndUserDigest(projectID *string, identifier string) string {
	return secrets.DigestEndUser(m.auth, projectID, identifier)
}

func (m *Manager) Digest(purpose secrets.DigestPurpose, value string) []byte {
	return m.auth.Digest(purpose, value)
}

// Authenticate resolves an API key against the last authority read. The
// authority it returns is shared with the installed key records: callers read
// it and copy it before changing it.
func (m *Manager) Authenticate(secret string) (*authority.Authority, error) {
	return m.AuthenticateContext(context.Background(), secret)
}

// AuthenticateContext resolves an API key against the last authority read,
// propagating ctx cancellation and deadlines to workload authentication.
func (m *Manager) AuthenticateContext(ctx context.Context, secret string) (*authority.Authority, error) {
	a := m.currentAuthority()
	if !a.loaded || time.Since(a.readAt) > AuthorityStaleAfter {
		return nil, ErrStaleAuthority
	}
	if !strings.HasPrefix(secret, "olp_") {
		return m.authenticateWorkload(ctx, secret)
	}
	presented := secret[len("olp_"):]
	before, after, ok := strings.Cut(presented, "_")
	if !ok {
		return nil, ErrInvalidKey
	}
	record, ok := a.keys[before]
	if !ok {
		return nil, ErrInvalidKey
	}
	// Only a known lookup needs its secret suffix inspected and authenticated.
	if strings.IndexByte(after, '_') >= 0 || record.authority.WorkloadIssuerID != nil || record.expiresAt != nil && !time.Now().Before(*record.expiresAt) || !hmac.Equal(record.digest, m.auth.Digest(secrets.APIKeyDigest, secret)) {
		return nil, ErrInvalidKey
	}
	if record.authority.SnapshotID != a.id {
		// An unchanged record can be shared across generations. Delegation
		// checks the generation in which this particular lookup took place.
		current := record.authority
		current.SnapshotID = a.id
		return &current, nil
	}
	return &record.authority, nil
}

// Authority reports the last authority read for health output.
func (m *Manager) Authority() AuthorityStatus {
	a := m.currentAuthority()
	return AuthorityStatus{Loaded: a.loaded, ID: a.id, Sequence: a.sequence, ReadAt: a.readAt, Stale: !a.loaded || time.Since(a.readAt) > AuthorityStaleAfter}
}

// DesiredGeneration is the newest release ordinal observed in storage; it
// leads the installed release when the newest one failed to install.
func (m *Manager) DesiredGeneration() int64 { return m.desired.Load() }

// HasHardLimits reports whether any key in the pinned authority carries a
// limit the distributed limiter enforces. A limiter outage only degrades
// traffic when such a key exists.
func (m *Manager) HasHardLimits() bool {
	a := m.currentAuthority()
	for _, issuer := range a.workloadIssuers {
		if !issuer.Config.Enabled {
			continue
		}
		for _, auth := range issuer.bindings {
			if auth.Policy.AdmissionLimits().Limited() || auth.ProjectEndUserPolicy != nil {
				return true
			}
		}
	}
	if a.installationBudget.Limited() {
		return true
	}
	for _, p := range a.projectAttributionBudgets {
		if len(p) > 0 {
			return true
		}
	}
	for _, p := range a.organizationBudgets {
		if p.Limited() {
			return true
		}
	}
	for _, p := range a.projectBudgets {
		if p.Limited() {
			return true
		}
	}
	for _, users := range a.projectEndUsers {
		if users.HasLimitedEntries() {
			return true
		}
	}
	for _, record := range a.keys {
		if record.authority.Policy.RouteLimits.Limited() {
			return true
		}
		p := record.authority.Policy
		if p.AdmissionLimits().Limited() || p.EndUserPolicy != nil || record.authority.ProjectEndUserPolicy != nil ||
			record.authority.BudgetGroup.Limits.Limited() {
			return true
		}
	}
	return false
}

func (m *Manager) RoutingInputs() *signals.Inputs {
	if current := m.inputs.Load(); current != nil {
		return new(*current.Inputs)
	}
	return nil
}
func (m *Manager) refreshInputs(ctx context.Context) error {
	now := time.Now()
	current := m.inputs.Load()
	if current != nil && now.Sub(current.Inputs.RefreshedAt()) < signals.RefreshInterval {
		return nil
	}
	inputs, err := measurements.LoadIncremental(ctx, m.pool, now, current)
	if err != nil {
		return fmt.Errorf("routing measurements: %w", err)
	}
	m.inputsMu.Lock()
	if prev := m.inputs.Load(); prev == nil || inputs.Inputs.RefreshedAt().After(prev.Inputs.RefreshedAt()) {
		m.inputs.Store(inputs)
	}
	m.inputsMu.Unlock()
	return nil
}

// BudgetAuthority gives system-origin work the same aggregate caps and freshness
// bound as caller work, without creating an API-key or end-user identity.
func (m *Manager) BudgetAuthority(project *string) (authority.Authority, error) {
	auth := m.currentAuthority()
	if !auth.loaded || time.Since(auth.readAt) > AuthorityStaleAfter {
		return authority.Authority{}, ErrStaleAuthority
	}
	a := authority.Authority{BudgetIncreases: auth.budgetIncreases, InstallationID: m.installation, ProjectID: project, InstallationBudget: auth.installationBudget}
	if project != nil {
		if org, ok := auth.projectOrganizations[*project]; ok {
			a.OrganizationID = &org
			a.OrganizationBudget = auth.organizationBudgets[org]
		}
		a.ProjectBudget = auth.projectBudgets[*project]
		a.ProjectAttributionBudgets = auth.projectAttributionBudgets[*project]
	}
	return a, nil
}
