package sessions

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/tyk-swe/olp/internal/code"
)

func reserveCodeTokens(ctx context.Context, tx pgx.Tx, attempt code.Attempt, bound *code.TokenBound) error {
	rows, err := tx.Query(ctx, `SELECT id::text,daily_tokens,monthly_tokens,route_id::text,api_key_id::text,
		date_trunc('day',now() AT TIME ZONE 'UTC') AT TIME ZONE 'UTC',
		date_trunc('month',now() AT TIME ZONE 'UTC') AT TIME ZONE 'UTC'
		FROM olp.code_token_budgets
		WHERE enabled AND project_id=$1 AND (route_id IS NULL OR route_id=$2) AND (api_key_id IS NULL OR api_key_id=$3)
		ORDER BY id FOR UPDATE`, attempt.ProjectID, attempt.RouteID, attempt.APIKeyID)
	if err != nil {
		return err
	}
	type budget struct {
		id         string
		day, month *int64
		route, key *string
	}
	var budgets []budget
	var dayStart, monthStart time.Time
	for rows.Next() {
		var b budget
		if err = rows.Scan(&b.id, &b.day, &b.month, &b.route, &b.key, &dayStart, &monthStart); err != nil {
			rows.Close()
			return err
		}
		budgets = append(budgets, b)
	}
	rows.Close()
	if err = rows.Err(); err != nil {
		return err
	}
	if len(budgets) == 0 {
		return nil
	}
	if err = bound.Validate(); err != nil {
		return err
	}

	budgetIDs := make([]string, 0, len(budgets)*2)
	periods := make([]string, 0, len(budgets)*2)
	starts := make([]time.Time, 0, len(budgets)*2)
	maximums := make([]int64, 0, len(budgets)*2)
	routes := make([]*string, 0, len(budgets)*2)
	keys := make([]*string, 0, len(budgets)*2)
	earliestStart := dayStart

	for _, b := range budgets {
		if b.day != nil {
			budgetIDs = append(budgetIDs, b.id)
			periods = append(periods, "day")
			starts = append(starts, dayStart)
			maximums = append(maximums, *b.day)
			routes = append(routes, b.route)
			keys = append(keys, b.key)
		}
		if b.month != nil {
			budgetIDs = append(budgetIDs, b.id)
			periods = append(periods, "month")
			starts = append(starts, monthStart)
			maximums = append(maximums, *b.month)
			routes = append(routes, b.route)
			keys = append(keys, b.key)
			if monthStart.Before(earliestStart) {
				earliestStart = monthStart
			}
		}
	}
	if len(budgetIDs) == 0 {
		return nil
	}

	var available bool
	err = tx.QueryRow(ctx, `WITH attempts AS MATERIALIZED (
			SELECT route_id,api_key_id,state,reserved_tokens,reported_tokens,created_at
			FROM olp.code_attempts
			WHERE project_id=$1 AND created_at >= $2 AND id<>$3
		),
		windows AS (
			SELECT *
			FROM unnest($4::uuid[],$5::text[],$6::timestamptz[],$7::bigint[],$8::uuid[],$9::uuid[])
				AS w(budget_id,period,starts_at,maximum,route_id,api_key_id)
		)
		SELECT COALESCE(bool_and(avail),true)
		FROM (
			SELECT COALESCE(sum(CASE WHEN a.state IN ('prepared','uncertain') THEN a.reserved_tokens ELSE COALESCE(a.reported_tokens,0) END),0) <= w.maximum - $10::bigint
				AND NOT COALESCE(bool_or(a.state IN ('prepared','uncertain') AND a.reserved_tokens=0),false)
				AND NOT COALESCE(bool_or(a.state='bound_violation'),false) AS avail
			FROM windows w
			LEFT JOIN attempts a
				ON (w.route_id IS NULL OR a.route_id=w.route_id)
				AND (w.api_key_id IS NULL OR a.api_key_id=w.api_key_id)
				AND a.created_at >= w.starts_at
			GROUP BY w.budget_id,w.period,w.maximum
		) s`,
		attempt.ProjectID, earliestStart, attempt.ID,
		budgetIDs, periods, starts, maximums, routes, keys, bound.Tokens,
	).Scan(&available)
	if err != nil {
		return err
	}
	if !available {
		return code.Refuse(429, "code_token_budget_exhausted")
	}

	var reservedCount int
	err = tx.QueryRow(ctx, `WITH target AS (
			SELECT budget_id,period,starts_at,maximum
			FROM unnest($2::uuid[],$3::text[],$4::timestamptz[],$5::bigint[])
				AS w(budget_id,period,starts_at,maximum)
			ORDER BY budget_id,period,starts_at
		),
		reserved_windows AS (
			INSERT INTO olp.code_token_windows(budget_id,period,starts_at,reserved)
			SELECT budget_id,period,starts_at,$6::bigint
			FROM target
			WHERE $6::bigint <= maximum
			ORDER BY budget_id,period,starts_at
			ON CONFLICT (budget_id,period,starts_at) DO UPDATE
				SET reserved = olp.code_token_windows.reserved + EXCLUDED.reserved
				WHERE olp.code_token_windows.measured + olp.code_token_windows.reserved <= (
					SELECT t.maximum
					FROM target t
					WHERE t.budget_id = olp.code_token_windows.budget_id
						AND t.period = olp.code_token_windows.period
						AND t.starts_at = olp.code_token_windows.starts_at
				) - EXCLUDED.reserved
			RETURNING budget_id,period,starts_at
		),
		inserted_reservations AS (
			INSERT INTO olp.code_token_reservations(attempt_id,budget_id,period,starts_at,tokens)
			SELECT $1::uuid,budget_id,period,starts_at,$6::bigint
			FROM reserved_windows
			RETURNING 1
		)
		SELECT count(*) FROM inserted_reservations`,
		attempt.ID, budgetIDs, periods, starts, maximums, bound.Tokens,
	).Scan(&reservedCount)
	if err != nil {
		return err
	}
	if reservedCount != len(budgetIDs) {
		return code.Refuse(429, "code_token_budget_exhausted")
	}
	return nil
}

