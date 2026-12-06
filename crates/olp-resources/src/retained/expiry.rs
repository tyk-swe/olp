use chrono::{DateTime, Utc};
use olp_platform::secrets::{SealPurpose, delete};
use olp_usage::{AttemptUsage, UsageEvidence};
use sqlx::{Postgres, Row, Transaction};
use uuid::Uuid;

use crate::retained::pending::persist_pending_usage_tx;
use crate::retained::store::{ResourceStore, resource_cols, scan_resource};
use crate::retained::{
    KIND_CLOUD_BATCH, KIND_FILE, Resource, ResourceError, STATE_DELETED, parse_local_id,
};

const EXPIRY_BATCH: i64 = 100;

#[derive(Debug, Clone, Default)]
pub struct ListCursor {
    pub id: String,
    pub created_at: Option<DateTime<Utc>>,
}

impl ListCursor {
    pub fn local_uuid(&self, kinds: &[&str]) -> Result<Option<Uuid>, ResourceError> {
        if self.id.is_empty() {
            return Ok(None);
        }
        let (kind, id) = parse_local_id(&self.id)?;
        if !kinds.contains(&kind.as_str()) {
            return Err(ResourceError::NotFound);
        }
        Ok(Some(id))
    }
}

#[derive(Debug, Clone)]
pub struct ExpiryFailures {
    pub count: usize,
    pub first_error: String,
}

const LIST_KINDS_ASC_SQL: &str = concat!(
    "SELECT ",
    resource_cols!(),
    " FROM olp.provider_resources r \
     WHERE kind=ANY($1) AND api_key_id=$2::uuid AND state<>$3 AND (expires_at IS NULL OR expires_at>now()) \
       AND ($8='' OR route_slug=$8) \
       AND NOT(kind=$7 AND state IN ('submitting','submission_unknown','not_accepted') \
         AND EXISTS(SELECT 1 FROM olp.retained_submissions s WHERE s.resource_id=r.id)) \
       AND ($4::uuid IS NULL OR (created_at,id)>(COALESCE($9::timestamptz, (SELECT created_at FROM olp.provider_resources \
         anchor WHERE id=$4 AND api_key_id=$2::uuid AND kind=ANY($1) AND ($6 OR state<>$3) AND (expires_at IS NULL OR expires_at>now()) \
         AND ($8='' OR route_slug=$8) \
         AND NOT(kind=$7 AND state IN ('submitting','submission_unknown','not_accepted') \
           AND EXISTS(SELECT 1 FROM olp.retained_submissions s WHERE s.resource_id=anchor.id)))), $4)) \
     ORDER BY created_at ASC, id ASC LIMIT $5"
);

const LIST_KINDS_DESC_SQL: &str = concat!(
    "SELECT ",
    resource_cols!(),
    " FROM olp.provider_resources r \
     WHERE kind=ANY($1) AND api_key_id=$2::uuid AND state<>$3 AND (expires_at IS NULL OR expires_at>now()) \
       AND ($8='' OR route_slug=$8) \
       AND NOT(kind=$7 AND state IN ('submitting','submission_unknown','not_accepted') \
         AND EXISTS(SELECT 1 FROM olp.retained_submissions s WHERE s.resource_id=r.id)) \
       AND ($4::uuid IS NULL OR (created_at,id)<(COALESCE($9::timestamptz, (SELECT created_at FROM olp.provider_resources \
         anchor WHERE id=$4 AND api_key_id=$2::uuid AND kind=ANY($1) AND ($6 OR state<>$3) AND (expires_at IS NULL OR expires_at>now()) \
         AND ($8='' OR route_slug=$8) \
         AND NOT(kind=$7 AND state IN ('submitting','submission_unknown','not_accepted') \
           AND EXISTS(SELECT 1 FROM olp.retained_submissions s WHERE s.resource_id=anchor.id)))), $4)) \
     ORDER BY created_at DESC, id DESC LIMIT $5"
);

