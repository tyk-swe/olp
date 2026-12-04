package notifications

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/tyk-swe/olp/internal/catalog"
	"github.com/tyk-swe/olp/internal/limits/fleet"
	"github.com/tyk-swe/olp/internal/platform/secrets"
	"github.com/tyk-swe/olp/internal/platform/workerhealth"
)

const (
	notificationEvery   = time.Minute
	notificationTimeout = 2 * time.Minute

	maxDeliveryAttempts = 5

	deliveriesPerPass = 200
)

type DeliveryConfig struct {
	Pool         *pgxpool.Pool
	Keys         *secrets.KeyRing
	Installation string
	Sender       *Sender
	Log          *slog.Logger
	Fleet        *fleet.State
	Catalog      *catalog.Signed
	NewID        func() string
	Now          func() time.Time
}

type deliveryWorker struct{ DeliveryConfig }

func RunDelivery(ctx context.Context, config DeliveryConfig) {
	w := &deliveryWorker{config}
	var health workerhealth.Execer
	if w.Pool != nil {
		health = w.Pool
	}
	workerhealth.Run(ctx, workerhealth.Loop{
		Task:        workerhealth.TaskNotificationDelivery,
		Interval:    notificationEvery,
		Budget:      notificationTimeout,
		Health:      health,
		Log:         w.Log,
		PassOutcome: w.pass,
	})
}

var errLockNotHeld = errors.New("another replica holds the notification claim lock")

func (w *deliveryWorker) pass(ctx context.Context) (workerhealth.Outcome, bool) {
	claimed, claimErr := w.claimDue(ctx)
	if errors.Is(claimErr, errLockNotHeld) {
		return workerhealth.OutcomeSkipped, false
	}
	if claimErr != nil {
		w.Log.Warn("notification claim failed", "error", claimErr)
	}
	deliveries, err := w.pending(ctx)
	if err != nil {
		w.Log.Warn("pending notification query failed", "error", err)
		return workerhealth.OutcomeFailure, claimed > 0
	}
	sent := 0
	for _, d := range deliveries {
		if ctx.Err() != nil {
			break
		}
		if w.deliver(ctx, d) {
			sent++
		}
	}
	if claimErr != nil {
		return workerhealth.OutcomeFailure, sent > 0
	}
	return workerhealth.OutcomeSuccess, claimed > 0 || sent > 0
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
	claimLockKey         = int64(0x4f4c505f414c5254)
	incidentLockSeed     = int64(502)
	ruleCreationLockName = "olp.notification_rule_creation"

	tryClaimLockSQL     = `SELECT pg_try_advisory_xact_lock($1)`
	tryIncidentLockSQL  = `SELECT pg_try_advisory_lock(hashtextextended($1,$2))`
	unlockIncidentSQL   = `SELECT pg_advisory_unlock(hashtextextended($1,$2))`
	ruleCreationLockSQL = `SELECT pg_advisory_xact_lock(hashtextextended($1,0))`
)
