pub mod reconcile;
pub mod report;
pub mod snapshots;
pub mod sql;

use std::collections::BTreeMap;

use chrono::{DateTime, Utc};
use olp_domain::attribution;
use sqlx::{AssertSqlSafe, PgConnection, Row};
use uuid::Uuid;

use crate::ledger::snapshots::{scan_pair_row, scan_supply_row};
use crate::ledger::sql::{
    ADD_SUPPLY_COST_DELTA_SQL, AGGREGATE_WINDOWS, END_USER_WINDOWS, GROUP_WINDOWS, KEY_WINDOWS,
    Storage, aggregate_event_deltas_sql, aggregate_snapshots_sql, cost_delta_sql,
    end_user_snapshots_sql,
};
use crate::owners::{
    OwnerKind, aggregate_budget_id, attribution_budget_id, end_user_key_id, end_user_project_id,
    key_route_budget_id,
};
use crate::types::{LimitsError, MAX_COUNTER, Snapshot, Windows, valid_decimal};

pub use reconcile::{Leader, ReconcileOutcome, ReconciliationWorker, Report, SnapshotInstaller};
pub use report::{
    attribution_budgets_sql, delegation_pair_budget_sql, group_budget_sql, installation_budget_sql,
    key_budget_sql, organization_budget_sql, project_budget_sql,
};
pub use snapshots::{
    load_budget_increases, owner_snapshots, reconcile_aggregate_budget, snapshots,
};

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct Delta {
    pub observed_at: DateTime<Utc>,
    pub cost: String,
    pub unpriced: i64,
    pub charge: String,
    pub uncharged: i64,
}

