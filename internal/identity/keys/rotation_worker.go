package keys

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/tyk-swe/olp/internal/notifications"
	"github.com/tyk-swe/olp/internal/platform/audit"
	"github.com/tyk-swe/olp/internal/platform/database"
	"github.com/tyk-swe/olp/internal/platform/secrets"
	"github.com/tyk-swe/olp/internal/platform/worker"
)

const (
	keyRotationInterval = time.Minute
	keyRotationBudget   = 2 * time.Minute
	keyRotationBatchMax = 50
	keyRotationAgent    = "olp-worker"
)

type RotationWorker struct {
	Pool             *pgxpool.Pool
	Auth             *secrets.AuthKey
	Keys             *secrets.KeyRing
	Installation     string
	AdvanceAuthority func(ctx context.Context, tx pgx.Tx, keyID string) error
	Log              *slog.Logger
}

func (w *RotationWorker) Run(ctx context.Context) {
	var health worker.Execer
	if w.Pool != nil {
		health = w.Pool
	}
	worker.Run(ctx, worker.Loop{
		Task:        worker.TaskKeyRotation,
		Interval:    keyRotationInterval,
		Budget:      keyRotationBudget,
		Health:      health,
		Log:         w.Log,
		PassOutcome: w.Pass,
	})
}

const nextDueAutoRotateKeySQL = `SELECT id::text, name, project_id::text,
 COALESCE((policy->>'auto_rotate_overlap_seconds')::int, $2)` +
	dueAutoRotateKeysSQL + `
 ORDER BY COALESCE(rotated_at, created_at) ASC, id ASC
 LIMIT 1
 FOR UPDATE SKIP LOCKED`

const anyDueAutoRotateKeySQL = `SELECT EXISTS(SELECT 1` + dueAutoRotateKeysSQL + `)`

const dueAutoRotateKeysSQL = `
 FROM olp.api_keys
 WHERE revoked_at IS NULL
   AND workload_issuer_id IS NULL
   AND (expires_at IS NULL OR expires_at > now())
   AND COALESCE((policy->>'auto_rotate')::boolean, false) = true
   AND policy->>'rotation_interval_days' IS NOT NULL
   AND COALESCE(rotated_at, created_at) + make_interval(secs => 86400.0 * (policy->>'rotation_interval_days')::int) <= now()
   AND NOT (id = ANY($1::uuid[]))`

type dueAutoRotateKey struct {
	id             string
	name           string
	projectID      *string
	overlapSeconds int
}

// Pass processes up to keyRotationBatchMax due auto-rotate keys. Each key is
// rotated in its own transaction under the authority lock and locked with FOR
// UPDATE SKIP LOCKED, so multiple OLP replicas rotate each due key once.
func (w *RotationWorker) Pass(ctx context.Context) (worker.Outcome, bool) {
	if w.Pool == nil || w.Auth == nil || w.Keys == nil || w.Installation == "" {
		return worker.OutcomeFailure, false
	}
	// Non-nil: pgx sends a nil slice as NULL, and NOT (id = ANY(NULL)) matches
	// no key.
	attempted := []string{}
	var rotated int
	var hadError bool
	// rotateOne takes the installation-wide authority lock, so look first.
	var pending bool
	if err := w.Pool.QueryRow(ctx, anyDueAutoRotateKeySQL, attempted).Scan(&pending); err != nil {
		if w.Log != nil {
			w.Log.Warn("scheduled key rotation pass failed", "error", err)
		}
		return worker.OutcomeFailure, false
	}
	if !pending {
		return worker.OutcomeSuccess, false
	}
	for range keyRotationBatchMax {
		if ctx.Err() != nil {
			break
		}
		keyID, didRotate, err := w.rotateOne(ctx, attempted)
		if errors.Is(err, pgx.ErrNoRows) {
			break
		}
		if err != nil {
			hadError = true
			if w.Log != nil {
				w.Log.Warn("scheduled key rotation pass failed", "api_key_id", keyID, "error", err)
			}
			if keyID == "" {
				break
			}
			attempted = append(attempted, keyID)
			continue
		}
		attempted = append(attempted, keyID)
		if didRotate {
			rotated++
		}
	}
	if hadError {
		return worker.OutcomeFailure, rotated > 0
	}
	return worker.OutcomeSuccess, rotated > 0
}

func (w *RotationWorker) rotateOne(ctx context.Context, excludeIDs []string) (string, bool, error) {
	tx, err := w.Pool.Begin(ctx)
	if err != nil {
		return "", false, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	// Before the row lock, in the same order as administrative key writes.
	if err := database.Acquire(ctx, tx, database.Authority(database.Exclusive)); err != nil {
		return "", false, err
	}

	var due dueAutoRotateKey
	err = tx.QueryRow(ctx, nextDueAutoRotateKeySQL, excludeIDs, DefaultAutoRotateOverlapSeconds).Scan(
		&due.id, &due.name, &due.projectID, &due.overlapSeconds,
	)
	if err != nil {
		return "", false, err
	}

	overlap := min(max(due.overlapSeconds, MinAutoRotateOverlapSeconds), MaxAutoRotateOverlapSeconds)

	rotator := Rotator{
		Auth:             w.Auth,
		Keys:             w.Keys,
		Installation:     w.Installation,
		AdvanceAuthority: w.AdvanceAuthority,
	}
	result, err := rotator.RotateTx(ctx, tx, RotationRequest{
		KeyID:          due.id,
		OverlapSeconds: overlap,
		SealForClaim:   true,
	})
	if err != nil {
		return due.id, false, err
	}

	if err := notifications.NotifyKeyRotated(ctx, tx, notifications.KeyRotated{
		APIKeyID:         due.id,
		APIKeyName:       due.name,
		ProjectID:        due.projectID,
		LookupID:         result.LookupID,
		RotatedAt:        result.RotatedAt,
		OverlapExpiresAt: result.OverlapExpiresAt,
		ClaimExpiresAt:   result.ClaimExpiresAt,
	}); err != nil {
		return due.id, false, err
	}

	if err := audit.Insert(ctx, tx, audit.Entry{
		Action:          "api_key.auto_rotate",
		ResourceType:    "api_key",
		ResourceID:      due.id,
		ProjectID:       due.projectID,
		Outcome:         "success",
		UserAgentFamily: keyRotationAgent,
	}); err != nil {
		return due.id, false, err
	}

	if err := tx.Commit(ctx); err != nil {
		return due.id, false, err
	}
	return due.id, true, nil
}
