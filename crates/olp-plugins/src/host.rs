use std::collections::HashMap;
use std::sync::{Arc, Mutex};

use tokio::sync::Notify;

use crate::abi::{
    Grant, GrantRefresh, GuardrailRequest, GuardrailVerdict, METHOD_GRANT_REFRESH,
    METHOD_GUARDRAIL, METHOD_ROUTE_PREDICATE, METHOD_SIGN, Manifest, RoutePredicate, RouteVerdict,
    SignRequest, SignResult,
};
use crate::errors::{CODE_FAILED, CODE_NOT_INSTALLED, PluginError};
use crate::http::{HttpGrant, HttpTransport};
use crate::runtime::{BoxFuture, CallOptions, LoadedPlugin, PluginRuntime, call_typed};

pub const DEFAULT_MAX_HOSTED: usize = 16;

#[derive(Debug, Clone)]
pub struct InstalledPlugin {
    pub digest: String,
    pub wasm_bytes: Vec<u8>,
    pub manifest: Manifest,
}

pub trait PluginSource: Send + Sync {
    fn fetch<'a>(&'a self, digest: &'a str) -> BoxFuture<'a, Result<InstalledPlugin, PluginError>>;
}

type ManifestCheck = fn(&Manifest) -> Result<(), PluginError>;
type LoadedEntry = (Arc<dyn LoadedPlugin>, Manifest);
type FinishLoadOutcome = (Result<LoadedEntry, PluginError>, Vec<Arc<dyn LoadedPlugin>>);

enum LoadSlot {
    Loading(Arc<Notify>),
    Ready {
        plugin: Arc<dyn LoadedPlugin>,
        manifest: Manifest,
    },
    Failed,
}

struct HostedEntry {
    slot: LoadSlot,
    pins: usize,
    calls: usize,
    last_used: u64,
}

struct HostState {
    entries: HashMap<String, HostedEntry>,
    clock: u64,
    max_hosted: usize,
}

impl HostState {
    fn evict_excess(&mut self) -> Vec<Arc<dyn LoadedPlugin>> {
        let mut unpinned_count = self
            .entries
            .values()
            .filter(|entry| entry.pins == 0)
            .count();
        let mut evicted = Vec::new();
        while unpinned_count > self.max_hosted {
            let oldest_digest = self
                .entries
                .iter()
                .filter(|(_, entry)| {
                    matches!(entry.slot, LoadSlot::Ready { .. })
                        && entry.pins == 0
                        && entry.calls == 0
                })
                .min_by_key(|(_, entry)| entry.last_used)
                .map(|(digest, _)| digest.clone());
            let Some(digest) = oldest_digest else {
                break;
            };
            if let Some(removed) = self.entries.remove(&digest)
                && let LoadSlot::Ready { plugin, .. } = removed.slot
            {
                evicted.push(plugin);
            }
            unpinned_count = unpinned_count.saturating_sub(1);
        }
        evicted
    }
}

pub struct GuardrailPin {
    digest: String,
    state: Arc<Mutex<HostState>>,
    released: bool,
}

impl GuardrailPin {
    pub fn digest(&self) -> &str {
        &self.digest
    }
}

impl Drop for GuardrailPin {
    fn drop(&mut self) {
        if self.released {
            return;
        }
        self.released = true;
        let evicted = {
            let Ok(mut state) = self.state.lock() else {
                return;
            };
            if let Some(entry) = state.entries.get_mut(&self.digest) {
                entry.pins = entry.pins.saturating_sub(1);
            }
            state.evict_excess()
        };
        close_plugins(evicted);
    }
}

pub struct PluginHost {
    runtime: Arc<dyn PluginRuntime>,
    source: Arc<dyn PluginSource>,
    state: Arc<Mutex<HostState>>,
}

impl PluginHost {
    pub fn new(runtime: Arc<dyn PluginRuntime>, source: Arc<dyn PluginSource>) -> Self {
        Self::with_capacity(runtime, source, DEFAULT_MAX_HOSTED)
    }

    pub fn with_capacity(
        runtime: Arc<dyn PluginRuntime>,
        source: Arc<dyn PluginSource>,
        max_hosted: usize,
    ) -> Self {
        Self {
            runtime,
            source,
            state: Arc::new(Mutex::new(HostState {
                entries: HashMap::new(),
                clock: 0,
                max_hosted: max_hosted.max(1),
            })),
        }
    }

    pub fn cached_digests(&self) -> Vec<String> {
        let Ok(state) = self.state.lock() else {
            return Vec::new();
        };
        let mut digests: Vec<String> = state
            .entries
            .iter()
            .filter(|(_, entry)| matches!(entry.slot, LoadSlot::Ready { .. }))
            .map(|(digest, _)| digest.clone())
            .collect();
        digests.sort();
        digests
    }

