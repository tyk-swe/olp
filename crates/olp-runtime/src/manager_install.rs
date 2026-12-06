use std::collections::HashMap;
use std::sync::Arc;
use std::sync::atomic::Ordering;

use chrono::Utc;
use olp_platform::secrets::{KeyRing, SealPurpose, store::Reference as SecretReference};
use olp_routing::{Snapshot, shared_token_quota_group_id};
use olp_usage::signals::REFRESH_INTERVAL as SIGNALS_REFRESH_INTERVAL;
use sqlx::{Postgres, Row, Transaction};
use tracing::info;
use uuid::Uuid;

use crate::credentials::{
    ServedGrant, grant_providers, install_mounted, read_external_references,
    read_grant_generations, read_sealed_secret,
};
use crate::error::RuntimeError;
use crate::manager::RuntimeManager;
use crate::snapshot::{RuntimeSnapshot, supply_budgets};

type LoadedReleaseMaterial = (
    HashMap<String, Vec<u8>>,
    HashMap<String, SecretReference>,
    HashMap<String, ServedGrant>,
);

impl RuntimeManager {
    pub async fn refresh_release(&self) -> Result<(), RuntimeError> {
        let Some(rpool) = self.read_pool() else {
            return Ok(());
        };
        let maybe_row = sqlx::query(
            "SELECT r.id::text AS id, r.sequence, r.sha256, r.snapshot::text AS snapshot, i.id::text AS inst \
             FROM olp.runtime_releases r CROSS JOIN olp.installation i \
             WHERE i.singleton ORDER BY r.sequence DESC LIMIT 1",
        )
        .fetch_optional(rpool)
        .await?;
        let Some(row) = maybe_row else {
            return Ok(());
        };
        let id: String = row.try_get("id")?;
        let sequence: i64 = row.try_get("sequence")?;
        let digest: String = row.try_get("sha256")?;
        let raw: String = row.try_get("snapshot")?;
        let inst: String = row.try_get("inst")?;
        if inst != self.installation {
            return Err(RuntimeError::InstallationMismatch(
                "runtime release database belongs to another installation".to_owned(),
            ));
        }
        self.desired.fetch_max(sequence, Ordering::AcqRel);
        if sequence <= self.snapshot.load().sequence {
            return Ok(());
        }
        match self
            .install_release(&id, sequence, &digest, raw.as_bytes())
            .await
        {
            Ok(installed) => {
                if installed {
                    let cur = self.snapshot.load();
                    info!(
                        sequence,
                        sha256 = %digest,
                        providers = cur.routing.provider_count(),
                        routes = cur.routing.route_count(),
                        "release installed"
                    );
                }
                Ok(())
            }
            Err(err) => {
                let mut failed = self.failed.lock().await;
                let repeat = *failed == sequence;
                if sequence > *failed {
                    *failed = sequence;
                }
                if repeat {
                    Ok(())
                } else {
                    Err(RuntimeError::ReleaseRejected(format!(
                        "release {sequence} not installed: {err}"
                    )))
                }
            }
        }
    }

