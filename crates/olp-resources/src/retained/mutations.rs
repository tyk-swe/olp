use chrono::{DateTime, Utc};
use sqlx::{Postgres, Row, Transaction};
use uuid::Uuid;

use crate::retained::lifecycle::Submission;
use crate::retained::store::{
    ResourceStore, get_by_upstream_newest_tx, resource_cols, scan_resource,
};
use crate::retained::{METADATA_LIMIT, Resource, ResourceError};

const SELECT_BY_OWNER_SQL: &str = concat!(
    "SELECT ",
    resource_cols!(),
    " FROM olp.provider_resources WHERE id=$1 AND api_key_id=$2::uuid"
);

impl ResourceStore {
    pub async fn save_retained_result(
        &self,
        resource: &mut Resource,
        mutation: bool,
    ) -> Result<(), ResourceError> {
        if mutation && resource.mutation_version == 0 {
            return Err(ResourceError::ContractUnavailable);
        }
        if resource.metadata_bytes()?.len() > METADATA_LIMIT {
            return Err(ResourceError::ContractUnavailable);
        }
        let updated: Option<DateTime<Utc>> = sqlx::query_scalar(
            "UPDATE olp.provider_resources \
             SET metadata=metadata||$2::jsonb, expires_at=$3, state=$5, updated_at=clock_timestamp() \
             WHERE id=$1 AND mutation_version=$6 AND ($7 OR updated_at=$4) AND state<>'deleted' \
             RETURNING updated_at",
        )
        .bind(resource.uuid)
        .bind(&resource.metadata)
        .bind(resource.expires_at)
        .bind(resource.updated_at)
        .bind(&resource.state)
        .bind(resource.mutation_version)
        .bind(mutation)
        .fetch_optional(self.pool())
        .await?;
        let Some(updated_at) = updated else {
            return Err(ResourceError::SubmissionConflict);
        };
        resource.updated_at = updated_at;
        Ok(())
    }

    pub async fn bind_discovered(
        &self,
        child: &Resource,
        submission_id: Option<Uuid>,
    ) -> Result<Resource, ResourceError> {
        let Some(parent_id) = child.parent_id else {
            return Err(ResourceError::ContractUnavailable);
        };
        let mut tx = self.pool().begin().await?;
        let lock_key = format!(
            "{}:{parent_id}:{}:{}",
            child.api_key_id, child.kind, child.upstream_id
        );
        sqlx::query("SELECT pg_advisory_xact_lock(hashtextextended($1, 0))")
            .bind(&lock_key)
            .execute(&mut *tx)
            .await?;
        match get_by_upstream_newest_tx(&mut tx, &child.native_identity()).await {
            Ok(bound) => {
                tx.commit().await?;
                return Ok(bound);
            }
            Err(ResourceError::NotFound) => {}
            Err(err) => return Err(err),
        }
        if let Some(sub_uuid) = submission_id
            && let Some(original) = self
                .bind_pending_submission_tx(&mut tx, child, sub_uuid)
                .await?
        {
            tx.commit().await?;
            return Ok(original);
        }
        let out = self.put_tx(&mut tx, child).await?;
        tx.commit().await?;
        Ok(out)
    }

