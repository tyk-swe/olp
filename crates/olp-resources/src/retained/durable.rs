use chrono::{DateTime, Duration, Utc};
use olp_platform::secrets::{KeyRing, SealPurpose};
use olp_protocols::wire::BatchStage;
use sqlx::{Postgres, Transaction};
use uuid::Uuid;

use crate::retained::continuation::{
    DURABLE_CONTRACT_VERSION, DURABLE_LIFETIME_SECS, MAX_CONTINUATION_BYTES,
    batch_update_regresses, validate_durable_at,
};
use crate::retained::store::{
    ResourceStore, authorize_owner_tx, insert_resource, resource_cols, scan_resource,
};
use crate::retained::{
    KIND_STRICT_BATCH, Resource, ResourceError, STATE_DELETED, durable_kind, parse_local_id,
};

impl ResourceStore {
    pub async fn put_durable_contract(
        &self,
        resource: &Resource,
        payload: &[u8],
    ) -> Result<Resource, ResourceError> {
        let mut tx = self.pool().begin().await?;
        let out = self
            .put_durable_contract_tx(&mut tx, resource, payload)
            .await?;
        tx.commit().await?;
        Ok(out)
    }

    pub async fn put_durable_contract_tx(
        &self,
        tx: &mut Transaction<'_, Postgres>,
        resource: &Resource,
        payload: &[u8],
    ) -> Result<Resource, ResourceError> {
        self.put_durable_inner_tx(tx, resource, payload, true).await
    }

    pub(crate) async fn put_recovered_durable_contract_tx(
        &self,
        tx: &mut Transaction<'_, Postgres>,
        resource: &Resource,
        payload: &[u8],
    ) -> Result<Resource, ResourceError> {
        if resource.kind != KIND_STRICT_BATCH {
            return Err(ResourceError::ContractUnavailable);
        }
        self.put_durable_inner_tx(tx, resource, payload, false)
            .await
    }

    async fn put_durable_inner_tx(
        &self,
        tx: &mut Transaction<'_, Postgres>,
        resource: &Resource,
        payload: &[u8],
        authorize: bool,
    ) -> Result<Resource, ResourceError> {
        validate_durable_at(self.encrypted(), resource, payload, Utc::now())?;
        if resource.target_id.is_empty()
            || (resource.kind == KIND_STRICT_BATCH
                && BatchStage::of(&resource.state) == BatchStage::Unknown)
        {
            return Err(ResourceError::ContractUnavailable);
        }
        let mut prepared = resource.clone();
        if prepared.uuid.is_nil() {
            prepared.uuid = Uuid::now_v7();
        }
        if authorize {
            authorize_owner_tx(tx, &prepared.api_key_id).await?;
        }
        if prepared.metadata.is_null() {
            prepared.metadata = serde_json::json!({});
        }
        self.insert_sealed_contract_tx(tx, &prepared, payload).await
    }

    pub async fn stage_durable_contract(
        &self,
        id: Uuid,
        payload: &[u8],
        expires_at: DateTime<Utc>,
    ) -> Result<(), ResourceError> {
        let now = Utc::now();
        let max_expiry = now + Duration::seconds(DURABLE_LIFETIME_SECS);
        if !self.encrypted()
            || id.is_nil()
            || expires_at <= now
            || expires_at > max_expiry
            || payload.is_empty()
            || payload.len() > MAX_CONTINUATION_BYTES
        {
            return Err(ResourceError::ContractUnavailable);
        }
        let keys = self.keys_ref()?;
        let installation = self.installation_ref()?;
        let mut tx = self.pool().begin().await?;
        keys.store(
            &mut tx,
            installation,
            id,
            SealPurpose::ProviderContinuation,
            payload,
            Some(expires_at),
        )
        .await?;
        tx.commit().await?;
        Ok(())
    }

    pub(crate) async fn read_staged_durable_contract(
        &self,
        id: Uuid,
    ) -> Result<Vec<u8>, ResourceError> {
        if !self.encrypted() || id.is_nil() {
            return Err(ResourceError::ContractUnavailable);
        }
        let keys = self.keys_ref()?;
        let installation = self.installation_ref()?;
        let payload = keys
            .read(
                self.pool(),
                installation,
                id,
                SealPurpose::ProviderContinuation,
            )
            .await
            .map_err(|_| ResourceError::ContractUnavailable)?;
        if payload.is_empty() || payload.len() > MAX_CONTINUATION_BYTES {
            return Err(ResourceError::ContractUnavailable);
        }
        Ok(payload)
    }

    pub async fn read_durable_contract(
        &self,
        kind: &str,
        owner: &str,
        local: &str,
    ) -> Result<(Resource, Vec<u8>), ResourceError> {
        if !durable_kind(kind) {
            return Err(ResourceError::ContractUnavailable);
        }
        self.read_sealed_contract(kind, owner, local, MAX_CONTINUATION_BYTES, |r| {
            r.contract_version.as_deref() == Some(DURABLE_CONTRACT_VERSION)
        })
        .await
    }

