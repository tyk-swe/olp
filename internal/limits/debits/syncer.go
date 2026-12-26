package debits

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/tyk-swe/olp/internal/domain/ids"
	"github.com/tyk-swe/olp/internal/limits"
	"github.com/tyk-swe/olp/internal/limits/ledger"
	"github.com/tyk-swe/olp/internal/limits/scripts"
	"golang.org/x/sync/singleflight"
)

type Session struct {
	*Store
	*Syncer
}

func NewSession(store *Store, syncer *Syncer) *Session {
	return &Session{Store: store, Syncer: syncer}
}

const (
	versionCacheSize  = 8192
	reconcileBatch    = 128
	firstOwner        = "00000000-0000-0000-0000-000000000000"
	syncFlightTimeout = 10 * time.Second
)

type versionCache struct {
	mu   sync.Mutex
	seen map[string]int64
}

func (c *versionCache) current(owner string, version int64) bool {
	if version == 0 {
		return true
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.seen[owner] >= version
}

func (c *versionCache) record(owner string, version int64) {
	if version == 0 {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.seen == nil {
		c.seen = map[string]int64{}
	}
	if cur, ok := c.seen[owner]; ok {
		if version <= cur {
			return
		}
		c.seen[owner] = version
		return
	}
	if len(c.seen) >= versionCacheSize {
		for evicted := range c.seen {
			delete(c.seen, evicted)
			break
		}
	}
	c.seen[owner] = version
}

type basisProjection struct {
	snapshot limits.Snapshot
	durable  scripts.Durable
}

type ownerProjection struct {
	version int64
	bases   [2]basisProjection
}

type Syncer struct {
	store      *Store
	scripts    scripts.Runner
	versions   versionCache
	syncFlight singleflight.Group

	flightTimeout   time.Duration
	readProjection  func(context.Context, string) (ownerProjection, error)
	installSnapshot func(context.Context, limits.Snapshot, *scripts.Durable) (limits.Installed, error)

	reconcileMu    sync.Mutex
	reconcileAfter string
}

func NewSyncer(store *Store, runner scripts.Runner) *Syncer {
	return &Syncer{store: store, scripts: runner, versions: versionCache{seen: map[string]int64{}}, reconcileAfter: firstOwner}
}

func (y *Syncer) SyncOwner(ctx context.Context, owner string) error {
	_, err := y.syncOwnerVersion(ctx, owner)
	return err
}

func (y *Syncer) syncOwnerVersion(ctx context.Context, owner string) (int64, error) {
	if !ids.Valid(owner) {
		return 0, ErrAuthority
	}
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	timeout := y.flightTimeout
	if timeout <= 0 {
		timeout = syncFlightTimeout
	}
	ch := y.syncFlight.DoChan(owner, func() (any, error) {
		flightCtx, cancel := context.WithTimeout(context.Background(), timeout)
		defer cancel()
		return y.syncOwnerOnce(flightCtx, owner)
	})
	select {
	case res := <-ch:
		if res.Err != nil {
			return 0, res.Err
		}
		version, _ := res.Val.(int64)
		return version, nil
	case <-ctx.Done():
		return 0, ctx.Err()
	}
}

func (y *Syncer) syncOwnerOnce(ctx context.Context, owner string) (int64, error) {
	proj, err := y.loadOwnerProjection(ctx, owner)
	if err != nil {
		return 0, err
	}
	if err := y.installOwnerProjection(ctx, owner, proj); err != nil {
		return 0, err
	}
	return proj.version, nil
}

func (y *Syncer) loadOwnerProjection(ctx context.Context, owner string) (ownerProjection, error) {
	if y.readProjection != nil {
		return y.readProjection(ctx, owner)
	}
	var proj ownerProjection
	err := y.store.inReadSnapshotTx(ctx, func(tx pgx.Tx) error {
		var err error
		proj, err = readOwnerProjectionTx(ctx, tx, owner)
		return err
	})
	return proj, err
}

func readOwnerProjectionTx(ctx context.Context, tx pgx.Tx, owner string) (ownerProjection, error) {
	w, err := ledger.CurrentBudgetWindows(ctx, tx, time.Now())
	if err != nil {
		return ownerProjection{}, err
	}
	var version int64
	if err := tx.QueryRow(ctx, `SELECT COALESCE((SELECT version FROM olp.execution_debit_versions WHERE owner_id=$1),0)`, owner).Scan(&version); err != nil {
		return ownerProjection{}, err
	}
	proj := ownerProjection{version: version}
	for i, basis := range [...]limits.Basis{limits.BasisCost, limits.BasisCharge} {
		durable := scripts.Durable{Version: version}
		if err := tx.QueryRow(ctx, `SELECT COALESCE(sum(GREATEST(0,o.bound-CASE WHEN o.basis='charge' THEN d.observed_charge ELSE d.observed_cost END)),0)::text,COALESCE(bool_or(d.bound_violation OR d.state='conflict'),false)
 FROM olp.execution_debit_owners o JOIN olp.execution_debits d ON d.id=o.dispatch_id
 WHERE o.owner_id=$1 AND o.basis=$2 AND d.closed_at IS NULL`, owner, basis).Scan(&durable.Open, &durable.Blocked); err != nil {
			return ownerProjection{}, err
		}
		snapshot, err := spendTx(ctx, tx, limits.Owner{ID: owner, Basis: basis}, w)
		if err != nil {
			return ownerProjection{}, err
		}
		proj.bases[i] = basisProjection{snapshot: snapshot, durable: durable}
	}
	return proj, nil
}

func (y *Syncer) installOwnerProjection(ctx context.Context, owner string, proj ownerProjection) error {
	install := y.installSnapshot
	if install == nil {
		install = y.scripts.InstallSnapshot
	}
	stale := false
	for _, b := range proj.bases {
		durable := b.durable
		if _, err := install(ctx, b.snapshot, &durable); err != nil {
			if errors.Is(err, scripts.ErrStaleDurableVersion) {
				stale = true
				continue
			}
			return err
		}
	}
	if !stale {
		y.versions.record(owner, proj.version)
	}
	return nil
}

func (y *Syncer) syncOwnerTx(ctx context.Context, tx pgx.Tx, owner string) error {
	proj, err := readOwnerProjectionTx(ctx, tx, owner)
	if err != nil {
		return err
	}
	return y.installOwnerProjection(ctx, owner, proj)
}

type windowSpend struct {
	kind, total string
	missing     int64
}

func spendTx(ctx context.Context, tx pgx.Tx, owner limits.Owner, w limits.Windows) (limits.Snapshot, error) {
	rows, err := tx.Query(ctx, `SELECT window_kind,sum(CASE WHEN $2='charge' THEN charged ELSE accrued END)::text,
 sum(CASE WHEN $2='charge' THEN uncharged_attempts ELSE unpriced_attempts END)::bigint
 FROM olp.execution_owner_spend WHERE owner_id=$1 AND ((window_kind='day' AND window_id=$3) OR (window_kind='month' AND window_id=$4) OR (window_kind='week' AND window_id=$5)) GROUP BY window_kind`, owner.ID, string(owner.Basis), w.DailyID, w.MonthlyID, w.WeeklyID)
	if err != nil {
		return limits.Snapshot{}, err
	}
	spent, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (windowSpend, error) {
		var s windowSpend
		err := row.Scan(&s.kind, &s.total, &s.missing)
		return s, err
	})
	if err != nil {
		return limits.Snapshot{}, err
	}
	by := make(map[string]windowSpend, len(spent))
	for _, s := range spent {
		by[s.kind] = s
	}
	day, month, week := by["day"], by["month"], by["week"]
	if day.total == "" || month.total == "" || week.total == "" {
		return limits.Snapshot{}, limits.ErrUninitializedCost
	}
	return limits.Snapshot{
		OwnerID:          owner.ID,
		Basis:            owner.Basis,
		Windows:          w,
		DailyAccrued:     day.total,
		WeeklyAccrued:    week.total,
		MonthlyAccrued:   month.total,
		UnpricedAttempts: month.missing,
	}, nil
}

type ownerAccountingQuerier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

func (y *Syncer) CheckOwnerAccounting(ctx context.Context, owner string) error {
	var pending bool
	var version int64
	if err := y.store.pool.QueryRow(ctx, `SELECT olp.has_pending_resource_usage($1::uuid),COALESCE((SELECT version FROM olp.execution_debit_versions WHERE owner_id=$1::uuid),0)`, owner).Scan(&pending, &version); err != nil {
		return err
	}
	if pending {
		return limits.ErrUninitializedCost
	}
	return ensureOwnerVersion(ctx, owner, version, &y.versions, y.syncOwnerVersion)
}

func ensureOwnerVersion(ctx context.Context, owner string, version int64, versions *versionCache, syncOwner func(context.Context, string) (int64, error)) error {
	if versions.current(owner, version) {
		return nil
	}
	synced, err := syncOwner(ctx, owner)
	if err != nil {
		return err
	}
	if synced < version && !versions.current(owner, version) {
		if _, err := syncOwner(ctx, owner); err != nil {
			return err
		}
	}
	return nil
}

func (y *Syncer) CheckOwnersAccounting(ctx context.Context, owners []string) error {
	unique := uniqueOwners(owners)
	if len(unique) == 0 {
		return nil
	}
	if len(unique) == 1 {
		return y.CheckOwnerAccounting(ctx, unique[0])
	}
	return checkOwnersAccounting(ctx, y.store.pool, unique, &y.versions, y.syncOwnerVersion)
}

func checkOwnersAccounting(ctx context.Context, q ownerAccountingQuerier, owners []string, versions *versionCache, syncOwner func(context.Context, string) (int64, error)) error {
	rows, err := q.Query(ctx, `SELECT u.owner::text,olp.has_pending_resource_usage(u.owner),COALESCE(v.version,0)
 FROM unnest($1::uuid[]) AS u(owner)
 LEFT JOIN olp.execution_debit_versions v ON v.owner_id=u.owner`, owners)
	if err != nil {
		return err
	}
	type ownerStatus struct {
		owner   string
		pending bool
		version int64
	}
	statuses, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (ownerStatus, error) {
		var s ownerStatus
		err := row.Scan(&s.owner, &s.pending, &s.version)
		return s, err
	})
	if err != nil {
		return err
	}
	for _, s := range statuses {
		if s.pending {
			return limits.ErrUninitializedCost
		}
	}
	for _, s := range statuses {
		if err := ensureOwnerVersion(ctx, s.owner, s.version, versions, syncOwner); err != nil {
			return err
		}
	}
	return nil
}

