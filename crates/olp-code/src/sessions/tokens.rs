use chrono::{DateTime, Duration, Utc};
use olp_domain::code::{Refusal, TokenBound, Usage};
use sqlx::{Acquire, Postgres, Transaction};

use crate::contract::Attempt;
use crate::decisions::{Candidate, choose_candidate};
use crate::sessions::{GENERATION_LEASE_SECONDS, SessionError};

pub fn is_code_generation(operation: &str) -> bool {
    !matches!(operation, "connect" | "connect_model" | "prewarm")
}

pub fn code_account_busy() -> Refusal {
    Refusal {
        status: 429,
        code: "code_account_busy",
        retry_at: Some(Utc::now() + Duration::seconds(1)),
    }
}

pub async fn choose_available_code_account(
    tx: &mut Transaction<'_, Postgres>,
    check_capacity: bool,
    mut outcomes: Vec<Candidate>,
) -> Result<(Candidate, Vec<Candidate>), SessionError> {
    if !check_capacity {
        let chosen = choose_candidate(&outcomes).unwrap_or_default();
        return Ok((chosen, outcomes));
    }
    loop {
        let Some(chosen) = choose_candidate(&outcomes) else {
            return Ok((Candidate::default(), outcomes));
        };
        if !chosen.eligible() {
            return Ok((chosen, outcomes));
        }
        if lock_code_capacity(tx, &chosen.account_id).await? {
            return Ok((chosen, outcomes));
        }
        outcomes = outcomes
            .into_iter()
            .map(|candidate| {
                if candidate.account_id == chosen.account_id {
                    Candidate {
                        busy: true,
                        ..candidate
                    }
                } else {
                    candidate
                }
            })
            .collect();
    }
}

pub async fn lock_code_capacity(
    tx: &mut Transaction<'_, Postgres>,
    account: &str,
) -> Result<bool, SessionError> {
    let mut savepoint = tx.begin().await?;
    let cap: Option<i32> = sqlx::query_scalar(
        "SELECT max_concurrency FROM olp.code_accounts WHERE id=$1::uuid FOR NO KEY UPDATE",
    )
    .bind(account)
    .fetch_one(&mut *savepoint)
    .await?;
    let Some(limit) = cap else {
        savepoint.commit().await?;
        return Ok(true);
    };
    let full: bool = sqlx::query_scalar(
        "SELECT EXISTS(SELECT 1 FROM olp.code_attempts \
        WHERE account_id=$1::uuid AND finished_at IS NULL AND operation<>'prewarm' \
        AND created_at>statement_timestamp()-make_interval(secs=>$2) OFFSET $3)",
    )
    .bind(account)
    .bind(GENERATION_LEASE_SECONDS)
    .bind(i64::from((limit - 1).max(0)))
    .fetch_one(&mut *savepoint)
    .await?;
    if full {
        savepoint.rollback().await?;
        return Ok(false);
    }
    savepoint.commit().await?;
    Ok(true)
}

type BudgetRow = (
    String,
    Option<i64>,
    Option<i64>,
    Option<String>,
    Option<String>,
);

pub async fn reserve_code_tokens(
    tx: &mut Transaction<'_, Postgres>,
    attempt: &Attempt,
    bound: Option<&TokenBound>,
) -> Result<(), SessionError> {
    let budgets: Vec<BudgetRow> = sqlx::query_as(
        "SELECT id::text,daily_tokens,monthly_tokens,route_id::text,api_key_id::text \
            FROM olp.code_token_budgets \
            WHERE enabled AND project_id=$1::uuid AND (route_id IS NULL OR route_id=$2::uuid) \
            AND (api_key_id IS NULL OR api_key_id=$3::uuid) ORDER BY id FOR UPDATE",
    )
    .bind(&attempt.project_id)
    .bind(&attempt.route_id)
    .bind(&attempt.api_key_id)
    .fetch_all(&mut **tx)
    .await?;
    if budgets.is_empty() {
        return Ok(());
    }
    let Some(bound) = bound else {
        return Err(Refusal::new(400, "code_token_bound_required").into());
    };
    bound.validate()?;
    for (budget_id, day, month, route_id, api_key_id) in budgets {
        for (period, maximum) in [("day", day), ("month", month)] {
            let Some(max_tokens) = maximum else {
                continue;
            };
            reserve_window(
                tx,
                attempt,
                &budget_id,
                period,
                max_tokens,
                bound.tokens,
                route_id.as_deref(),
                api_key_id.as_deref(),
            )
            .await?;
        }
    }
    Ok(())
}