    pub fn pin_count(&self, digest: &str) -> usize {
        self.state
            .lock()
            .ok()
            .and_then(|state| state.entries.get(digest).map(|entry| entry.pins))
            .unwrap_or(0)
    }

    pub async fn pin_guardrail(&self, digest: &str) -> Result<GuardrailPin, PluginError> {
        let (_plugin, manifest) = self.acquire_entry(digest).await?;
        if !manifest.capabilities.guardrail {
            self.release_call(digest);
            return Err(PluginError::refuse(
                CODE_FAILED,
                "approved guardrail plugin required",
            ));
        }
        {
            let mut state = self
                .state
                .lock()
                .map_err(|_| PluginError::Runtime("plugin host state poisoned".to_owned()))?;
            if let Some(entry) = state.entries.get_mut(digest) {
                entry.pins = entry.pins.saturating_add(1);
                entry.calls = entry.calls.saturating_sub(1);
            }
        }
        Ok(GuardrailPin {
            digest: digest.to_owned(),
            state: Arc::clone(&self.state),
            released: false,
        })
    }

    pub async fn manifest(&self, digest: &str) -> Result<Manifest, PluginError> {
        let (_plugin, manifest) = self.acquire_entry(digest).await?;
        self.release_call(digest);
        Ok(manifest)
    }

    pub async fn sign(
        &self,
        digest: &str,
        request: &SignRequest,
        secrets: Vec<String>,
    ) -> Result<SignResult, PluginError> {
        let options = CallOptions {
            method: METHOD_SIGN.to_owned(),
            secrets,
            suppress_diagnostics: false,
            http: None,
        };
        self.invoke_typed(digest, None, options, request).await
    }

    pub async fn route_predicate(
        &self,
        digest: &str,
        input: &RoutePredicate,
    ) -> Result<bool, PluginError> {
        let options = CallOptions {
            method: METHOD_ROUTE_PREDICATE.to_owned(),
            ..CallOptions::default()
        };
        let verdict: RouteVerdict = self
            .invoke_typed(
                digest,
                Some(|manifest: &Manifest| {
                    if !manifest.capabilities.route_predicate {
                        return Err(PluginError::refuse(
                            CODE_FAILED,
                            "The plugin does not declare route_predicate capability.",
                        ));
                    }
                    Ok(())
                }),
                options,
                input,
            )
            .await?;
        Ok(verdict.matched)
    }

    pub async fn guardrail(
        &self,
        digest: &str,
        input: &GuardrailRequest,
    ) -> Result<GuardrailVerdict, PluginError> {
        let options = CallOptions {
            method: METHOD_GUARDRAIL.to_owned(),
            suppress_diagnostics: true,
            ..CallOptions::default()
        };
        self.invoke_typed(
            digest,
            Some(|manifest: &Manifest| {
                if !manifest.capabilities.guardrail {
                    return Err(PluginError::refuse(
                        CODE_FAILED,
                        "The plugin does not declare guardrail capability.",
                    ));
                }
                Ok(())
            }),
            options,
            input,
        )
        .await
    }

    pub async fn refresh_grant(
        &self,
        digest: &str,
        refresh: &GrantRefresh,
        transport: Arc<dyn HttpTransport>,
        secrets: Vec<String>,
    ) -> Result<Grant, PluginError> {
        let manifest = self
            .manifest(digest)
            .await
            .map_err(|err| PluginError::NotSent(err.to_string()))?;
        let options = CallOptions {
            method: METHOD_GRANT_REFRESH.to_owned(),
            secrets,
            suppress_diagnostics: false,
            http: Some(HttpGrant {
                origins: manifest.origins,
                transport,
            }),
        };
        self.invoke_typed(digest, None, options, refresh).await
    }

    pub fn evict(&self, digest: &str) {
        let removed = self
            .state
            .lock()
            .ok()
            .and_then(|mut state| state.entries.remove(digest));
        if let Some(entry) = removed
            && let LoadSlot::Ready { plugin, .. } = entry.slot
        {
            plugin.close();
        }
    }

    pub fn close(&self) {
        let removed: Vec<HostedEntry> = self
            .state
            .lock()
            .ok()
            .map(|mut state| state.entries.drain().map(|(_, entry)| entry).collect())
            .unwrap_or_default();
        for entry in removed {
            if let LoadSlot::Ready { plugin, .. } = entry.slot {
                plugin.close();
            }
        }
    }

