package capture

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"math/big"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/tyk-swe/olp/internal/domain/ptr"
	"github.com/tyk-swe/olp/internal/export/destination"
	"github.com/tyk-swe/olp/internal/guardrails"
	"github.com/tyk-swe/olp/internal/platform/secrets"
)

const (
	queueSize          = 64
	deliverWorkers     = 4
	projectMinuteBytes = 4 << 20
	maxProjects        = 4096
	maxCollectors      = 256
	cacheRefresh       = 5 * time.Second
	cacheTimeout       = 3 * time.Second
	cacheTTL           = 15 * time.Second
	localPurgeInterval = 5 * time.Minute
	localPurgeBatch    = 1000
)

type Manager struct {
	pool         *pgxpool.Pool
	keys         *secrets.KeyRing
	installation string
	sender       *destination.Sender
	log          *slog.Logger

	cache      atomic.Pointer[snapshot]
	engines    map[[32]byte]*guardrails.Engine
	budget     budget
	queue      chan queued
	stopped    bool // protected by budget.mu, which serializes enqueue
	collectors atomic.Int64

	queued          atomic.Int64
	delivered       atomic.Int64
	dropped         atomic.Int64
	droppedByReason [len(reasonLabels)]atomic.Int64
	failed          atomic.Int64
	redactionFailed atomic.Int64
}

func NewManager(pool *pgxpool.Pool, keys *secrets.KeyRing, installation string, sender *destination.Sender, log *slog.Logger) *Manager {
	return &Manager{
		pool: pool, keys: keys, installation: installation, sender: sender, log: log,
		budget: budget{windows: map[string]window{}},
		queue:  make(chan queued, queueSize),
	}
}

type scopeKey struct {
	project string
	route   string
}

type snapshot struct {
	byProjectRoute    map[scopeKey][]active
	byRouteOnly       map[string][]active
	byProjectWildcard map[string][]active
	unscoped          []active
	at                time.Time
}

func newSnapshot(policies []active, at time.Time) *snapshot {
	s := &snapshot{at: at}
	for i, p := range policies {
		p.order = i
		p.keySet = selectorSet(p.KeyIDs)
		p.userSet = selectorSet(p.EndUsers)
		switch {
		case p.ProjectID != nil && p.Route != nil:
			if s.byProjectRoute == nil {
				s.byProjectRoute = make(map[scopeKey][]active)
			}
			k := scopeKey{project: *p.ProjectID, route: *p.Route}
			s.byProjectRoute[k] = append(s.byProjectRoute[k], p)
		case p.Route != nil:
			if s.byRouteOnly == nil {
				s.byRouteOnly = make(map[string][]active)
			}
			s.byRouteOnly[*p.Route] = append(s.byRouteOnly[*p.Route], p)
		case p.ProjectID != nil:
			if s.byProjectWildcard == nil {
				s.byProjectWildcard = make(map[string][]active)
			}
			s.byProjectWildcard[*p.ProjectID] = append(s.byProjectWildcard[*p.ProjectID], p)
		default:
			s.unscoped = append(s.unscoped, p)
		}
	}
	return s
}

func selectorSet(values []string) map[string]struct{} {
	if len(values) == 0 {
		return nil
	}
	set := make(map[string]struct{}, len(values))
	for _, value := range values {
		set[value] = struct{}{}
	}
	return set
}

func (s *snapshot) match(project, route, key, endUser string, now time.Time) (active, bool) {
	best, found := firstMatch(s.byProjectRoute[scopeKey{project: project, route: route}], project, route, key, endUser, now, -1)
	maxOrder := -1
	if found {
		maxOrder = best.order
	}
	if routeMatch, ok := firstMatch(s.byRouteOnly[route], project, route, key, endUser, now, maxOrder); ok {
		return routeMatch, true
	}
	if found {
		return best, true
	}
	if p, ok := firstMatch(s.byProjectWildcard[project], project, route, key, endUser, now, -1); ok {
		return p, true
	}
	return firstMatch(s.unscoped, project, route, key, endUser, now, -1)
}

func firstMatch(policies []active, project, route, key, endUser string, now time.Time, beforeOrder int) (active, bool) {
	for i := range policies {
		p := &policies[i]
		if beforeOrder >= 0 && p.order >= beforeOrder {
			break
		}
		if beforeExpiry(p.ExpiresAt, now) && p.matches(project, route, key, endUser) {
			return *p, true
		}
	}
	return active{}, false
}

type active struct {
	Policy
	ratio     *big.Rat
	redaction redaction
	order     int
	keySet    map[string]struct{}
	userSet   map[string]struct{}
}

func (p *active) matches(project, route, key, endUser string) bool {
	if p.ProjectID != nil && *p.ProjectID != project {
		return false
	}
	if p.Route != nil && *p.Route != route {
		return false
	}
	if len(p.keySet) > 0 {
		if _, ok := p.keySet[key]; !ok {
			return false
		}
	}
	if len(p.userSet) > 0 {
		if _, ok := p.userSet[endUser]; !ok {
			return false
		}
	}
	return true
}

