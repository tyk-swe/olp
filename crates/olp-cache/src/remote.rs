use std::future::Future;
use std::path::Path;
use std::pin::Pin;
use std::sync::Arc;
use std::sync::atomic::{AtomicU64, Ordering};
use std::time::{Duration, Instant};

use olp_platform::coordination::client::parse_ft_search_reply;
use olp_platform::coordination::{Client, CommandError, Config, SearchDocument};
use redis::{Cmd, Value};
use thiserror::Error;

const RECONNECT_DELAY: Duration = Duration::from_secs(1);
const REMOTE_POOL_SIZE: usize = 8;
const REMOTE_TIMEOUT: Duration = Duration::from_millis(250);

#[derive(Debug, Clone, PartialEq, Eq, Error)]
pub enum CacheError {
    #[error("response cache unavailable")]
    Unavailable,
    #[error("response cache entry excluded by storage policy")]
    NotStored,
    #[error("invalid response cache connection configuration")]
    InvalidConfig,
    #[error("{0}")]
    InvalidControl(String),
    #[error("{0}")]
    InvalidVector(&'static str),
    #[error("invalid purge scope")]
    InvalidPurgeScope,
}

#[derive(Debug, Clone)]
pub enum CmdArg {
    Text(String),
    Bytes(Vec<u8>),
}

impl From<String> for CmdArg {
    fn from(value: String) -> Self {
        Self::Text(value)
    }
}

impl From<&str> for CmdArg {
    fn from(value: &str) -> Self {
        Self::Text(value.to_owned())
    }
}

impl From<Vec<u8>> for CmdArg {
    fn from(value: Vec<u8>) -> Self {
        Self::Bytes(value)
    }
}

impl CmdArg {
    pub fn as_bytes(&self) -> &[u8] {
        match self {
            Self::Text(s) => s.as_bytes(),
            Self::Bytes(b) => b.as_slice(),
        }
    }

    pub fn as_str(&self) -> Option<&str> {
        match self {
            Self::Text(s) => Some(s.as_str()),
            Self::Bytes(b) => std::str::from_utf8(b).ok(),
        }
    }
}

pub type BoxFuture<'a, T> = Pin<Box<dyn Future<Output = T> + Send + 'a>>;

pub trait CacheCommander: Send + Sync {
    fn execute_args<'a>(&'a self, args: &'a [CmdArg])
    -> BoxFuture<'a, Result<Value, CommandError>>;
    fn search_args<'a>(
        &'a self,
        args: &'a [CmdArg],
    ) -> BoxFuture<'a, Result<Vec<SearchDocument>, CommandError>>;
}

#[derive(Clone)]
pub struct CoordinationCacheClient {
    client: Client,
}

impl CoordinationCacheClient {
    pub const fn new(client: Client) -> Self {
        Self { client }
    }

    pub const fn client(&self) -> &Client {
        &self.client
    }
}

impl CacheCommander for CoordinationCacheClient {
    fn execute_args<'a>(
        &'a self,
        args: &'a [CmdArg],
    ) -> BoxFuture<'a, Result<Value, CommandError>> {
        Box::pin(async move {
            let cmd = build_redis_cmd(args)?;
            self.client.execute(&cmd).await
        })
    }

    fn search_args<'a>(
        &'a self,
        args: &'a [CmdArg],
    ) -> BoxFuture<'a, Result<Vec<SearchDocument>, CommandError>> {
        Box::pin(async move {
            let mut cmd = redis::cmd("FT.SEARCH");
            for arg in args {
                match arg {
                    CmdArg::Text(s) => {
                        cmd.arg(s.as_str());
                    }
                    CmdArg::Bytes(b) => {
                        cmd.arg(b.as_slice());
                    }
                }
            }
            let raw: Value = self.client.execute(&cmd).await?;
            parse_ft_search_reply(&raw)
        })
    }
}

fn build_redis_cmd(args: &[CmdArg]) -> Result<Cmd, CommandError> {
    let Some((first, rest)) = args.split_first() else {
        return Err(CommandError::rejected("empty Valkey command"));
    };
    let name = first
        .as_str()
        .ok_or_else(|| CommandError::rejected("non-UTF8 Valkey command name"))?;
    let mut cmd = redis::cmd(name);
    for arg in rest {
        match arg {
            CmdArg::Text(s) => {
                cmd.arg(s.as_str());
            }
            CmdArg::Bytes(b) => {
                cmd.arg(b.as_slice());
            }
        }
    }
    Ok(cmd)
}

pub fn parse_server_run_id(info: &str) -> Option<&str> {
    info.lines()
        .find_map(|line| line.trim().strip_prefix("run_id:"))
        .filter(|id| !id.is_empty())
}

struct RemoteState {
    clients: Vec<Client>,
    retry_after: Option<Instant>,
    closed: bool,
}

