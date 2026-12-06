use std::sync::Arc;

use olp_access::{AccessError, AccessServer, BoxFuture};
use olp_domain::problem::Problem;
use olp_platform::egress::IdentityHttpClient;
use olp_platform::secrets::{hash_password, random_token};
use sqlx::{Postgres, Transaction};
use tokio::sync::Semaphore;

use crate::keys::OverlapRecorder;

pub type BootstrapProvider = Arc<dyn Fn() -> Option<String> + Send + Sync>;

pub type PublishRuntimeFn = Arc<
    dyn for<'a> Fn(
            &'a mut Transaction<'_, Postgres>,
            &'a str,
        ) -> BoxFuture<'a, Result<(), AccessError>>
        + Send
        + Sync,
>;

pub struct PasswordGate {
    slots: Semaphore,
    dummy_hash: String,
}

impl PasswordGate {
    pub fn new() -> Self {
        let dummy_hash = hash_password(&random_token()).unwrap_or_default();
        Self {
            slots: Semaphore::new(4),
            dummy_hash,
        }
    }

    pub fn dummy_hash(&self) -> &str {
        &self.dummy_hash
    }

    pub async fn run<T, F>(&self, work: F) -> Result<T, AccessError>
    where
        T: Send + 'static,
        F: FnOnce() -> T + Send + 'static,
    {
        let Ok(permit) = self.slots.try_acquire() else {
            return Err(Problem::fail(
                429,
                "authentication_busy",
                "Authentication is busy. Try again shortly.",
            )
            .into());
        };
        let result = tokio::task::spawn_blocking(work)
            .await
            .map_err(|_| AccessError::Unexpected("password_task_failed"));
        drop(permit);
        result
    }
}

impl Default for PasswordGate {
    fn default() -> Self {
        Self::new()
    }
}

pub fn default_publish_runtime() -> PublishRuntimeFn {
    Arc::new(|tx, actor| {
        Box::pin(async move {
            olp_runtime::publish(tx, actor)
                .await
                .map_err(|_| AccessError::Unexpected("runtime_publish_failed"))?;
            Ok(())
        })
    })
}

#[derive(Clone)]
pub struct IdentityConfig {
    pub access: Arc<AccessServer>,
    pub identity_http: IdentityHttpClient,
    pub overlaps: Option<Arc<OverlapRecorder>>,
    pub bootstrap: Option<BootstrapProvider>,
    pub publish_runtime: Option<PublishRuntimeFn>,
    pub management_network_restricted: bool,
    pub response_cache_configured: bool,
}

impl IdentityConfig {
    pub fn new(access: Arc<AccessServer>, identity_http: IdentityHttpClient) -> Self {
        Self {
            access,
            identity_http,
            overlaps: None,
            bootstrap: None,
            publish_runtime: None,
            management_network_restricted: false,
            response_cache_configured: false,
        }
    }
}

#[derive(Clone)]
pub struct IdentityState {
    access: Arc<AccessServer>,
    identity_http: IdentityHttpClient,
    overlaps: Arc<OverlapRecorder>,
    bootstrap: BootstrapProvider,
    publish_runtime: PublishRuntimeFn,
    passwords: Arc<PasswordGate>,
    management_network_restricted: bool,
    response_cache_configured: bool,
}

impl IdentityState {
    pub fn new(cfg: IdentityConfig) -> Self {
        let overlaps = cfg
            .overlaps
            .unwrap_or_else(|| Arc::new(OverlapRecorder::new(cfg.access.pool().clone())));
        let bootstrap = cfg.bootstrap.unwrap_or_else(|| Arc::new(|| None));
        let publish_runtime = cfg.publish_runtime.unwrap_or_else(default_publish_runtime);
        Self {
            access: cfg.access,
            identity_http: cfg.identity_http,
            overlaps,
            bootstrap,
            publish_runtime,
            passwords: Arc::new(PasswordGate::new()),
            management_network_restricted: cfg.management_network_restricted,
            response_cache_configured: cfg.response_cache_configured,
        }
    }

    pub fn access(&self) -> &AccessServer {
        &self.access
    }

    pub fn access_arc(&self) -> Arc<AccessServer> {
        Arc::clone(&self.access)
    }

    pub fn identity_http(&self) -> &IdentityHttpClient {
        &self.identity_http
    }

    pub fn overlaps(&self) -> &Arc<OverlapRecorder> {
        &self.overlaps
    }

    pub fn bootstrap_token(&self) -> Option<String> {
        (self.bootstrap)()
    }

    pub async fn publish_runtime(
        &self,
        tx: &mut Transaction<'_, Postgres>,
        actor: &str,
    ) -> Result<(), AccessError> {
        (self.publish_runtime)(tx, actor).await
    }

    pub fn passwords(&self) -> &PasswordGate {
        &self.passwords
    }

    pub const fn management_network_restricted(&self) -> bool {
        self.management_network_restricted
    }

    pub const fn response_cache_configured(&self) -> bool {
        self.response_cache_configured
    }
}
