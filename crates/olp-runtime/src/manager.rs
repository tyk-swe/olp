use std::collections::HashMap;
use std::sync::atomic::{AtomicI64, Ordering};
use std::sync::{Arc, RwLock};
use std::time::Instant;

use arc_swap::ArcSwap;
use chrono::{DateTime, Utc};
use olp_domain::authority::Authority;
use olp_platform::secrets::{AuthKey, DigestPurpose, KeyRing, digest_end_user};
use olp_routing::View;
use olp_usage::completeness::gateway_instance;
use olp_usage::signals::Inputs as UsageInputs;
use sqlx::{PgPool, Row};
use tokio::sync::{Mutex, Notify, watch};
use tracing::{info, warn};

use crate::authority::{AuthorityState, AuthorityStatus, allows_resource};
use crate::authority_load::load_authority_state;
use crate::credentials::{
    BoxFuture, Credentials, ExternalCredentialsCache, ExternalSecrets, MountedProvider, ServedGrant,
};
use crate::error::RuntimeError;
use crate::manager_credentials::run_change_listener;
use crate::replica::{POLL_INTERVAL, ReplicaProgress, authority_read_time};
use crate::snapshot::RuntimeSnapshot;

pub type GuardrailPluginPreparer =
    Arc<dyn Fn(&str) -> BoxFuture<'static, Result<(), String>> + Send + Sync>;
pub type SharedQuotaSyncer =
    Arc<dyn Fn(View, View, Vec<String>) -> BoxFuture<'static, Result<(), String>> + Send + Sync>;
pub type GrantRefreshRequester =
    Arc<dyn Fn(String, i64) -> BoxFuture<'static, Result<(), String>> + Send + Sync>;
pub type GrantRefreshedCallback = Arc<dyn Fn(String, String) + Send + Sync>;

#[derive(Default)]
pub struct ManagerConfig {
    pub pool: Option<PgPool>,
    pub read_pool: Option<PgPool>,
    pub installation: String,
    pub auth: Option<Arc<AuthKey>>,
    pub keys: Option<Arc<KeyRing>>,
    pub hostname: String,
    pub region: String,
    pub external_secrets: Option<Arc<dyn ExternalSecrets>>,
    pub mounted: HashMap<String, MountedProvider>,
    pub prepare_guardrail_plugin: Option<GuardrailPluginPreparer>,
    pub sync_shared_quotas: Option<SharedQuotaSyncer>,
    pub request_grant_refresh: Option<GrantRefreshRequester>,
    pub on_grant_refreshed: Option<GrantRefreshedCallback>,
}

pub struct RuntimeManager {
    pub(crate) pool: Option<PgPool>,
    pub(crate) read_pool: Option<PgPool>,
    pub(crate) installation: String,
    region: String,
    instance_id: String,
    auth: Option<Arc<AuthKey>>,
    pub(crate) keys: Option<Arc<KeyRing>>,
    pub(crate) mounted: HashMap<String, MountedProvider>,
    pub(crate) external_secrets: Option<Arc<dyn ExternalSecrets>>,
    pub(crate) prepare_guardrail_plugin: Option<GuardrailPluginPreparer>,
    pub(crate) sync_shared_quotas: Option<SharedQuotaSyncer>,
    request_grant_refresh: Option<GrantRefreshRequester>,
    pub(crate) on_grant_refreshed: Option<GrantRefreshedCallback>,

    pub(crate) snapshot: ArcSwap<RuntimeSnapshot>,
    pub(crate) authority: ArcSwap<AuthorityState>,
    pub(crate) desired: AtomicI64,
    pub(crate) failed: Mutex<i64>,
    authority_refresh_lock: Mutex<()>,
    pub(crate) grant_refresh_lock: Mutex<()>,
    replica: Mutex<ReplicaProgress>,
    pub(crate) grants: RwLock<HashMap<String, ServedGrant>>,
    refresh_requested: Mutex<HashMap<String, i64>>,
    pub(crate) external: ExternalCredentialsCache,

    runtime_changed: Arc<Notify>,
    shutdown_tx: watch::Sender<bool>,
}