impl Delta {
    pub fn validate(&self) -> Result<(), LimitsError> {
        if !valid_decimal(&self.cost) {
            return Err(LimitsError::invalid(format!(
                "cost delta {:?} is not a non-negative decimal with at most 12 fractional digits",
                self.cost
            )));
        }
        if !valid_decimal(&self.charge) {
            return Err(LimitsError::invalid(format!(
                "charge delta {:?} is not a non-negative decimal with at most 12 fractional digits",
                self.charge
            )));
        }
        if !(0..=MAX_COUNTER).contains(&self.unpriced) {
            return Err(LimitsError::invalid(format!(
                "unpriced attempt count {} is out of range",
                self.unpriced
            )));
        }
        if !(0..=MAX_COUNTER).contains(&self.uncharged) {
            return Err(LimitsError::invalid(format!(
                "uncharged attempt count {} is out of range",
                self.uncharged
            )));
        }
        Ok(())
    }
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct SupplyBudget {
    pub owner_id: String,
    pub kind: String,
    pub daily: Option<String>,
    pub monthly: Option<String>,
}

#[derive(Debug, Clone)]
pub struct AggregateEvent {
    pub event_id: String,
    pub attempt_id: Option<String>,
    pub key_id: String,
    pub provider_id: Option<String>,
    pub route: String,
    pub labels: BTreeMap<String, String>,
    pub at: DateTime<Utc>,
}

pub async fn current_budget_windows(
    conn: &mut PgConnection,
    at: DateTime<Utc>,
) -> Result<Windows, LimitsError> {
    let row = sqlx::query(
        "SELECT daily_id,daily_start,daily_end,monthly_id,monthly_start,monthly_end,weekly_id,weekly_start,weekly_end FROM olp.budget_windows($1)",
    )
    .bind(at)
    .fetch_one(conn)
    .await?;
    Ok(Windows {
        daily_id: row.try_get(0)?,
        daily_start: row.try_get(1)?,
        daily_end: row.try_get(2)?,
        monthly_id: row.try_get(3)?,
        monthly_start: row.try_get(4)?,
        monthly_end: row.try_get(5)?,
        weekly_id: row.try_get(6)?,
        weekly_start: row.try_get(7)?,
        weekly_end: row.try_get(8)?,
    })
}

pub async fn ensure_aggregate_budget(
    conn: &mut PgConnection,
    level: &str,
    subject: &str,
) -> Result<(), LimitsError> {
    let column = match level {
        "installation" => "installation_id",
        "project" => "project_id",
        "organization" => "organization_id",
        _ => return Err(LimitsError::invalid("invalid aggregate budget level")),
    };
    let id = aggregate_budget_id(level, subject);
    let query = format!(
        "INSERT INTO olp.aggregate_budget_accounts (id,{column}) VALUES ($1::uuid,$2::uuid) ON CONFLICT (id) DO NOTHING"
    );
    sqlx::query(AssertSqlSafe(query))
        .bind(&id)
        .bind(subject)
        .execute(conn)
        .await?;
    Ok(())
}

pub async fn ensure_key_route_budget(
    conn: &mut PgConnection,
    key: &str,
    route: &str,
) -> Result<(), LimitsError> {
    let id = key_route_budget_id(key, route);
    sqlx::query(
        "INSERT INTO olp.aggregate_budget_accounts (id,api_key_id,route_slug) VALUES ($1::uuid,$2::uuid,$3) ON CONFLICT(id) DO NOTHING",
    )
    .bind(&id)
    .bind(key)
    .bind(route)
    .execute(conn)
    .await?;
    Ok(())
}

pub async fn ensure_attribution_budget(
    conn: &mut PgConnection,
    project: &str,
    key: &str,
    value: &str,
) -> Result<(), LimitsError> {
    let id = attribution_budget_id(project, key, value);
    sqlx::query(
        "INSERT INTO olp.aggregate_budget_accounts(id,project_id,attribution_key,attribution_value) VALUES($1::uuid,$2::uuid,$3,$4) ON CONFLICT(id) DO NOTHING",
    )
    .bind(&id)
    .bind(project)
    .bind(key)
    .bind(value)
    .execute(conn)
    .await?;
    Ok(())
}

pub async fn ensure_end_user_accounts(
    conn: &mut PgConnection,
    key_id: &str,
    project_id: Option<&str>,
    digest: &str,
) -> Result<(), LimitsError> {
    let key_acct = end_user_key_id(key_id, digest);
    sqlx::query(
        "INSERT INTO olp.end_user_accounts (id,api_key_id,project_id,end_user_digest) VALUES ($1::uuid,$2::uuid,NULL,$3) ON CONFLICT (id) DO NOTHING",
    )
    .bind(&key_acct)
    .bind(key_id)
    .bind(digest)
    .execute(&mut *conn)
    .await?;
    if let Some(proj) = project_id {
        let proj_acct = end_user_project_id(proj, digest);
        sqlx::query(
            "INSERT INTO olp.end_user_accounts (id,api_key_id,project_id,end_user_digest) VALUES ($1::uuid,NULL,$2::uuid,$3) ON CONFLICT (id) DO NOTHING",
        )
        .bind(&proj_acct)
        .bind(proj)
        .bind(digest)
        .execute(conn)
        .await?;
    }
    Ok(())
}

pub async fn replace_supply_budgets(
    conn: &mut PgConnection,
    budgets: &[SupplyBudget],
) -> Result<(), LimitsError> {
    sqlx::query("DELETE FROM olp.supply_budgets")
        .execute(&mut *conn)
        .await?;
    for budget in budgets {
        sqlx::query(
            "INSERT INTO olp.supply_budgets(owner_id,owner_kind,daily_cost_limit,monthly_cost_limit) VALUES($1::uuid,$2,$3::text::numeric,$4::text::numeric) ON CONFLICT (owner_id) DO NOTHING",
        )
        .bind(&budget.owner_id)
        .bind(&budget.kind)
        .bind(budget.daily.as_deref())
        .bind(budget.monthly.as_deref())
        .execute(&mut *conn)
        .await?;
    }
    Ok(())
}

pub async fn open_fresh_owner(
    conn: &mut PgConnection,
    kind: OwnerKind,
    owner_id: &str,
) -> Result<(), LimitsError> {
    let now = Utc::now();
    match kind {
        OwnerKind::Aggregate | OwnerKind::EndUser => {
            let _ = owner_snapshots(conn, kind, owner_id, now).await?;
            Ok(())
        }
        OwnerKind::Supply => open_supply_windows(conn, owner_id, now).await,
        OwnerKind::Key => open_owner_windows(conn, KEY_WINDOWS, owner_id, now, true).await,
        OwnerKind::Group => open_owner_windows(conn, GROUP_WINDOWS, owner_id, now, false).await,
    }
}

async fn open_supply_windows(
    conn: &mut PgConnection,
    owner_id: &str,
    now: DateTime<Utc>,
) -> Result<(), LimitsError> {
    let w = current_budget_windows(conn, now).await?;
    for (kind, id) in [
        ("day", w.daily_id),
        ("week", w.weekly_id),
        ("month", w.monthly_id),
    ] {
        sqlx::query(
            "INSERT INTO olp.supply_cost_windows(owner_id,window_kind,window_id,accrued,unpriced_attempts) SELECT $1::uuid,$2,$3,0,0 WHERE EXISTS(SELECT 1 FROM olp.supply_budgets WHERE owner_id=$1::uuid) ON CONFLICT(owner_id,window_kind,window_id) DO NOTHING",
        )
        .bind(owner_id)
        .bind(kind)
        .bind(id)
        .execute(&mut *conn)
        .await?;
    }
    Ok(())
}

async fn open_owner_windows(
    conn: &mut PgConnection,
    s: Storage,
    owner_id: &str,
    now: DateTime<Utc>,
    includes_agent_principal: bool,
) -> Result<(), LimitsError> {
    let w = current_budget_windows(conn, now).await?;
    let start = w.daily_start.min(w.monthly_start).min(w.weekly_start);
    let end = w.daily_end.max(w.monthly_end).max(w.weekly_end);
    let check_sql = format!(
        "SELECT EXISTS(SELECT 1 FROM olp.attempt_usage_facts WHERE ({col}=$1::uuid OR ($4::boolean AND agent_principal_id=$1::uuid)) AND observed_at>=$2 AND observed_at<$3) OR EXISTS(SELECT 1 FROM olp.attempt_usage_hourly WHERE ({col}=$1::uuid OR ($4::boolean AND agent_principal_id=$1::uuid)) AND budget_bucket>=$2 AND budget_bucket<$3)",
        col = s.column
    );
    let has_facts: bool = sqlx::query_scalar(AssertSqlSafe(check_sql))
        .bind(owner_id)
        .bind(start)
        .bind(end)
        .bind(includes_agent_principal)
        .fetch_one(&mut *conn)
        .await?;
    if has_facts {
        return Err(LimitsError::UninitializedCost);
    }
    let insert_sql = format!(
        "INSERT INTO {table}({col},window_kind,window_id,accrued,unpriced_attempts,charged,uncharged_attempts) VALUES($1::uuid,$2,$3,0,0,0,0) ON CONFLICT({col},window_kind,window_id) DO NOTHING",
        table = s.table,
        col = s.column
    );
    for (kind, id) in [
        ("day", w.daily_id),
        ("week", w.weekly_id),
        ("month", w.monthly_id),
    ] {
        sqlx::query(AssertSqlSafe(insert_sql.clone()))
            .bind(owner_id)
            .bind(kind)
            .bind(id)
            .execute(&mut *conn)
            .await?;
    }
    Ok(())
}

pub async fn add_delta(
    conn: &mut PgConnection,
    kind: OwnerKind,
    owner_id: &str,
    delta: &Delta,
) -> Result<Vec<Snapshot>, LimitsError> {
    if Uuid::parse_str(owner_id).is_err() {
        return Err(LimitsError::invalid(format!(
            "{kind} budget owner ID is not a UUID"
        )));
    }
    delta.validate()?;
    if kind == OwnerKind::Supply {
        let row = sqlx::query(ADD_SUPPLY_COST_DELTA_SQL)
            .bind(owner_id)
            .bind(&delta.cost)
            .bind(delta.unpriced)
            .bind(delta.observed_at)
            .fetch_one(conn)
            .await?;
        return scan_supply_row(&row);
    }
    let storage = match kind {
        OwnerKind::Key => KEY_WINDOWS,
        OwnerKind::Group => GROUP_WINDOWS,
        OwnerKind::EndUser => END_USER_WINDOWS,
        OwnerKind::Aggregate => AGGREGATE_WINDOWS,
        OwnerKind::Supply => unreachable!(),
    };
    let query = cost_delta_sql(storage);
    let row = sqlx::query(AssertSqlSafe(query))
        .bind(owner_id)
        .bind(&delta.cost)
        .bind(delta.unpriced)
        .bind(&delta.charge)
        .bind(delta.uncharged)
        .bind(delta.observed_at)
        .fetch_one(conn)
        .await?;
    scan_pair_row(&row)
}

pub async fn add_end_user_delta(
    conn: &mut PgConnection,
    key_id: &str,
    digest: &str,
    delta: &Delta,
) -> Result<Vec<Snapshot>, LimitsError> {
    let project_id: Option<String> =
        sqlx::query_scalar("SELECT project_id::text FROM olp.api_keys WHERE id=$1::uuid")
            .bind(key_id)
            .fetch_one(&mut *conn)
            .await?;
    let mut snapshots = add_end_user_account_delta(
        conn,
        &end_user_key_id(key_id, digest),
        Some(key_id),
        None,
        digest,
        delta,
    )
    .await?;
    if let Some(proj) = project_id.as_deref() {
        let project = add_end_user_account_delta(
            conn,
            &end_user_project_id(proj, digest),
            None,
            Some(proj),
            digest,
            delta,
        )
        .await?;
        snapshots.extend(project);
    }
    Ok(snapshots)
}

async fn add_end_user_account_delta(
    conn: &mut PgConnection,
    account_id: &str,
    key_id: Option<&str>,
    project_id: Option<&str>,
    digest: &str,
    delta: &Delta,
) -> Result<Vec<Snapshot>, LimitsError> {
    let result = sqlx::query(
        "INSERT INTO olp.end_user_accounts (id,api_key_id,project_id,end_user_digest) VALUES ($1::uuid,$2::uuid,$3::uuid,$4) ON CONFLICT (id) DO NOTHING",
    )
    .bind(account_id)
    .bind(key_id)
    .bind(project_id)
    .bind(digest)
    .execute(&mut *conn)
    .await?;
    if result.rows_affected() > 0 {
        let query = end_user_snapshots_sql();
        let row = sqlx::query(AssertSqlSafe(query))
            .bind(delta.observed_at)
            .bind(account_id)
            .fetch_one(conn)
            .await?;
        return scan_pair_row(&row);
    }
    add_delta(conn, OwnerKind::EndUser, account_id, delta).await
}

pub async fn add_aggregate_deltas(
    conn: &mut PgConnection,
    event: &AggregateEvent,
) -> Result<Vec<Snapshot>, LimitsError> {
    let labels_json =
        String::from_utf8(attribution::to_json(&event.labels)).unwrap_or_else(|_| "{}".to_owned());
    let query = aggregate_event_deltas_sql();
    let rows = sqlx::query(AssertSqlSafe(query))
        .bind(&event.key_id)
        .bind(event.provider_id.as_deref())
        .bind(&event.route)
        .bind(&labels_json)
        .bind(&event.event_id)
        .bind(event.attempt_id.as_deref())
        .fetch_all(&mut *conn)
        .await?;
    let mut snapshots = Vec::with_capacity(rows.len() * 2);
    for row in rows {
        let id: String = row.try_get(0)?;
        let delta = Delta {
            observed_at: event.at,
            cost: row.try_get(1)?,
            unpriced: row.try_get(2)?,
            charge: row.try_get(3)?,
            uncharged: row.try_get(4)?,
        };
        let res = sqlx::query(
            "UPDATE olp.aggregate_budget_accounts SET initialized=true WHERE id=$1::uuid AND NOT initialized",
        )
        .bind(&id)
        .execute(&mut *conn)
        .await?;
        let applied = if res.rows_affected() > 0 {
            let snap_sql = aggregate_snapshots_sql();
            let snap_row = sqlx::query(AssertSqlSafe(snap_sql))
                .bind(delta.observed_at)
                .bind(&id)
                .fetch_one(&mut *conn)
                .await?;
            scan_pair_row(&snap_row)?
        } else {
            add_delta(&mut *conn, OwnerKind::Aggregate, &id, &delta).await?
        };
        snapshots.extend(applied);
    }
    Ok(snapshots)
}