    pub async fn install_release(
        &self,
        id: &str,
        sequence: i64,
        expected_digest: &str,
        raw: &[u8],
    ) -> Result<bool, RuntimeError> {
        let mut snapshot: Snapshot = serde_json::from_slice(raw)?;
        snapshot.compile()?;
        let computed = snapshot.digest()?;
        if !constant_time_eq(computed.as_bytes(), expected_digest.as_bytes()) {
            return Err(RuntimeError::DigestMismatch);
        }
        let base_sequence = self.snapshot.load().sequence;
        let budgets = supply_budgets(&snapshot);
        let (credentials, references, seeded_grants) =
            self.load_release_material(&snapshot).await?;

        let _grant_guard = self.grant_refresh_lock.lock().await;
        let current = self.snapshot.load_full();
        if sequence <= current.sequence {
            return Ok(false);
        }
        if !seeded_grants.is_empty() && base_sequence != current.sequence {
            return Ok(false);
        }
        let next_view = snapshot.read_only();
        if let Some(sync) = &self.sync_shared_quotas {
            let retired = self
                .shared_quota_retirements(current.sequence, sequence)
                .await?;
            sync(current.routing.clone(), next_view.clone(), retired)
                .await
                .map_err(RuntimeError::invalid)?;
        }
        let next = RuntimeSnapshot {
            id: id.to_owned(),
            sequence,
            digest: expected_digest.to_owned(),
            installed_at: Utc::now(),
            routing: next_view,
            pricebook: Arc::clone(&current.pricebook),
            routing_signals: Arc::clone(&current.routing_signals),
            supply_budgets: budgets,
            credentials,
            references,
        };
        if let Ok(mut guard) = self.grants.write() {
            let mut merged = seeded_grants;
            for (cid, prev) in guard.iter() {
                if let Some(seeded) = merged.get_mut(cid)
                    && prev.generation >= seeded.generation
                {
                    *seeded = prev.clone();
                }
            }
            *guard = merged;
        }
        self.snapshot.store(Arc::new(next));
        Ok(true)
    }

    async fn load_release_material(
        &self,
        snapshot: &Snapshot,
    ) -> Result<LoadedReleaseMaterial, RuntimeError> {
        let Some(keys) = self.keys.as_deref() else {
            let creds = install_mounted(snapshot, &self.mounted)?;
            return Ok((creds, HashMap::new(), HashMap::new()));
        };
        let Some(pool) = self.pool.as_ref() else {
            return Ok((HashMap::new(), HashMap::new(), HashMap::new()));
        };
        let mut tx = pool.begin().await?;
        sqlx::query("SET TRANSACTION ISOLATION LEVEL REPEATABLE READ READ ONLY")
            .execute(&mut *tx)
            .await?;
        let slot_uuids: Vec<Uuid> = snapshot
            .providers
            .values()
            .flat_map(|p| p.slots.iter())
            .filter_map(|s| s.credential_id.as_deref())
            .filter_map(|id| Uuid::parse_str(id).ok())
            .collect();
        let references = read_external_references(&mut *tx, &slot_uuids).await?;
        let mut credentials = HashMap::new();
        self.load_provider_credentials(&mut tx, keys, snapshot, &references, &mut credentials)
            .await?;
        if let Some(reg) = &snapshot.guardrails {
            self.load_guardrail_credentials(&mut tx, keys, reg, &mut credentials)
                .await?;
        }
        let seeded = self.load_seeded_grants(&mut tx, keys, snapshot).await?;
        tx.commit().await?;
        for (cid, reference) in &references {
            let _ = self
                .external
                .read(self.external_secrets.as_deref(), cid, reference)
                .await;
        }
        Ok((credentials, references, seeded))
    }

    async fn load_provider_credentials(
        &self,
        tx: &mut Transaction<'_, Postgres>,
        keys: &KeyRing,
        snapshot: &Snapshot,
        references: &HashMap<String, SecretReference>,
        credentials: &mut HashMap<String, Vec<u8>>,
    ) -> Result<(), RuntimeError> {
        for provider in snapshot.providers.values() {
            if let Some(net) = &provider.options.network
                && !net.credential_id.is_empty()
            {
                let cid = Uuid::parse_str(&net.credential_id)
                    .map_err(|_| RuntimeError::invalid("malformed network credential id"))?;
                let owner: String = sqlx::query_scalar(
                    "SELECT provider_id::text FROM olp.provider_network_credentials WHERE id = $1",
                )
                .bind(cid)
                .fetch_one(&mut **tx)
                .await?;
                if owner != provider.id {
                    return Err(RuntimeError::invalid(format!(
                        "provider {} network credential unavailable",
                        provider.id
                    )));
                }
                let secret = read_sealed_secret(
                    &mut **tx,
                    keys,
                    &self.installation,
                    cid,
                    SealPurpose::ProviderCredential,
                )
                .await?;
                credentials.insert(net.credential_id.clone(), secret);
            }
            if provider.identity.auth_mode == "grant" {
                continue;
            }
            for slot in &provider.slots {
                let Some(cid_str) = &slot.credential_id else {
                    continue;
                };
                if references.contains_key(cid_str) || credentials.contains_key(cid_str) {
                    continue;
                }
                let cid = Uuid::parse_str(cid_str)
                    .map_err(|_| RuntimeError::invalid("malformed slot credential id"))?;
                let secret = read_sealed_secret(
                    &mut **tx,
                    keys,
                    &self.installation,
                    cid,
                    SealPurpose::ProviderCredential,
                )
                .await?;
                credentials.insert(cid_str.clone(), secret);
            }
        }
        Ok(())
    }