impl RuntimeManager {
    pub fn new(config: ManagerConfig) -> Arc<Self> {
        let (shutdown_tx, _) = watch::channel(false);
        let instance_id = gateway_instance(&config.hostname);
        Arc::new(Self {
            pool: config.pool,
            read_pool: config.read_pool,
            installation: config.installation,
            region: config.region,
            instance_id,
            auth: config.auth,
            keys: config.keys,
            mounted: config.mounted,
            external_secrets: config.external_secrets,
            prepare_guardrail_plugin: config.prepare_guardrail_plugin,
            sync_shared_quotas: config.sync_shared_quotas,
            request_grant_refresh: config.request_grant_refresh,
            on_grant_refreshed: config.on_grant_refreshed,
            snapshot: ArcSwap::from_pointee(RuntimeSnapshot::empty()),
            authority: ArcSwap::from_pointee(AuthorityState::default()),
            desired: AtomicI64::new(0),
            failed: Mutex::new(0),
            authority_refresh_lock: Mutex::new(()),
            grant_refresh_lock: Mutex::new(()),
            replica: Mutex::new(ReplicaProgress::default()),
            grants: RwLock::new(HashMap::new()),
            refresh_requested: Mutex::new(HashMap::new()),
            external: ExternalCredentialsCache::default(),
            runtime_changed: Arc::new(Notify::new()),
            shutdown_tx,
        })
    }

    pub fn region(&self) -> &str {
        &self.region
    }

    pub fn instance_id(&self) -> &str {
        &self.instance_id
    }

    pub fn snapshot(&self) -> Arc<RuntimeSnapshot> {
        self.snapshot.load_full()
    }

    pub fn release(&self) -> Arc<RuntimeSnapshot> {
        self.snapshot.load_full()
    }

    pub fn routing(&self) -> View {
        self.snapshot.load().routing.clone()
    }

    pub fn desired_generation(&self) -> i64 {
        self.desired.load(Ordering::Acquire)
    }

    pub fn authority_status(&self) -> AuthorityStatus {
        self.authority.load().status(Instant::now())
    }

    pub fn authority_status_at(&self, now: Instant) -> AuthorityStatus {
        self.authority.load().status(now)
    }

    pub fn has_hard_limits(&self) -> bool {
        self.authority.load().has_hard_limits()
    }

    pub fn routing_inputs(&self) -> Arc<UsageInputs> {
        Arc::clone(&self.snapshot.load().pricebook)
    }

    pub fn end_user_digest(&self, project_id: Option<&str>, identifier: &str) -> Option<String> {
        self.auth
            .as_deref()
            .map(|auth| digest_end_user(auth, project_id, identifier))
    }

    pub fn digest(&self, purpose: DigestPurpose, value: &str) -> Option<[u8; 32]> {
        self.auth.as_deref().map(|auth| auth.digest(purpose, value))
    }

    pub fn install_snapshot(&self, next: RuntimeSnapshot) {
        self.desired.fetch_max(next.sequence, Ordering::AcqRel);
        self.snapshot.store(Arc::new(next));
    }

    pub fn install_authority(&self, next: AuthorityState) {
        self.authority.store(Arc::new(next));
    }

    pub fn authenticate(&self, secret: &str) -> Result<Authority, RuntimeError> {
        self.authenticate_at(secret, Instant::now(), Utc::now())
    }

    pub fn authenticate_at(
        &self,
        secret: &str,
        now_mono: Instant,
        now_utc: DateTime<Utc>,
    ) -> Result<Authority, RuntimeError> {
        let state = self.authority.load();
        if state.is_stale(now_mono) {
            return Err(RuntimeError::StaleAuthority);
        }
        let Some(presented) = secret.strip_prefix("olp_") else {
            return Err(RuntimeError::InvalidKey);
        };
        let Some((lookup, tail)) = presented.split_once('_') else {
            return Err(RuntimeError::InvalidKey);
        };
        if tail.contains('_') {
            return Err(RuntimeError::InvalidKey);
        }
        let Some(record) = state.keys.get(lookup) else {
            return Err(RuntimeError::InvalidKey);
        };
        if record.authority.workload_issuer_id.is_some()
            || record.expires_at.is_some_and(|exp| now_utc >= exp)
        {
            return Err(RuntimeError::InvalidKey);
        }
        let Some(auth_key) = self.auth.as_deref() else {
            return Err(RuntimeError::InvalidKey);
        };
        if !auth_key.verify(DigestPurpose::ApiKey, secret, &record.digest) {
            return Err(RuntimeError::InvalidKey);
        }
        Ok(record.authority.clone())
    }

    pub fn budget_authority(&self, project: Option<&str>) -> Result<Authority, RuntimeError> {
        self.budget_authority_at(project, Instant::now())
    }

