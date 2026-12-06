pub mod consumer;
mod consumer_work;
mod facts;
mod http_completion;
pub mod persist;
pub mod protocol;
mod stream_client;

use std::collections::BTreeMap;
use std::future::Future;
use std::pin::Pin;
use std::time::Duration;

use chrono::{DateTime, Utc};
use sqlx::{Postgres, Transaction};
use uuid::Uuid;

use crate::completeness::process_name;
use crate::util::sha256::uuid_v5;

pub const CONSUMER_GROUP: &str = "olp:persistence";
pub const RECLAIM_IDLE: Duration = Duration::from_secs(30);
pub const BATCH_SIZE: usize = 100;

pub const ACK_DELETE_LUA: &str = "\
local acknowledged = redis.call(\"XACK\", KEYS[1], ARGV[1], ARGV[2])\n\
local deleted = redis.call(\"XDEL\", KEYS[1], ARGV[2])\n\
return { acknowledged, deleted }\n";

pub const CLAIM_REQUEST_METADATA_LUA: &str = "\
local page = redis.call(\n\
  \"XAUTOCLAIM\",\n\
  KEYS[1],\n\
  ARGV[1],\n\
  ARGV[2],\n\
  ARGV[3],\n\
  ARGV[4],\n\
  \"COUNT\",\n\
  ARGV[5]\n\
)\n\
\n\
if #page == 3 then\n\
  for _, deleted_id in ipairs(page[3]) do\n\
    redis.call(\"XADD\", KEYS[1], \"*\", \"deleted_pending_id\", deleted_id)\n\
  end\n\
end\n\
\n\
return page\n";

#[derive(Debug, Default, Clone, Copy, PartialEq, Eq)]
pub struct Activity {
    pub reclaimed: i64,
    pub recovered: i64,
    pub duplicates: i64,
    pub processed: i64,
}

impl Activity {
    pub const fn is_empty(&self) -> bool {
        self.reclaimed == 0 && self.recovered == 0 && self.duplicates == 0 && self.processed == 0
    }
}

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum PersistOutcome {
    Persisted,
    Duplicate,
    RejectedOutsideReplayWindow,
}

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum OwnerKind {
    Key,
    Group,
    Supply,
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct CostDelta {
    pub observed_at: DateTime<Utc>,
    pub cost: String,
    pub unpriced: i64,
    pub charge: String,
    pub uncharged: i64,
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct CostSnapshot {
    pub owner_kind: OwnerKind,
    pub owner_id: String,
    pub request_id: String,
    pub window: String,
    pub cost: String,
    pub charge: String,
    pub unpriced: i64,
    pub uncharged: i64,
}

#[derive(Debug, Clone)]
pub struct AggregateEvent {
    pub event_id: String,
    pub attempt_id: Option<String>,
    pub key_id: String,
    pub provider_id: Option<String>,
    pub route: String,
    pub labels: BTreeMap<String, String>,
    pub at: DateTime<Utc>,
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct Persisted {
    pub outcome: PersistOutcome,
    pub cost_snapshots: Vec<CostSnapshot>,
}

pub trait LedgerSink: Send + Sync {
    fn add_delta<'a>(
        &'a self,
        tx: &'a mut Transaction<'_, Postgres>,
        kind: OwnerKind,
        owner_id: &'a str,
        delta: &'a CostDelta,
    ) -> Pin<Box<dyn Future<Output = Result<Vec<CostSnapshot>, String>> + Send + 'a>>;

    fn add_end_user_delta<'a>(
        &'a self,
        tx: &'a mut Transaction<'_, Postgres>,
        api_key_id: &'a str,
        end_user_digest: &'a str,
        delta: &'a CostDelta,
    ) -> Pin<Box<dyn Future<Output = Result<Vec<CostSnapshot>, String>> + Send + 'a>>;

    fn add_aggregate_deltas<'a>(
        &'a self,
        tx: &'a mut Transaction<'_, Postgres>,
        event: &'a AggregateEvent,
    ) -> Pin<Box<dyn Future<Output = Result<Vec<CostSnapshot>, String>> + Send + 'a>>;
}

pub trait LimiterSink: Send + Sync {
    fn install_snapshots<'a>(
        &'a self,
        snapshots: &'a [CostSnapshot],
    ) -> Pin<Box<dyn Future<Output = Result<(), String>> + Send + 'a>>;
}

pub fn consumer_name(hostname: &str) -> String {
    let epoch = Uuid::now_v7();
    process_name(hostname, std::process::id(), epoch)
}

pub fn workflow_event_id(run_id: &str, request_id: &str) -> Result<Uuid, uuid::Error> {
    let run = Uuid::parse_str(run_id)?;
    let req = Uuid::parse_str(request_id)?;
    let name = format!("request:{req}");
    Ok(uuid_v5(run, name.as_bytes()))
}

pub use consumer::{Consumer, ConsumerPolicy, StreamClient};
pub use persist::{
    PersistError, UnpricedCause, classify_unpriced, complete_request_http_tx, persist_event,
    persist_event_tx, report_consumer_activity, sum_fact_charges,
};
pub use protocol::{
    AutoClaimPage, GroupProgress, PendingSummary, ProtocolError, StreamEntry,
    parse_auto_claim_reply, parse_group_progress, parse_pending_summary, parse_read_reply,
    parse_stream_id,
};
