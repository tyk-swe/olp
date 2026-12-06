use std::collections::HashMap;
use std::sync::atomic::{AtomicBool, Ordering};
use std::sync::{Arc, RwLock};
use std::time::Duration;

use chrono::{DateTime, Utc};
use tokio::sync::mpsc;
use tracing::warn;

use crate::fleet::State;

const CIRCUIT_FAILURES: usize = 5;
const CIRCUIT_WINDOW: Duration = Duration::from_secs(30);
pub const CIRCUIT_OPEN_FOR: Duration = Duration::from_secs(30);
pub const CREDENTIAL_COOLDOWN: Duration = Duration::from_secs(60);
const RATE_LIMIT_COOLDOWN: Duration = Duration::from_secs(10);
const MAX_COOLDOWN: Duration = Duration::from_secs(60);
const FLEET_POLL: Duration = Duration::from_secs(2);

pub type Clock = Arc<dyn Fn() -> DateTime<Utc> + Send + Sync>;

pub fn system_clock() -> Clock {
    Arc::new(Utc::now)
}

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum AttemptClass {
    Success,
    RateLimit,
    UpstreamServer,
    Connect,
    Timeout,
    Protocol,
    Ambiguous,
    Other,
}

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub struct AttemptRecord {
    pub class: AttemptClass,
    pub local_refusal: bool,
    pub has_interaction: bool,
}

#[derive(Debug, Clone)]
pub(crate) struct CircuitChange {
    pub provider: String,
    pub until: Option<DateTime<Utc>>,
}

#[derive(Debug, Clone)]
struct CooldownChange {
    scope: String,
    until: Option<DateTime<Utc>>,
}

#[derive(Default)]
struct ProviderHealth {
    failures: usize,
    first_failure: Option<DateTime<Utc>>,
    open_until: Option<DateTime<Utc>>,
    probing: bool,
    cooldowns: HashMap<String, DateTime<Utc>>,
}

impl ProviderHealth {
    fn is_open(&self, now: DateTime<Utc>) -> bool {
        self.probing || self.open_until.is_some_and(|until| now < until)
    }
}

pub fn cooldown_duration(d: Duration) -> Duration {
    if d.is_zero() {
        RATE_LIMIT_COOLDOWN
    } else {
        d.min(MAX_COOLDOWN)
    }
}

pub struct CircuitTracker {
    providers: RwLock<HashMap<String, ProviderHealth>>,
    clock: Clock,
    changes_tx: mpsc::Sender<CircuitChange>,
    changes_rx: tokio::sync::Mutex<Option<mpsc::Receiver<CircuitChange>>>,
}

impl CircuitTracker {
    pub fn new(clock: Clock) -> Self {
        let (tx, rx) = mpsc::channel(64);
        Self {
            providers: RwLock::new(HashMap::new()),
            clock,
            changes_tx: tx,
            changes_rx: tokio::sync::Mutex::new(Some(rx)),
        }
    }

    pub fn is_open(&self, provider_id: &str) -> bool {
        let guard = self
            .providers
            .read()
            .unwrap_or_else(std::sync::PoisonError::into_inner);
        guard
            .get(provider_id)
            .is_some_and(|p| p.is_open((self.clock)()))
    }

    pub fn open_circuits(&self) -> usize {
        let guard = self
            .providers
            .read()
            .unwrap_or_else(std::sync::PoisonError::into_inner);
        let now = (self.clock)();
        guard.values().filter(|p| p.is_open(now)).count()
    }

    pub fn cooling_down(&self, provider_id: &str, slot_id: &str) -> bool {
        let guard = self
            .providers
            .read()
            .unwrap_or_else(std::sync::PoisonError::into_inner);
        let Some(until) = guard
            .get(provider_id)
            .and_then(|p| p.cooldowns.get(slot_id))
            .copied()
        else {
            return false;
        };
        (self.clock)() < until
    }

    pub fn cooldown(&self, provider_id: &str, slot_id: &str, duration: Duration) {
        let mut guard = self
            .providers
            .write()
            .unwrap_or_else(std::sync::PoisonError::into_inner);
        let until = (self.clock)()
            + chrono::Duration::from_std(cooldown_duration(duration))
                .unwrap_or_else(|_| chrono::Duration::seconds(60));
        guard
            .entry(provider_id.to_owned())
            .or_default()
            .cooldowns
            .insert(slot_id.to_owned(), until);
    }