    pub fn budget_authority_at(
        &self,
        project: Option<&str>,
        now_mono: Instant,
    ) -> Result<Authority, RuntimeError> {
        let state = self.authority.load();
        if state.is_stale(now_mono) {
            return Err(RuntimeError::StaleAuthority);
        }
        let mut auth = Authority {
            budget_increases: state.budget_increases.clone(),
            installation_id: self.installation.clone(),
            project_id: project.map(str::to_owned),
            installation_budget: state.installation_budget.clone(),
            ..Authority::default()
        };
        if let Some(pid) = project {
            if let Some(org) = state.project_organizations.get(pid) {
                auth.organization_id = Some(org.clone());
                auth.organization_budget = state.organization_budgets.get(org).cloned().flatten();
            }
            auth.project_budget = state.project_budgets.get(pid).cloned().flatten();
            auth.project_attribution_budgets = state
                .project_attribution_budgets
                .get(pid)
                .cloned()
                .unwrap_or_default();
        }
        Ok(auth)
    }

    pub fn authorize_agent_resource(
        &self,
        auth: &Authority,
        scope: &str,
        id: &str,
        revision: &str,
        project: &str,
    ) -> Result<(), RuntimeError> {
        if let Some(cap) = &auth.task_capability
            && (scope != "tools" || !cap.toolset_revisions.iter().any(|r| r == revision))
        {
            return Err(RuntimeError::Forbidden);
        }
        let now_utc = Utc::now();
        if !allows_resource(auth, scope, id, project, now_utc) {
            return Err(RuntimeError::Forbidden);
        }
        let state = self.authority.load();
        if state.is_stale(Instant::now()) {
            return Err(RuntimeError::StaleAuthority);
        }
        if !state.current_agent_principal(auth, scope, id, project, now_utc, false) {
            return Err(RuntimeError::Forbidden);
        }
        let Some(resource) = state.agent_resources.get(id) else {
            return Err(RuntimeError::Forbidden);
        };
        if resource.project_id != project
            || !resource.revisions.contains(revision)
            || (scope == "tools" && resource.kind != "toolset")
            || (scope == "agents" && resource.kind != "agent")
        {
            return Err(RuntimeError::Forbidden);
        }
        Ok(())
    }

    pub fn authorize_mcp_tool(
        &self,
        auth: &Authority,
        id: &str,
        revision: &str,
        project: &str,
        server: &str,
        server_revision: &str,
    ) -> Result<(), RuntimeError> {
        if let Some(cap) = &auth.task_capability
            && !cap.toolset_revisions.iter().any(|r| r == revision)
        {
            return Err(RuntimeError::Forbidden);
        }
        let now_utc = Utc::now();
        if !allows_resource(auth, "tools", id, project, now_utc) {
            return Err(RuntimeError::Forbidden);
        }
        let state = self.authority.load();
        if state.is_stale(Instant::now()) {
            return Err(RuntimeError::StaleAuthority);
        }
        if !state.current_agent_principal(auth, "tools", id, project, now_utc, false) {
            return Err(RuntimeError::Forbidden);
        }
        let Some(toolset) = state.mcp_tools.get(revision) else {
            return Err(RuntimeError::Forbidden);
        };
        if toolset.publication_id != id || toolset.project_id != project {
            return Err(RuntimeError::Forbidden);
        }
        if !server.is_empty()
            && toolset.servers.get(server).map(String::as_str) != Some(server_revision)
        {
            return Err(RuntimeError::Forbidden);
        }
        Ok(())
    }

    pub fn grant_generation(&self, credential_id: &str) -> i64 {
        self.grants
            .read()
            .ok()
            .and_then(|g| g.get(credential_id).map(|s| s.generation))
            .unwrap_or(0)
    }

    pub fn credential_refused(self: &Arc<Self>, credential_id: String, generation: i64) {
        let Some(requester) = self.request_grant_refresh.clone() else {
            return;
        };
        if generation < 1 || !self.eligibility(&credential_id).is_eligible() {
            return;
        }
        let this = Arc::clone(self);
        tokio::spawn(async move {
            {
                let current_gen = this.grant_generation(&credential_id);
                if current_gen > 0 && current_gen != generation {
                    return;
                }
                let mut req = this.refresh_requested.lock().await;
                if req.get(&credential_id).copied() == Some(generation) {
                    return;
                }
                req.insert(credential_id.clone(), generation);
            }
            let res =
                tokio::time::timeout(POLL_INTERVAL, requester(credential_id.clone(), generation))
                    .await;
            if !matches!(res, Ok(Ok(()))) {
                let mut req = this.refresh_requested.lock().await;
                if req.get(&credential_id).copied() == Some(generation) {
                    req.remove(&credential_id);
                }
            }
        });
    }