func uniqueOwners(owners []string) []string {
	if len(owners) <= 1 {
		return owners
	}
	seen := make(map[string]struct{}, len(owners))
	unique := make([]string, 0, len(owners))
	for _, owner := range owners {
		if _, ok := seen[owner]; ok {
			continue
		}
		seen[owner] = struct{}{}
		unique = append(unique, owner)
	}
	return unique
}

func (y *Syncer) Admit(ctx context.Context, id, claim string, boundaries []limits.Boundary) error {
	return y.store.inTx(ctx, func(tx pgx.Tx) error {
		var state State
		if err := tx.QueryRow(ctx, `SELECT state FROM olp.execution_debits WHERE id=$1 AND claim_id=$2 AND prepared_until>clock_timestamp() FOR UPDATE`, id, claim).Scan(&state); err != nil || state != Prepared {
			return ErrState
		}
		owners, err := ownersTx(ctx, tx, id)
		if err != nil {
			return err
		}
		if len(boundaries)*2 != len(owners) {
			return ErrConflict
		}
		if err := lockOwners(ctx, tx, owners); err != nil {
			return err
		}
		kinds := make(map[limits.Owner]limits.OwnerKind, len(owners))
		for _, o := range owners {
			kinds[limits.Owner{ID: o.ID, Basis: o.Basis}] = o.Kind
		}
		seen := make(map[string]bool, len(boundaries))
		for _, b := range boundaries {
			kind, owned := kinds[limits.Owner{ID: b.Owner.ID, Basis: b.Owner.Basis.Normalized()}]
			if seen[b.Owner.ID] || !owned {
				return ErrConflict
			}
			seen[b.Owner.ID] = true
			if b.Budget == nil {
				continue
			}
			if err := y.admitTx(ctx, tx, limits.Owner{ID: b.Owner.ID, Kind: kind, Basis: b.Owner.Basis}, *b.Budget); err != nil {
				return err
			}
		}
		_, err = tx.Exec(ctx, `UPDATE olp.execution_debits SET state='ready' WHERE id=$1`, id)
		return err
	})
}

