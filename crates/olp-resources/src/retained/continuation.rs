use chrono::{DateTime, Duration, Utc};
use olp_platform::secrets::SealPurpose;
use olp_protocols::wire::BatchStage;
use sqlx::{Postgres, Row, Transaction};
use uuid::Uuid;

use crate::retained::store::{ResourceStore, authorize_owner_tx, resource_cols, scan_resource};
use crate::retained::{
    KIND_CONTINUATION, KIND_INTERACTION, KIND_STRICT_BATCH, KIND_STRICT_RESPONSE, METADATA_LIMIT,
    Resource, ResourceError, STATE_DELETED, STATE_DISPATCHING, STATE_READY, STATE_UNKNOWN,
    durable_kind, local_id, valid_interaction_state,
};

pub use crate::retained::handles::{
    SealedContinuation, SealedHandleClaims, open_continuation_handle, seal_continuation_handle,
};

pub const MAX_CONTINUATION_BYTES: usize = 4 << 20;
pub const CONTINUATION_LIFETIME_SECS: i64 = 24 * 3600;
pub const DURABLE_CONTRACT_VERSION: &str = "native-durable-v1";
pub const DURABLE_LIFETIME_SECS: i64 = 7 * 24 * 3600;
pub const INTERACTION_CONTRACT: &str = "gemini-interaction/v1beta";

const SUBMISSION_PAST_WINDOW_SECS: i64 = 15 * 60;
const SUBMISSION_FUTURE_WINDOW_SECS: i64 = 5 * 60;

pub fn submission_id(at: DateTime<Utc>, id: Uuid) -> String {
    format!("{}.{id}", at.timestamp_millis())
}

pub fn validate_submission(value: &str, now: DateTime<Utc>) -> Result<(), ResourceError> {
    let Some((stamp, text)) = value.split_once('.') else {
        return Err(ResourceError::InvalidSubmission);
    };
    let millis: i64 = stamp
        .parse()
        .map_err(|_| ResourceError::InvalidSubmission)?;
    let id = Uuid::parse_str(text).map_err(|_| ResourceError::InvalidSubmission)?;
    let at = DateTime::from_timestamp_millis(millis).ok_or(ResourceError::InvalidSubmission)?;
    if id.is_nil() || submission_id(at, id) != value {
        return Err(ResourceError::InvalidSubmission);
    }
    let earliest = now - Duration::seconds(SUBMISSION_PAST_WINDOW_SECS);
    let latest = now + Duration::seconds(SUBMISSION_FUTURE_WINDOW_SECS);
    if at < earliest || at > latest {
        return Err(ResourceError::InvalidSubmission);
    }
    Ok(())
}

pub fn validate_contract_at(
    encrypted: bool,
    resource: &Resource,
    payload: &[u8],
    now: DateTime<Utc>,
) -> Result<(), ResourceError> {
    if !encrypted || (resource.kind != KIND_CONTINUATION && resource.kind != KIND_STRICT_RESPONSE) {
        return Err(ResourceError::ContractUnavailable);
    }
    let Some(version) = resource.contract_version.as_deref() else {
        return Err(ResourceError::ContractUnavailable);
    };
    if version.is_empty() || version.len() > 128 {
        return Err(ResourceError::ContractUnavailable);
    }
    if payload.is_empty() || payload.len() > MAX_CONTINUATION_BYTES {
        return Err(ResourceError::PayloadTooLarge);
    }
    let max_expiry = now + Duration::seconds(CONTINUATION_LIFETIME_SECS);
    let Some(expires_at) = resource.expires_at else {
        return Err(ResourceError::ContractUnavailable);
    };
    if expires_at <= now || expires_at > max_expiry {
        return Err(ResourceError::ContractUnavailable);
    }
    if resource.metadata_bytes()?.len() > METADATA_LIMIT {
        return Err(ResourceError::MetadataTooLarge);
    }
    Ok(())
}

pub fn validate_durable_at(
    encrypted: bool,
    resource: &Resource,
    payload: &[u8],
    now: DateTime<Utc>,
) -> Result<(), ResourceError> {
    if !encrypted || !durable_kind(&resource.kind) {
        return Err(ResourceError::ContractUnavailable);
    }
    if resource.contract_version.as_deref() != Some(DURABLE_CONTRACT_VERSION)
        || resource.submission_id.is_some()
    {
        return Err(ResourceError::ContractUnavailable);
    }
    let max_expiry = now + Duration::seconds(DURABLE_LIFETIME_SECS);
    let Some(expires_at) = resource.expires_at else {
        return Err(ResourceError::ContractUnavailable);
    };
    if expires_at <= now || expires_at > max_expiry {
        return Err(ResourceError::ContractUnavailable);
    }
    if payload.is_empty() || payload.len() > MAX_CONTINUATION_BYTES {
        return Err(ResourceError::PayloadTooLarge);
    }
    if resource.metadata_bytes()?.len() > METADATA_LIMIT {
        return Err(ResourceError::MetadataTooLarge);
    }
    Ok(())
}