    async fn load_seeded_grants(
        &self,
        tx: &mut Transaction<'_, Postgres>,
        keys: &KeyRing,
        snapshot: &Snapshot,
    ) -> Result<HashMap<String, ServedGrant>, RuntimeError> {
        let view = snapshot.read_only();
        let grant_map = grant_providers(&view);
        let grant_uuids: Vec<Uuid> = grant_map
            .keys()
            .filter_map(|id| Uuid::parse_str(id).ok())
            .collect();
        let generations = read_grant_generations(&mut **tx, &grant_uuids).await?;
        let mut seeded = HashMap::new();
        for (cid_str, generation) in generations {
            let cid = Uuid::parse_str(&cid_str)
                .map_err(|_| RuntimeError::invalid("malformed grant credential id"))?;
            let secret = read_sealed_secret(
                &mut **tx,
                keys,
                &self.installation,
                cid,
                SealPurpose::ProviderCredential,
            )
            .await?;
            seeded.insert(cid_str, ServedGrant { generation, secret });
        }
        Ok(seeded)
    }

    async fn load_guardrail_credentials(
        &self,
        tx: &mut Transaction<'_, Postgres>,
        keys: &KeyRing,
        registry: &olp_guardrails::Registry,
        credentials: &mut HashMap<String, Vec<u8>>,
    ) -> Result<(), RuntimeError> {
        for def in registry.definitions.values() {
            let spec = olp_guardrails::parse_revision(def).map_err(|e| {
                RuntimeError::invalid(format!("invalid guardrail configuration: {e}"))
            })?;
            if let Some(plugin) = spec.as_plugin() {
                let preparer = self
                    .prepare_guardrail_plugin
                    .as_ref()
                    .ok_or_else(|| RuntimeError::invalid("guardrail plugin unavailable"))?;
                preparer(&plugin.plugin_version).await.map_err(|_| {
                    RuntimeError::invalid("guardrail plugin could not be preloaded")
                })?;
            }
            for cid_str in spec.references().ids() {
                if credentials.contains_key(&cid_str) {
                    continue;
                }
                let cid = Uuid::parse_str(&cid_str)
                    .map_err(|_| RuntimeError::invalid("malformed guardrail credential id"))?;
                let owner: Option<String> = sqlx::query_scalar(
                    "SELECT COALESCE(project_id::text, 'installation') FROM olp.guardrail_credentials WHERE id = $1",
                )
                .bind(cid)
                .fetch_optional(&mut **tx)
                .await?;
                if owner.as_deref() != Some(def.project_id.as_str()) {
                    return Err(RuntimeError::invalid(
                        "guardrail credential boundary mismatch",
                    ));
                }
                let secret = read_sealed_secret(
                    &mut **tx,
                    keys,
                    &self.installation,
                    cid,
                    SealPurpose::GuardrailCredential,
                )
                .await?;
                credentials.insert(cid_str, secret);
            }
        }
        Ok(())
    }

    async fn shared_quota_retirements(
        &self,
        current: i64,
        next: i64,
    ) -> Result<Vec<String>, RuntimeError> {
        if next - current <= 1 {
            return Ok(Vec::new());
        }
        let Some(rpool) = self.read_pool() else {
            return Ok(Vec::new());
        };
        let rows = sqlx::query(
            "SELECT DISTINCT project_id::text AS pid, group_name \
             FROM olp.runtime_shared_quota_retirements WHERE sequence > $1 AND sequence <= $2",
        )
        .bind(current)
        .bind(next)
        .fetch_all(rpool)
        .await?;
        let mut out = Vec::with_capacity(rows.len());
        for row in rows {
            let pid: String = row.try_get("pid")?;
            let group: String = row.try_get("group_name")?;
            out.push(shared_token_quota_group_id(&pid, &group));
        }
        Ok(out)
    }