    pub(crate) async fn prepare_retained_mutation(
        &self,
        resource: &mut Resource,
        submission: &Submission,
        paid: bool,
    ) -> Result<(), ResourceError> {
        if submission.key.is_empty() || submission.key.len() > 128 || submission.digest.len() != 32
        {
            return Err(ResourceError::SubmissionConflict);
        }
        let mut tx = self.pool().begin().await?;
        let lock_key = format!(
            "{}:{}:{}",
            resource.api_key_id, submission.operation, submission.key
        );
        sqlx::query("SELECT pg_advisory_xact_lock(hashtextextended($1, 0))")
            .bind(&lock_key)
            .execute(&mut *tx)
            .await?;

        let settlement_state: Option<String> = sqlx::query_scalar(
            "SELECT state FROM olp.retained_settlements WHERE resource_id=$1 FOR UPDATE",
        )
        .bind(resource.uuid)
        .fetch_optional(&mut *tx)
        .await?;
        if paid && settlement_state.as_deref() == Some("closed") {
            return Err(ResourceError::SubmissionConflict);
        }
        let exists: bool = sqlx::query_scalar(
            "SELECT EXISTS(SELECT 1 FROM olp.retained_mutations \
             WHERE api_key_id=$1::uuid AND operation=$2 AND submission_key=$3)",
        )
        .bind(&resource.api_key_id)
        .bind(&submission.operation)
        .bind(&submission.key)
        .fetch_one(&mut *tx)
        .await?;
        if exists {
            return Err(ResourceError::SubmissionConflict);
        }
        let next_version = if paid {
            let v: Option<i64> = sqlx::query_scalar(
                "UPDATE olp.provider_resources SET mutation_version=mutation_version+1 \
                 WHERE id=$1 AND api_key_id=$2::uuid AND state<>'deleted' RETURNING mutation_version",
            )
            .bind(resource.uuid)
            .bind(&resource.api_key_id)
            .fetch_optional(&mut *tx)
            .await?;
            v.ok_or(ResourceError::SubmissionConflict)?
        } else {
            resource.mutation_version
        };
        sqlx::query(
            "INSERT INTO olp.retained_mutations(api_key_id,operation,submission_key,resource_id,request_digest,state) \
             VALUES($1::uuid,$2,$3,$4,$5,'dispatched')",
        )
        .bind(&resource.api_key_id)
        .bind(&submission.operation)
        .bind(&submission.key)
        .bind(resource.uuid)
        .bind(&submission.digest)
        .execute(&mut *tx)
        .await?;
        tx.commit().await?;
        resource.mutation_version = next_version;
        Ok(())
    }

    pub(crate) async fn complete_lifecycle_children(
        &self,
        resource: &mut Resource,
        children: &[Resource],
    ) -> Result<(), ResourceError> {
        if resource.upstream_id.is_empty()
            || resource.upstream_id.len() > 512
            || resource.metadata_bytes()?.len() > METADATA_LIMIT
        {
            return Err(ResourceError::ContractUnavailable);
        }
        let mut tx = self.pool().begin().await?;
        let res = sqlx::query(
            "UPDATE olp.retained_submissions SET state='accepted', updated_at=now() \
             WHERE resource_id=$1 AND state IN ('dispatched','submission_unknown')",
        )
        .bind(resource.uuid)
        .execute(&mut *tx)
        .await?;
        if res.rows_affected() != 1 {
            return Err(ResourceError::SubmissionConflict);
        }
        let updated_at: DateTime<Utc> = sqlx::query_scalar(
            "UPDATE olp.provider_resources SET upstream_id=$2, state=$3, metadata=$4, expires_at=$5, updated_at=clock_timestamp() \
             WHERE id=$1 RETURNING updated_at",
        )
        .bind(resource.uuid)
        .bind(&resource.upstream_id)
        .bind(&resource.state)
        .bind(&resource.metadata)
        .bind(resource.expires_at)
        .fetch_one(&mut *tx)
        .await?;
        for child in children {
            let _ = self.put_tx(&mut tx, child).await?;
        }
        tx.commit().await?;
        resource.updated_at = updated_at;
        Ok(())
    }

    pub(crate) async fn reject_retained(
        &self,
        resource_id: Uuid,
        key: &str,
        operation: &str,
        is_create: bool,
    ) -> Result<(), ResourceError> {
        let mut tx = self.pool().begin().await?;
        if !is_create {
            let res = sqlx::query(
                "UPDATE olp.retained_mutations SET state='not_accepted', updated_at=clock_timestamp() \
                 WHERE resource_id=$1 AND submission_key=$2 AND operation=$3 AND state='dispatched'",
            )
            .bind(resource_id)
            .bind(key)
            .bind(operation)
            .execute(&mut *tx)
            .await?;
            if res.rows_affected() != 1 {
                return Err(ResourceError::SubmissionConflict);
            }
            tx.commit().await?;
            return Ok(());
        }
        let res = sqlx::query(
            "UPDATE olp.retained_submissions SET state='not_accepted', updated_at=now() \
             WHERE resource_id=$1 AND state='dispatched'",
        )
        .bind(resource_id)
        .execute(&mut *tx)
        .await?;
        if res.rows_affected() != 1 {
            return Err(ResourceError::SubmissionConflict);
        }
        sqlx::query(
            "UPDATE olp.provider_resources SET state='not_accepted', updated_at=clock_timestamp() WHERE id=$1",
        )
        .bind(resource_id)
        .execute(&mut *tx)
        .await?;
        sqlx::query(
            "UPDATE olp.retained_settlements SET state='closed', updated_at=clock_timestamp() WHERE resource_id=$1",
        )
        .bind(resource_id)
        .execute(&mut *tx)
        .await?;
        tx.commit().await?;
        Ok(())
    }

