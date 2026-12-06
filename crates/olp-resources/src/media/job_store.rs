use chrono::{DateTime, Utc};
use olp_domain::media::MediaOperation;
use olp_platform::database::is_unique_violation;
use olp_routing::{ReleasePinIdentity, decode_release_pin};
use sqlx::PgPool;
use uuid::Uuid;

use crate::media::job_queries::{scan_claimed, scan_job};
use crate::media::jobs::{
    ClaimedJob, Fence, JobError, JobErrorKind, JobLifecycle, JobRecord, JobUpdate,
    POLL_GATE_SECONDS, Reservation,
};

macro_rules! job_select_from {
    ($source:literal) => {
        concat!(
            "SELECT j.id::text, j.upstream_job_id, j.api_key_id::text, k.project_id::text, \
             j.provider_id::text, p.name, j.provider_model, j.route_slug, j.operation, j.surface, \
             j.state, j.lifecycle_state, j.progress_percent::real, j.expires_at, j.error_class, \
             j.completed_at, j.last_polled_at, j.reconciliation_error, j.deleted_at, \
             j.runtime_generation_id::text, j.provider_revision_id::text, j.credential_version_id::text, \
             j.slot_id::text, j.reconciliation_claim_id::text, j.reconciliation_attempts, \
             j.next_reconciliation_at, j.last_reconciliation_at, j.etag::text, j.created_at, j.updated_at, \
             j.strict_contract, EXISTS (SELECT 1 FROM olp.provider_revisions rev \
               WHERE rev.id = j.provider_revision_id AND rev.configuration->>'credential_source' = 'caller') \
             FROM ",
            $source,
            " j JOIN olp.providers p ON p.id = j.provider_id \
             JOIN olp.api_keys k ON k.id = j.api_key_id"
        )
    };
}

macro_rules! job_returning {
    ($mutation:literal) => {
        concat!(
            "WITH changed AS (",
            $mutation,
            " RETURNING *) ",
            job_select_from!("changed")
        )
    };
}

#[derive(Clone)]
pub struct MediaJobStore {
    pool: PgPool,
}

impl MediaJobStore {
    pub fn new(pool: PgPool) -> Self {
        Self { pool }
    }

    pub const fn pool(&self) -> &PgPool {
        &self.pool
    }

    pub async fn get(&self, id: &str) -> Result<JobRecord, JobError> {
        let row = sqlx::query(concat!(
            job_select_from!("olp.media_jobs"),
            " WHERE j.id = $1::uuid"
        ))
        .bind(id)
        .fetch_optional(&self.pool)
        .await
        .map_err(|e| JobError::db(&e))?
        .ok_or_else(JobError::not_found)?;
        scan_job(&row)
    }

    pub async fn release_snapshot(&self, generation_id: &str) -> Result<Vec<u8>, JobError> {
        let raw: String = sqlx::query_scalar(
            "SELECT snapshot::text FROM olp.runtime_releases WHERE id = $1::uuid",
        )
        .bind(generation_id)
        .fetch_one(&self.pool)
        .await
        .map_err(|e| JobError::db(&e))?;
        Ok(raw.into_bytes())
    }

