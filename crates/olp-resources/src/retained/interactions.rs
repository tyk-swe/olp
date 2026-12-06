use chrono::{DateTime, Duration, Utc};
use olp_platform::secrets::{SealPurpose, SecretError, delete};
use olp_usage::ingest::Persisted;
use olp_usage::{AttemptUsage, UsageEvidence};
use serde::{Deserialize, Serialize};
use sqlx::Row;
use uuid::Uuid;

use crate::retained::continuation::{INTERACTION_CONTRACT, validate_interaction_contract};
use crate::retained::pending::{apply_pending_usage_tx, persist_pending_usage_tx};
use crate::retained::store::{ResourceStore, authorize_owner_tx};
use crate::retained::{
    KIND_GEMINI_FILE, KIND_GEMINI_UPLOAD, KIND_INTERACTION, Resource, ResourceError, STATE_DELETED,
    interaction_turn_finished, parse_local_id, valid_interaction_state,
};

#[derive(Serialize, Deserialize)]
struct InteractionPayload {
    upstream_id: String,
}

impl ResourceStore {
    pub async fn put_interaction_contract(
        &self,
        resource: &Resource,
        upstream_id: &str,
    ) -> Result<Resource, ResourceError> {
        validate_interaction_contract(self.encrypted(), resource, upstream_id, Utc::now())?;
        let payload = serde_json::to_vec(&InteractionPayload {
            upstream_id: upstream_id.to_owned(),
        })?;
        let mut prepared = resource.clone();
        let id = Uuid::now_v7();
        prepared.uuid = id;
        prepared.upstream_id = id.to_string();
        if prepared.metadata.is_null() {
            prepared.metadata = serde_json::json!({});
        }
        let mut tx = self.pool().begin().await?;
        authorize_owner_tx(&mut tx, &prepared.api_key_id).await?;
        if let Some(parent_id) = prepared.parent_id {
            let found: Option<bool> = sqlx::query_scalar(
                "SELECT true FROM olp.provider_resources \
                 WHERE id=$1 AND api_key_id=$2::uuid AND kind=$3 AND state<>$4 AND expires_at>now() FOR SHARE",
            )
            .bind(parent_id)
            .bind(&prepared.api_key_id)
            .bind(KIND_INTERACTION)
            .bind(STATE_DELETED)
            .fetch_optional(&mut *tx)
            .await?;
            if found != Some(true) {
                return Err(ResourceError::NotFound);
            }
        }
        let out = self
            .insert_sealed_contract_tx(&mut tx, &prepared, &payload)
            .await?;
        tx.commit().await?;
        Ok(out)
    }

    pub async fn read_interaction_contract(
        &self,
        owner: &str,
        local: &str,
    ) -> Result<(Resource, String), ResourceError> {
        let (resource, payload) = self
            .read_sealed_contract(KIND_INTERACTION, owner, local, 1024, |r| {
                r.contract_version.as_deref() == Some(INTERACTION_CONTRACT)
                    && r.upstream_id == r.uuid.to_string()
                    && valid_interaction_state(&r.state)
            })
            .await?;
        let native: InteractionPayload =
            serde_json::from_slice(&payload).map_err(|_| ResourceError::ContractUnavailable)?;
        if native.upstream_id.is_empty() || native.upstream_id.len() > 512 {
            return Err(ResourceError::ContractUnavailable);
        }
        Ok((resource, native.upstream_id))
    }

    pub async fn observe_interaction(
        &self,
        owner: &str,
        local: &str,
        status: &str,
        evidence: AttemptUsage,
        now: DateTime<Utc>,
    ) -> Result<Persisted, ResourceError> {
        if !valid_interaction_state(status) || status == STATE_DELETED {
            return Err(ResourceError::ContractUnavailable);
        }
        let (parsed_kind, id) = parse_local_id(local)?;
        if parsed_kind != KIND_INTERACTION {
            return Err(ResourceError::NotFound);
        }
        let mut tx = self.pool().begin().await?;
        let row = sqlx::query(
            "SELECT state, metadata->'pending_usage' FROM olp.provider_resources \
             WHERE id=$1 AND kind=$2 AND api_key_id=$3::uuid AND state<>$4 AND expires_at>now() FOR UPDATE",
        )
        .bind(id)
        .bind(KIND_INTERACTION)
        .bind(owner)
        .bind(STATE_DELETED)
        .fetch_optional(&mut *tx)
        .await?
        .ok_or(ResourceError::NotFound)?;
        let current: String = row.try_get(0)?;
        let pending: Option<serde_json::Value> = row.try_get(1)?;
        let terminal = interaction_turn_finished(status);
        let current_terminal = interaction_turn_finished(&current);
        let next_state = if current_terminal {
            current.clone()
        } else {
            status.to_owned()
        };
        let persisted = apply_pending_usage_tx(
            &mut tx,
            id,
            &current,
            &next_state,
            pending.as_ref(),
            terminal,
            current_terminal,
            evidence,
            now,
        )
        .await?;
        tx.commit().await?;
        Ok(persisted)
    }

