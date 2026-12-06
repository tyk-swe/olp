use std::sync::Arc;

use chrono::{DateTime, Duration, Utc};
use olp_domain::retained;
use olp_platform::secrets::{KeyRing, SealPurpose, delete};
use olp_usage::{AttemptUsage, UsageEvidence};
use sqlx::{PgPool, Postgres, Row, Transaction, postgres::PgRow};
use uuid::Uuid;

use crate::retained::continuation::CONTINUATION_LIFETIME_SECS;
use crate::retained::pending::persist_pending_usage_tx;
use crate::retained::settlement::SettlementStore;
use crate::retained::{
    KIND_CONTINUATION, KIND_STRICT_BATCH, KIND_STRICT_FILE, KIND_STRICT_RESPONSE, METADATA_LIMIT,
    NativeIdentity, Resource, ResourceError, STATE_DELETED, local_id, owns_pending_usage,
    parse_local_id,
};

macro_rules! resource_cols {
    () => {
        "id,kind,api_key_id::text,route_slug,provider_id::text,\
         provider_revision_id::text,route_revision_id::text,slot_id::text,credential_id::text,\
         upstream_id,state,metadata,expires_at,created_at,updated_at,contract_version,parent_id,\
         submission_id,target_id::text,mutation_version"
    };
}
pub(crate) use resource_cols;

pub use crate::retained::expiry::{ExpiryFailures, ListCursor};
pub use crate::retained::pending::{BatchRecovery, BatchRecoveryEvidence};

#[derive(Clone)]
pub struct ResourceStore {
    pool: PgPool,
    installation: String,
    keys: Option<Arc<KeyRing>>,
}

impl ResourceStore {
    pub fn new(pool: PgPool) -> Self {
        Self {
            pool,
            installation: String::new(),
            keys: None,
        }
    }

    pub fn new_encrypted(
        pool: PgPool,
        installation: impl Into<String>,
        keys: Arc<KeyRing>,
    ) -> Self {
        Self {
            pool,
            installation: installation.into(),
            keys: Some(keys),
        }
    }

    pub const fn pool(&self) -> &PgPool {
        &self.pool
    }

    pub fn encrypted(&self) -> bool {
        self.keys.is_some() && !self.installation.is_empty()
    }

    pub(crate) fn keys_ref(&self) -> Result<&KeyRing, ResourceError> {
        self.keys
            .as_deref()
            .ok_or(ResourceError::ContractUnavailable)
    }

    pub(crate) fn installation_ref(&self) -> Result<&str, ResourceError> {
        if self.installation.is_empty() {
            return Err(ResourceError::ContractUnavailable);
        }
        Ok(&self.installation)
    }

    pub fn settlements(&self) -> SettlementStore {
        SettlementStore::new(self.pool.clone())
    }

    pub async fn put(&self, resource: &Resource) -> Result<Resource, ResourceError> {
        let mut tx = self.pool.begin().await?;
        let out = self.put_tx(&mut tx, resource).await?;
        tx.commit().await?;
        Ok(out)
    }

    pub async fn put_tx(
        &self,
        tx: &mut Transaction<'_, Postgres>,
        resource: &Resource,
    ) -> Result<Resource, ResourceError> {
        let prepared = prepare_resource_for_put(resource, Utc::now())?;
        insert_resource(tx, &prepared).await
    }

    pub async fn get(
        &self,
        kind: &str,
        api_key_id: &str,
        local: &str,
    ) -> Result<Resource, ResourceError> {
        let (parsed_kind, id) = parse_local_id(local)?;
        if parsed_kind != kind {
            return Err(ResourceError::NotFound);
        }
        let row = sqlx::query(concat!(
            "SELECT ",
            resource_cols!(),
            " FROM olp.provider_resources \
             WHERE kind=$1 AND id=$2 AND api_key_id=$3::uuid AND state<>$4 \
               AND (expires_at IS NULL OR expires_at>now())"
        ))
        .bind(kind)
        .bind(id)
        .bind(api_key_id)
        .bind(STATE_DELETED)
        .fetch_optional(&self.pool)
        .await?
        .ok_or(ResourceError::NotFound)?;
        scan_resource(&row)
    }

    pub async fn get_by_uuid(&self, id: Uuid, owner: &str) -> Result<Resource, ResourceError> {
        let row = sqlx::query(concat!(
            "SELECT ",
            resource_cols!(),
            " FROM olp.provider_resources WHERE id=$1 AND api_key_id=$2::uuid"
        ))
        .bind(id)
        .bind(owner)
        .fetch_optional(&self.pool)
        .await?
        .ok_or(ResourceError::NotFound)?;
        scan_resource(&row)
    }

