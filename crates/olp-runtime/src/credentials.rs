use std::collections::HashMap;
use std::future::Future;
use std::pin::Pin;
use std::sync::Mutex;
use std::sync::atomic::{AtomicBool, Ordering};
use std::time::{Duration, Instant};

use olp_connectors::AuthMode;
use olp_platform::secrets::{KeyRing, SealPurpose, store::Reference as SecretReference};
use olp_routing::{Configuration, Eligibility, ModelMetadata, Snapshot, View};
use sqlx::{Executor, Postgres, Row};
use uuid::Uuid;

use crate::error::RuntimeError;
use crate::snapshot::RuntimeSnapshot;

pub const EXTERNAL_CREDENTIAL_TTL: Duration = Duration::from_secs(60);
pub const MAX_EXTERNAL_CREDENTIALS: usize = 128;

pub type BoxFuture<'a, T> = Pin<Box<dyn Future<Output = T> + Send + 'a>>;

pub trait ExternalSecrets: Send + Sync {
    fn resolve<'a>(
        &'a self,
        reference: &'a SecretReference,
    ) -> BoxFuture<'a, Result<Vec<u8>, String>>;
}

pub trait Credentials: Send + Sync {
    fn eligibility(&self, credential_id: &str) -> Eligibility;

    fn secret<'a>(
        &'a self,
        release: Option<&'a RuntimeSnapshot>,
        credential_id: &'a str,
    ) -> BoxFuture<'a, Result<(Vec<u8>, i64), RuntimeError>>;

    fn network_secret<'a>(
        &'a self,
        release: Option<&'a RuntimeSnapshot>,
        provider_id: &'a str,
        credential_id: &'a str,
    ) -> BoxFuture<'a, Result<Vec<u8>, RuntimeError>>;
}

#[derive(Debug, Clone)]
pub struct ServedGrant {
    pub generation: i64,
    pub secret: Vec<u8>,
}

#[derive(Debug, Clone)]
struct ExternalEntry {
    reference: SecretReference,
    value: Vec<u8>,
    expires: Instant,
    last_used: Instant,
}

#[derive(Debug, Default)]
pub struct ExternalCredentialsCache {
    populated: AtomicBool,
    entries: Mutex<HashMap<String, ExternalEntry>>,
}

impl ExternalCredentialsCache {
    pub fn available(&self, id: &str) -> (bool, bool) {
        if !self.populated.load(Ordering::Acquire) {
            return (false, false);
        }
        let Ok(guard) = self.entries.lock() else {
            return (false, false);
        };
        let Some(entry) = guard.get(id) else {
            return (false, false);
        };
        (
            true,
            !entry.value.is_empty() && Instant::now() < entry.expires,
        )
    }

    pub async fn read(
        &self,
        resolver: Option<&dyn ExternalSecrets>,
        id: &str,
        reference: &SecretReference,
    ) -> Result<Vec<u8>, RuntimeError> {
        let now = Instant::now();
        if let Ok(mut guard) = self.entries.lock()
            && let Some(entry) = guard.get_mut(id)
            && entry.reference == *reference
            && !entry.value.is_empty()
            && now < entry.expires
        {
            entry.last_used = now;
            return Ok(entry.value.clone());
        }
        let Some(resolver) = resolver else {
            self.record_failure(id, reference, now);
            return Err(RuntimeError::credential_unavailable(format!(
                "external secret resolver unavailable for {id}"
            )));
        };
        match resolver.resolve(reference).await {
            Ok(secret) if !secret.is_empty() => {
                self.record_success(id, reference, &secret, Instant::now());
                Ok(secret)
            }
            Ok(_) | Err(_) => {
                self.record_failure(id, reference, Instant::now());
                Err(RuntimeError::credential_unavailable(format!(
                    "external secret unavailable for {id}"
                )))
            }
        }
    }

    fn record_success(&self, id: &str, reference: &SecretReference, secret: &[u8], now: Instant) {
        if let Ok(mut guard) = self.entries.lock() {
            evict_if_full(&mut guard, id);
            guard.insert(
                id.to_owned(),
                ExternalEntry {
                    reference: reference.clone(),
                    value: secret.to_vec(),
                    expires: now + EXTERNAL_CREDENTIAL_TTL,
                    last_used: now,
                },
            );
            self.populated.store(true, Ordering::Release);
        }
    }

    fn record_failure(&self, id: &str, reference: &SecretReference, now: Instant) {
        if let Ok(mut guard) = self.entries.lock() {
            evict_if_full(&mut guard, id);
            guard.insert(
                id.to_owned(),
                ExternalEntry {
                    reference: reference.clone(),
                    value: Vec::new(),
                    expires: now,
                    last_used: now,
                },
            );
            self.populated.store(true, Ordering::Release);
        }
    }

    pub fn prune_to(&self, active_ids: &HashMap<String, SecretReference>) {
        if let Ok(mut guard) = self.entries.lock() {
            guard.retain(|id, entry| active_ids.get(id).is_some_and(|r| r == &entry.reference));
            self.populated.store(!guard.is_empty(), Ordering::Release);
        }
    }
}