    pub async fn delete_interaction_contract(
        &self,
        owner: &str,
        local: &str,
    ) -> Result<(), ResourceError> {
        let (parsed_kind, id) = parse_local_id(local)?;
        if parsed_kind != KIND_INTERACTION {
            return Err(ResourceError::NotFound);
        }
        let mut tx = self.pool().begin().await?;
        authorize_owner_tx(&mut tx, owner).await?;
        let row = sqlx::query(
            "SELECT metadata->'pending_usage' FROM olp.provider_resources \
             WHERE id=$1 AND kind=$2 AND api_key_id=$3::uuid AND state<>$4 FOR UPDATE",
        )
        .bind(id)
        .bind(KIND_INTERACTION)
        .bind(owner)
        .bind(STATE_DELETED)
        .fetch_optional(&mut *tx)
        .await?
        .ok_or(ResourceError::NotFound)?;
        let pending: Option<serde_json::Value> = row.try_get(0)?;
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
        let res = sqlx::query(
            "UPDATE olp.provider_resources SET state=$4, metadata=metadata-'pending_usage', updated_at=now() \
             WHERE id=$1 AND kind=$2 AND api_key_id=$3::uuid AND state<>$4",
        )
        .bind(id)
        .bind(KIND_INTERACTION)
        .bind(owner)
        .bind(STATE_DELETED)
        .execute(&mut *tx)
        .await?;
        if res.rows_affected() != 1 {
            return Err(ResourceError::NotFound);
        }
        delete(&mut tx, SealPurpose::ProviderContinuation, &[id]).await?;
        tx.commit().await?;
        Ok(())
    }

    pub async fn put_gemini_upload_session(
        &self,
        resource: &Resource,
        upload_url: &str,
    ) -> Result<Resource, ResourceError> {
        let now = Utc::now();
        let Some(expires_at) = resource.expires_at else {
            return Err(ResourceError::ContractUnavailable);
        };
        if !self.encrypted()
            || resource.kind != KIND_GEMINI_UPLOAD
            || resource.uuid.is_nil()
            || expires_at <= now
            || expires_at > now + Duration::hours(1)
            || upload_url.is_empty()
        {
            return Err(ResourceError::ContractUnavailable);
        }
        let keys = self.keys_ref()?;
        let installation = self.installation_ref()?;
        let mut tx = self.pool().begin().await?;
        let out = self.put_tx(&mut tx, resource).await?;
        keys.store(
            &mut tx,
            installation,
            out.uuid,
            SealPurpose::ProviderUploadSession,
            upload_url.as_bytes(),
            out.expires_at,
        )
        .await?;
        tx.commit().await?;
        Ok(out)
    }

    pub async fn read_gemini_upload_url(&self, id: Uuid) -> Result<String, ResourceError> {
        if !self.encrypted() || id.is_nil() {
            return Err(ResourceError::ContractUnavailable);
        }
        let keys = self.keys_ref()?;
        let installation = self.installation_ref()?;
        match keys
            .read(
                self.pool(),
                installation,
                id,
                SealPurpose::ProviderUploadSession,
            )
            .await
        {
            Ok(plain) => String::from_utf8(plain).map_err(|_| ResourceError::ContractUnavailable),
            Err(SecretError::StorageReadFailed) => Err(ResourceError::NotFound),
            Err(err) => Err(ResourceError::Secret(err)),
        }
    }

    pub async fn finalize_gemini_upload(
        &self,
        owner: &str,
        session_id: Uuid,
        final_offset: i64,
        file: &Resource,
    ) -> Result<Resource, ResourceError> {
        if !self.encrypted()
            || session_id.is_nil()
            || file.kind != KIND_GEMINI_FILE
            || file.api_key_id != owner
        {
            return Err(ResourceError::ContractUnavailable);
        }
        let mut tx = self.pool().begin().await?;
        let row = sqlx::query(
            "SELECT state, metadata FROM olp.provider_resources \
             WHERE id=$1 AND kind=$2 AND api_key_id=$3::uuid AND state<>$4 AND (expires_at IS NULL OR expires_at>now()) FOR UPDATE",
        )
        .bind(session_id)
        .bind(KIND_GEMINI_UPLOAD)
        .bind(owner)
        .bind(STATE_DELETED)
        .fetch_optional(&mut *tx)
        .await?
        .ok_or(ResourceError::NotFound)?;
        let state: String = row.try_get(0)?;
        let metadata: serde_json::Value = row.try_get(1)?;
        if state != "active" {
            return Err(ResourceError::InvalidTransition);
        }
        let expected = metadata
            .get("expected_length")
            .and_then(serde_json::Value::as_i64)
            .unwrap_or(0);
        if expected <= 0 || final_offset != expected {
            return Err(ResourceError::ContractUnavailable);
        }
        let created = self.put_tx(&mut tx, file).await?;
        let offset_meta = serde_json::json!({ "offset": final_offset });
        let res = sqlx::query(
            "UPDATE olp.provider_resources SET state=$2, metadata=metadata||$3::jsonb, updated_at=now() \
             WHERE id=$1 AND kind=$4 AND api_key_id=$5::uuid AND state=$6",
        )
        .bind(session_id)
        .bind(STATE_DELETED)
        .bind(&offset_meta)
        .bind(KIND_GEMINI_UPLOAD)
        .bind(owner)
        .bind("active")
        .execute(&mut *tx)
        .await?;
        if res.rows_affected() != 1 {
            return Err(ResourceError::InvalidTransition);
        }
        delete(&mut tx, SealPurpose::ProviderUploadSession, &[session_id]).await?;
        tx.commit().await?;
        Ok(created)
    }
}