func settleCodeTokens(ctx context.Context, tx pgx.Tx, id string, usage code.Usage, abort bool) error {
	if err := usage.Validate(); err != nil {
		return err
	}
	var state string
	var reported *int64
	var reserved int64
	err := tx.QueryRow(ctx, `SELECT state,reported_tokens,reserved_tokens FROM olp.code_attempts WHERE id=$1 FOR UPDATE`, id).Scan(&state, &reported, &reserved)
	if err != nil {
		return err
	}
	if state == "settled" || state == "bound_violation" || state == "aborted" {
		if abort && state == "aborted" || !abort && usage.Total == nil || reported != nil && usage.Total != nil && *reported == *usage.Total {
			return nil
		}
		return code.Refuse(409, "code_settlement_conflict")
	}
	if abort && state != "prepared" {
		return code.Refuse(409, "code_dispatch_uncertain")
	}
	if usage.Total == nil && !abort {
		_, err = tx.Exec(ctx, `UPDATE olp.code_attempts SET state='uncertain',input_tokens=COALESCE($2,input_tokens),output_tokens=COALESCE($3,output_tokens),cached_tokens=COALESCE($4,cached_tokens),reasoning_tokens=COALESCE($5,reasoning_tokens),finished_at=now() WHERE id=$1`, id, usage.Input, usage.Output, usage.Cached, usage.Reasoning)
		return err
	}
	actual := int64(0)
	if usage.Total != nil {
		actual = *usage.Total
	}
	var reservationCount, updatedCount int
	err = tx.QueryRow(ctx, `WITH reservations AS (
			SELECT budget_id,period,starts_at,tokens
			FROM olp.code_token_reservations
			WHERE attempt_id=$1
			ORDER BY budget_id,period,starts_at
		),
		locked_windows AS (
			SELECT w.budget_id,w.period,w.starts_at,r.tokens
			FROM olp.code_token_windows w
			JOIN reservations r
				ON w.budget_id=r.budget_id
				AND w.period=r.period
				AND w.starts_at=r.starts_at
			ORDER BY w.budget_id,w.period,w.starts_at
			FOR UPDATE OF w
		),
		updated AS (
			UPDATE olp.code_token_windows w
			SET reserved=w.reserved-l.tokens,measured=w.measured+$2
			FROM locked_windows l
			WHERE w.budget_id=l.budget_id
				AND w.period=l.period
				AND w.starts_at=l.starts_at
				AND w.reserved >= l.tokens
			RETURNING 1
		)
		SELECT (SELECT count(*) FROM reservations),(SELECT count(*) FROM updated)`, id, actual).Scan(&reservationCount, &updatedCount)
	if err != nil {
		return err
	}
	if updatedCount != reservationCount {
		return errors.New("code token reservation missing")
	}
	state = "settled"
	if abort {
		state = "aborted"
	} else if reserved > 0 && actual > reserved {
		state = "bound_violation"
	}
	_, err = tx.Exec(ctx, `UPDATE olp.code_attempts SET state=$2,reported_tokens=$3,input_tokens=$4,output_tokens=$5,cached_tokens=$6,reasoning_tokens=$7,finished_at=now() WHERE id=$1`, id, state, usage.Total, usage.Input, usage.Output, usage.Cached, usage.Reasoning)
	if err != nil {
		return fmt.Errorf("code usage settlement: %w", err)
	}
	return nil
}