fn evict_if_full(map: &mut HashMap<String, ExternalEntry>, incoming_id: &str) {
    if map.len() < MAX_EXTERNAL_CREDENTIALS || map.contains_key(incoming_id) {
        return;
    }
    if let Some(oldest_key) = map
        .iter()
        .min_by_key(|(_, e)| e.last_used)
        .map(|(k, _)| k.clone())
    {
        map.remove(&oldest_key);
    }
}

#[derive(Clone)]
pub struct MountedProvider {
    pub configuration: Configuration,
    pub credential: Vec<u8>,
    pub network_credential: Vec<u8>,
}

impl std::fmt::Debug for MountedProvider {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        f.write_str("MountedProvider([REDACTED])")
    }
}

pub fn install_mounted<S: std::hash::BuildHasher>(
    snapshot: &Snapshot,
    entries: &HashMap<String, MountedProvider, S>,
) -> Result<HashMap<String, Vec<u8>>, RuntimeError> {
    let mut credentials = HashMap::new();
    for (id, provider) in &snapshot.providers {
        if !provider.enabled {
            continue;
        }
        if provider.identity.auth_mode == "grant" {
            return Err(RuntimeError::invalid(format!(
                "a mounted gateway can't serve provider {id}: its credential slots hold grants, which need the master key"
            )));
        }
        let mounted = entries
            .get(id)
            .ok_or_else(|| RuntimeError::invalid("enabled provider has no mounted connector"))?;
        let cfg = &mounted.configuration;
        if cfg.identity.kind != provider.identity.kind
            || cfg.identity.auth_mode != provider.identity.auth_mode
        {
            return Err(RuntimeError::invalid(
                "mounted connector kind and authentication must match the published provider",
            ));
        }
        if provider.default_slot_id.is_empty() {
            return Err(RuntimeError::invalid(
                "mounted connector requires a published default slot",
            ));
        }
        let auth_mode: AuthMode = cfg.identity.auth_mode.parse().unwrap_or(AuthMode::ApiKey);
        for slot in &provider.slots {
            if !slot.enabled {
                continue;
            }
            if slot.id != provider.default_slot_id {
                return Err(RuntimeError::invalid(
                    "OLP_MASTER_KEY_FILE is required for named credential slots",
                ));
            }
            if auth_mode.secret_required() {
                let cred_id = slot.credential_id.as_deref().ok_or_else(|| {
                    RuntimeError::invalid(
                        "mounted connector requires a published credential identity",
                    )
                })?;
                credentials.insert(cred_id.to_owned(), mounted.credential.clone());
            }
        }
        check_mounted_network(provider, mounted, &mut credentials)?;
        check_mounted_settings(provider, cfg)?;
    }
    Ok(credentials)
}

fn check_mounted_network(
    provider: &olp_routing::Provider,
    mounted: &MountedProvider,
    credentials: &mut HashMap<String, Vec<u8>>,
) -> Result<(), RuntimeError> {
    if let Some(net) = &provider.options.network
        && !net.credential_id.is_empty()
    {
        let matches = mounted
            .configuration
            .options
            .options
            .network
            .as_ref()
            .is_some_and(|m| m.credential_id == net.credential_id)
            && !mounted.network_credential.is_empty();
        if !matches {
            return Err(RuntimeError::invalid(
                "mounted network credential must match the published provider reference",
            ));
        }
        credentials.insert(
            net.credential_id.clone(),
            mounted.network_credential.clone(),
        );
    } else if !mounted.network_credential.is_empty() {
        return Err(RuntimeError::invalid(
            "mounted network credential has no published authority",
        ));
    }
    Ok(())
}

fn check_mounted_settings(
    provider: &olp_routing::Provider,
    cfg: &Configuration,
) -> Result<(), RuntimeError> {
    let left = serde_json::json!([
        provider.identity.profile_id,
        provider.identity.profile_revision,
        provider.identity.endpoint,
        provider.identity.cloud_region,
        provider.identity.cloud_project,
        provider.identity.deployment,
        provider.identity.api_version,
        provider.options.credential_headers,
        provider.options.semantic_headers,
        provider.options.query_settings,
        provider.options.operation_defaults,
        provider.options.bindings,
        provider.options.network,
        provider.options.plugin_options,
    ]);
    let right = serde_json::json!([
        cfg.identity.profile_id,
        cfg.identity.profile_revision,
        cfg.identity.endpoint,
        cfg.identity.cloud_region,
        cfg.identity.cloud_project,
        cfg.identity.deployment,
        cfg.identity.api_version,
        cfg.options.options.credential_headers,
        cfg.options.options.semantic_headers,
        cfg.options.options.query_settings,
        cfg.options.options.operation_defaults,
        cfg.options.options.bindings,
        cfg.options.options.network,
        cfg.options.options.plugin_options,
    ]);
    if left != right {
        return Err(RuntimeError::invalid(
            "mounted explicit profile configuration must match the published revision",
        ));
    }
    for (model, raw) in &cfg.options.options.models {
        let override_meta: ModelMetadata = serde_json::from_value(raw.clone()).unwrap_or_default();
        let current_meta: ModelMetadata = provider
            .options
            .models
            .get(model)
            .and_then(|v| serde_json::from_value(v.clone()).ok())
            .unwrap_or_default();
        if override_meta.deployment.is_some() && override_meta.deployment != current_meta.deployment
        {
            return Err(RuntimeError::invalid(
                "mounted model deployment differs from the published binding",
            ));
        }
    }
    Ok(())
}