func (y *Syncer) admitTx(ctx context.Context, tx pgx.Tx, owner limits.Owner, budget limits.CostBudget) error {
	if budget.Owner.ID != owner.ID || budget.Owner.Basis.Normalized() != owner.Basis.Normalized() || !ids.Valid(owner.ID) || budget.Validate() != nil {
		return ErrConflict
	}
	if err := y.syncFreshTx(ctx, tx, owner); err != nil {
		return err
	}
	return y.scripts.VerifyCost(ctx, scripts.BudgetCaps(budget))
}

func (y *Syncer) syncFreshTx(ctx context.Context, tx pgx.Tx, owner limits.Owner) error {
	err := y.syncOwnerTx(ctx, tx, owner.ID)
	if !errors.Is(err, limits.ErrUninitializedCost) {
		return err
	}
	if err := ledger.OpenFreshOwner(ctx, tx, owner.Kind, owner.ID); err != nil {
		return err
	}
	return y.syncOwnerTx(ctx, tx, owner.ID)
}

func (y *Syncer) ReconcileDebits(ctx context.Context) error {
	y.reconcileMu.Lock()
	defer y.reconcileMu.Unlock()
	if _, err := y.store.RecoverPrepared(ctx, 256); err != nil {
		return err
	}
	rows, err := y.store.pool.Query(ctx, `SELECT owner_id::text FROM olp.execution_debit_versions WHERE owner_id>$1::uuid ORDER BY owner_id LIMIT $2`, y.reconcileAfter, reconcileBatch)
	if err != nil {
		return err
	}
	owners, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err
	}
	for _, owner := range owners {
		if err := ctx.Err(); err != nil {
			return err
		}
		err := y.SyncOwner(ctx, owner)
		y.reconcileAfter = owner
		if err != nil && !errors.Is(err, limits.ErrUninitializedCost) {
			return err
		}
	}
	if len(owners) < reconcileBatch {
		y.reconcileAfter = firstOwner
	}
	return nil
}