    async fn invoke_typed<P, R>(
        &self,
        digest: &str,
        check: Option<ManifestCheck>,
        options: CallOptions,
        params: &P,
    ) -> Result<R, PluginError>
    where
        P: serde::Serialize + Sync,
        R: serde::de::DeserializeOwned,
    {
        let (plugin, manifest) = self.acquire_entry(digest).await?;
        let result = async {
            if let Some(verify) = check {
                verify(&manifest)?;
            }
            call_typed(plugin.as_ref(), options, params).await
        }
        .await;
        self.release_call(digest);
        result
    }

    async fn acquire_entry(
        &self,
        digest: &str,
    ) -> Result<(Arc<dyn LoadedPlugin>, Manifest), PluginError> {
        loop {
            enum Action {
                Ready(Arc<dyn LoadedPlugin>, Manifest),
                Wait(Arc<Notify>),
                Load(Arc<Notify>),
            }

            let action = {
                let mut state = self
                    .state
                    .lock()
                    .map_err(|_| PluginError::Runtime("plugin host state poisoned".to_owned()))?;
                state.clock = state.clock.saturating_add(1);
                let tick = state.clock;
                if let Some(entry) = state.entries.get_mut(digest) {
                    match &entry.slot {
                        LoadSlot::Ready { plugin, manifest } => {
                            entry.calls = entry.calls.saturating_add(1);
                            entry.last_used = tick;
                            Action::Ready(Arc::clone(plugin), manifest.clone())
                        }
                        LoadSlot::Loading(notify) => Action::Wait(Arc::clone(notify)),
                        LoadSlot::Failed => {
                            let notify = Arc::new(Notify::new());
                            entry.slot = LoadSlot::Loading(Arc::clone(&notify));
                            entry.last_used = tick;
                            Action::Load(notify)
                        }
                    }
                } else {
                    let notify = Arc::new(Notify::new());
                    state.entries.insert(
                        digest.to_owned(),
                        HostedEntry {
                            slot: LoadSlot::Loading(Arc::clone(&notify)),
                            pins: 0,
                            calls: 0,
                            last_used: tick,
                        },
                    );
                    Action::Load(notify)
                }
            };

            match action {
                Action::Ready(plugin, manifest) => return Ok((plugin, manifest)),
                Action::Wait(notify) => {
                    notify.notified().await;
                }
                Action::Load(notify) => {
                    let loaded = self.load_from_source(digest).await;
                    let (result, evicted) = self.finish_load(digest, loaded);
                    notify.notify_waiters();
                    close_plugins(evicted);
                    return result;
                }
            }
        }
    }

    async fn load_from_source(
        &self,
        digest: &str,
    ) -> Result<(Arc<dyn LoadedPlugin>, Manifest), PluginError> {
        let installed = self.source.fetch(digest).await?;
        let plugin = self.runtime.load(&installed.wasm_bytes).await?;
        Ok((plugin, installed.manifest))
    }

    fn finish_load(
        &self,
        digest: &str,
        loaded: Result<LoadedEntry, PluginError>,
    ) -> FinishLoadOutcome {
        let Ok(mut state) = self.state.lock() else {
            return (
                Err(PluginError::Runtime(
                    "plugin host state poisoned".to_owned(),
                )),
                Vec::new(),
            );
        };
        match loaded {
            Ok((plugin, manifest)) => {
                if let Some(entry) = state.entries.get_mut(digest) {
                    entry.slot = LoadSlot::Ready {
                        plugin: Arc::clone(&plugin),
                        manifest: manifest.clone(),
                    };
                    entry.calls = entry.calls.saturating_add(1);
                    let evicted = state.evict_excess();
                    (Ok((plugin, manifest)), evicted)
                } else {
                    (
                        Err(PluginError::refuse(
                            CODE_NOT_INSTALLED,
                            "The plugin is no longer installed.",
                        )),
                        vec![plugin],
                    )
                }
            }
            Err(err) => {
                if let Some(entry) = state.entries.get_mut(digest) {
                    entry.slot = LoadSlot::Failed;
                }
                state.entries.remove(digest);
                (Err(err), Vec::new())
            }
        }
    }

    fn release_call(&self, digest: &str) {
        let evicted = {
            let Ok(mut state) = self.state.lock() else {
                return;
            };
            if let Some(entry) = state.entries.get_mut(digest) {
                entry.calls = entry.calls.saturating_sub(1);
            }
            state.evict_excess()
        };
        close_plugins(evicted);
    }
}

fn close_plugins(plugins: Vec<Arc<dyn LoadedPlugin>>) {
    for plugin in plugins {
        plugin.close();
    }
}
