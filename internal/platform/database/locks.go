package database

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/prometheus/client_golang/prometheus"
)

type LockMode uint8

const (
	Shared LockMode = iota
	Exclusive
)

type Resource string

type Scope struct {
	key  int64
	mode LockMode
}

type category uint8

const (
	installation category = iota + 1
	directory
	principal
	membership
	replay
	resource
	creation
	authority
	publication
)

func scope(kind category, mode LockMode, parts ...string) Scope {
	digest := sha256.Sum256([]byte(strings.Join(parts, "\x00")))
	key := int64(kind)<<56 | int64(binary.BigEndian.Uint64(digest[:8])&((1<<56)-1))
	return Scope{key: key, mode: mode}
}

func InstallationScope(mode LockMode) Scope    { return scope(installation, mode) }
func Directory(mode LockMode) Scope            { return scope(directory, mode) }
func Principal(id string, mode LockMode) Scope { return scope(principal, mode, id) }
func Membership(kind Resource, id string, mode LockMode) Scope {
	return scope(membership, mode, string(kind), id)
}
func Replay(actor, key string) Scope { return scope(replay, Exclusive, actor, key) }
func Root(kind Resource, id string, mode LockMode) Scope {
	return scope(resource, mode, string(kind), id)
}
func Creation(kind Resource, owner, key string) Scope {
	return scope(creation, Exclusive, string(kind), owner, key)
}
func Authority(mode LockMode) Scope   { return scope(authority, mode) }
func Publication(mode LockMode) Scope { return scope(publication, mode) }

func ordered(scopes []Scope) []Scope {
	all := slices.Concat([]Scope{InstallationScope(Shared)}, scopes)
	slices.SortFunc(all, func(a, b Scope) int {
		return cmp.Or(cmp.Compare(a.key, b.key), cmp.Compare(b.mode, a.mode))
	})
	return slices.CompactFunc(all, func(a, b Scope) bool { return a.key == b.key })
}

const acquireSQL = `SELECT CASE WHEN exclusive_lock THEN pg_advisory_xact_lock(lock_key)
	ELSE pg_advisory_xact_lock_shared(lock_key) END
	FROM unnest($1::bigint[], $2::boolean[]) WITH ORDINALITY AS locks(lock_key, exclusive_lock, position)
	ORDER BY position`

func Acquire(ctx context.Context, tx pgx.Tx, scopes ...Scope) error {
	locks := ordered(scopes)
	keys, modes := make([]int64, len(locks)), make([]bool, len(locks))
	for i, lock := range locks {
		keys[i], modes[i] = lock.key, lock.mode == Exclusive
	}
	start := time.Now()
	_, err := tx.Exec(ctx, acquireSQL, keys, modes)
	observeWait("advisory", start, err)
	return err
}

var lockWait = prometheus.NewHistogramVec(prometheus.HistogramOpts{
	Name:    "olp_db_lock_wait_seconds",
	Help:    "Time to acquire a transaction's ordered database locks.",
	Buckets: []float64{0.0001, 0.0005, 0.001, 0.005, 0.01, 0.05, 0.1, 0.5, 1, 2, 5, 10},
}, []string{"kind", "outcome"})

func LockMetrics() prometheus.Collector { return lockWait }

func ObserveRowWait(start time.Time, err error) { observeWait("row", start, err) }

func LockBusy(err error) bool { return isSQLState(err, "55P03") || isSQLState(err, "40P01") }

func observeWait(kind string, start time.Time, err error) {
	outcome := "acquired"
	if LockBusy(err) {
		outcome = "busy"
	} else if err != nil {
		outcome = "error"
	}
	lockWait.WithLabelValues(kind, outcome).Observe(time.Since(start).Seconds())
}