    pub fn start(self: &Arc<Self>) -> Vec<tokio::task::JoinHandle<()>> {
        let mut handles = Vec::new();
        if let Some(pool) = self.pool.clone() {
            let notify = Arc::clone(&self.runtime_changed);
            let mut rx = self.shutdown_tx.subscribe();
            handles.push(tokio::spawn(async move {
                run_change_listener(pool, notify, &mut rx).await;
            }));
        }
        let manager = Arc::clone(self);
        let mut rx = self.shutdown_tx.subscribe();
        handles.push(tokio::spawn(async move {
            let mut ticker = tokio::time::interval(POLL_INTERVAL);
            loop {
                tokio::select! {
                    _ = rx.changed() => {
                        if *rx.borrow() {
                            return;
                        }
                    }
                    _ = ticker.tick() => {
                        if let Err(err) = manager.refresh().await {
                            warn!(error = %err, "runtime refresh failed");
                        }
                    }
                    () = manager.runtime_changed.notified() => {
                        if let Err(err) = manager.refresh().await {
                            warn!(error = %err, "runtime refresh failed");
                        }
                    }
                }
            }
        }));
        handles
    }

    pub fn stop(&self) {
        let _ = self.shutdown_tx.send(true);
    }

    pub async fn refresh(&self) -> Result<(), RuntimeError> {
        let (auth_res, rel_res, grant_res, inputs_res, ext_res) = tokio::join!(
            tokio::time::timeout(POLL_INTERVAL, self.refresh_authority()),
            tokio::time::timeout(POLL_INTERVAL, self.refresh_release()),
            tokio::time::timeout(POLL_INTERVAL, self.refresh_grants()),
            tokio::time::timeout(POLL_INTERVAL, self.refresh_inputs()),
            tokio::time::timeout(POLL_INTERVAL, self.refresh_external_credentials()),
        );
        let mut first_err: Option<RuntimeError> = None;
        for outcome in [auth_res, rel_res, grant_res, inputs_res, ext_res] {
            match outcome {
                Ok(Ok(())) => {}
                Ok(Err(e)) => {
                    if first_err.is_none() {
                        first_err = Some(e);
                    }
                }
                Err(_) => {
                    if first_err.is_none() {
                        first_err = Some(RuntimeError::invalid(
                            "runtime refresh obligation timed out",
                        ));
                    }
                }
            }
        }
        first_err.map_or(Ok(()), Err)
    }

    pub(crate) fn read_pool(&self) -> Option<&PgPool> {
        self.read_pool.as_ref().or(self.pool.as_ref())
    }

    pub async fn refresh_authority(&self) -> Result<(), RuntimeError> {
        let (Some(pool), Some(rpool)) = (self.pool.as_ref(), self.read_pool()) else {
            return Ok(());
        };
        let _guard = self.authority_refresh_lock.lock().await;
        let (read_mono, read_utc) =
            authority_read_time(pool, self.read_pool.as_ref(), &self.replica).await?;
        let mut tx = rpool.begin().await?;
        sqlx::query("SET TRANSACTION ISOLATION LEVEL REPEATABLE READ READ ONLY")
            .execute(&mut *tx)
            .await?;
        let row = sqlx::query(
            "SELECT id::text AS inst, COALESCE(authority_id::text, '') AS auth_id, authority_sequence \
             FROM olp.installation WHERE singleton",
        )
        .fetch_one(&mut *tx)
        .await?;
        let inst: String = row.try_get("inst")?;
        let auth_id: String = row.try_get("auth_id")?;
        let sequence: i64 = row.try_get("authority_sequence")?;
        if inst != self.installation {
            return Err(RuntimeError::InstallationMismatch(
                "runtime read database belongs to another installation".to_owned(),
            ));
        }
        let prev = self.authority.load();
        if prev.loaded && prev.id == auth_id && sequence < prev.sequence {
            return Err(RuntimeError::StaleAuthority);
        }
        if prev.loaded && prev.id == auth_id && prev.sequence == sequence {
            let mut updated = (**prev).clone();
            updated.read_at_monotonic = read_mono;
            updated.read_at_utc = Some(read_utc);
            self.authority.store(Arc::new(updated));
            return Ok(());
        }
        let state = load_authority_state(
            &mut tx,
            &self.installation,
            &self.region,
            auth_id,
            sequence,
            read_mono,
            read_utc,
        )
        .await?;
        let keys_len = state.keys.len();
        let inelig_len = state.ineligible.len();
        self.authority.store(Arc::new(state));
        info!(
            sequence,
            keys = keys_len,
            ineligible_credentials = inelig_len,
            "authority refreshed"
        );
        Ok(())
    }
}