    pub async fn reserve(&self, input: &Reservation) -> Result<JobRecord, JobError> {
        if Uuid::parse_str(&input.id).is_err()
            || Uuid::parse_str(&input.slot_id).is_err()
            || input.upstream_model.is_empty()
            || input.route_slug.is_empty()
        {
            return Err(JobError::invalid(
                "reservation ID, slot, provider model, and route are required",
            ));
        }
        let mut tx = self.pool.begin().await.map_err(|e| JobError::db(&e))?;
        sqlx::query("SELECT id FROM olp.providers WHERE id = $1::uuid FOR SHARE")
            .bind(&input.provider_id)
            .execute(&mut *tx)
            .await
            .map_err(|e| JobError::db(&e))?;
        let snapshot: String = sqlx::query_scalar(
            "SELECT snapshot::text FROM olp.runtime_releases WHERE id = $1::uuid",
        )
        .bind(&input.runtime_generation_id)
        .fetch_one(&mut *tx)
        .await
        .map_err(|e| JobError::db(&e))?;
        let pin = decode_release_pin(
            snapshot.as_bytes(),
            &ReleasePinIdentity {
                provider_id: input.provider_id.clone(),
                provider_revision_id: input.provider_revision_id.clone(),
                route_slug: input.route_slug.clone(),
                model: input.upstream_model.clone(),
                slot_id: input.slot_id.clone(),
                credential_id: input.credential_version_id.clone(),
            },
        )
        .map_err(|_| {
            JobError::invalid("the selected historical serving identity is unavailable")
        })?;

        let row = sqlx::query(concat!(
            "WITH compatible AS ( \
                 SELECT 1 FROM olp.providers provider \
                 JOIN olp.provider_revisions current ON current.id = provider.active_revision_id \
                 WHERE provider.id = $3::uuid AND provider.state <> 'disabled' \
                   AND (SELECT credential.version FROM olp.provider_credentials credential \
                        WHERE credential.id = $13::uuid) IS NOT DISTINCT FROM current.credential_version \
             ), changed AS ( \
                 INSERT INTO olp.media_jobs ( \
                     id, api_key_id, provider_id, provider_model, route_slug, operation, surface, \
                     state, lifecycle_state, runtime_generation_id, provider_revision_id, \
                     credential_version_id, etag, slot_id, strict_contract, next_reconciliation_at) \
                 SELECT $1::uuid, $2::uuid, $3::uuid, $4, $5, $14, $6, 'queued', 'creating', \
                        $7::uuid, $12::uuid, $8::uuid, gen_random_uuid(), $9::uuid, $10::boolean, \
                        COALESCE($11::timestamptz, now() + interval '5 minutes') \
                 FROM compatible RETURNING *) ",
            job_select_from!("changed")
        ))
        .bind(&input.id)
        .bind(&input.api_key_id)
        .bind(&input.provider_id)
        .bind(&input.upstream_model)
        .bind(&input.route_slug)
        .bind(&input.surface)
        .bind(&input.runtime_generation_id)
        .bind(input.credential_version_id.as_deref())
        .bind(&input.slot_id)
        .bind(input.strict_contract)
        .bind(input.stale_after)
        .bind(&input.provider_revision_id)
        .bind(pin.provider.active_credential.as_deref())
        .bind(MediaOperation::VideoCreate.as_str())
        .fetch_optional(&mut *tx)
        .await
        .map_err(|e| JobError::db(&e))?
        .ok_or_else(|| {
            JobError::invalid(
                "the pinned provider authority is unavailable or incompatible with current video support",
            )
        })?;
        let record = scan_job(&row)?;
        tx.commit().await.map_err(|e| JobError::db(&e))?;
        Ok(record)
    }

    pub async fn attach(
        &self,
        id: &str,
        upstream: &str,
        update: &JobUpdate,
    ) -> Result<JobRecord, JobError> {
        if upstream.is_empty() || upstream.trim() != upstream {
            return Err(JobError::invalid("upstream job ID cannot be empty"));
        }
        match sqlx::query(job_returning!(
            "UPDATE olp.media_jobs SET upstream_job_id = $2, state = $3, lifecycle_state = 'active', \
             progress_percent = $4::real::numeric, expires_at = $5, error_class = $6, last_polled_at = $7, \
             reconciliation_error = NULL, next_reconciliation_at = now(), etag = gen_random_uuid() \
             WHERE id = $1::uuid AND lifecycle_state = 'creating'"
        ))
        .bind(id)
        .bind(upstream)
        .bind(update.state.as_str())
        .bind(update.progress)
        .bind(update.expires)
        .bind(update.failure.as_deref())
        .bind(update.polled)
        .fetch_optional(&self.pool)
        .await
        {
            Ok(Some(row)) => scan_job(&row),
            Ok(None) => {
                let current = self.get(id).await?;
                if current.lifecycle == JobLifecycle::Active
                    && current.upstream_job_id.as_deref() == Some(upstream)
                {
                    Ok(current)
                } else {
                    Err(JobError::changed())
                }
            }
            Err(err) if is_unique_violation(&err, &["media_jobs_upstream_unique_idx"]) => {
                Err(JobError::new(
                    JobErrorKind::Conflict,
                    "upstream job is already attached to another media job",
                ))
            }
            Err(err) => Err(JobError::db(&err)),
        }
    }

    pub async fn mark_ambiguous(
        &self,
        id: &str,
        fence: &Fence,
        reason: &str,
    ) -> Result<JobRecord, JobError> {
        self.mark_lifecycle(
            id,
            fence,
            JobLifecycle::CreateAmbiguous,
            None,
            reason,
            &["creating", "create_ambiguous"],
        )
        .await
    }