pub fn grant_providers(view: &View) -> HashMap<String, String> {
    let mut providers = HashMap::new();
    for provider in view.providers().values() {
        if provider.identity.auth_mode != "grant" {
            continue;
        }
        for slot in &provider.slots {
            if let Some(cred_id) = &slot.credential_id {
                providers.insert(cred_id.clone(), provider.id.clone());
            }
        }
    }
    providers
}

pub async fn read_ineligible<'e, E>(
    executor: E,
    ids: Option<&[Uuid]>,
) -> Result<HashMap<String, Eligibility>, RuntimeError>
where
    E: Executor<'e, Database = Postgres>,
{
    let rows = sqlx::query(
        "SELECT c.id::text AS id, CASE WHEN c.revoked_at IS NOT NULL THEN 'revoked' ELSE 'lapsed' END AS elig \
         FROM olp.provider_credentials c LEFT JOIN olp.provider_grants g ON g.credential_id = c.id \
         WHERE (c.revoked_at IS NOT NULL OR g.lapsed_at IS NOT NULL OR (c.plugin_digest IS NOT NULL AND c.profile_id IS NULL)) \
         AND ($1::uuid[] IS NULL OR c.id = ANY($1)) \
         UNION ALL SELECT id::text AS id, 'revoked' AS elig FROM olp.provider_network_credentials \
         WHERE revoked_at IS NOT NULL AND ($1::uuid[] IS NULL OR id = ANY($1))",
    )
    .bind(ids)
    .fetch_all(executor)
    .await?;
    let mut out = HashMap::with_capacity(rows.len());
    for row in rows {
        let id: String = row.try_get("id")?;
        let elig_raw: String = row.try_get("elig")?;
        let elig = match elig_raw.as_str() {
            "revoked" => Eligibility::Revoked,
            "lapsed" => Eligibility::Lapsed,
            _ => Eligibility::Eligible,
        };
        out.insert(id, elig);
    }
    Ok(out)
}

pub async fn read_grant_generations<'e, E>(
    executor: E,
    credentials: &[Uuid],
) -> Result<HashMap<String, i64>, RuntimeError>
where
    E: Executor<'e, Database = Postgres>,
{
    if credentials.is_empty() {
        return Ok(HashMap::new());
    }
    let rows = sqlx::query(
        "SELECT credential_id::text AS id, generation FROM olp.provider_grants WHERE credential_id = ANY($1::uuid[])",
    )
    .bind(credentials)
    .fetch_all(executor)
    .await?;
    let mut out = HashMap::with_capacity(rows.len());
    for row in rows {
        let id: String = row.try_get("id")?;
        let generation: i64 = row.try_get("generation")?;
        out.insert(id, generation);
    }
    Ok(out)
}

pub async fn read_external_references<'e, E>(
    executor: E,
    credential_ids: &[Uuid],
) -> Result<HashMap<String, SecretReference>, RuntimeError>
where
    E: Executor<'e, Database = Postgres>,
{
    if credential_ids.is_empty() {
        return Ok(HashMap::new());
    }
    let rows = sqlx::query(
        "SELECT id::text AS id, external_reference FROM olp.provider_credentials \
         WHERE id = ANY($1::uuid[]) AND external_reference IS NOT NULL",
    )
    .bind(credential_ids)
    .fetch_all(executor)
    .await?;
    let mut out = HashMap::with_capacity(rows.len());
    for row in rows {
        let id: String = row.try_get("id")?;
        let raw: serde_json::Value = row.try_get("external_reference")?;
        let encoded = serde_json::to_vec(&raw)?;
        let reference = SecretReference::parse(&encoded)
            .map_err(|e| RuntimeError::invalid(format!("external reference {id}: {e}")))?;
        out.insert(id, reference);
    }
    Ok(out)
}

pub async fn read_sealed_secret<'e, E>(
    executor: E,
    keys: &KeyRing,
    installation: &str,
    id: Uuid,
    purpose: SealPurpose,
) -> Result<Vec<u8>, RuntimeError>
where
    E: Executor<'e, Database = Postgres>,
{
    let row = sqlx::query(
        "SELECT key_version, ciphertext FROM olp.secrets \
         WHERE id = $1 AND purpose = $2 AND (expires_at IS NULL OR expires_at > now())",
    )
    .bind(id)
    .bind(purpose.as_str())
    .fetch_one(executor)
    .await?;
    let version: i32 = row.try_get("key_version")?;
    let ciphertext: Vec<u8> = row.try_get("ciphertext")?;
    let id_str = id.to_string();
    Ok(keys.open(installation, purpose, &id_str, version, &ciphertext)?)
}
