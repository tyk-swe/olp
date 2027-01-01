package ledger

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/tyk-swe/olp/internal/limits"
)

// ResetKeySpend advances the spend-reset watermark for either an entire API key
// (when model is empty) or a specific per-model aggregate budget account (when
// model is non-empty), clears materialized cost-window rows without touching
// olp.attempt_usage_facts, and returns fresh zeroed snapshots with ForceReset
// set so the caller can immediately overwrite Valkey counters.
func ResetKeySpend(ctx context.Context, tx pgx.Tx, keyID, model string, resetAt time.Time) ([]limits.Snapshot, error) {
	if _, err := uuid.Parse(keyID); err != nil {
		return nil, fmt.Errorf("api key ID is not a UUID")
	}
	resetAt = resetAt.UTC()
	if model != "" {
		if err := EnsureKeyModelBudget(ctx, tx, keyID, model); err != nil {
			return nil, fmt.Errorf("ensure key model budget: %w", err)
		}
		accountID := limits.KeyModelBudgetID(keyID, model)
		if _, err := tx.Exec(ctx, `UPDATE olp.aggregate_budget_accounts SET spend_reset_at=$2, initialized=true WHERE id=$1`, accountID, resetAt); err != nil {
			return nil, fmt.Errorf("advance model spend reset watermark: %w", err)
		}
		if _, err := tx.Exec(ctx, `DELETE FROM olp.aggregate_cost_windows WHERE account_id=$1`, accountID); err != nil {
			return nil, fmt.Errorf("clear model cost windows: %w", err)
		}
		if _, err := tx.Exec(ctx, `DELETE FROM olp.budget_window_rollovers WHERE owner_id=$1`, accountID); err != nil {
			return nil, fmt.Errorf("clear model rollover state: %w", err)
		}
		snapshots, err := scanReconciledPairWithTotal(tx.QueryRow(ctx, aggregateSnapshotsSQL, resetAt, accountID))
		if err != nil {
			return nil, fmt.Errorf("reconcile reset model windows: %w", err)
		}
		return markForceReset(snapshots), nil
	}

	if _, err := tx.Exec(ctx, `UPDATE olp.api_keys SET spend_reset_at=$2 WHERE id=$1`, keyID, resetAt); err != nil {
		return nil, fmt.Errorf("advance key spend reset watermark: %w", err)
	}
	if _, err := tx.Exec(ctx, `DELETE FROM olp.api_key_cost_windows WHERE api_key_id=$1`, keyID); err != nil {
		return nil, fmt.Errorf("clear key cost windows: %w", err)
	}
	if _, err := tx.Exec(ctx, `DELETE FROM olp.budget_window_rollovers WHERE owner_id=$1`, keyID); err != nil {
		return nil, fmt.Errorf("clear key rollover state: %w", err)
	}
	keySnaps, err := scanReconciledPairWithTotal(tx.QueryRow(ctx, reconciliationKeySnapshotSQL, resetAt, keyID))
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return nil, fmt.Errorf("reconcile reset key windows: %w", err)
	}
	snapshots := markForceReset(keySnaps)

	rows, err := tx.Query(ctx, `UPDATE olp.aggregate_budget_accounts SET spend_reset_at=$2, initialized=true WHERE api_key_id=$1 RETURNING id::text`, keyID, resetAt)
	if err != nil {
		return nil, fmt.Errorf("advance key aggregate reset watermarks: %w", err)
	}
	accountIDs, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read key aggregate account IDs: %w", err)
	}
	if len(accountIDs) > 0 {
		if _, err := tx.Exec(ctx, `DELETE FROM olp.aggregate_cost_windows WHERE account_id = ANY($1::uuid[])`, accountIDs); err != nil {
			return nil, fmt.Errorf("clear key aggregate cost windows: %w", err)
		}
		if _, err := tx.Exec(ctx, `DELETE FROM olp.budget_window_rollovers WHERE owner_id = ANY($1::uuid[])`, accountIDs); err != nil {
			return nil, fmt.Errorf("clear key aggregate rollover state: %w", err)
		}
		for _, accountID := range accountIDs {
			aggSnaps, err := scanReconciledPairWithTotal(tx.QueryRow(ctx, aggregateSnapshotsSQL, resetAt, accountID))
			if err != nil {
				return nil, fmt.Errorf("reconcile reset aggregate windows: %w", err)
			}
			snapshots = append(snapshots, markForceReset(aggSnaps)...)
		}
	}
	return snapshots, nil
}