    pub async fn get_by_upstream(
        &self,
        identity: &NativeIdentity,
    ) -> Result<Resource, ResourceError> {
        if identity.target_id.is_empty() {
            return Err(ResourceError::ContractUnavailable);
        }
        let is_retained = retained::kinds().contains(&identity.kind.as_str());
        let row = sqlx::query(concat!(
            "SELECT ",
            resource_cols!(),
            " FROM olp.provider_resources \
             WHERE kind=$1 AND api_key_id=$2::uuid AND provider_id=$3::uuid AND provider_revision_id=$4::uuid \
               AND route_slug=$5 AND route_revision_id=$6::uuid AND target_id=$7::uuid AND slot_id=$8::uuid \
               AND credential_id IS NOT DISTINCT FROM $9::uuid AND upstream_id=$10 \
               AND (NOT $12::boolean OR parent_id IS NOT DISTINCT FROM $11::uuid) \
               AND state<>$13 AND (expires_at IS NULL OR expires_at>now())"
        ))
        .bind(&identity.kind)
        .bind(&identity.api_key_id)
        .bind(&identity.provider_id)
        .bind(&identity.provider_revision_id)
        .bind(&identity.route_slug)
        .bind(&identity.route_revision_id)
        .bind(&identity.target_id)
        .bind(&identity.slot_id)
        .bind(identity.credential_id.as_deref())
        .bind(&identity.upstream_id)
        .bind(identity.parent_id)
        .bind(is_retained)
        .bind(STATE_DELETED)
        .fetch_optional(&self.pool)
        .await?
        .ok_or(ResourceError::NotFound)?;
        scan_resource(&row)
    }

    pub async fn get_by_upstream_including_deleted(
        &self,
        identity: &NativeIdentity,
    ) -> Result<Resource, ResourceError> {
        let mut tx = self.pool.begin().await?;
        let out = get_by_upstream_newest_tx(&mut tx, identity).await;
        let _ = tx.rollback().await;
        out
    }

    pub async fn get_batch_file_by_upstream(
        &self,
        identity: &NativeIdentity,
        batch_id: Uuid,
    ) -> Result<Resource, ResourceError> {
        if identity.target_id.is_empty() {
            return Err(ResourceError::ContractUnavailable);
        }
        let is_retained = retained::kinds().contains(&identity.kind.as_str());
        let row = sqlx::query(concat!(
            "SELECT ",
            resource_cols!(),
            " FROM olp.provider_resources \
             WHERE kind=$1 AND api_key_id=$2::uuid AND provider_id=$3::uuid AND provider_revision_id=$4::uuid \
               AND route_slug=$5 AND route_revision_id=$6::uuid AND target_id=$7::uuid AND slot_id=$8::uuid \
               AND credential_id IS NOT DISTINCT FROM $9::uuid AND upstream_id=$10 \
               AND (NOT $12::boolean OR parent_id IS NOT DISTINCT FROM $11::uuid) \
               AND (parent_id=$13 OR (state<>$14 AND (expires_at IS NULL OR expires_at>now()))) \
             ORDER BY (parent_id IS NOT DISTINCT FROM $13::uuid) DESC, (state=$14) ASC, updated_at DESC, id DESC LIMIT 1"
        ))
        .bind(&identity.kind)
        .bind(&identity.api_key_id)
        .bind(&identity.provider_id)
        .bind(&identity.provider_revision_id)
        .bind(&identity.route_slug)
        .bind(&identity.route_revision_id)
        .bind(&identity.target_id)
        .bind(&identity.slot_id)
        .bind(identity.credential_id.as_deref())
        .bind(&identity.upstream_id)
        .bind(identity.parent_id)
        .bind(is_retained)
        .bind(batch_id)
        .bind(STATE_DELETED)
        .fetch_optional(&self.pool)
        .await?
        .ok_or(ResourceError::NotFound)?;
        scan_resource(&row)
    }