pub fn validate_interaction_contract(
    encrypted: bool,
    resource: &Resource,
    upstream_id: &str,
    now: DateTime<Utc>,
) -> Result<(), ResourceError> {
    if !encrypted || resource.target_id.is_empty() || resource.kind != KIND_INTERACTION {
        return Err(ResourceError::ContractUnavailable);
    }
    if resource.contract_version.as_deref() != Some(INTERACTION_CONTRACT)
        || resource.submission_id.is_some()
    {
        return Err(ResourceError::ContractUnavailable);
    }
    if !valid_interaction_state(&resource.state)
        || upstream_id.is_empty()
        || upstream_id.len() > 512
    {
        return Err(ResourceError::ContractUnavailable);
    }
    let max_expiry = now + Duration::seconds(CONTINUATION_LIFETIME_SECS);
    let Some(expires_at) = resource.expires_at else {
        return Err(ResourceError::ContractUnavailable);
    };
    if expires_at <= now
        || expires_at > max_expiry
        || resource.metadata_bytes()?.len() > METADATA_LIMIT
    {
        return Err(ResourceError::ContractUnavailable);
    }
    Ok(())
}

pub fn batch_update_regresses(kind: &str, current: &str, next: &str) -> bool {
    if kind != KIND_STRICT_BATCH {
        return false;
    }
    let cur_stage = BatchStage::of(current);
    let next_stage = BatchStage::of(next);
    cur_stage == BatchStage::Terminal || stage_rank(next_stage) < stage_rank(cur_stage)
}

const fn stage_rank(stage: BatchStage) -> u8 {
    match stage {
        BatchStage::Unknown => 0,
        BatchStage::Validating => 1,
        BatchStage::InProgress => 2,
        BatchStage::Finalizing => 3,
        BatchStage::Cancelling => 4,
        BatchStage::Terminal => 5,
    }
}

impl ResourceStore {
    pub async fn claim_for_dispatch(
        &self,
        resource: &Resource,
        payload: &[u8],
    ) -> Result<(Resource, bool), ResourceError> {
        let now = Utc::now();
        validate_contract_at(self.encrypted(), resource, payload, now)?;
        let Some(sub_id) = resource.submission_id.as_deref() else {
            return Err(ResourceError::InvalidSubmission);
        };
        if resource.kind != KIND_CONTINUATION {
            return Err(ResourceError::InvalidSubmission);
        }
        if resource.target_id.is_empty() {
            return Err(ResourceError::ContractUnavailable);
        }
        validate_submission(sub_id, now)?;
        let keys = self.keys_ref()?;
        let installation = self.installation_ref()?;

        let mut prepared = resource.clone();
        let id = Uuid::now_v7();
        prepared.uuid = id;
        STATE_DISPATCHING.clone_into(&mut prepared.state);
        prepared.upstream_id = id.to_string();
        if prepared.metadata.is_null() {
            prepared.metadata = serde_json::json!({});
        }

        let mut tx = self.pool().begin().await?;
        let claimed = insert_claim_tx(&mut tx, &prepared, keys.active_version()).await?;
        if let Some(claimed_row) = claimed {
            keys.store(
                &mut tx,
                installation,
                claimed_row.uuid,
                SealPurpose::ProviderContinuation,
                payload,
                claimed_row.expires_at,
            )
            .await?;
            tx.commit().await?;
            return Ok((claimed_row, true));
        }
        tx.rollback().await?;
        let existing = self.existing_claim(resource).await?;
        Ok((existing, false))
    }

