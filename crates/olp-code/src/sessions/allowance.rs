use std::collections::BTreeMap;
use std::future::Future;
use std::pin::Pin;
use std::sync::Arc;
use std::time::Duration as StdDuration;

use chrono::{DateTime, Duration, Utc};
use olp_connectors::{AuthMode, ConnectorKind};
use olp_domain::code::{Adapter, Allowance, AllowanceEvidence, Protocol};
use olp_platform::worker::{Outcome as WorkerOutcome, PassResult};
use olp_plugins::{HttpRequest, HttpTransport};
use olp_routing::Configuration;
use sqlx::PgPool;

use crate::adapter::{allowance_signal_for_profile, for_connection, qualified_profile_ids};
use crate::contract::{Account, Authorization, Dispatch};
use crate::plans::{MINIMAX_CN_PROFILE, MINIMAX_PROFILE};
use crate::sessions::SessionError;
pub use crate::sessions::allowance_codex::parse_codex_usage;
pub use crate::sessions::allowance_minimax::{
    MINIMAX_REMAINS_URL, MINIMAX_REMAINS_URL_CN, parse_minimax_remains,
};

pub const READ_FRESH_FOR: Duration = Duration::minutes(5);
pub const READ_EVERY: StdDuration = StdDuration::from_secs(15);
pub const READ_TIMEOUT: StdDuration = StdDuration::from_secs(30);
pub const READS_PER_PASS: i64 = 50;
pub const ALLOWANCE_LOCK_ID: i64 = 0x4f4c_505f_414c_5752;

pub const CODEX_USAGE_URL: &str = "https://chatgpt.com/backend-api/wham/usage";
pub const MAX_USAGE_BYTES: usize = 256 << 10;

const CODEX_USER_AGENT: &str = "codex_cli_rs/0.172.0 (Mac OS 26.5.2; arm64) Apple_Terminal/455";
const CODEX_ORIGINATOR: &str = "codex_cli_rs";
const MINIMAX_USER_AGENT: &str = "claude-cli/2.1.332 (external, cli)";

#[derive(Debug, Clone)]
pub struct DueAccount {
    pub account: Account,
    pub configuration: Configuration,
}

pub fn is_due(account: &Account, now: DateTime<Utc>) -> bool {
    if let Some(requested_at) = account.allowance_read_requested_at
        && account
            .allowance_read_at
            .is_none_or(|read_at| requested_at > read_at)
    {
        return true;
    }
    let cutoff = now - READ_FRESH_FOR;
    if account
        .allowance_read_at
        .is_some_and(|read_at| read_at > cutoff)
    {
        return false;
    }
    let Some(allowance) = &account.allowance else {
        return true;
    };
    !allowance
        .windows
        .iter()
        .any(|window| window.evidence == AllowanceEvidence::Active && window.observed_at > cutoff)
}

pub type BoxFuture<'a, T> = Pin<Box<dyn Future<Output = T> + Send + 'a>>;

pub trait AllowanceStore: Send + Sync {
    fn due_allowance_reads<'a>(
        &'a self,
        now: DateTime<Utc>,
        limit: i64,
        qualified_profile_ids: &'a [String],
    ) -> BoxFuture<'a, Result<Vec<DueAccount>, SessionError>>;

    fn observe_allowance<'a>(
        &'a self,
        account: &'a str,
        allowance: &'a Allowance,
    ) -> BoxFuture<'a, Result<(), SessionError>>;

    fn invalidate_active_allowance<'a>(
        &'a self,
        account: &'a str,
    ) -> BoxFuture<'a, Result<(), SessionError>>;

    fn complete_allowance_read<'a>(
        &'a self,
        account: &'a str,
        read_at: DateTime<Utc>,
    ) -> BoxFuture<'a, Result<(), SessionError>>;
}

pub trait AllowanceAuthorizer: Send + Sync {
    fn authorize_code<'a>(
        &'a self,
        cfg: &'a Configuration,
        account: &'a Account,
        dispatch: &'a Dispatch,
    ) -> BoxFuture<'a, Result<Authorization, SessionError>>;
}

pub trait AllowanceLocker: Send + Sync {
    fn try_acquire<'a>(
        &'a self,
        key: &'a str,
    ) -> BoxFuture<'a, Result<Option<LockGuard>, SessionError>>;
}

pub struct LockGuard {
    release: Option<Box<dyn FnOnce() + Send>>,
}

impl LockGuard {
    pub fn noop() -> Self {
        Self { release: None }
    }

    pub fn with_release(release: impl FnOnce() + Send + 'static) -> Self {
        Self {
            release: Some(Box::new(release)),
        }
    }
}

impl Drop for LockGuard {
    fn drop(&mut self) {
        if let Some(release) = self.release.take() {
            release();
        }
    }
}

pub struct PgAdvisoryLocker {
    pub pool: PgPool,
}

impl AllowanceLocker for PgAdvisoryLocker {
    fn try_acquire<'a>(
        &'a self,
        key: &'a str,
    ) -> BoxFuture<'a, Result<Option<LockGuard>, SessionError>> {
        let key_owned = key.to_owned();
        Box::pin(async move {
            let mut conn = self.pool.acquire().await?;
            let held: bool =
                sqlx::query_scalar("SELECT pg_try_advisory_lock(hashtextextended($1,$2))")
                    .bind(&key_owned)
                    .bind(ALLOWANCE_LOCK_ID)
                    .fetch_one(&mut *conn)
                    .await?;
            if !held {
                return Ok(None);
            }
            let pool = self.pool.clone();
            Ok(Some(LockGuard::with_release(move || {
                drop(conn);
                let unlock_key = key_owned;
                tokio::spawn(async move {
                    let _ = sqlx::query("SELECT pg_advisory_unlock(hashtextextended($1,$2))")
                        .bind(unlock_key)
                        .bind(ALLOWANCE_LOCK_ID)
                        .execute(&pool)
                        .await;
                });
            })))
        })
    }
}

