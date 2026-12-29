package budgets

import (
	"context"

	"github.com/jackc/pgx/v5"
	"github.com/tyk-swe/olp/internal/domain/ids"
	"github.com/tyk-swe/olp/internal/domain/problem"
)

// Retirement preserves the original identity carried by in-flight events and
// accepted generation templates without retaining assignable budget policy.
// The caller owns the serialized, authorized conditional mutation transaction.
func retireBudgetGroup(ctx context.Context, tx pgx.Tx, id string) error {
	var used bool
	if err := tx.QueryRow(ctx, `SELECT
 EXISTS(SELECT 1 FROM olp.api_keys WHERE budget_group_id=$1 AND revoked_at IS NULL AND (expires_at IS NULL OR expires_at>now()))
 OR EXISTS(SELECT 1 FROM olp.notification_rules WHERE subject_kind='budget_group' AND subject_id=$1 AND enabled)`, id).Scan(&used); err != nil {
		return err
	}
	if used {
		return problem.Fail(409, "budget_group_in_use", "The budget group still has active keys or notification rules.")
	}
	_, err := tx.Exec(ctx, `UPDATE olp.budget_groups SET retired_at=now(),updated_at=now(),etag=$2,
 limit_template=NULL,requests_per_minute=NULL,tokens_per_minute=NULL,max_concurrency=NULL,
 daily_cost_limit=NULL,weekly_cost_limit=NULL,monthly_cost_limit=NULL,total_cost_limit=NULL,budget_duration=NULL,
 enforcement_mode='hard',throttle_percent=NULL,throttle_requests_per_minute=NULL,throttle_tokens_per_minute=NULL,
 rollover_overspend=false,rollover_unused_cap=NULL WHERE id=$1`, id, ids.New())
	return err
}