    async fn bind_pending_submission_tx(
        &self,
        tx: &mut Transaction<'_, Postgres>,
        child: &Resource,
        submission_id: Uuid,
    ) -> Result<Option<Resource>, ResourceError> {
        let Some(row) = sqlx::query(SELECT_BY_OWNER_SQL)
            .bind(submission_id)
            .bind(&child.api_key_id)
            .fetch_optional(&mut **tx)
            .await?
        else {
            return Ok(None);
        };
        let original = scan_resource(&row)?;
        if !matches_discovery_pin(&original, child) {
            return Err(ResourceError::ContractUnavailable);
        }
        if original.upstream_id == child.upstream_id {
            return Ok(Some(original));
        }
        if original.upstream_id != format!("pending:{}", original.uuid)
            || original.state == "not_accepted"
        {
            return Err(ResourceError::ContractUnavailable);
        }
        let state: String =
            sqlx::query_scalar("SELECT state FROM olp.retained_submissions WHERE resource_id=$1")
                .bind(original.uuid)
                .fetch_one(&mut **tx)
                .await?;
        match state.as_str() {
            "accepted" => {
                let current_row = sqlx::query(SELECT_BY_OWNER_SQL)
                    .bind(original.uuid)
                    .bind(&child.api_key_id)
                    .fetch_one(&mut **tx)
                    .await?;
                let current = scan_resource(&current_row)?;
                if current.upstream_id != child.upstream_id {
                    return Err(ResourceError::ContractUnavailable);
                }
                Ok(Some(current))
            }
            "dispatched" | "submission_unknown" => {
                self.settlements()
                    .request_reconciliation_tx(tx, original.uuid, &child.upstream_id)
                    .await?;
                Ok(Some(original))
            }
            _ => Err(ResourceError::ContractUnavailable),
        }
    }
}

pub(crate) async fn lookup_lifecycle_tx(
    tx: &mut Transaction<'_, Postgres>,
    owner: &str,
    submission: &Submission,
) -> Result<Resource, ResourceError> {
    if submission.key.is_empty() || submission.key.len() > 128 || submission.digest.len() != 32 {
        return Err(ResourceError::SubmissionConflict);
    }
    let row = sqlx::query(
        "SELECT resource_id, request_digest FROM olp.retained_submissions \
         WHERE api_key_id=$1::uuid AND operation=$2 AND submission_key=$3",
    )
    .bind(owner)
    .bind(&submission.operation)
    .bind(&submission.key)
    .fetch_optional(&mut **tx)
    .await?
    .ok_or(ResourceError::NotFound)?;
    let id: Uuid = row.try_get(0)?;
    let prior_digest: Vec<u8> = row.try_get(1)?;
    if prior_digest != submission.digest {
        return Err(ResourceError::SubmissionConflict);
    }
    let res_row = sqlx::query(SELECT_BY_OWNER_SQL)
        .bind(id)
        .bind(owner)
        .fetch_one(&mut **tx)
        .await?;
    scan_resource(&res_row)
}

fn matches_discovery_pin(original: &Resource, child: &Resource) -> bool {
    original.kind == child.kind
        && original.route_slug == child.route_slug
        && original.route_revision_id == child.route_revision_id
        && original.provider_id == child.provider_id
        && original.provider_revision_id == child.provider_revision_id
        && original.target_id == child.target_id
        && original.slot_id == child.slot_id
        && original.credential_id == child.credential_id
        && original.parent_id.is_some()
        && original.parent_id == child.parent_id
        && original.contract_version == child.contract_version
}