    pub async fn update_durable_contract(
        &self,
        kind: &str,
        owner: &str,
        local: &str,
        state: &str,
        payload: &[u8],
    ) -> Result<(Resource, Vec<u8>), ResourceError> {
        if !self.encrypted()
            || !durable_kind(kind)
            || state.is_empty()
            || (kind == KIND_STRICT_BATCH && BatchStage::of(state) == BatchStage::Unknown)
            || payload.is_empty()
            || payload.len() > MAX_CONTINUATION_BYTES
        {
            return Err(ResourceError::ContractUnavailable);
        }
        let (parsed_kind, id) = parse_local_id(local)?;
        if parsed_kind != kind {
            return Err(ResourceError::NotFound);
        }
        let keys = self.keys_ref()?;
        let installation = self.installation_ref()?;
        let mut tx = self.pool().begin().await?;
        authorize_owner_tx(&mut tx, owner).await?;
        let row = sqlx::query(concat!(
            "SELECT ",
            resource_cols!(),
            " FROM olp.provider_resources \
             WHERE id=$1 AND kind=$2 AND api_key_id=$3::uuid AND state<>$4 AND expires_at>now() FOR UPDATE"
        ))
        .bind(id)
        .bind(kind)
        .bind(owner)
        .bind(STATE_DELETED)
        .fetch_optional(&mut *tx)
        .await?
        .ok_or(ResourceError::NotFound)?;
        let mut resource = scan_resource(&row)?;
        if resource.contract_version.as_deref() != Some(DURABLE_CONTRACT_VERSION) {
            return Err(ResourceError::ContractUnavailable);
        }
        if batch_update_regresses(kind, &resource.state, state) {
            let current = read_secret_tx(
                &mut tx,
                keys,
                installation,
                id,
                SealPurpose::ProviderContinuation,
            )
            .await?;
            tx.commit().await?;
            return Ok((resource, current));
        }
        sqlx::query("UPDATE olp.provider_resources SET state=$2, updated_at=now() WHERE id=$1")
            .bind(id)
            .bind(state)
            .execute(&mut *tx)
            .await?;
        keys.store(
            &mut tx,
            installation,
            id,
            SealPurpose::ProviderContinuation,
            payload,
            resource.expires_at,
        )
        .await?;
        tx.commit().await?;
        resource.state = state.to_owned();
        Ok((resource, payload.to_vec()))
    }

    pub(crate) async fn insert_sealed_contract_tx(
        &self,
        tx: &mut Transaction<'_, Postgres>,
        resource: &Resource,
        payload: &[u8],
    ) -> Result<Resource, ResourceError> {
        let keys = self.keys_ref()?;
        let installation = self.installation_ref()?;
        let out = insert_resource(tx, resource).await?;
        keys.store(
            tx,
            installation,
            out.uuid,
            SealPurpose::ProviderContinuation,
            payload,
            out.expires_at,
        )
        .await?;
        Ok(out)
    }

    pub(crate) async fn read_sealed_contract<F>(
        &self,
        kind: &str,
        owner: &str,
        local: &str,
        max_bytes: usize,
        valid: F,
    ) -> Result<(Resource, Vec<u8>), ResourceError>
    where
        F: FnOnce(&Resource) -> bool,
    {
        if !self.encrypted() {
            return Err(ResourceError::ContractUnavailable);
        }
        let (parsed_kind, id) = parse_local_id(local)?;
        if parsed_kind != kind {
            return Err(ResourceError::NotFound);
        }
        let keys = self.keys_ref()?;
        let installation = self.installation_ref()?;
        let mut tx = self.pool().begin().await?;
        authorize_owner_tx(&mut tx, owner).await?;
        let row = sqlx::query(concat!(
            "SELECT ",
            resource_cols!(),
            " FROM olp.provider_resources \
             WHERE id=$1 AND kind=$2 AND api_key_id=$3::uuid AND state<>$4 AND expires_at>now() FOR SHARE"
        ))
        .bind(id)
        .bind(kind)
        .bind(owner)
        .bind(STATE_DELETED)
        .fetch_optional(&mut *tx)
        .await?
        .ok_or(ResourceError::NotFound)?;
        let resource = scan_resource(&row)?;
        if !valid(&resource) {
            return Err(ResourceError::ContractUnavailable);
        }
        let payload = read_secret_tx(
            &mut tx,
            keys,
            installation,
            id,
            SealPurpose::ProviderContinuation,
        )
        .await?;
        if payload.is_empty() || payload.len() > max_bytes {
            return Err(ResourceError::ContractUnavailable);
        }
        tx.rollback().await?;
        Ok((resource, payload))
    }
}

async fn read_secret_tx(
    tx: &mut Transaction<'_, Postgres>,
    keys: &KeyRing,
    installation: &str,
    id: Uuid,
    purpose: SealPurpose,
) -> Result<Vec<u8>, ResourceError> {
    let row: Option<(i32, Vec<u8>)> = sqlx::query_as(
        "SELECT key_version, ciphertext FROM olp.secrets \
         WHERE id=$1 AND purpose=$2 AND (expires_at IS NULL OR expires_at>now())",
    )
    .bind(id)
    .bind(purpose.as_str())
    .fetch_optional(&mut **tx)
    .await?;
    let Some((version, ciphertext)) = row else {
        return Err(ResourceError::ContractUnavailable);
    };
    let id_str = id.to_string();
    keys.open(installation, purpose, &id_str, version, &ciphertext)
        .map_err(|_| ResourceError::ContractUnavailable)
}