    pub async fn mark_cleanup(
        &self,
        id: &str,
        fence: &Fence,
        upstream: &str,
        reason: &str,
    ) -> Result<JobRecord, JobError> {
        if upstream.trim().is_empty() {
            return Err(JobError::invalid("upstream job ID cannot be empty"));
        }
        self.mark_lifecycle(
            id,
            fence,
            JobLifecycle::CreateCleanupPending,
            Some(upstream),
            reason,
            &["creating", "create_ambiguous", "create_cleanup_pending"],
        )
        .await
    }

    pub async fn begin_deletion(&self, id: &str, fence: &Fence) -> Result<JobRecord, JobError> {
        if let Some(row) = sqlx::query(job_returning!(
            "UPDATE olp.media_jobs SET lifecycle_state = 'delete_pending', \
             reconciliation_error = NULL, next_reconciliation_at = now(), etag = gen_random_uuid() \
             WHERE id = $1::uuid AND lifecycle_state = 'active' \
               AND ($2::uuid IS NULL OR reconciliation_claim_id = $2::uuid)"
        ))
        .bind(id)
        .bind(fence.claim.as_deref())
        .fetch_optional(&self.pool)
        .await
        .map_err(|e| JobError::db(&e))?
        {
            return scan_job(&row);
        }
        let current = self.get(id).await?;
        let owned = fence.claim.is_none() || current.reconciliation_claim_id == fence.claim;
        if owned
            && matches!(
                current.lifecycle,
                JobLifecycle::DeletePending | JobLifecycle::Deleted
            )
        {
            return Ok(current);
        }
        Err(JobError::changed())
    }

    pub async fn refresh(
        &self,
        id: &str,
        fence: &Fence,
        update: &JobUpdate,
    ) -> Result<JobRecord, JobError> {
        if let Some(row) = sqlx::query(job_returning!(
            "UPDATE olp.media_jobs SET state = $2::text, \
             progress_percent = CASE WHEN $3::real IS NULL THEN progress_percent \
               WHEN progress_percent IS NULL THEN $3::real::numeric \
               ELSE GREATEST(progress_percent, $3::real::numeric) END, \
             expires_at = COALESCE($4, expires_at), error_class = COALESCE($5, error_class), \
             last_polled_at = $6, \
             completed_at = CASE WHEN $2::text IN ('succeeded','failed','cancelled') \
               THEN COALESCE(completed_at, $6) ELSE completed_at END, \
             next_reconciliation_at = GREATEST(next_reconciliation_at, $6 + $7::int * interval '1 second'), \
             etag = gen_random_uuid() \
             WHERE id = $1::uuid AND lifecycle_state = 'active' \
               AND ($8::uuid IS NULL OR reconciliation_claim_id = $8::uuid) \
               AND (last_polled_at IS NULL OR last_polled_at <= $6) \
               AND (state = 'queued' OR (state = 'running' AND $2::text <> 'queued') OR state = $2::text)"
        ))
        .bind(id)
        .bind(update.state.as_str())
        .bind(update.progress)
        .bind(update.expires)
        .bind(update.failure.as_deref())
        .bind(update.polled)
        .bind(i32::try_from(POLL_GATE_SECONDS).unwrap_or(5))
        .bind(fence.claim.as_deref())
        .fetch_optional(&self.pool)
        .await
        .map_err(|e| JobError::db(&e))?
        {
            return scan_job(&row);
        }
        let current = self.get(id).await?;
        if fence.claim.is_none()
            || (current.reconciliation_claim_id == fence.claim
                && current.lifecycle == JobLifecycle::Active)
        {
            return Ok(current);
        }
        Err(JobError::changed())
    }

    pub async fn finalize(&self, id: &str, fence: &Fence) -> Result<JobRecord, JobError> {
        if let Some(row) = sqlx::query(job_returning!(
            "UPDATE olp.media_jobs SET lifecycle_state = 'deleted', \
             deleted_at = COALESCE(deleted_at, now()), reconciliation_error = NULL, etag = gen_random_uuid() \
             WHERE id = $1::uuid AND ($2::uuid IS NULL OR reconciliation_claim_id = $2::uuid) \
               AND lifecycle_state IN ('creating','create_ambiguous','create_cleanup_pending','delete_pending')"
        ))
        .bind(id)
        .bind(fence.claim.as_deref())
        .fetch_optional(&self.pool)
        .await
        .map_err(|e| JobError::db(&e))?
        {
            return scan_job(&row);
        }
        let current = self.get(id).await?;
        if fence.claim.is_none()
            || (current.reconciliation_claim_id == fence.claim
                && current.lifecycle == JobLifecycle::Deleted)
        {
            return Ok(current);
        }
        Err(JobError::changed())
    }