#[allow(
    clippy::too_many_arguments,
    reason = "executes the single-window token budget reservation queries"
)]
async fn reserve_window(
    tx: &mut Transaction<'_, Postgres>,
    attempt: &Attempt,
    budget_id: &str,
    period: &str,
    max_tokens: i64,
    bound_tokens: i64,
    route_id: Option<&str>,
    api_key_id: Option<&str>,
) -> Result<(), SessionError> {
    let start: DateTime<Utc> =
        sqlx::query_scalar("SELECT date_trunc($1,now() AT TIME ZONE 'UTC') AT TIME ZONE 'UTC'")
            .bind(period)
            .fetch_one(&mut **tx)
            .await?;
    let available: bool = sqlx::query_scalar(
        "SELECT COALESCE(sum(CASE WHEN state IN ('prepared','uncertain') THEN reserved_tokens ELSE COALESCE(reported_tokens,0) END),0)<=$6::bigint-$7::bigint \
        AND NOT COALESCE(bool_or(state IN ('prepared','uncertain') AND reserved_tokens=0),false) \
        AND NOT COALESCE(bool_or(state='bound_violation'),false) \
        FROM olp.code_attempts WHERE project_id=$1::uuid AND ($2::uuid IS NULL OR route_id=$2::uuid) \
        AND ($3::uuid IS NULL OR api_key_id=$3::uuid) AND created_at >= $4 AND id<>$5::uuid",
    )
    .bind(&attempt.project_id)
    .bind(route_id)
    .bind(api_key_id)
    .bind(start)
    .bind(&attempt.id)
    .bind(max_tokens)
    .bind(bound_tokens)
    .fetch_one(&mut **tx)
    .await?;
    if !available {
        return Err(Refusal::new(429, "code_token_budget_exhausted").into());
    }
    sqlx::query(
        "INSERT INTO olp.code_token_windows(budget_id,period,starts_at) VALUES($1::uuid,$2,$3) ON CONFLICT DO NOTHING",
    )
    .bind(budget_id)
    .bind(period)
    .bind(start)
    .execute(&mut **tx)
    .await?;
    let updated = sqlx::query(
        "UPDATE olp.code_token_windows SET reserved=reserved+$4 \
        WHERE budget_id=$1::uuid AND period=$2 AND starts_at=$3 AND measured+reserved <= $5::bigint-$4::bigint",
    )
    .bind(budget_id)
    .bind(period)
    .bind(start)
    .bind(bound_tokens)
    .bind(max_tokens)
    .execute(&mut **tx)
    .await?;
    if updated.rows_affected() != 1 {
        return Err(Refusal::new(429, "code_token_budget_exhausted").into());
    }
    sqlx::query(
        "INSERT INTO olp.code_token_reservations(attempt_id,budget_id,period,starts_at,tokens) VALUES($1::uuid,$2::uuid,$3,$4,$5)",
    )
    .bind(&attempt.id)
    .bind(budget_id)
    .bind(period)
    .bind(start)
    .bind(bound_tokens)
    .execute(&mut **tx)
    .await?;
    Ok(())
}

pub async fn settle_code_tokens(
    tx: &mut Transaction<'_, Postgres>,
    id: &str,
    usage: &Usage,
    abort: bool,
) -> Result<(), SessionError> {
    usage
        .validate()
        .map_err(|msg| SessionError::Other(msg.to_owned()))?;
    let (state, reported, reserved): (String, Option<i64>, i64) = sqlx::query_as(
        "SELECT state,reported_tokens,reserved_tokens FROM olp.code_attempts WHERE id=$1::uuid FOR UPDATE",
    )
    .bind(id)
    .fetch_one(&mut **tx)
    .await?;
    if matches!(state.as_str(), "settled" | "bound_violation" | "aborted") {
        let idempotent = (abort && state == "aborted")
            || (!abort && usage.total.is_none())
            || (reported.is_some() && reported == usage.total);
        if idempotent {
            return Ok(());
        }
        return Err(Refusal::new(409, "code_settlement_conflict").into());
    }
    if abort && state != "prepared" {
        return Err(Refusal::new(409, "code_dispatch_uncertain").into());
    }
    if usage.total.is_none() && !abort {
        sqlx::query(
            "UPDATE olp.code_attempts SET state='uncertain',input_tokens=COALESCE($2,input_tokens),output_tokens=COALESCE($3,output_tokens),cached_tokens=COALESCE($4,cached_tokens),reasoning_tokens=COALESCE($5,reasoning_tokens),finished_at=now() WHERE id=$1::uuid",
        )
        .bind(id)
        .bind(usage.input)
        .bind(usage.output)
        .bind(usage.cached)
        .bind(usage.reasoning)
        .execute(&mut **tx)
        .await?;
        return Ok(());
    }
    let actual = usage.total.unwrap_or(0);
    let charges: Vec<(String, String, DateTime<Utc>, i64)> = sqlx::query_as(
        "SELECT budget_id::text,period,starts_at,tokens FROM olp.code_token_reservations WHERE attempt_id=$1::uuid ORDER BY budget_id,period",
    )
    .bind(id)
    .fetch_all(&mut **tx)
    .await?;
    for (budget, period, start, tokens) in charges {
        let updated = sqlx::query(
            "UPDATE olp.code_token_windows SET reserved=reserved-$4,measured=measured+$5 \
            WHERE budget_id=$1::uuid AND period=$2 AND starts_at=$3 AND reserved >= $4",
        )
        .bind(&budget)
        .bind(&period)
        .bind(start)
        .bind(tokens)
        .bind(actual)
        .execute(&mut **tx)
        .await?;
        if updated.rows_affected() != 1 {
            return Err(SessionError::Other(
                "code token reservation missing".to_owned(),
            ));
        }
    }
    let next_state = if abort {
        "aborted"
    } else if reserved > 0 && actual > reserved {
        "bound_violation"
    } else {
        "settled"
    };
    sqlx::query(
        "UPDATE olp.code_attempts SET state=$2,reported_tokens=$3,input_tokens=$4,output_tokens=$5,cached_tokens=$6,reasoning_tokens=$7,finished_at=now() WHERE id=$1::uuid",
    )
    .bind(id)
    .bind(next_state)
    .bind(usage.total)
    .bind(usage.input)
    .bind(usage.output)
    .bind(usage.cached)
    .bind(usage.reasoning)
    .execute(&mut **tx)
    .await?;
    Ok(())
}