    pub fn end_cooldown(&self, provider_id: &str, slot_id: &str) {
        let mut guard = self
            .providers
            .write()
            .unwrap_or_else(std::sync::PoisonError::into_inner);
        if let Some(provider) = guard.get_mut(provider_id) {
            provider.cooldowns.remove(slot_id);
        }
    }

    pub fn record(&self, provider_id: &str, fact: AttemptRecord, probe: bool) {
        if !probe && fact.class == AttemptClass::Success {
            let guard = self
                .providers
                .read()
                .unwrap_or_else(std::sync::PoisonError::into_inner);
            let clean = guard.get(provider_id).is_none_or(|p| {
                p.failures == 0 && p.open_until.is_none() && p.cooldowns.is_empty()
            });
            if clean {
                return;
            }
        }
        let mut guard = self
            .providers
            .write()
            .unwrap_or_else(std::sync::PoisonError::into_inner);
        let now = (self.clock)();
        let provider = guard.entry(provider_id.to_owned()).or_default();
        if probe {
            provider.probing = false;
        }
        provider.cooldowns.retain(|_, until| now < *until);
        if fact.local_refusal && fact.class != AttemptClass::Success {
            return;
        }
        match fact.class {
            AttemptClass::Success => {
                provider.failures = 0;
                if provider.open_until.take().is_some() {
                    self.publish(provider_id, None);
                }
                return;
            }
            AttemptClass::RateLimit | AttemptClass::Other => return,
            AttemptClass::Ambiguous if !fact.has_interaction => return,
            AttemptClass::UpstreamServer
            | AttemptClass::Connect
            | AttemptClass::Timeout
            | AttemptClass::Protocol
            | AttemptClass::Ambiguous => {}
        }
        let open_delta = chrono::Duration::from_std(CIRCUIT_OPEN_FOR)
            .unwrap_or_else(|_| chrono::Duration::seconds(30));
        if probe {
            let until = now + open_delta;
            provider.open_until = Some(until);
            provider.failures = 0;
            self.publish(provider_id, Some(until));
            return;
        }
        let window_expired = provider
            .first_failure
            .is_none_or(|first| (now - first).to_std().is_ok_and(|d| d > CIRCUIT_WINDOW));
        if provider.failures == 0 || window_expired {
            provider.failures = 0;
            provider.first_failure = Some(now);
        }
        provider.failures += 1;
        if provider.failures >= CIRCUIT_FAILURES {
            let until = now + open_delta;
            provider.open_until = Some(until);
            provider.failures = 0;
            self.publish(provider_id, Some(until));
        }
    }

    pub fn claim(&self, provider_id: &str) -> (bool, bool) {
        {
            let guard = self
                .providers
                .read()
                .unwrap_or_else(std::sync::PoisonError::into_inner);
            if guard
                .get(provider_id)
                .is_none_or(|p| !p.probing && p.open_until.is_none())
            {
                return (false, true);
            }
        }
        let mut guard = self
            .providers
            .write()
            .unwrap_or_else(std::sync::PoisonError::into_inner);
        let provider = guard.entry(provider_id.to_owned()).or_default();
        let now = (self.clock)();
        if provider.probing || provider.open_until.is_some_and(|until| now < until) {
            return (false, false);
        }
        let probed = provider.open_until.is_some();
        if probed {
            provider.probing = true;
        }
        (probed, true)
    }

    pub fn release_probe(&self, provider_id: &str) {
        let mut guard = self
            .providers
            .write()
            .unwrap_or_else(std::sync::PoisonError::into_inner);
        if let Some(provider) = guard.get_mut(provider_id) {
            provider.probing = false;
        }
    }

    fn publish(&self, provider_id: &str, until: Option<DateTime<Utc>>) {
        let _ = self.changes_tx.try_send(CircuitChange {
            provider: provider_id.to_owned(),
            until,
        });
    }

    async fn take_changes_receiver(&self) -> Option<mpsc::Receiver<CircuitChange>> {
        self.changes_rx.lock().await.take()
    }
}

pub struct FleetMirror {
    open: RwLock<Option<HashMap<String, DateTime<Utc>>>>,
    cooldowns: RwLock<Option<HashMap<String, DateTime<Utc>>>>,
    cooldown_tx: mpsc::Sender<CooldownChange>,
    cooldown_rx: tokio::sync::Mutex<Option<mpsc::Receiver<CooldownChange>>>,
    synced: AtomicBool,
    clock: Clock,
}

impl FleetMirror {
    pub fn new(clock: Clock) -> Self {
        let (tx, rx) = mpsc::channel(64);
        Self {
            open: RwLock::new(None),
            cooldowns: RwLock::new(None),
            cooldown_tx: tx,
            cooldown_rx: tokio::sync::Mutex::new(Some(rx)),
            synced: AtomicBool::new(false),
            clock,
        }
    }

