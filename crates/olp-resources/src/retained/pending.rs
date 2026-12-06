use chrono::{DateTime, Duration, Utc};
use olp_domain::oif::OifDocument;
use olp_protocols::wire::{BatchStage, response_status_finished};
use olp_usage::ingest::{PersistOutcome, Persisted, persist_event_tx};
use olp_usage::{AttemptUsage, GenerationState, PendingGeneration};
use sqlx::{Postgres, Row, Transaction};
use uuid::Uuid;

use crate::retained::continuation::{DURABLE_CONTRACT_VERSION, DURABLE_LIFETIME_SECS};
use crate::retained::observation::lookup_path;
use crate::retained::store::ResourceStore;
use crate::retained::{
    KIND_RESPONSE, KIND_STRICT_BATCH, KIND_STRICT_RESPONSE, Resource, ResourceError, STATE_DELETED,
    parse_local_id,
};

#[derive(Debug, Clone)]
pub struct BatchRecoveryEvidence {
    pub state: String,
    pub metadata: serde_json::Value,
    pub model: String,
    pub created_at: DateTime<Utc>,
    pub submitted_file_id: String,
    pub observed_file_id: String,
    pub native_status: String,
    pub result_body: Vec<u8>,
}

#[derive(Clone)]
pub struct BatchRecovery {
    pub(crate) store: ResourceStore,
    pub(crate) resource: Resource,
    pub(crate) payload: Vec<u8>,
}

impl BatchRecovery {
    pub fn upstream_id(&self) -> &str {
        &self.resource.upstream_id
    }

    pub async fn persist(&self, tx: &mut Transaction<'_, Postgres>) -> Result<(), ResourceError> {
        if self.resource.kind == KIND_STRICT_BATCH {
            let _ = self
                .store
                .put_recovered_durable_contract_tx(tx, &self.resource, &self.payload)
                .await?;
            return Ok(());
        }
        let _ = self.store.put_tx(tx, &self.resource).await?;
        Ok(())
    }
}

impl ResourceStore {
    pub async fn prepare_batch_recovery(
        &self,
        candidate: Resource,
        evidence: BatchRecoveryEvidence,
    ) -> Result<BatchRecovery, ResourceError> {
        let mut resource = candidate;
        resource.state = evidence.state;
        resource.metadata = evidence.metadata;
        if resource.kind != KIND_STRICT_BATCH {
            return Ok(BatchRecovery {
                store: self.clone(),
                resource,
                payload: Vec::new(),
            });
        }
        if evidence.submitted_file_id.is_empty()
            || resource.upstream_id.is_empty()
            || evidence.observed_file_id != evidence.submitted_file_id
            || BatchStage::of(&evidence.native_status) == BatchStage::Unknown
        {
            return Err(ResourceError::ContractUnavailable);
        }
        let staged = self.read_staged_durable_contract(resource.uuid).await?;
        let payload =
            recover_batch_contract(&staged, &evidence.submitted_file_id, &evidence.result_body)?;
        resource.metadata = serde_json::json!({ "upstream_model": evidence.model });
        resource.contract_version = Some(DURABLE_CONTRACT_VERSION.to_owned());
        resource.expires_at =
            Some(evidence.created_at + Duration::seconds(DURABLE_LIFETIME_SECS - 1));
        Ok(BatchRecovery {
            store: self.clone(),
            resource,
            payload,
        })
    }