    pub async fn update(
        &self,
        local: &str,
        state: Option<&str>,
        metadata: Option<&serde_json::Value>,
        expires_at: Option<DateTime<Utc>>,
    ) -> Result<(), ResourceError> {
        if let Some(meta) = metadata
            && serde_json::to_vec(meta)?.len() > METADATA_LIMIT
        {
            return Err(ResourceError::MetadataTooLarge);
        }
        let (_, id) = parse_local_id(local)?;
        let res = sqlx::query(
            "UPDATE olp.provider_resources \
             SET state=COALESCE($2,state), metadata=metadata||COALESCE($3,'{}'::jsonb), \
                 expires_at=COALESCE($4,expires_at), updated_at=now() \
             WHERE id=$1 AND state<>$5 AND (expires_at IS NULL OR expires_at>now()) \
               AND kind NOT IN ('continuation','strict_file','strict_batch') \
               AND (kind<>'strict_response' OR ($3::jsonb IS NULL AND $4::timestamptz IS NULL))",
        )
        .bind(id)
        .bind(state.filter(|s| !s.is_empty()))
        .bind(metadata)
        .bind(expires_at)
        .bind(STATE_DELETED)
        .execute(&self.pool)
        .await?;
        if res.rows_affected() == 0 {
            return Err(ResourceError::NotFound);
        }
        Ok(())
    }

    pub async fn tombstone(&self, local: &str) -> Result<(), ResourceError> {
        let (_, id) = parse_local_id(local)?;
        let mut tx = self.pool.begin().await?;
        let row = sqlx::query(
            "SELECT kind, metadata->'pending_usage' FROM olp.provider_resources \
             WHERE id=$1 AND state<>$2 FOR UPDATE",
        )
        .bind(id)
        .bind(STATE_DELETED)
        .fetch_optional(&mut *tx)
        .await?
        .ok_or(ResourceError::NotFound)?;
        let kind: String = row.try_get(0)?;
        let pending: Option<serde_json::Value> = row.try_get(1)?;
        if owns_pending_usage(&kind) {
            let _ = persist_pending_usage_tx(
                &mut tx,
                pending.as_ref(),
                AttemptUsage {
                    evidence: UsageEvidence::UnobservedUncertain,
                    ..AttemptUsage::default()
                },
                Utc::now(),
                false,
            )
            .await?;
        }
        let res = sqlx::query(
            "UPDATE olp.provider_resources SET state=$2, \
             metadata=CASE WHEN olp.resource_owns_pending_usage(kind) THEN metadata-'pending_usage' ELSE metadata END, \
             updated_at=now() WHERE id=$1 AND state<>$2",
        )
        .bind(id)
        .bind(STATE_DELETED)
        .execute(&mut *tx)
        .await?;
        if res.rows_affected() == 0 {
            return Err(ResourceError::NotFound);
        }
        delete(&mut tx, SealPurpose::ProviderContinuation, &[id]).await?;
        tx.commit().await?;
        Ok(())
    }
}

pub fn prepare_resource_for_put(
    resource: &Resource,
    now: DateTime<Utc>,
) -> Result<Resource, ResourceError> {
    if resource.target_id.is_empty() {
        return Err(ResourceError::ContractUnavailable);
    }
    if matches!(
        resource.kind.as_str(),
        KIND_CONTINUATION | KIND_STRICT_RESPONSE | KIND_STRICT_FILE | KIND_STRICT_BATCH
    ) {
        return Err(ResourceError::ContractUnavailable);
    }
    let mut prepared = resource.clone();
    if prepared.metadata.is_null() {
        prepared.metadata = serde_json::json!({});
    }
    if prepared.metadata_bytes()?.len() > METADATA_LIMIT {
        return Err(ResourceError::MetadataTooLarge);
    }
    if prepared.expires_at.is_none()
        && owns_pending_usage(&prepared.kind)
        && prepared
            .metadata
            .get("pending_usage")
            .is_some_and(|v| !v.is_null())
    {
        prepared.expires_at = Some(now + Duration::seconds(CONTINUATION_LIFETIME_SECS));
    }
    if prepared.uuid.is_nil() {
        prepared.uuid = Uuid::now_v7();
    }
    prepared.id = local_id(&prepared.kind, prepared.uuid);
    Ok(prepared)
}

