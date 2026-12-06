use std::collections::HashMap;

use chrono::{DateTime, Utc};
use sqlx::{AssertSqlSafe, PgConnection, PgPool, Row};

use crate::ledger::sql::{
    SUPPLY_SNAPSHOTS_SQL, aggregate_snapshots_sql, end_user_snapshots_sql,
    reconciliation_group_snapshots_sql, reconciliation_snapshots_sql,
};
use crate::owners::{OwnerKind, aggregate_budget_id};
use crate::types::{Basis, LimitsError, Snapshot, Windows};

pub async fn load_budget_increases(pool: &PgPool) -> Result<HashMap<String, String>, LimitsError> {
    let rows = sqlx::query(
        "SELECT owner_id::text,jsonb_agg(jsonb_build_object('window',window_kind,'window_id',window_id,'amount',amount::text,'starts_at',floor(extract(epoch FROM starts_at)*1000)::bigint,'expires_at',floor(extract(epoch FROM expires_at)*1000)::bigint) ORDER BY id)::text FROM olp.budget_increases WHERE revoked_at IS NULL AND expires_at>now() GROUP BY owner_id",
    )
    .fetch_all(pool)
    .await?;
    let mut result = HashMap::with_capacity(rows.len());
    for row in rows {
        let owner: String = row.try_get(0)?;
        let increases: String = row.try_get(1)?;
        result.insert(owner, increases);
    }
    Ok(result)
}

pub async fn snapshots(
    conn: &mut PgConnection,
    now: DateTime<Utc>,
) -> Result<Vec<Snapshot>, LimitsError> {
    let mut all = Vec::new();
    for query in [
        reconciliation_snapshots_sql(),
        reconciliation_group_snapshots_sql(),
    ] {
        let rows = sqlx::query(AssertSqlSafe(query))
            .bind(now)
            .fetch_all(&mut *conn)
            .await?;
        for row in rows {
            all.extend(scan_pair_row(&row)?);
        }
    }
    let supply_rows = sqlx::query(SUPPLY_SNAPSHOTS_SQL)
        .bind(now)
        .fetch_all(&mut *conn)
        .await?;
    for row in supply_rows {
        all.extend(scan_supply_row(&row)?);
    }
    for query in [end_user_snapshots_sql(), aggregate_snapshots_sql()] {
        let rows = sqlx::query(AssertSqlSafe(query))
            .bind(now)
            .bind(Option::<String>::None)
            .fetch_all(&mut *conn)
            .await?;
        for row in rows {
            all.extend(scan_pair_row(&row)?);
        }
    }
    Ok(all)
}

pub async fn owner_snapshots(
    conn: &mut PgConnection,
    kind: OwnerKind,
    owner_id: &str,
    at: DateTime<Utc>,
) -> Result<Vec<Snapshot>, LimitsError> {
    let query = match kind {
        OwnerKind::EndUser => end_user_snapshots_sql(),
        OwnerKind::Aggregate => aggregate_snapshots_sql(),
        _ => return Err(LimitsError::UninitializedCost),
    };
    let row = sqlx::query(AssertSqlSafe(query))
        .bind(at)
        .bind(owner_id)
        .fetch_optional(conn)
        .await?
        .ok_or(LimitsError::UninitializedCost)?;
    scan_pair_row(&row)
}

pub async fn reconcile_aggregate_budget(
    conn: &mut PgConnection,
    level: &str,
    subject: &str,
    at: DateTime<Utc>,
) -> Result<Vec<Snapshot>, LimitsError> {
    let id = aggregate_budget_id(level, subject);
    match owner_snapshots(conn, OwnerKind::Aggregate, &id, at).await {
        Ok(snaps) => Ok(snaps),
        Err(LimitsError::UninitializedCost) => Ok(Vec::new()),
        Err(err) => Err(err),
    }
}

pub(crate) fn scan_pair_row(row: &sqlx::postgres::PgRow) -> Result<Vec<Snapshot>, LimitsError> {
    let owner: String = row.try_get(0)?;
    let daily_id: i64 = row.try_get(1)?;
    let daily_cost: String = row.try_get(2)?;
    let daily_charge: String = row.try_get(3)?;
    let monthly_id: i64 = row.try_get(4)?;
    let monthly_cost: String = row.try_get(5)?;
    let monthly_charge: String = row.try_get(6)?;
    let unpriced: i64 = row.try_get(7)?;
    let uncharged: i64 = row.try_get(8)?;
    let weekly_id: i64 = row.try_get(9)?;
    let weekly_cost: String = row.try_get(10)?;
    let weekly_charge: String = row.try_get(11)?;
    let windows = Windows {
        daily_id,
        monthly_id,
        weekly_id,
        daily_start: row.try_get(12)?,
        daily_end: row.try_get(13)?,
        monthly_start: row.try_get(14)?,
        monthly_end: row.try_get(15)?,
        weekly_start: row.try_get(16)?,
        weekly_end: row.try_get(17)?,
    };
    let pair = vec![
        Snapshot {
            owner_id: owner.clone(),
            basis: Basis::Cost,
            windows: windows.clone(),
            daily_accrued: daily_cost,
            weekly_accrued: weekly_cost,
            monthly_accrued: monthly_cost,
            unpriced_attempts: unpriced,
            request_id: String::new(),
        },
        Snapshot {
            owner_id: owner,
            basis: Basis::Charge,
            windows,
            daily_accrued: daily_charge,
            weekly_accrued: weekly_charge,
            monthly_accrued: monthly_charge,
            unpriced_attempts: uncharged,
            request_id: String::new(),
        },
    ];
    for snapshot in &pair {
        snapshot.validate()?;
    }
    Ok(pair)
}

pub(crate) fn scan_supply_row(row: &sqlx::postgres::PgRow) -> Result<Vec<Snapshot>, LimitsError> {
    let snapshot = Snapshot {
        owner_id: row.try_get(0)?,
        basis: Basis::Cost,
        windows: Windows {
            daily_id: row.try_get(1)?,
            monthly_id: row.try_get(3)?,
            weekly_id: row.try_get(6)?,
            daily_start: row.try_get(8)?,
            daily_end: row.try_get(9)?,
            monthly_start: row.try_get(10)?,
            monthly_end: row.try_get(11)?,
            weekly_start: row.try_get(12)?,
            weekly_end: row.try_get(13)?,
        },
        daily_accrued: row.try_get(2)?,
        monthly_accrued: row.try_get(4)?,
        unpriced_attempts: row.try_get(5)?,
        weekly_accrued: row.try_get(7)?,
        request_id: String::new(),
    };
    snapshot.validate()?;
    Ok(vec![snapshot])
}
