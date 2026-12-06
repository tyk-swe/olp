use std::time::Duration;

use chrono::{DateTime, NaiveDate, Utc};
use sqlx::{PgPool, Postgres, Row, Transaction};
use uuid::Uuid;

use crate::util::sha256::sha256;

use super::reconcile::ReconcileRange;
use super::report::{FailureCode, Period, Resume};

pub const CLAIM_LEASE: Duration = Duration::from_secs(600);
pub const SUCCESS_DELAY: Duration = Duration::from_secs(3600);
pub const BASE_BACKOFF: Duration = Duration::from_secs(300);
pub const MAX_BACKOFF: Duration = Duration::from_secs(3600);
const PURGE_BATCH: i64 = 5000;
const PURGE_BATCHES: usize = 20;

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct ImportRecord {
    pub provider_id: Uuid,
    pub source: String,
    pub credential_id: Option<String>,
    pub scope: Vec<u8>,
    pub enabled: bool,
    pub etag: String,
    pub next_import_at: Option<DateTime<Utc>>,
    pub last_import_at: Option<DateTime<Utc>>,
    pub last_success_at: Option<DateTime<Utc>>,
    pub last_error_code: Option<String>,
    pub consecutive_failures: i32,
    pub imported_from: Option<NaiveDate>,
    pub imported_through: Option<NaiveDate>,
    pub source_revision: Option<String>,
    pub resume_period: Option<NaiveDate>,
    pub resume_remaining: i32,
}