// ResetBudgetGroupSpend advances the spend-reset watermark for a budget group,
// clears materialized cost-window and rollover rows without touching
// olp.attempt_usage_facts, and returns fresh zeroed snapshots with ForceReset
// set so the caller can immediately overwrite Valkey counters.
func ResetBudgetGroupSpend(ctx context.Context, tx pgx.Tx, groupID string, resetAt time.Time) ([]limits.Snapshot, error) {
	if _, err := uuid.Parse(groupID); err != nil {
		return nil, fmt.Errorf("budget group ID is not a UUID")
	}
	resetAt = resetAt.UTC()
	if _, err := tx.Exec(ctx, `UPDATE olp.budget_groups SET spend_reset_at=$2 WHERE id=$1`, groupID, resetAt); err != nil {
		return nil, fmt.Errorf("advance budget group spend reset watermark: %w", err)
	}
	if _, err := tx.Exec(ctx, `DELETE FROM olp.budget_group_cost_windows WHERE budget_group_id=$1`, groupID); err != nil {
		return nil, fmt.Errorf("clear budget group cost windows: %w", err)
	}
	if _, err := tx.Exec(ctx, `DELETE FROM olp.budget_window_rollovers WHERE owner_id=$1`, groupID); err != nil {
		return nil, fmt.Errorf("clear budget group rollover state: %w", err)
	}
	snapshots, err := scanReconciledPairWithTotal(tx.QueryRow(ctx, reconciliationGroupSnapshotSQL, resetAt, groupID))
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return nil, fmt.Errorf("reconcile reset budget group windows: %w", err)
	}
	return markForceReset(snapshots), nil
}

// ResetAggregateBudgetSpend advances the spend-reset watermark for a project,
// organization, or installation aggregate budget account, clears materialized
// cost-window and rollover rows without touching olp.attempt_usage_facts, and
// returns fresh zeroed snapshots with ForceReset set so the caller can
// immediately overwrite Valkey counters.
func ResetAggregateBudgetSpend(ctx context.Context, tx pgx.Tx, level, subjectID string, resetAt time.Time) ([]limits.Snapshot, error) {
	if _, err := uuid.Parse(subjectID); err != nil {
		return nil, fmt.Errorf("%s ID is not a UUID", level)
	}
	resetAt = resetAt.UTC()
	if err := EnsureAggregateBudget(ctx, tx, level, subjectID); err != nil {
		return nil, fmt.Errorf("ensure %s aggregate budget: %w", level, err)
	}
	accountID := limits.AggregateBudgetID(level, subjectID)
	if _, err := tx.Exec(ctx, `UPDATE olp.aggregate_budget_accounts SET spend_reset_at=$2, initialized=true WHERE id=$1`, accountID, resetAt); err != nil {
		return nil, fmt.Errorf("advance %s spend reset watermark: %w", level, err)
	}
	if _, err := tx.Exec(ctx, `DELETE FROM olp.aggregate_cost_windows WHERE account_id=$1`, accountID); err != nil {
		return nil, fmt.Errorf("clear %s cost windows: %w", level, err)
	}
	if _, err := tx.Exec(ctx, `DELETE FROM olp.budget_window_rollovers WHERE owner_id=$1`, accountID); err != nil {
		return nil, fmt.Errorf("clear %s rollover state: %w", level, err)
	}
	snapshots, err := scanReconciledPairWithTotal(tx.QueryRow(ctx, aggregateSnapshotsSQL, resetAt, accountID))
	if err != nil {
		return nil, fmt.Errorf("reconcile reset %s windows: %w", level, err)
	}
	return markForceReset(snapshots), nil
}

func markForceReset(snapshots []limits.Snapshot) []limits.Snapshot {
	for i := range snapshots {
		snapshots[i].ForceReset = true
	}
	return snapshots
}