    async fn existing_claim(&self, resource: &Resource) -> Result<Resource, ResourceError> {
        let keys = self.keys_ref()?;
        let sub_id = resource
            .submission_id
            .as_deref()
            .ok_or(ResourceError::InvalidSubmission)?;
        let mut tx = self.pool().begin().await?;
        authorize_owner_tx(&mut tx, &resource.api_key_id).await?;
        if let Some(parent_id) = resource.parent_id {
            let valid: Option<bool> = sqlx::query_scalar(
                "SELECT true FROM olp.provider_resources \
                 WHERE id=$1 AND api_key_id=$2::uuid AND kind=$3 AND state=$4 AND expires_at>now() FOR SHARE",
            )
            .bind(parent_id)
            .bind(&resource.api_key_id)
            .bind(KIND_CONTINUATION)
            .bind(STATE_READY)
            .fetch_optional(&mut *tx)
            .await?;
            if valid != Some(true) {
                return Err(ResourceError::NotFound);
            }
        }
        let row = sqlx::query(concat!(
            "SELECT ",
            resource_cols!(),
            " FROM olp.provider_resources \
             WHERE api_key_id=$1::uuid AND submission_id=$2 AND kind=$3 AND state<>$4 AND expires_at>now()"
        ))
        .bind(&resource.api_key_id)
        .bind(sub_id)
        .bind(KIND_CONTINUATION)
        .bind(STATE_DELETED)
        .fetch_optional(&mut *tx)
        .await?;
        if let Some(found) = row {
            let out = scan_resource(&found)?;
            tx.rollback().await?;
            Ok(out)
        } else {
            let active: i32 = sqlx::query_scalar(
                "SELECT active_key_version FROM olp.installation WHERE singleton FOR SHARE",
            )
            .fetch_one(&mut *tx)
            .await?;
            tx.rollback().await?;
            if active != keys.active_version() {
                return Err(ResourceError::StaleActiveKeyVersion);
            }
            Err(ResourceError::NotFound)
        }
    }

    pub async fn mark_unknown(&self, resource: &Resource) -> Result<(), ResourceError> {
        let res = sqlx::query(
            "UPDATE olp.provider_resources SET state=$4, updated_at=now() \
             WHERE id=$1 AND api_key_id=$2::uuid AND state=$3 AND kind=$5 AND expires_at>now()",
        )
        .bind(resource.uuid)
        .bind(&resource.api_key_id)
        .bind(STATE_DISPATCHING)
        .bind(STATE_UNKNOWN)
        .bind(KIND_CONTINUATION)
        .execute(self.pool())
        .await?;
        if res.rows_affected() != 1 {
            return Err(ResourceError::InvalidTransition);
        }
        Ok(())
    }

    pub async fn complete_continuation(
        &self,
        resource: &Resource,
        payload: &[u8],
    ) -> Result<(), ResourceError> {
        validate_contract_at(self.encrypted(), resource, payload, Utc::now())?;
        let keys = self.keys_ref()?;
        let installation = self.installation_ref()?;
        let mut tx = self.pool().begin().await?;
        let row = sqlx::query(
            "WITH owner AS MATERIALIZED ( \
                 SELECT id FROM olp.api_keys WHERE id=$1::uuid AND revoked_at IS NULL \
                 AND (expires_at IS NULL OR expires_at>now()) FOR SHARE \
             ), active AS MATERIALIZED ( \
                 SELECT active_key_version FROM olp.installation WHERE singleton FOR SHARE \
             ), updated AS ( \
                 UPDATE olp.provider_resources AS r SET state=$4, updated_at=now() \
                 FROM owner, active \
                 WHERE r.id=$2 AND r.api_key_id=$1::uuid AND r.state=$3 AND r.kind=$5 \
                   AND r.expires_at>now() AND active.active_key_version=$6 RETURNING r.id \
             ) \
             SELECT EXISTS(SELECT 1 FROM owner), \
                    EXISTS(SELECT 1 FROM active WHERE active_key_version=$6), \
                    EXISTS(SELECT 1 FROM updated)",
        )
        .bind(&resource.api_key_id)
        .bind(resource.uuid)
        .bind(STATE_DISPATCHING)
        .bind(STATE_READY)
        .bind(KIND_CONTINUATION)
        .bind(keys.active_version())
        .fetch_one(&mut *tx)
        .await?;
        let owner_ok: bool = row.try_get(0)?;
        let active_ok: bool = row.try_get(1)?;
        let updated_ok: bool = row.try_get(2)?;
        if !owner_ok {
            return Err(ResourceError::NotFound);
        }
        if !active_ok {
            return Err(ResourceError::StaleActiveKeyVersion);
        }
        if !updated_ok {
            return Err(ResourceError::InvalidTransition);
        }
        keys.store(
            &mut tx,
            installation,
            resource.uuid,
            SealPurpose::ProviderContinuation,
            payload,
            resource.expires_at,
        )
        .await?;
        tx.commit().await?;
        Ok(())
    }