impl ResourceStore {
    #[allow(
        clippy::too_many_arguments,
        reason = "mirrors Go listKindsPage pagination signature"
    )]
    pub async fn list_kinds_page(
        &self,
        kinds: &[&str],
        api_key_id: &str,
        limit: i64,
        cursor: &ListCursor,
        deleted_cursor: bool,
        ascending: bool,
        route_slug: Option<&str>,
    ) -> Result<Vec<Resource>, ResourceError> {
        let anchor = cursor.local_uuid(kinds)?;
        let kinds_owned: Vec<String> = kinds.iter().map(|s| (*s).to_owned()).collect();
        let sql = if ascending {
            LIST_KINDS_ASC_SQL
        } else {
            LIST_KINDS_DESC_SQL
        };
        let rows = sqlx::query(sql)
            .bind(&kinds_owned)
            .bind(api_key_id)
            .bind(STATE_DELETED)
            .bind(anchor)
            .bind(limit)
            .bind(deleted_cursor)
            .bind(KIND_FILE)
            .bind(route_slug.unwrap_or(""))
            .bind(cursor.created_at)
            .fetch_all(self.pool())
            .await?;
        rows.iter().map(scan_resource).collect()
    }

    pub async fn list_cloud_batches(
        &self,
        api_key_id: &str,
        dialect: &str,
        limit: i64,
        cursor: &ListCursor,
    ) -> Result<Vec<Resource>, ResourceError> {
        let anchor = cursor.local_uuid(&[KIND_CLOUD_BATCH])?;
        let rows = sqlx::query(concat!(
            "SELECT ",
            resource_cols!(),
            " FROM olp.provider_resources \
             WHERE kind=$1 AND api_key_id=$2::uuid AND metadata->>'dialect'=$3 AND state<>$4 \
               AND (expires_at IS NULL OR expires_at>now()) \
               AND ($5::uuid IS NULL OR (created_at,id)<(COALESCE($7::timestamptz, (SELECT created_at FROM olp.provider_resources \
                 WHERE id=$5 AND api_key_id=$2::uuid AND kind=$1 AND metadata->>'dialect'=$3 AND state<>$4 \
                 AND (expires_at IS NULL OR expires_at>now()))), $5)) \
             ORDER BY created_at DESC, id DESC LIMIT $6"
        ))
        .bind(KIND_CLOUD_BATCH)
        .bind(api_key_id)
        .bind(dialect)
        .bind(STATE_DELETED)
        .bind(anchor)
        .bind(limit)
        .bind(cursor.created_at)
        .fetch_all(self.pool())
        .await?;
        rows.iter().map(scan_resource).collect()
    }

    pub async fn expire(
        &self,
        now: DateTime<Utc>,
    ) -> Result<(u64, Option<ExpiryFailures>), ResourceError> {
        let mut removed = 0_u64;
        let mut cursor: Option<(DateTime<Utc>, Uuid)> = None;
        let mut failures: Option<ExpiryFailures> = None;
        loop {
            let (visited, batch_removed, next_cursor, batch_failures) =
                self.expire_batch(now, cursor).await?;
            removed += batch_removed;
            if let Some(fail) = batch_failures {
                match &mut failures {
                    Some(existing) => existing.count += fail.count,
                    None => failures = Some(fail),
                }
            }
            cursor = next_cursor;
            if visited < usize::try_from(EXPIRY_BATCH).unwrap_or(100) {
                return Ok((removed, failures));
            }
        }
    }

    async fn expire_batch(
        &self,
        now: DateTime<Utc>,
        cursor: Option<(DateTime<Utc>, Uuid)>,
    ) -> Result<
        (
            usize,
            u64,
            Option<(DateTime<Utc>, Uuid)>,
            Option<ExpiryFailures>,
        ),
        ResourceError,
    > {
        let mut tx = self.pool().begin().await?;
        let (after_at, after_id) = match cursor {
            Some((at, id)) => (Some(at), id),
            None => (None, Uuid::nil()),
        };
        let rows = sqlx::query(
            "SELECT id, expires_at, \
                    CASE WHEN olp.resource_owns_pending_usage(kind) THEN metadata->'pending_usage' END \
             FROM olp.provider_resources \
             WHERE expires_at IS NOT NULL AND expires_at<$1 \
               AND NOT EXISTS(SELECT 1 FROM olp.retained_submissions rs WHERE rs.resource_id=olp.provider_resources.id) \
               AND NOT EXISTS(SELECT 1 FROM olp.retained_settlements rs WHERE rs.resource_id=olp.provider_resources.id) \
               AND ($3::timestamptz IS NULL OR (expires_at,id)>($3,$4)) \
             ORDER BY expires_at, id LIMIT $2 FOR UPDATE SKIP LOCKED",
        )
        .bind(now)
        .bind(EXPIRY_BATCH)
        .bind(after_at)
        .bind(after_id)
        .fetch_all(&mut *tx)
        .await?;

        let visited = rows.len();
        let mut removed = 0_u64;
        let mut next = None;
        let mut failed: Option<ExpiryFailures> = None;

        for row in rows {
            let id: Uuid = row.try_get(0)?;
            let exp: DateTime<Utc> = row.try_get(1)?;
            let pending: Option<serde_json::Value> = row.try_get(2)?;
            next = Some((exp, id));
            sqlx::query("SAVEPOINT expire_item")
                .execute(&mut *tx)
                .await?;
            match reclaim_one_tx(&mut tx, id, pending.as_ref(), now).await {
                Ok(()) => {
                    sqlx::query("RELEASE SAVEPOINT expire_item")
                        .execute(&mut *tx)
                        .await?;
                    removed += 1;
                }
                Err(err) => {
                    sqlx::query("ROLLBACK TO SAVEPOINT expire_item")
                        .execute(&mut *tx)
                        .await?;
                    match &mut failed {
                        Some(f) => f.count += 1,
                        None => {
                            failed = Some(ExpiryFailures {
                                count: 1,
                                first_error: err.to_string(),
                            });
                        }
                    }
                }
            }
        }
        tx.commit().await?;
        Ok((visited, removed, next, failed))
    }
}

async fn reclaim_one_tx(
    tx: &mut Transaction<'_, Postgres>,
    id: Uuid,
    pending: Option<&serde_json::Value>,
    now: DateTime<Utc>,
) -> Result<(), ResourceError> {
    let _ = persist_pending_usage_tx(
        tx,
        pending,
        AttemptUsage {
            evidence: UsageEvidence::UnobservedUncertain,
            ..AttemptUsage::default()
        },
        now,
        false,
    )
    .await?;
    delete(tx, SealPurpose::ProviderContinuation, &[id]).await?;
    sqlx::query("DELETE FROM olp.provider_resources WHERE id=$1")
        .bind(id)
        .execute(&mut **tx)
        .await?;
    Ok(())
}