    pub fn marked(&self) -> bool {
        let guard = self
            .open
            .read()
            .unwrap_or_else(std::sync::PoisonError::into_inner);
        guard.as_ref().is_some_and(|map| !map.is_empty())
    }

    pub fn unhealthy(&self, provider_id: &str) -> bool {
        let guard = self
            .open
            .read()
            .unwrap_or_else(std::sync::PoisonError::into_inner);
        guard
            .as_ref()
            .and_then(|map| map.get(provider_id))
            .is_some_and(|&until| (self.clock)() < until)
    }

    pub fn mirroring_cooldowns(&self) -> bool {
        self.synced.load(Ordering::Acquire)
    }

    pub fn set_synced_for_test(&self, synced: bool) {
        self.synced.store(synced, Ordering::Release);
    }

    pub fn cooling(&self, scopes: &[&str]) -> bool {
        let guard = self
            .cooldowns
            .read()
            .unwrap_or_else(std::sync::PoisonError::into_inner);
        let Some(active) = guard.as_ref() else {
            return false;
        };
        if active.is_empty() {
            return false;
        }
        let now = (self.clock)();
        scopes
            .iter()
            .any(|scope| active.get(*scope).is_some_and(|&until| now < until))
    }

    pub fn publish_cooldown(&self, scope: &str, until: Option<DateTime<Utc>>) {
        if !self.synced.load(Ordering::Acquire) {
            return;
        }
        {
            let mut guard = self
                .cooldowns
                .write()
                .unwrap_or_else(std::sync::PoisonError::into_inner);
            let map = guard.get_or_insert_with(HashMap::new);
            match until {
                None => {
                    map.remove(scope);
                }
                Some(ts) => {
                    if map.get(scope).is_none_or(|&existing| ts > existing) {
                        map.insert(scope.to_owned(), ts);
                    }
                }
            }
        }
        let _ = self.cooldown_tx.try_send(CooldownChange {
            scope: scope.to_owned(),
            until,
        });
    }

    pub async fn poll(&self, shared: &State, timeout: Duration) {
        let now = (self.clock)();
        let Ok(Ok(open)) = tokio::time::timeout(timeout, shared.circuits(now)).await else {
            *self
                .open
                .write()
                .unwrap_or_else(std::sync::PoisonError::into_inner) = None;
            *self
                .cooldowns
                .write()
                .unwrap_or_else(std::sync::PoisonError::into_inner) = None;
            self.synced.store(false, Ordering::Release);
            return;
        };
        *self
            .open
            .write()
            .unwrap_or_else(std::sync::PoisonError::into_inner) = Some(open);
        if let Ok(Ok(active)) = tokio::time::timeout(timeout, shared.cooldowns(now)).await {
            *self
                .cooldowns
                .write()
                .unwrap_or_else(std::sync::PoisonError::into_inner) = Some(active);
            self.synced.store(true, Ordering::Release);
        } else {
            *self
                .cooldowns
                .write()
                .unwrap_or_else(std::sync::PoisonError::into_inner) = None;
            self.synced.store(false, Ordering::Release);
        }
    }

    pub async fn follow(
        &self,
        local: &CircuitTracker,
        shared: &State,
        timeout: Duration,
        mut shutdown: tokio::sync::watch::Receiver<bool>,
    ) {
        let Some(mut circuit_rx) = local.take_changes_receiver().await else {
            return;
        };
        let Some(mut cooldown_rx) = self.cooldown_rx.lock().await.take() else {
            return;
        };
        let mut ticker = tokio::time::interval(FLEET_POLL);
        self.poll(shared, timeout).await;
        loop {
            tokio::select! {
                _ = shutdown.changed() => break,
                Some(change) = circuit_rx.recv() => {
                    if let Ok(Err(err)) = tokio::time::timeout(timeout, shared.publish_circuit(&change.provider, change.until)).await {
                        warn!(provider_id = %change.provider, error = %err, "circuit transition not shared with the fleet");
                    }
                }
                Some(change) = cooldown_rx.recv() => {
                    if let Ok(Err(err)) = tokio::time::timeout(timeout, shared.publish_cooldown(&change.scope, change.until)).await {
                        warn!(scope = %change.scope, error = %err, "cooldown transition not shared with the fleet");
                    }
                }
                _ = ticker.tick() => {
                    self.poll(shared, timeout).await;
                }
            }
        }
    }
}
