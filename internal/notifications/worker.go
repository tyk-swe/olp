package notifications

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/tyk-swe/olp/internal/limits/fleet"
	"github.com/tyk-swe/olp/internal/platform/secrets"
	"github.com/tyk-swe/olp/internal/platform/worker"
	"github.com/tyk-swe/olp/internal/providers/catalog"
)

const (
	notificationEvery   = time.Minute
	notificationTimeout = 2 * time.Minute

	maxDeliveryAttempts = 5

	deliveriesPerPass = 200

	defaultDeliveryConcurrency = 16
	deliveryLeaseDuration      = 30 * time.Second
)

type DeliveryConfig struct {
	Pool          *pgxpool.Pool
	Keys          *secrets.KeyRing
	Installation  string
	Sender        *Sender
	Log           *slog.Logger
	Fleet         *fleet.State
	Catalog       *catalog.Signed
	NewID         func() string
	Now           func() time.Time
	Concurrency   int
	LeaseDuration time.Duration
}

type deliveryWorker struct{ DeliveryConfig }

func (w *deliveryWorker) concurrency() int {
	if w.Concurrency > 0 {
		return w.Concurrency
	}
	return defaultDeliveryConcurrency
}

func (w *deliveryWorker) leaseDuration() time.Duration {
	if w.LeaseDuration > 0 {
		return w.LeaseDuration
	}
	return deliveryLeaseDuration
}

func RunDelivery(ctx context.Context, config DeliveryConfig) {
	w := &deliveryWorker{config}
	var health worker.Execer
	if w.Pool != nil {
		health = w.Pool
	}
	worker.Run(ctx, worker.Loop{
		Task:        worker.TaskNotificationDelivery,
		Interval:    notificationEvery,
		Budget:      notificationTimeout,
		Health:      health,
		Log:         w.Log,
		PassOutcome: w.pass,
	})
}

var errLockNotHeld = errors.New("another replica holds the notification claim lock")

func (w *deliveryWorker) pass(ctx context.Context) (worker.Outcome, bool) {
	claimed, claimErr := w.claimDue(ctx)
	if errors.Is(claimErr, errLockNotHeld) {
		return worker.OutcomeSkipped, false
	}
	if claimErr != nil {
		w.Log.Warn("notification claim failed", "error", claimErr)
	}
	deliveries, err := w.pending(ctx)
	if err != nil {
		w.Log.Warn("pending notification query failed", "error", err)
		return worker.OutcomeFailure, claimed > 0
	}
	var sent atomic.Int64
	if len(deliveries) > 0 && ctx.Err() == nil {
		targets, err := w.prefetchDestinations(ctx, deliveries)
		if err != nil {
			w.Log.Warn("notification destination prefetch failed", "error", err)
			return worker.OutcomeFailure, claimed > 0
		}
		groups := partitionDeliveries(deliveries)
		jobs := make(chan []delivery, len(groups))
		for _, g := range groups {
			jobs <- g
		}
		close(jobs)
		workers := min(w.concurrency(), len(groups))
		var wg sync.WaitGroup
		for range workers {
			wg.Go(func() {
				for group := range jobs {
					if ctx.Err() != nil {
						return
					}
					for _, d := range group {
						if ctx.Err() != nil {
							return
						}
						if w.attempt(ctx, d, targets) {
							sent.Add(1)
						}
					}
				}
			})
		}
		wg.Wait()
	}
	delivered := sent.Load() > 0
	if claimErr != nil {
		return worker.OutcomeFailure, delivered
	}
	return worker.OutcomeSuccess, claimed > 0 || delivered
}

// partitionDeliveries groups pending deliveries by non-empty incidentKey while
// preserving their (created_at, id) order within each group. Deliveries with an
// empty incidentKey are placed into independent single-element groups.
func partitionDeliveries(deliveries []delivery) [][]delivery {
	if len(deliveries) == 0 {
		return nil
	}
	groups := make([][]delivery, 0, len(deliveries))
	byIncident := make(map[string]int)
	for _, d := range deliveries {
		if d.incidentKey == "" {
			groups = append(groups, []delivery{d})
			continue
		}
		if idx, ok := byIncident[d.incidentKey]; ok {
			groups[idx] = append(groups[idx], d)
			continue
		}
		byIncident[d.incidentKey] = len(groups)
		groups = append(groups, []delivery{d})
	}
	return groups
}

func (w *deliveryWorker) claimDue(ctx context.Context) (int, error) {
	tx, err := w.Pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var held bool
	if err := tx.QueryRow(ctx, tryClaimLockSQL, claimLockKey).Scan(&held); err != nil {
		return 0, err
	}
	if !held {
		return 0, errLockNotHeld
	}
	budgets, err := w.claimBudgetAlerts(ctx, tx)
	if err != nil {
		return 0, err
	}
	reminders, err := claimKeyReminders(ctx, tx)
	if err != nil {
		return 0, err
	}
	signals, err := w.claimSignals(ctx, tx)
	if err != nil {
		return 0, err
	}
	return budgets + reminders + signals, tx.Commit(ctx)
}

const (
	claimLockKey = int64(0x4f4c505f414c5254)

	tryClaimLockSQL = `SELECT pg_try_advisory_xact_lock($1)`
)