    pub async fn claim(&self, now: DateTime<Utc>, limit: i64) -> Result<Vec<ClaimedJob>, JobError> {
        let rows = sqlx::query(concat!(
            "WITH candidates AS ( \
                 SELECT id FROM olp.media_jobs \
                 WHERE lifecycle_state <> 'deleted' \
                   AND NOT EXISTS (SELECT 1 FROM olp.provider_revisions rev \
                     WHERE rev.id = media_jobs.provider_revision_id AND rev.configuration->>'credential_source' = 'caller') \
                   AND next_reconciliation_at <= $1 \
                   AND (reconciliation_claimed_until IS NULL OR reconciliation_claimed_until <= $1) \
                   AND (lifecycle_state IN ('creating','create_ambiguous','create_cleanup_pending','delete_pending') \
                     OR (lifecycle_state = 'active' AND upstream_job_id IS NOT NULL AND ( \
                       (state IN ('queued','running') AND (last_polled_at IS NULL OR last_polled_at <= $1 - $3::int * interval '1 second')) \
                       OR expires_at <= $1 OR created_at <= $1 - interval '30 days'))) \
                 ORDER BY CASE WHEN lifecycle_state = 'active' THEN 1 ELSE 0 END, next_reconciliation_at, created_at, id \
                 FOR UPDATE SKIP LOCKED LIMIT $2 \
             ), claimed AS ( \
                 UPDATE olp.media_jobs SET \
                     reconciliation_claim_id = gen_random_uuid(), \
                     reconciliation_claimed_until = $1 + interval '2 minutes', \
                     last_reconciliation_at = $1, \
                     next_reconciliation_at = $1 + interval '2 minutes', \
                     reconciliation_attempts = reconciliation_attempts + 1, \
                     etag = gen_random_uuid() \
                 FROM candidates c WHERE media_jobs.id = c.id RETURNING media_jobs.* \
             ) ",
            job_select_from!("claimed"),
            " ORDER BY j.created_at, j.id"
        ))
        .bind(now)
        .bind(limit)
        .bind(i32::try_from(POLL_GATE_SECONDS).unwrap_or(5))
        .fetch_all(&self.pool)
        .await
        .map_err(|e| JobError::db(&e))?;
        rows.iter().map(scan_claimed).collect()
    }

    pub async fn finish(
        &self,
        job: &ClaimedJob,
        next: DateTime<Utc>,
        failure: Option<&str>,
    ) -> Result<(), JobError> {
        if let Some(f) = failure
            && (f.is_empty() || f.len() > 120)
        {
            return Err(JobError::invalid(
                "reconciliation error class must contain 1-120 bytes",
            ));
        }
        let res = sqlx::query(
            "UPDATE olp.media_jobs SET reconciliation_claim_id = NULL, \
             reconciliation_claimed_until = NULL, next_reconciliation_at = $3, \
             reconciliation_error = $4, \
             reconciliation_attempts = CASE WHEN $4::text IS NULL THEN 0 ELSE reconciliation_attempts END, \
             etag = gen_random_uuid() \
             WHERE id = $1::uuid AND reconciliation_claim_id = $2::uuid",
        )
        .bind(&job.record.id)
        .bind(&job.claim_id)
        .bind(next)
        .bind(failure)
        .execute(&self.pool)
        .await
        .map_err(|e| JobError::db(&e))?;
        if res.rows_affected() != 1 {
            return Err(JobError::changed());
        }
        Ok(())
    }

    async fn mark_lifecycle(
        &self,
        id: &str,
        fence: &Fence,
        lifecycle: JobLifecycle,
        upstream: Option<&str>,
        reason: &str,
        from: &[&str],
    ) -> Result<JobRecord, JobError> {
        let from_owned: Vec<String> = from.iter().map(|s| (*s).to_owned()).collect();
        let row = sqlx::query(job_returning!(
            "UPDATE olp.media_jobs SET lifecycle_state = $2, \
             upstream_job_id = COALESCE($3, upstream_job_id), \
             reconciliation_error = $4, next_reconciliation_at = now(), etag = gen_random_uuid() \
             WHERE id = $1::uuid AND lifecycle_state = ANY($5::text[]) \
               AND ($6::uuid IS NULL OR reconciliation_claim_id = $6::uuid)"
        ))
        .bind(id)
        .bind(lifecycle.as_str())
        .bind(upstream)
        .bind(reason)
        .bind(&from_owned)
        .bind(fence.claim.as_deref())
        .fetch_optional(&self.pool)
        .await
        .map_err(|e| JobError::db(&e))?
        .ok_or_else(JobError::changed)?;
        scan_job(&row)
    }
}