type redaction interface {
	engineFor(project string) (*guardrails.Engine, bool)
}

type unredacted struct{}

type pinned struct {
	engine  *guardrails.Engine
	project string
}

type unavailable struct{}

func (unredacted) engineFor(string) (*guardrails.Engine, bool) { return nil, true }

func (p pinned) engineFor(project string) (*guardrails.Engine, bool) {
	return p.engine, p.project == project
}

func (unavailable) engineFor(string) (*guardrails.Engine, bool) { return nil, false }

// Resolution describes how a capture policy resolved a caller's opt-out request.
type Resolution uint8

const (
	ResolutionNone Resolution = iota
	ResolutionBypassed
	ResolutionEnforced
)

func (r Resolution) OptedOut() bool {
	return r == ResolutionBypassed
}

func (r Resolution) HeaderValue() string {
	switch r {
	case ResolutionBypassed:
		return "bypassed"
	case ResolutionEnforced:
		return "enforced"
	default:
		return ""
	}
}

func (m *Manager) Resolve(project, route, key, endUser, requestID string, clientOptOut bool) (*Collector, Resolution) {
	cached := m.cache.Load()
	if cached == nil || time.Since(cached.at) > cacheTTL {
		return nil, ResolutionNone
	}
	policy, ok := cached.match(project, route, key, endUser, time.Now())
	if !ok || !sampled(policy.ratio, policy.ID, requestID) {
		return nil, ResolutionNone
	}
	if clientOptOut && policy.AllowClientOptOut {
		m.drop(dropClientOptOut)
		return nil, ResolutionBypassed
	}
	engine, ok := policy.redaction.engineFor(project)
	if !ok {
		m.redactionFailed.Add(1)
		m.drop(dropRedactionUnavailable)
		return nil, ResolutionNone
	}
	if m.collectors.Add(1) > maxCollectors {
		m.collectors.Add(-1)
		m.drop(dropCollectorLimit)
		return nil, ResolutionNone
	}
	resolution := ResolutionNone
	if clientOptOut {
		resolution = ResolutionEnforced
	}
	return &Collector{manager: m, policyID: policy.ID, etag: policy.ETag, requestID: requestID, maxBytes: policy.MaxBytes, include: policy.Include, redactor: engine, expiresAt: policy.ExpiresAt, localRetention: policy.LocalRetentionEnabled}, resolution
}

func (m *Manager) drop(reason dropReason) {
	m.dropped.Add(1)
	m.droppedByReason[reason].Add(1)
}

// SeedPoliciesForTest installs static unredacted capture policies directly into
// the manager cache for in-process gateway tests without a database.
func (m *Manager) SeedPoliciesForTest(policies ...Policy) {
	items := make([]active, len(policies))
	for i, p := range policies {
		ratio, ok := new(big.Rat).SetString(p.SampleRatio)
		if !ok {
			panic("capture policy " + p.ID + " has an unreadable sample ratio")
		}
		items[i] = active{Policy: p, ratio: ratio, redaction: unredacted{}}
	}
	m.cache.Store(newSnapshot(items, time.Now()))
}

func (m *Manager) Run(ctx context.Context) {
	var wg sync.WaitGroup
	wg.Go(func() { m.reloadLoop(ctx) })
	wg.Go(func() { m.deliverLoop(ctx, deliverWorkers, m.deliver) })
	wg.Go(func() { m.purgeLocalLoop(ctx) })
	wg.Wait()
}

func (m *Manager) purgeLocalLoop(ctx context.Context) {
	ticker := time.NewTicker(localPurgeInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			m.purgeExpiredLocal(ctx)
		}
	}
}

func (m *Manager) purgeExpiredLocal(ctx context.Context) {
	if m.pool == nil {
		return
	}
	purgeCtx, cancel := context.WithTimeout(ctx, cacheTimeout)
	defer cancel()
	if err := pgx.BeginFunc(purgeCtx, m.pool, func(tx pgx.Tx) error {
		_, err := PurgeExpiredLocalPayloads(purgeCtx, tx, time.Now(), localPurgeBatch)
		return err
	}); err != nil && ctx.Err() == nil {
		m.log.Warn("local capture payload purge failed", "code", "database", "error", err)
	}
}

// PurgeExpiredLocalPayloads deletes up to limit locally retained capture payloads
// whose expires_at timestamp is at or before now.
func PurgeExpiredLocalPayloads(ctx context.Context, tx pgx.Tx, now time.Time, limit int) (int64, error) {
	tag, err := tx.Exec(ctx, purgeExpiredLocalPayloadsSQL, now.UTC(), limit)
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}

func (m *Manager) reloadLoop(ctx context.Context) {
	for {
		m.reload(ctx)
		select {
		case <-ctx.Done():
			return
		case <-time.After(cacheRefresh):
		}
	}
}

