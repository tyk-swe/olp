package observability

import (
	"context"
	"log/slog"
	"math"
	"net/http"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/tyk-swe/olp/internal/platform/metric"
)

const (
	refreshTimeout        = 4 * time.Second
	readinessRefreshEvery = 5 * time.Second
	metricsRefreshEvery   = 15 * time.Second
	snapshotStaleAfter    = 30 * time.Second
)

const (
	headerSnapshotAge   = "X-Olp-Observability-Snapshot-Age-Seconds"
	headerSnapshotFresh = "X-Olp-Observability-Snapshot-Fresh"
)

type snapshot[T any] struct {
	Value       T
	Err         error
	LastAttempt time.Time
	LastSuccess time.Time
}

func (s snapshot[T]) current(now time.Time) bool {
	return s.Err == nil && !s.LastSuccess.IsZero() && now.Sub(s.LastSuccess) <= snapshotStaleAfter && s.LastSuccess.Equal(s.LastAttempt)
}

func (s snapshot[T]) age(now time.Time) float64 {
	if s.LastSuccess.IsZero() {
		return math.Inf(1)
	}
	return float64(max(now.Sub(s.LastSuccess), 0) / time.Second)
}

func (s snapshot[T]) attachFreshness(w http.ResponseWriter, now time.Time) {
	age := "unknown"
	if !s.LastSuccess.IsZero() {
		age = strconv.FormatInt(int64(now.Sub(s.LastSuccess)/time.Second), 10)
	}
	w.Header().Set(headerSnapshotAge, age)
	w.Header().Set(headerSnapshotFresh, strconv.Itoa(int(metric.Flag(s.current(now)))))
}

type Cache struct {
	diagnostics atomic.Pointer[snapshot[diagnostics]]
	readiness   atomic.Pointer[snapshot[*health]]
	metrics     atomic.Pointer[snapshot[[]prometheus.Metric]]
}

func NewCache() *Cache {
	c := &Cache{}
	c.readiness.Store(&snapshot[*health]{})
	c.metrics.Store(&snapshot[[]prometheus.Metric]{})
	return c
}

func (c *Cache) readinessSnapshot() snapshot[*health] { return *c.readiness.Load() }

func (c *Cache) metricsSnapshot() snapshot[[]prometheus.Metric] { return *c.metrics.Load() }

func record[T any](latest *atomic.Pointer[snapshot[T]], value T, err error) {
	now := time.Now()
	if err != nil {
		previous := latest.Load()
		latest.Store(&snapshot[T]{Value: previous.Value, Err: err, LastAttempt: now, LastSuccess: previous.LastSuccess})
		return
	}
	latest.Store(&snapshot[T]{Value: value, LastAttempt: now, LastSuccess: now})
}

func (c *Cache) Run(ctx context.Context, state *Sources, log *slog.Logger) {
	var wg sync.WaitGroup
	wg.Go(func() { poll(ctx, readinessRefreshEvery, func() { c.refreshDiagnostics(ctx, state) }) })
	wg.Go(func() { poll(ctx, metricsRefreshEvery, func() { c.refreshMetrics(ctx, state) }) })
	poll(ctx, readinessRefreshEvery, func() { c.refreshReadiness(ctx, state, log) })
	wg.Wait()
}

func poll(ctx context.Context, every time.Duration, refresh func()) {
	ticker := time.NewTicker(every)
	defer ticker.Stop()
	for ctx.Err() == nil {
		refresh()
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (c *Cache) refreshDiagnostics(ctx context.Context, state *Sources) {
	record(&c.diagnostics, collectDiagnostics(ctx, state), nil)
}

func (c *Cache) evidence() diagnostics {
	if latest := c.diagnostics.Load(); latest != nil && latest.current(time.Now()) {
		return latest.Value
	}
	return diagnostics{}
}

func (c *Cache) refreshReadiness(ctx context.Context, state *Sources, log *slog.Logger) {
	ctx, cancel := context.WithTimeout(ctx, refreshTimeout)
	defer cancel()
	health, err := collectReadiness(ctx, state, c.evidence())
	if err != nil {
		log.Warn("observability readiness refresh failed", "error", err)
	}
	record(&c.readiness, health, err)
}

func (c *Cache) refreshMetrics(ctx context.Context, state *Sources) {
	ctx, cancel := context.WithTimeout(ctx, refreshTimeout)
	defer cancel()
	metrics := collectMetrics(ctx, state, c.evidence())
	record(&c.metrics, metrics, ctx.Err())
}