impl ImportRecord {
    pub fn resume(&self) -> Option<Resume> {
        self.resume_period.map(|period| Resume {
            period,
            remaining: usize::try_from(self.resume_remaining.max(0)).unwrap_or(0),
        })
    }
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct InvoicedCost {
    pub amount: String,
    pub currency: String,
    pub day: NaiveDate,
    pub fetched_at: DateTime<Utc>,
    pub line_item: String,
    pub source: String,
}

pub fn backoff(failures: i32) -> Duration {
    let shift = u32::try_from((failures - 1).clamp(0, 5)).unwrap_or(0);
    let secs = BASE_BACKOFF.as_secs().saturating_mul(1_u64 << shift);
    Duration::from_secs(secs.min(MAX_BACKOFF.as_secs()))
}

pub async fn store_period(
    pool: &PgPool,
    record: &ImportRecord,
    scope_json: &[u8],
    period: &Period,
) -> Result<(), sqlx::Error> {
    let mut tx = pool.begin().await?;
    let held: Option<String> = sqlx::query_scalar(
        "SELECT i.etag::text FROM olp.providers p \
         JOIN olp.provider_billing_imports i ON i.provider_id = p.id \
         WHERE p.id = $1 FOR KEY SHARE OF p FOR UPDATE OF i",
    )
    .bind(record.provider_id)
    .fetch_optional(&mut *tx)
    .await?;
    if held.as_deref() != Some(record.etag.as_str()) {
        return Ok(());
    }
    let (revision_id, fresh) = apply_revision(&mut tx, record, scope_json, period).await?;
    if fresh {
        write_days(&mut tx, record, scope_json, period, revision_id.as_deref()).await?;
    }
    sqlx::query(
        "UPDATE olp.provider_billing_imports SET \
         last_import_at = now(), last_success_at = now(), last_error_code = NULL, \
         consecutive_failures = 0, next_import_at = now() + make_interval(secs => $3), \
         updated_at = now(), source_revision = COALESCE($2, source_revision) \
         WHERE provider_id = $1",
    )
    .bind(record.provider_id)
    .bind(&revision_id)
    .bind(SUCCESS_DELAY.as_secs_f64())
    .execute(&mut *tx)
    .await?;
    refresh_coverage(&mut tx, record.provider_id, &record.source, scope_json).await?;
    tx.commit().await
}

async fn apply_revision(
    tx: &mut Transaction<'_, Postgres>,
    record: &ImportRecord,
    scope_json: &[u8],
    period: &Period,
) -> Result<(Option<String>, bool), sqlx::Error> {
    let Some(ref rev) = period.revision else {
        return Ok((None, true));
    };
    let digest = sha256(scope_json);
    let (from, through) = period.coverage().unzip();
    let res = sqlx::query(
        "INSERT INTO olp.provider_billing_revisions \
         (provider_id, source, scope_digest, period_start, source_revision, ordering_at, covered_from, covered_through) \
         VALUES ($1, $2, $3, $4, $5, $6, $7, $8) \
         ON CONFLICT (provider_id, source, scope_digest, period_start) DO UPDATE SET \
             source_revision = EXCLUDED.source_revision, \
             ordering_at = CASE WHEN olp.provider_billing_revisions.source_revision = EXCLUDED.source_revision \
                 THEN olp.provider_billing_revisions.ordering_at ELSE EXCLUDED.ordering_at END, \
             covered_from = CASE WHEN olp.provider_billing_revisions.source_revision = EXCLUDED.source_revision AND NOT $9 \
                 THEN LEAST(olp.provider_billing_revisions.covered_from, EXCLUDED.covered_from) ELSE EXCLUDED.covered_from END, \
             covered_through = CASE WHEN olp.provider_billing_revisions.source_revision = EXCLUDED.source_revision AND NOT $9 \
                 THEN GREATEST(olp.provider_billing_revisions.covered_through, EXCLUDED.covered_through) ELSE EXCLUDED.covered_through END \
         WHERE olp.provider_billing_revisions.source_revision = EXCLUDED.source_revision \
            OR olp.provider_billing_revisions.ordering_at < EXCLUDED.ordering_at",
    )
    .bind(record.provider_id)
    .bind(&record.source)
    .bind(digest.as_slice())
    .bind(rev.period_start)
    .bind(&rev.id)
    .bind(rev.ordering_at)
    .bind(from)
    .bind(through)
    .bind(rev.replaces.is_some())
    .execute(&mut **tx)
    .await?;
    if res.rows_affected() == 0 {
        return Ok((None, false));
    }
    Ok((Some(rev.id.clone()), true))
}

async fn write_days(
    tx: &mut Transaction<'_, Postgres>,
    record: &ImportRecord,
    scope_json: &[u8],
    period: &Period,
    revision: Option<&str>,
) -> Result<(), sqlx::Error> {
    let days = period.days.dates();
    let scope_str = std::str::from_utf8(scope_json).unwrap_or("{}");
    if let Some(replaces) = period.revision.as_ref().and_then(|r| r.replaces.as_ref()) {
        sqlx::query(
            "WITH omitted AS ( \
                DELETE FROM olp.provider_billing_days WHERE provider_id = $1 \
                AND day >= $2 AND day < $3 AND day <> ALL($4::date[]) RETURNING day \
             ) DELETE FROM olp.provider_invoiced_costs WHERE provider_id = $1 AND day IN (SELECT day FROM omitted)",
        )
        .bind(record.provider_id)
        .bind(replaces.from)
        .bind(replaces.to)
        .bind(&days)
        .execute(&mut **tx)
        .await?;
    }
    sqlx::query(
        "INSERT INTO olp.provider_billing_days (provider_id, day, source, scope, last_success_at) \
         SELECT $1, day, $2, $3::jsonb, now() FROM unnest($4::date[]) AS day \
         ON CONFLICT (provider_id, day) DO UPDATE SET source = EXCLUDED.source, scope = EXCLUDED.scope, last_success_at = EXCLUDED.last_success_at",
    )
    .bind(record.provider_id)
    .bind(&record.source)
    .bind(scope_str)
    .bind(&days)
    .execute(&mut **tx)
    .await?;
    sqlx::query(
        "DELETE FROM olp.provider_invoiced_costs WHERE provider_id = $1 AND day = ANY($2::date[])",
    )
    .bind(record.provider_id)
    .bind(&days)
    .execute(&mut **tx)
    .await?;
    let mut line_days = Vec::new();
    let mut items = Vec::new();
    let mut currencies = Vec::new();
    let mut amounts = Vec::new();
    for day in days {
        for line in period.days.lines_for(day) {
            line_days.push(day);
            items.push(line.item);
            currencies.push(line.currency);
            amounts.push(line.amount.to_string());
        }
    }
    sqlx::query(
        "INSERT INTO olp.provider_invoiced_costs (provider_id, day, line_item, currency, amount, source, source_revision) \
         SELECT $1, day, item, currency, amount::numeric, $2, $3 \
         FROM unnest($4::date[], $5::text[], $6::text[], $7::text[]) AS line(day, item, currency, amount)",
    )
    .bind(record.provider_id)
    .bind(&record.source)
    .bind(revision)
    .bind(&line_days)
    .bind(&items)
    .bind(&currencies)
    .bind(&amounts)
    .execute(&mut **tx)
    .await?;
    Ok(())
}

async fn refresh_coverage(
    tx: &mut Transaction<'_, Postgres>,
    provider_id: Uuid,
    source: &str,
    scope_json: &[u8],
) -> Result<(), sqlx::Error> {
    let scope_str = std::str::from_utf8(scope_json).unwrap_or("{}");
    sqlx::query(
        "WITH spans AS ( \
            SELECT unnest(range_agg(daterange(day, day, '[]'))) AS span \
            FROM olp.provider_billing_days \
            WHERE provider_id = $1 AND source = $2 AND scope = $3::jsonb \
         ), latest AS ( \
            SELECT lower(span) AS first_day, upper(span) - 1 AS last_day \
            FROM spans ORDER BY upper(span) DESC LIMIT 1 \
         ) UPDATE olp.provider_billing_imports SET \
            imported_from = (SELECT first_day FROM latest), \
            imported_through = (SELECT last_day FROM latest) \
         WHERE provider_id = $1",
    )
    .bind(provider_id)
    .bind(source)
    .bind(scope_str)
    .execute(&mut **tx)
    .await?;
    Ok(())
}

pub async fn record_failure(
    pool: &PgPool,
    record: &ImportRecord,
    code: FailureCode,
) -> Result<(), sqlx::Error> {
    let failures = record.consecutive_failures + 1;
    let delay = backoff(failures);
    sqlx::query(
        "UPDATE olp.provider_billing_imports SET \
         last_import_at = now(), last_error_code = $2, consecutive_failures = $3, \
         resume_period = NULL, resume_remaining = 0, \
         next_import_at = now() + make_interval(secs => $4), updated_at = now() \
         WHERE provider_id = $1 AND etag = $5::uuid",
    )
    .bind(record.provider_id)
    .bind(code.as_str())
    .bind(failures)
    .bind(delay.as_secs_f64())
    .bind(&record.etag)
    .execute(pool)
    .await?;
    Ok(())
}

pub async fn purge_billing_history(pool: &PgPool, cutoff: NaiveDate) -> Result<(), sqlx::Error> {
    let mut tx = pool.begin().await?;
    for query in [
        "UPDATE olp.provider_billing_imports SET \
         imported_from = CASE WHEN imported_through < $1 THEN NULL ELSE GREATEST(imported_from, $1) END, \
         imported_through = CASE WHEN imported_through < $1 THEN NULL ELSE imported_through END \
         WHERE imported_from < $1",
        "UPDATE olp.provider_billing_contexts SET \
         imported_from = CASE WHEN imported_through < $1 THEN NULL ELSE GREATEST(imported_from, $1) END, \
         imported_through = CASE WHEN imported_through < $1 THEN NULL ELSE imported_through END \
         WHERE imported_from < $1",
        "DELETE FROM olp.provider_billing_days WHERE day < $1",
        "UPDATE olp.provider_billing_revisions SET \
         covered_from = CASE WHEN covered_through < $1 THEN NULL ELSE GREATEST(covered_from, $1) END, \
         covered_through = CASE WHEN covered_through < $1 THEN NULL ELSE covered_through END \
         WHERE covered_from < $1",
    ] {
        sqlx::query(query).bind(cutoff).execute(&mut *tx).await?;
    }
    tx.commit().await?;
    for _ in 0..PURGE_BATCHES {
        let res = sqlx::query(
            "DELETE FROM olp.provider_invoiced_costs WHERE ctid IN \
             (SELECT ctid FROM olp.provider_invoiced_costs WHERE day < $1 LIMIT $2)",
        )
        .bind(cutoff)
        .bind(PURGE_BATCH)
        .execute(pool)
        .await?;
        if res.rows_affected() < u64::try_from(PURGE_BATCH).unwrap_or(5000) {
            break;
        }
    }
    Ok(())
}

pub async fn list_invoiced_costs(
    pool: &PgPool,
    provider_id: Uuid,
    window: ReconcileRange,
) -> Result<Vec<InvoicedCost>, sqlx::Error> {
    let rows = sqlx::query(
        "SELECT amount::text, btrim(currency), day, fetched_at, line_item, source \
         FROM olp.provider_invoiced_costs \
         WHERE provider_id = $1 AND day >= $2 AND day < $3 \
         ORDER BY day, line_item, currency",
    )
    .bind(provider_id)
    .bind(window.start)
    .bind(window.end)
    .fetch_all(pool)
    .await?;
    rows.into_iter()
        .map(|row| {
            Ok(InvoicedCost {
                amount: row.try_get(0)?,
                currency: row.try_get(1)?,
                day: row.try_get(2)?,
                fetched_at: row.try_get(3)?,
                line_item: row.try_get(4)?,
                source: row.try_get(5)?,
            })
        })
        .collect()
}