pub struct Remote {
    config: Config,
    control: Option<Arc<dyn CacheCommander>>,
    fast_pool: std::sync::RwLock<Option<Arc<[Client]>>>,
    state: tokio::sync::Mutex<RemoteState>,
    next: AtomicU64,
}

impl Remote {
    pub fn new(
        url: &str,
        ca_file: Option<&Path>,
        control: Option<Arc<dyn CacheCommander>>,
    ) -> Result<Self, CacheError> {
        let config =
            Config::parse(url, ca_file, REMOTE_TIMEOUT).map_err(|_| CacheError::InvalidConfig)?;
        Ok(Self {
            config,
            control,
            fast_pool: std::sync::RwLock::new(None),
            state: tokio::sync::Mutex::new(RemoteState {
                clients: Vec::new(),
                retry_after: None,
                closed: false,
            }),
            next: AtomicU64::new(0),
        })
    }

    pub async fn close(&self) {
        let mut guard = self.state.lock().await;
        guard.closed = true;
        guard.clients.clear();
        *self
            .fast_pool
            .write()
            .unwrap_or_else(std::sync::PoisonError::into_inner) = None;
    }

    async fn connection(&self) -> Result<Client, CacheError> {
        {
            let fast = self
                .fast_pool
                .read()
                .unwrap_or_else(std::sync::PoisonError::into_inner);
            if let Some(pool) = fast.as_ref()
                && !pool.is_empty()
            {
                let idx = usize::try_from(
                    self.next.fetch_add(1, Ordering::Relaxed) % (pool.len() as u64),
                )
                .unwrap_or(0);
                return Ok(pool[idx].clone());
            }
        }
        let mut guard = self.state.lock().await;
        if guard.closed {
            return Err(CacheError::Unavailable);
        }
        if guard.clients.is_empty() {
            if guard
                .retry_after
                .is_some_and(|until| Instant::now() < until)
            {
                return Err(CacheError::Unavailable);
            }
            let Ok(first) = Client::open(&self.config).await else {
                guard.retry_after = Some(Instant::now() + RECONNECT_DELAY);
                return Err(CacheError::Unavailable);
            };
            if self.shares_server(&first).await {
                guard.retry_after = Some(Instant::now() + RECONNECT_DELAY);
                return Err(CacheError::Unavailable);
            }
            let mut pool = Vec::with_capacity(REMOTE_POOL_SIZE);
            pool.push(first);
            while pool.len() < REMOTE_POOL_SIZE {
                match Client::open(&self.config).await {
                    Ok(extra) => pool.push(extra),
                    Err(_) => break,
                }
            }
            let shared: Arc<[Client]> = Arc::from(pool.clone());
            *self
                .fast_pool
                .write()
                .unwrap_or_else(std::sync::PoisonError::into_inner) = Some(shared);
            guard.clients = pool;
        }
        let len = guard.clients.len();
        let idx =
            usize::try_from(self.next.fetch_add(1, Ordering::Relaxed) % (len as u64)).unwrap_or(0);
        Ok(guard.clients[idx].clone())
    }

    async fn shares_server(&self, candidate: &Client) -> bool {
        let Some(control) = &self.control else {
            return false;
        };
        let info_args = [CmdArg::from("INFO"), CmdArg::from("server")];
        let own = candidate.do_args(&["INFO", "server"]).await;
        let other = control.execute_args(&info_args).await;
        let (Ok(own_val), Ok(other_val)) = (own, other) else {
            return true;
        };
        let (Some(own_text), Some(other_text)) = (value_to_str(&own_val), value_to_str(&other_val))
        else {
            return true;
        };
        match (
            parse_server_run_id(&own_text),
            parse_server_run_id(&other_text),
        ) {
            (Some(a), Some(b)) => a == b,
            _ => true,
        }
    }
}

impl CacheCommander for Remote {
    fn execute_args<'a>(
        &'a self,
        args: &'a [CmdArg],
    ) -> BoxFuture<'a, Result<Value, CommandError>> {
        Box::pin(async move {
            let client = self
                .connection()
                .await
                .map_err(|_| CommandError::rejected("response cache unavailable"))?;
            let wrapper = CoordinationCacheClient::new(client);
            wrapper.execute_args(args).await
        })
    }

    fn search_args<'a>(
        &'a self,
        args: &'a [CmdArg],
    ) -> BoxFuture<'a, Result<Vec<SearchDocument>, CommandError>> {
        Box::pin(async move {
            let client = self
                .connection()
                .await
                .map_err(|_| CommandError::rejected("response cache unavailable"))?;
            let wrapper = CoordinationCacheClient::new(client);
            wrapper.search_args(args).await
        })
    }
}

fn value_to_str(value: &Value) -> Option<String> {
    match value {
        Value::SimpleString(s) => Some(s.clone()),
        Value::BulkString(b) => String::from_utf8(b.clone()).ok(),
        _ => None,
    }
}
