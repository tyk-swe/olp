use chrono::{DateTime, Utc};
use olp_domain::media::MediaOperation;
use olp_routing::{RouteFidelity, decode_fidelity};
use sqlx::{Row, postgres::PgRow};

use crate::media::job_store::MediaJobStore;
use crate::media::jobs::{
    ClaimedJob, JobError, JobLifecycle, JobRecord, JobState, JobSummary, POLL_GATE_SECONDS,
};

impl MediaJobStore {
    pub async fn summary(&self, now: DateTime<Utc>) -> Result<JobSummary, JobError> {
        let row = sqlx::query(
            "SELECT \
                 COUNT(*) FILTER (WHERE lifecycle_state NOT IN ('active','deleted'))::bigint, \
                 COUNT(*) FILTER ( \
                     WHERE (lifecycle_state = 'creating' AND next_reconciliation_at < $1::timestamptz) \
                        OR (lifecycle_state NOT IN ('creating','active','deleted') AND next_reconciliation_at < $1::timestamptz - interval '1 minute') \
                        OR (lifecycle_state = 'active' AND state IN ('queued','running') \
                            AND next_reconciliation_at < $1::timestamptz - interval '1 minute' \
                            AND (last_polled_at IS NULL OR last_polled_at <= $1::timestamptz - $2::int * interval '1 second')))::bigint, \
                 COUNT(*) FILTER (WHERE reconciliation_error IS NOT NULL)::bigint, \
                 MIN(created_at) FILTER (WHERE lifecycle_state NOT IN ('active','deleted')) \
             FROM olp.media_jobs WHERE lifecycle_state <> 'deleted' \
               AND NOT EXISTS (SELECT 1 FROM olp.provider_revisions rev \
                 WHERE rev.id = media_jobs.provider_revision_id AND rev.configuration->>'credential_source' = 'caller')",
        )
        .bind(now)
        .bind(i32::try_from(POLL_GATE_SECONDS).unwrap_or(5))
        .fetch_one(self.pool())
        .await
        .map_err(|e| JobError::db(&e))?;
        Ok(JobSummary {
            pending: row.try_get(0).map_err(|e| JobError::db(&e))?,
            stale: row.try_get(1).map_err(|e| JobError::db(&e))?,
            failed: row.try_get(2).map_err(|e| JobError::db(&e))?,
            oldest_pending_at: row.try_get(3).map_err(|e| JobError::db(&e))?,
        })
    }

    pub async fn route_authority(
        &self,
        slug: &str,
    ) -> Result<(Option<String>, RouteFidelity), JobError> {
        let row = sqlx::query(
            "SELECT r.project_id::text, v.fidelity::text FROM olp.routes r \
             JOIN olp.route_revisions v ON v.id = r.latest_revision_id WHERE r.slug = $1",
        )
        .bind(slug)
        .fetch_optional(self.pool())
        .await
        .map_err(|e| JobError::db(&e))?
        .ok_or_else(JobError::not_found)?;
        let project: Option<String> = row.try_get(0).map_err(|e| JobError::db(&e))?;
        let fidelity_raw: String = row.try_get(1).map_err(|e| JobError::db(&e))?;
        let fidelity = decode_fidelity(fidelity_raw.as_bytes())
            .map_err(|e| JobError::invalid(e.to_string()))?;
        Ok((project, fidelity))
    }
}

pub(crate) fn scan_job(row: &PgRow) -> Result<JobRecord, JobError> {
    let op_str: String = row.try_get(8).map_err(|e| JobError::db(&e))?;
    let operation = match op_str.as_str() {
        "video_list" => MediaOperation::VideoList,
        "video_get" => MediaOperation::VideoGet,
        "video_content" => MediaOperation::VideoContent,
        "video_delete" => MediaOperation::VideoDelete,
        _ => MediaOperation::VideoCreate,
    };
    let state_str: String = row.try_get(10).map_err(|e| JobError::db(&e))?;
    let lifecycle_str: String = row.try_get(11).map_err(|e| JobError::db(&e))?;
    Ok(JobRecord {
        id: row.try_get(0).map_err(|e| JobError::db(&e))?,
        upstream_job_id: row.try_get(1).map_err(|e| JobError::db(&e))?,
        api_key_id: row.try_get(2).map_err(|e| JobError::db(&e))?,
        project_id: row.try_get(3).map_err(|e| JobError::db(&e))?,
        provider_id: row.try_get(4).map_err(|e| JobError::db(&e))?,
        provider_name: row.try_get(5).map_err(|e| JobError::db(&e))?,
        upstream_model: row.try_get(6).map_err(|e| JobError::db(&e))?,
        route_slug: row.try_get(7).map_err(|e| JobError::db(&e))?,
        operation,
        surface: row.try_get(9).map_err(|e| JobError::db(&e))?,
        state: JobState::parse(&state_str)
            .ok_or_else(|| JobError::invalid("unknown media job state"))?,
        lifecycle: JobLifecycle::parse(&lifecycle_str)
            .ok_or_else(|| JobError::invalid("unknown media job lifecycle"))?,
        progress_percent: row.try_get(12).map_err(|e| JobError::db(&e))?,
        expires_at: row.try_get(13).map_err(|e| JobError::db(&e))?,
        error_class: row.try_get(14).map_err(|e| JobError::db(&e))?,
        completed_at: row.try_get(15).map_err(|e| JobError::db(&e))?,
        last_polled_at: row.try_get(16).map_err(|e| JobError::db(&e))?,
        reconciliation_error: row.try_get(17).map_err(|e| JobError::db(&e))?,
        deleted_at: row.try_get(18).map_err(|e| JobError::db(&e))?,
        runtime_generation_id: row.try_get(19).map_err(|e| JobError::db(&e))?,
        provider_revision_id: row.try_get(20).map_err(|e| JobError::db(&e))?,
        credential_version_id: row.try_get(21).map_err(|e| JobError::db(&e))?,
        slot_id: row.try_get(22).map_err(|e| JobError::db(&e))?,
        reconciliation_claim_id: row.try_get(23).map_err(|e| JobError::db(&e))?,
        reconciliation_attempts: row.try_get(24).map_err(|e| JobError::db(&e))?,
        next_reconciliation_at: row.try_get(25).map_err(|e| JobError::db(&e))?,
        last_reconciliation_at: row.try_get(26).map_err(|e| JobError::db(&e))?,
        etag: row.try_get(27).map_err(|e| JobError::db(&e))?,
        created_at: row.try_get(28).map_err(|e| JobError::db(&e))?,
        updated_at: row.try_get(29).map_err(|e| JobError::db(&e))?,
        strict_contract: row.try_get(30).map_err(|e| JobError::db(&e))?,
        caller_credential: row.try_get(31).map_err(|e| JobError::db(&e))?,
    })
}

pub(crate) fn scan_claimed(row: &PgRow) -> Result<ClaimedJob, JobError> {
    let record = scan_job(row)?;
    let claim_id = record
        .reconciliation_claim_id
        .clone()
        .ok_or_else(|| JobError::invalid("claimed media job has no claim"))?;
    Ok(ClaimedJob { record, claim_id })
}