    pub async fn refresh_grants(&self) -> Result<(), RuntimeError> {
        let (Some(keys), Some(pool)) = (self.keys.as_deref(), self.pool.as_ref()) else {
            return Ok(());
        };
        let _guard = self.grant_refresh_lock.lock().await;
        let providers = grant_providers(&self.snapshot.load().routing);
        if providers.is_empty() {
            if let Ok(mut g) = self.grants.write() {
                g.clear();
            }
            return Ok(());
        }
        let mut tx = pool.begin().await?;
        sqlx::query("SET TRANSACTION ISOLATION LEVEL REPEATABLE READ READ ONLY")
            .execute(&mut *tx)
            .await?;
        let uuids: Vec<Uuid> = providers
            .keys()
            .filter_map(|id| Uuid::parse_str(id).ok())
            .collect();
        let generations = read_grant_generations(&mut *tx, &uuids).await?;
        let known = self.grants.read().map(|g| g.clone()).unwrap_or_default();
        let mut served = HashMap::with_capacity(generations.len());
        let mut refreshed = Vec::new();
        for (cid_str, generation) in generations {
            if let Some(prev) = known.get(&cid_str)
                && prev.generation >= generation
            {
                served.insert(cid_str, prev.clone());
                continue;
            }
            let cid = Uuid::parse_str(&cid_str)
                .map_err(|_| RuntimeError::invalid("malformed grant credential id"))?;
            let secret = read_sealed_secret(
                &mut *tx,
                keys,
                &self.installation,
                cid,
                SealPurpose::ProviderCredential,
            )
            .await?;
            if known
                .get(&cid_str)
                .is_some_and(|prev| prev.generation < generation)
                && let Some(pid) = providers.get(&cid_str)
            {
                refreshed.push((pid.clone(), cid_str.clone()));
            }
            served.insert(cid_str, ServedGrant { generation, secret });
        }
        if let Ok(mut g) = self.grants.write() {
            *g = served;
        }
        if let Some(cb) = &self.on_grant_refreshed {
            for (pid, cid) in refreshed {
                cb(pid, cid);
            }
        }
        Ok(())
    }

    pub async fn refresh_inputs(&self) -> Result<(), RuntimeError> {
        let Some(pool) = self.pool.as_ref() else {
            return Ok(());
        };
        let now = Utc::now();
        let current = self.snapshot.load_full();
        let min_age = chrono::Duration::from_std(SIGNALS_REFRESH_INTERVAL)
            .unwrap_or_else(|_| chrono::Duration::seconds(10));
        if current.pricebook.refreshed_at.timestamp() > 0
            && now.signed_duration_since(current.pricebook.refreshed_at) < min_age
        {
            return Ok(());
        }
        let loaded = olp_usage::signals::load_incremental(
            pool,
            now,
            (current.pricebook.refreshed_at.timestamp() > 0).then_some(current.pricebook.as_ref()),
        )
        .await?;
        let next = current.with_pricebook(Arc::new(loaded));
        self.snapshot.store(Arc::new(next));
        Ok(())
    }

    pub async fn refresh_external_credentials(&self) -> Result<(), RuntimeError> {
        let current = self.snapshot.load_full();
        self.external.prune_to(&current.references);
        for (cid, reference) in &current.references {
            let _ = self
                .external
                .read(self.external_secrets.as_deref(), cid, reference)
                .await;
        }
        Ok(())
    }
}

fn constant_time_eq(a: &[u8], b: &[u8]) -> bool {
    if a.len() != b.len() {
        return false;
    }
    let mut diff = 0_u8;
    for (x, y) in a.iter().zip(b.iter()) {
        diff |= x ^ y;
    }
    diff == 0
}