pub(crate) async fn insert_resource(
    tx: &mut Transaction<'_, Postgres>,
    resource: &Resource,
) -> Result<Resource, ResourceError> {
    let row = sqlx::query(concat!(
        "INSERT INTO olp.provider_resources \
         (id,kind,api_key_id,route_slug,provider_id,provider_revision_id,route_revision_id,slot_id,credential_id,upstream_id,state,metadata,expires_at,target_id,parent_id,contract_version) \
         VALUES ($1,$2,$3::uuid,$4,$5::uuid,$6::uuid,$7::uuid,$8::uuid,$9::uuid,$10,$11,$12,$13,$14::uuid,$15,$16) \
         RETURNING ",
        resource_cols!()
    ))
    .bind(resource.uuid)
    .bind(&resource.kind)
    .bind(&resource.api_key_id)
    .bind(&resource.route_slug)
    .bind(&resource.provider_id)
    .bind(&resource.provider_revision_id)
    .bind(&resource.route_revision_id)
    .bind(&resource.slot_id)
    .bind(resource.credential_id.as_deref())
    .bind(&resource.upstream_id)
    .bind(&resource.state)
    .bind(&resource.metadata)
    .bind(resource.expires_at)
    .bind(&resource.target_id)
    .bind(resource.parent_id)
    .bind(resource.contract_version.as_deref())
    .fetch_one(&mut **tx)
    .await?;
    scan_resource(&row)
}

pub(crate) async fn get_by_upstream_newest_tx(
    tx: &mut Transaction<'_, Postgres>,
    identity: &NativeIdentity,
) -> Result<Resource, ResourceError> {
    if identity.target_id.is_empty() {
        return Err(ResourceError::ContractUnavailable);
    }
    let is_retained = retained::kinds().contains(&identity.kind.as_str());
    let row = sqlx::query(concat!(
        "SELECT ",
        resource_cols!(),
        " FROM olp.provider_resources \
         WHERE kind=$1 AND api_key_id=$2::uuid AND provider_id=$3::uuid AND provider_revision_id=$4::uuid \
           AND route_slug=$5 AND route_revision_id=$6::uuid AND target_id=$7::uuid AND slot_id=$8::uuid \
           AND credential_id IS NOT DISTINCT FROM $9::uuid AND upstream_id=$10 \
           AND (NOT $12::boolean OR parent_id IS NOT DISTINCT FROM $11::uuid) \
         ORDER BY (state='deleted') ASC, updated_at DESC, id DESC LIMIT 1"
    ))
    .bind(&identity.kind)
    .bind(&identity.api_key_id)
    .bind(&identity.provider_id)
    .bind(&identity.provider_revision_id)
    .bind(&identity.route_slug)
    .bind(&identity.route_revision_id)
    .bind(&identity.target_id)
    .bind(&identity.slot_id)
    .bind(identity.credential_id.as_deref())
    .bind(&identity.upstream_id)
    .bind(identity.parent_id)
    .bind(is_retained)
    .fetch_optional(&mut **tx)
    .await?
    .ok_or(ResourceError::NotFound)?;
    scan_resource(&row)
}

pub(crate) async fn authorize_owner_tx(
    tx: &mut Transaction<'_, Postgres>,
    owner: &str,
) -> Result<(), ResourceError> {
    let valid: Option<bool> = sqlx::query_scalar(
        "SELECT true FROM olp.api_keys WHERE id=$1::uuid AND revoked_at IS NULL \
         AND (expires_at IS NULL OR expires_at>now()) FOR SHARE",
    )
    .bind(owner)
    .fetch_optional(&mut **tx)
    .await?;
    if valid != Some(true) {
        return Err(ResourceError::NotFound);
    }
    Ok(())
}

pub(crate) fn scan_resource(row: &PgRow) -> Result<Resource, ResourceError> {
    let uuid: Uuid = row.try_get(0)?;
    let kind: String = row.try_get(1)?;
    let target_id: Option<String> = row.try_get(18)?;
    Ok(Resource {
        id: local_id(&kind, uuid),
        uuid,
        kind,
        api_key_id: row.try_get(2)?,
        route_slug: row.try_get(3)?,
        provider_id: row.try_get(4)?,
        provider_revision_id: row.try_get(5)?,
        route_revision_id: row.try_get(6)?,
        slot_id: row.try_get(7)?,
        credential_id: row.try_get(8)?,
        upstream_id: row.try_get(9)?,
        state: row.try_get(10)?,
        metadata: row.try_get(11)?,
        expires_at: row.try_get(12)?,
        created_at: row.try_get(13)?,
        updated_at: row.try_get(14)?,
        contract_version: row.try_get(15)?,
        parent_id: row.try_get(16)?,
        submission_id: row.try_get(17)?,
        target_id: target_id.unwrap_or_default(),
        mutation_version: row.try_get(19)?,
        retained_accounting: None,
    })
}