    pub async fn observe_response_usage(
        &self,
        local: &str,
        status: &str,
        evidence: AttemptUsage,
        now: DateTime<Utc>,
    ) -> Result<Persisted, ResourceError> {
        let (kind, id) = parse_local_id(local)?;
        if kind != KIND_RESPONSE && kind != KIND_STRICT_RESPONSE {
            return Err(ResourceError::NotFound);
        }
        let mut tx = self.pool().begin().await?;
        let row = sqlx::query(
            "SELECT state, metadata->'pending_usage' FROM olp.provider_resources \
             WHERE id=$1 AND kind IN ('response','strict_response') AND state<>$2 FOR UPDATE",
        )
        .bind(id)
        .bind(STATE_DELETED)
        .fetch_optional(&mut *tx)
        .await?
        .ok_or(ResourceError::NotFound)?;
        let current: String = row.try_get(0)?;
        let pending: Option<serde_json::Value> = row.try_get(1)?;
        let terminal = response_status_finished(status);
        let current_terminal = response_status_finished(&current);
        let next_state = if current_terminal || status.is_empty() {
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

    pub async fn discover_retained_models(
        &self,
        parent: &Resource,
        source: &OifDocument,
    ) -> Result<(), ResourceError> {
        if !matches!(
            parent.kind.as_str(),
            "fine_tuning_job" | "vertex_tuning_job" | "fine_tuning_checkpoint"
        ) {
            return Ok(());
        }
        let pointers: &[&[&str]] = &[
            &["fine_tuned_model"],
            &["fine_tuned_model_checkpoint"],
            &["tunedModel", "model"],
        ];
        for ptr in pointers {
            if let Some(model) = lookup_path(source.root(), ptr).and_then(|v| v.text()) {
                let trimmed = model.trim();
                if trimmed.is_empty() {
                    continue;
                }
                if trimmed.len() > 512 || trimmed.contains(['\0', '\r', '\n']) {
                    return Err(ResourceError::ContractUnavailable);
                }
                sqlx::query(
                    "INSERT INTO olp.provider_models(id,provider_id,upstream_model,display_name,enabled,capabilities,discovered_at) \
                     SELECT $1, provider_id, $2, $2, false, '[]'::jsonb, now() FROM olp.provider_resources \
                     WHERE id=$3 AND api_key_id=$4::uuid AND provider_id=$5::uuid \
                       AND kind IN ('fine_tuning_job','vertex_tuning_job','fine_tuning_checkpoint') \
                     ON CONFLICT(provider_id,upstream_model) DO NOTHING",
                )
                .bind(Uuid::now_v7())
                .bind(trimmed)
                .bind(parent.uuid)
                .bind(&parent.api_key_id)
                .bind(&parent.provider_id)
                .execute(self.pool())
                .await?;
            }
        }
        Ok(())
    }
}

pub(crate) async fn persist_pending_usage_tx(
    tx: &mut Transaction<'_, Postgres>,
    raw: Option<&serde_json::Value>,
    evidence: AttemptUsage,
    now: DateTime<Utc>,
    terminal: bool,
) -> Result<Persisted, ResourceError> {
    let Some(val) = raw.filter(|v| !v.is_null()) else {
        return Ok(Persisted {
            outcome: PersistOutcome::Duplicate,
            cost_snapshots: Vec::new(),
        });
    };
    let bytes = serde_json::to_vec(val)?;
    let pending =
        PendingGeneration::decode(&bytes).map_err(|e| ResourceError::Usage(e.to_string()))?;
    let state = if terminal {
        GenerationState::Terminal
    } else {
        GenerationState::Unknown
    };
    let observed = pending
        .observe(evidence, state)
        .map_err(|e| ResourceError::Usage(e.to_string()))?;
    let accepted = observed
        .accounting_event(now, state)
        .map_err(|e| ResourceError::Usage(e.to_string()))?;
    persist_event_tx(tx, &accepted, None, &[])
        .await
        .map_err(|e| ResourceError::Usage(e.to_string()))
}

#[allow(
    clippy::too_many_arguments,
    reason = "mirrors Go pendingUsageUpdate transaction helper"
)]
pub(crate) async fn apply_pending_usage_tx(
    tx: &mut Transaction<'_, Postgres>,
    id: Uuid,
    current_state: &str,
    next_state: &str,
    raw: Option<&serde_json::Value>,
    terminal: bool,
    current_terminal: bool,
    evidence: AttemptUsage,
    now: DateTime<Utc>,
) -> Result<Persisted, ResourceError> {
    let has_pending = raw.is_some_and(|v| !v.is_null());
    let mut result = Persisted {
        outcome: PersistOutcome::Duplicate,
        cost_snapshots: Vec::new(),
    };
    let mut settled = false;
    let mut encoded: Option<serde_json::Value> = None;

    if has_pending && terminal {
        result = persist_pending_usage_tx(tx, raw, evidence, now, true).await?;
        settled = true;
    } else if has_pending
        && !current_terminal
        && evidence.evidence.observed()
        && let Some(val) = raw
    {
        let bytes = serde_json::to_vec(val)?;
        let pending =
            PendingGeneration::decode(&bytes).map_err(|e| ResourceError::Usage(e.to_string()))?;
        let observed = pending
            .observe(evidence, GenerationState::Pending)
            .map_err(|e| ResourceError::Usage(e.to_string()))?;
        let next_bytes = observed
            .encode()
            .map_err(|e| ResourceError::Usage(e.to_string()))?;
        encoded = Some(serde_json::from_slice(&next_bytes)?);
    }

    if settled || encoded.is_some() || next_state != current_state {
        sqlx::query(
            "UPDATE olp.provider_resources SET state=$2, \
             metadata=CASE WHEN $3 THEN metadata-'pending_usage' \
               WHEN $4::jsonb IS NOT NULL THEN jsonb_set(metadata,'{pending_usage}',$4::jsonb) \
               ELSE metadata END, updated_at=now() WHERE id=$1",
        )
        .bind(id)
        .bind(next_state)
        .bind(settled)
        .bind(&encoded)
        .execute(&mut **tx)
        .await?;
    }
    Ok(result)
}

fn recover_batch_contract(
    staged: &[u8],
    input_file_id: &str,
    body: &[u8],
) -> Result<Vec<u8>, ResourceError> {
    let mut doc: serde_json::Map<String, serde_json::Value> = serde_json::from_slice(staged)?;
    let effective_b64 = doc
        .get("effective")
        .and_then(serde_json::Value::as_str)
        .ok_or(ResourceError::ContractUnavailable)?;
    let effective_bytes =
        crate::util::base64_decode(effective_b64).ok_or(ResourceError::ContractUnavailable)?;
    let req: serde_json::Value = serde_json::from_slice(&effective_bytes)?;
    if req.get("input_file_id").and_then(serde_json::Value::as_str) != Some(input_file_id) {
        return Err(ResourceError::ContractUnavailable);
    }
    doc.insert(
        "result".to_owned(),
        serde_json::Value::String(crate::util::base64_encode(body)),
    );
    Ok(serde_json::to_vec(&doc)?)
}