pub struct AllowanceReader {
    pub store: Arc<dyn AllowanceStore>,
    pub authorizer: Arc<dyn AllowanceAuthorizer>,
    pub locker: Arc<dyn AllowanceLocker>,
    pub transport: Arc<dyn HttpTransport>,
    pub now_fn: Option<Arc<dyn Fn() -> DateTime<Utc> + Send + Sync>>,
}

impl AllowanceReader {
    fn now(&self) -> DateTime<Utc> {
        self.now_fn.as_ref().map_or_else(Utc::now, |clock| clock())
    }

    pub async fn pass(&self) -> PassResult {
        let profiles = qualified_profile_ids();
        let Ok(due) = self
            .store
            .due_allowance_reads(self.now(), READS_PER_PASS, &profiles)
            .await
        else {
            return PassResult::failure(false);
        };
        let mut progress = false;
        for entry in due {
            if !qualified_for_active_read(&entry.configuration) {
                continue;
            }
            let Ok(maybe_guard) = self.locker.try_acquire(&entry.account.id).await else {
                return PassResult::failure(progress);
            };
            let Some(_guard) = maybe_guard else {
                continue;
            };
            match self.read_account(&entry).await {
                Ok(wrote) => progress = progress || wrote,
                Err(_) => return PassResult::failure(progress),
            }
        }
        PassResult {
            outcome: WorkerOutcome::Success,
            progress,
        }
    }

    pub async fn read_account(&self, entry: &DueAccount) -> Result<bool, SessionError> {
        let now = self.now();
        if !is_due(&entry.account, now) {
            return Ok(false);
        }
        let Ok(kind) = entry.configuration.identity.kind.parse::<ConnectorKind>() else {
            return Ok(false);
        };
        let Ok(auth_mode) = entry.configuration.identity.auth_mode.parse::<AuthMode>() else {
            return Ok(false);
        };
        let Some(vendor) =
            for_connection(kind, auth_mode, &entry.configuration.identity.profile_id)
        else {
            return Ok(false);
        };
        let parsed = match vendor.adapter {
            Adapter::Codex => self.fetch_codex(entry, now).await,
            Adapter::MiniMaxPlan => self.fetch_minimax(entry, now).await,
            _ => return Ok(false),
        };
        if let Some(allowance) = parsed {
            self.store
                .observe_allowance(&entry.account.id, &allowance)
                .await?;
            self.store
                .complete_allowance_read(&entry.account.id, now)
                .await?;
            Ok(true)
        } else {
            self.store
                .invalidate_active_allowance(&entry.account.id)
                .await?;
            self.store
                .complete_allowance_read(&entry.account.id, now)
                .await?;
            Ok(false)
        }
    }

    async fn fetch_codex(&self, entry: &DueAccount, now: DateTime<Utc>) -> Option<Allowance> {
        let dispatch = Dispatch {
            adapter: Adapter::Codex,
            protocol: Protocol::Responses,
            client_path: "responses".to_owned(),
        };
        let auth = self
            .authorizer
            .authorize_code(&entry.configuration, &entry.account, &dispatch)
            .await
            .ok()?;
        let mut headers = auth.headers;
        headers.set("Accept", "application/json");
        headers.set("User-Agent", CODEX_USER_AGENT);
        headers.set("Originator", CODEX_ORIGINATOR);
        let body = self.fetch_json(CODEX_USAGE_URL, headers.into_map()).await?;
        parse_codex_usage(&body, now)
    }

    async fn fetch_minimax(&self, entry: &DueAccount, now: DateTime<Utc>) -> Option<Allowance> {
        let url = match entry.configuration.identity.profile_id.as_str() {
            MINIMAX_PROFILE => MINIMAX_REMAINS_URL,
            MINIMAX_CN_PROFILE => MINIMAX_REMAINS_URL_CN,
            _ => return None,
        };
        let dispatch = Dispatch {
            adapter: Adapter::MiniMaxPlan,
            protocol: Protocol::Messages,
            client_path: "v1/messages".to_owned(),
        };
        let auth = self
            .authorizer
            .authorize_code(&entry.configuration, &entry.account, &dispatch)
            .await
            .ok()?;
        auth.headers.get("Authorization")?;
        let mut headers = auth.headers;
        headers.set("Accept", "application/json");
        headers.set("User-Agent", MINIMAX_USER_AGENT);
        let body = self.fetch_json(url, headers.into_map()).await?;
        parse_minimax_remains(&body, &entry.account.models, now)
    }

    async fn fetch_json(
        &self,
        url: &str,
        headers: BTreeMap<String, Vec<String>>,
    ) -> Option<Vec<u8>> {
        let request = HttpRequest {
            method: "GET".to_owned(),
            url: url.to_owned(),
            header: headers,
            body: Vec::new(),
        };
        let response = self.transport.send(request).await.ok()?;
        if response.status != 200 || response.body.len() > MAX_USAGE_BYTES {
            return None;
        }
        Some(response.body)
    }
}

pub fn qualified_for_active_read(cfg: &Configuration) -> bool {
    let Ok(kind) = cfg.identity.kind.parse::<ConnectorKind>() else {
        return false;
    };
    let Ok(auth_mode) = cfg.identity.auth_mode.parse::<AuthMode>() else {
        return false;
    };
    allowance_signal_for_profile(kind, auth_mode, &cfg.identity.profile_id)
        .is_some_and(|info| info.active_qualified)
}