    pub async fn read_contract(
        &self,
        kind: &str,
        owner: &str,
        local: &str,
    ) -> Result<(Resource, Vec<u8>), ResourceError> {
        if kind != KIND_CONTINUATION && kind != KIND_STRICT_RESPONSE {
            return Err(ResourceError::ContractUnavailable);
        }
        self.read_sealed_contract(kind, owner, local, MAX_CONTINUATION_BYTES, |_| true)
            .await
    }

    pub async fn find_submission(
        &self,
        owner: &str,
        submission: &str,
    ) -> Result<(Resource, Vec<u8>), ResourceError> {
        let id: Option<Uuid> = sqlx::query_scalar(
            "SELECT id FROM olp.provider_resources \
             WHERE api_key_id=$1::uuid AND submission_id=$2 AND kind=$3",
        )
        .bind(owner)
        .bind(submission)
        .bind(KIND_CONTINUATION)
        .fetch_optional(self.pool())
        .await?;
        let Some(id) = id else {
            return Err(ResourceError::NotFound);
        };
        self.read_contract(KIND_CONTINUATION, owner, &local_id(KIND_CONTINUATION, id))
            .await
    }

    pub async fn put_contract(
        &self,
        resource: &Resource,
        payload: &[u8],
    ) -> Result<Resource, ResourceError> {
        validate_contract_at(self.encrypted(), resource, payload, Utc::now())?;
        if resource.kind != KIND_STRICT_RESPONSE
            || resource.submission_id.is_some()
            || resource.target_id.is_empty()
        {
            return Err(ResourceError::ContractUnavailable);
        }
        let mut prepared = resource.clone();
        prepared.uuid = Uuid::now_v7();
        if prepared.metadata.is_null() {
            prepared.metadata = serde_json::json!({});
        }
        let mut tx = self.pool().begin().await?;
        authorize_owner_tx(&mut tx, &prepared.api_key_id).await?;
        let out = self
            .insert_sealed_contract_tx(&mut tx, &prepared, payload)
            .await?;
        tx.commit().await?;
        Ok(out)
    }
}

async fn insert_claim_tx(
    tx: &mut Transaction<'_, Postgres>,
    prepared: &Resource,
    key_version: i32,
) -> Result<Option<Resource>, ResourceError> {
    let row = sqlx::query(concat!(
        "WITH owner AS MATERIALIZED ( \
             SELECT id FROM olp.api_keys WHERE id=$3::uuid AND revoked_at IS NULL \
               AND (expires_at IS NULL OR expires_at>now()) FOR SHARE \
         ), parent AS MATERIALIZED ( \
             SELECT id FROM olp.provider_resources WHERE id=$15 AND api_key_id=$3::uuid \
               AND kind=$2 AND state=$18 AND expires_at>now() FOR SHARE \
         ), active AS MATERIALIZED ( \
             SELECT active_key_version FROM olp.installation WHERE singleton FOR SHARE \
         ) \
         INSERT INTO olp.provider_resources \
         (id,kind,api_key_id,route_slug,provider_id,provider_revision_id,route_revision_id,slot_id,credential_id,upstream_id,state,metadata,expires_at,contract_version,parent_id,submission_id,target_id) \
         SELECT $1,$2,$3::uuid,$4,$5::uuid,$6::uuid,$7::uuid,$8::uuid,$9::uuid,$10,$11,$12,$13,$14,$15,$16,$19::uuid \
         FROM owner CROSS JOIN active \
         WHERE active.active_key_version=$17 \
           AND ($15::uuid IS NULL OR EXISTS(SELECT 1 FROM parent)) \
         ON CONFLICT(api_key_id,submission_id) WHERE submission_id IS NOT NULL DO NOTHING \
         RETURNING ",
        resource_cols!()
    ))
    .bind(prepared.uuid)
    .bind(&prepared.kind)
    .bind(&prepared.api_key_id)
    .bind(&prepared.route_slug)
    .bind(&prepared.provider_id)
    .bind(&prepared.provider_revision_id)
    .bind(&prepared.route_revision_id)
    .bind(&prepared.slot_id)
    .bind(prepared.credential_id.as_deref())
    .bind(&prepared.upstream_id)
    .bind(&prepared.state)
    .bind(&prepared.metadata)
    .bind(prepared.expires_at)
    .bind(prepared.contract_version.as_deref())
    .bind(prepared.parent_id)
    .bind(prepared.submission_id.as_deref())
    .bind(key_version)
    .bind(STATE_READY)
    .bind(&prepared.target_id)
    .fetch_optional(&mut **tx)
    .await?;
    row.as_ref().map(scan_resource).transpose()
}