func (m *Manager) reload(ctx context.Context) {
	ctx, cancel := context.WithTimeout(ctx, cacheTimeout)
	defer cancel()
	policies, err := m.load(ctx)
	if err != nil {
		m.cache.Store(nil)
		m.log.Warn("capture policy load failed", "code", "database", "error", err)
		return
	}
	m.cache.Store(newSnapshot(policies, time.Now()))
	m.budget.prune(time.Now())
}

type loadedPolicy struct {
	policy  Policy
	project *string
}

func (m *Manager) load(ctx context.Context) ([]active, error) {
	rows, err := m.pool.Query(ctx, loadPoliciesSQL)
	if err != nil {
		return nil, err
	}
	loaded, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (loadedPolicy, error) {
		var raw []byte
		var l loadedPolicy
		if err := row.Scan(&raw, &l.project); err != nil {
			return l, err
		}
		return l, json.Unmarshal(raw, &l.policy)
	})
	if err != nil {
		return nil, err
	}
	definitions, definitionsErr := loadDefinitions(ctx, m.pool)
	return m.activate(ctx, loaded, definitions, definitionsErr)
}

func (m *Manager) activate(ctx context.Context, loaded []loadedPolicy, definitions map[string]guardrails.Revision, definitionsErr error) ([]active, error) {
	policies := make([]active, len(loaded))
	nextEngines := make(map[[32]byte]*guardrails.Engine, len(m.engines))
	for i, l := range loaded {
		ratio, ok := new(big.Rat).SetString(l.policy.SampleRatio)
		if !ok {
			return nil, fmt.Errorf("capture policy %s has an unreadable sample ratio", l.policy.ID)
		}
		policies[i] = active{
			Policy:    l.policy,
			ratio:     ratio,
			redaction: compiled(ctx, l.policy, ptr.Value(l.project), definitions, definitionsErr, m.engines, nextEngines),
		}
	}
	m.engines = nextEngines
	return policies, nil
}

func compiled(ctx context.Context, p Policy, project string, definitions map[string]guardrails.Revision, definitionsErr error, prev, next map[[32]byte]*guardrails.Engine) redaction {
	if ctx.Err() != nil || definitionsErr != nil && len(p.Redact) > 0 {
		return unavailable{}
	}
	fp, hasRedactors, err := redactorFingerprint(project, p.Redact, p.RedactorRevisions, definitions)
	if err != nil {
		return unavailable{}
	}
	if !hasRedactors {
		return unredacted{}
	}
	if engine, ok := next[fp]; ok {
		return pinned{engine: engine, project: project}
	}
	if engine, ok := prev[fp]; ok {
		next[fp] = engine
		return pinned{engine: engine, project: project}
	}
	engine, err := compile(project, p.Redact, p.RedactorRevisions, definitions)
	switch {
	case err != nil:
		return unavailable{}
	case engine == nil:
		return unredacted{}
	}
	next[fp] = engine
	return pinned{engine: engine, project: project}
}

type queued struct {
	policyID, etag string
	requestID      string
	projectID      string
	at             time.Time
	record         []byte
	local          *LocalPayload
}

func (m *Manager) enqueue(item queued, expiresAt *time.Time) bool {
	if len(item.record) > maxRecord {
		if beforeExpiry(expiresAt, time.Now()) {
			m.drop(dropTooLarge)
		}
		return false
	}
	reason := dropBudgetExceeded
	if !m.budget.admit(item.projectID, len(item.record), item.at, func() bool {
		if !beforeExpiry(expiresAt, time.Now()) {
			return false
		}
		if m.stopped {
			reason = dropStale
			return false
		}
		select {
		case m.queue <- item:
			return true
		default:
			reason = dropQueueFull
			return false
		}
	}) {
		if beforeExpiry(expiresAt, time.Now()) {
			m.drop(reason)
		}
		return false
	}
	m.queued.Add(1)
	return true
}

type window struct {
	start time.Time
	bytes int
}

type budget struct {
	mu      sync.Mutex
	windows map[string]window
}

func (b *budget) admit(project string, size int, now time.Time, push func() bool) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	current := b.current(project, now)
	if current.bytes+size > projectMinuteBytes || !b.tracks(project, now) || !push() {
		return false
	}
	b.windows[project] = window{start: current.start, bytes: current.bytes + size}
	return true
}

func (b *budget) current(project string, now time.Time) window {
	w := b.windows[project]
	if now.Sub(w.start) > time.Minute {
		return window{start: now}
	}
	return w
}

func (b *budget) tracks(project string, now time.Time) bool {
	if _, known := b.windows[project]; known || len(b.windows) < maxProjects {
		return true
	}
	b.pruneLocked(now)
	return len(b.windows) < maxProjects
}

func (b *budget) prune(now time.Time) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.pruneLocked(now)
}

func (b *budget) pruneLocked(now time.Time) {
	maps.DeleteFunc(b.windows, func(_ string, w window) bool { return now.Sub(w.start) > time.Minute })
}
