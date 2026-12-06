use std::sync::Arc;
use std::time::{Duration, Instant};

use chrono::Utc;
use olp_platform::coordination::LuaScript;
use redis::Value;
use sqlx::PgPool;
use tokio::sync::watch;
use tracing::warn;

use crate::completeness::{Gap, report_gap_once};

use super::protocol::{
    AutoClaimPage, StreamEntry, parse_auto_claim_reply, parse_read_reply, value_as_string,
};
pub use super::stream_client::{ConsumerPolicy, StreamClient, StreamReplyFuture};
use super::{
    ACK_DELETE_LUA, Activity, CLAIM_REQUEST_METADATA_LUA, CONSUMER_GROUP, LedgerSink, LimiterSink,
};

const CONSUMER_RETRY_FLOOR: Duration = Duration::from_millis(100);
const CONSUMER_RETRY_CEILING: Duration = Duration::from_secs(5);
const CONSUMER_RESPONSE_MARGIN: Duration = Duration::from_secs(1);
const CONSUMER_COMMAND_TIMEOUT: Duration = Duration::from_secs(5);

pub struct Consumer<C: StreamClient> {
    pub pool: PgPool,
    pub client: Arc<C>,
    pub stream: String,
    pub name: String,
    pub region: String,
    pub ledger: Option<Arc<dyn LedgerSink>>,
    pub limiter: Option<Arc<dyn LimiterSink>>,
    pub policy: ConsumerPolicy,
}

impl<C: StreamClient> Consumer<C> {
    pub async fn run(self, mut stop: watch::Receiver<bool>) -> Result<(), String> {
        self.policy.validate(&self.stream, &self.name)?;
        let claim_script = LuaScript::new(CLAIM_REQUEST_METADATA_LUA);
        let ack_script = LuaScript::new(ACK_DELETE_LUA);
        let mut runner = ConsumerRunner {
            pool: self.pool,
            client: self.client,
            stream: self.stream,
            consumer: self.name,
            region: self.region,
            ledger: self.ledger,
            limiter: self.limiter,
            policy: self.policy,
            claim_sha: claim_script.sha1().to_owned(),
            ack_sha: ack_script.sha1().to_owned(),
            group_lost: false,
            pending_activity: Activity::default(),
            activity_due: Instant::now(),
        };
        runner.drive(&mut stop).await;
        runner.flush_activity().await;
        Ok(())
    }
}

pub(super) struct ConsumerRunner<C: StreamClient> {
    pub(super) pool: PgPool,
    pub(super) client: Arc<C>,
    pub(super) stream: String,
    pub(super) consumer: String,
    pub(super) region: String,
    pub(super) ledger: Option<Arc<dyn LedgerSink>>,
    pub(super) limiter: Option<Arc<dyn LimiterSink>>,
    pub(super) policy: ConsumerPolicy,
    claim_sha: String,
    ack_sha: String,
    pub(super) group_lost: bool,
    pub(super) pending_activity: Activity,
    pub(super) activity_due: Instant,
}

#[derive(Default)]
pub(super) struct EntrySummary {
    pub completed: i64,
    pub duplicates: i64,
    pub retry: bool,
    pub stopped: bool,
}

struct RecoveryPass {
    cursor: String,
    due: Instant,
    more: bool,
    retry: bool,
}

#[derive(Clone, Copy)]
pub(super) enum EntryOutcome {
    Retry,
    Completed,
    Duplicate,
}

impl<C: StreamClient> ConsumerRunner<C> {
    async fn drive(&mut self, stop: &mut watch::Receiver<bool>) {
        let mut own_start = "0-0".to_owned();
        let mut stale_start = "0-0".to_owned();
        let now = Instant::now();
        let mut own_due = now;
        let mut stale_due = now;
        let mut health_due = now;
        let mut retry_delay = CONSUMER_RETRY_FLOOR;
        let mut created = false;

        loop {
            if *stop.borrow() {
                return;
            }
            if self.group_lost {
                created = false;
                self.group_lost = false;
            }
            if !created {
                if let Err(err) = self.create_group().await {
                    warn!(error = %err, "request metadata consumer group is unavailable");
                    if wait_retry(stop, retry_delay).await {
                        return;
                    }
                    retry_delay = (retry_delay * 2).min(CONSUMER_RETRY_CEILING);
                    continue;
                }
                created = true;
                retry_delay = CONSUMER_RETRY_FLOOR;
            }
            let (recovery_active, cycle_retry) = self
                .run_recovery_and_health(
                    stop,
                    &mut own_start,
                    &mut own_due,
                    &mut stale_start,
                    &mut stale_due,
                    &mut health_due,
                )
                .await;
            if *stop.borrow() {
                return;
            }
            if cycle_retry {
                if wait_retry(stop, retry_delay).await {
                    return;
                }
                retry_delay = (retry_delay * 2).min(CONSUMER_RETRY_CEILING);
            } else {
                retry_delay = CONSUMER_RETRY_FLOOR;
            }
            let block = if recovery_active {
                self.policy.active_recovery_block
            } else {
                self.policy.block_interval
            };
            if self
                .settle_new(stop, &mut own_start, &mut own_due, block, &mut retry_delay)
                .await
            {
                return;
            }
        }
    }

    async fn run_recovery_and_health(
        &mut self,
        stop: &watch::Receiver<bool>,
        own_start: &mut String,
        own_due: &mut Instant,
        stale_start: &mut String,
        stale_due: &mut Instant,
        health_due: &mut Instant,
    ) -> (bool, bool) {
        let mut recovery_active = false;
        let mut cycle_retry = false;
        if Instant::now() >= *own_due {
            let pass = self.drain_own_pending(stop, own_start).await;
            *own_start = pass.cursor;
            *own_due = pass.due;
            recovery_active |= pass.more;
            cycle_retry |= pass.retry;
        }
        if *stop.borrow() {
            return (recovery_active, cycle_retry);
        }
        if Instant::now() >= *stale_due {
            let pass = self.reclaim_stale(stop, stale_start).await;
            *stale_start = pass.cursor;
            *stale_due = pass.due;
            recovery_active |= pass.more;
            cycle_retry |= pass.retry;
        }
        if *stop.borrow() {
            return (recovery_active, cycle_retry);
        }
        if Instant::now() >= *health_due {
            if let Err(err) = self.checkpoint_health().await {
                warn!(error = %err, "request metadata consumer health was not recorded");
                cycle_retry = true;
            }
            *health_due = Instant::now() + self.policy.health_interval;
        }
        (recovery_active, cycle_retry)
    }

    async fn create_group(&self) -> Result<(), String> {
        let reply = tokio::time::timeout(
            CONSUMER_COMMAND_TIMEOUT,
            self.client.do_args(&[
                "XGROUP",
                "CREATE",
                &self.stream,
                CONSUMER_GROUP,
                "0",
                "MKSTREAM",
            ]),
        )
        .await
        .map_err(|_| "XGROUP CREATE timed out".to_owned())?;
        match reply {
            Ok(val) if value_as_string(&val).as_deref() == Some("OK") => Ok(()),
            Ok(_) => Err("invalid consumer group creation reply".to_owned()),
            Err(err) if err.contains("BUSYGROUP") => Ok(()),
            Err(err) => Err(err),
        }
    }

    async fn read_group(
        &mut self,
        id: &str,
        block: Option<Duration>,
    ) -> Result<Vec<StreamEntry>, String> {
        let count = self.policy.batch_size.to_string();
        let reply = if let Some(block_dur) = block {
            let block_ms = block_dur.as_millis().to_string();
            let args = [
                "XREADGROUP",
                "GROUP",
                CONSUMER_GROUP,
                &self.consumer,
                "COUNT",
                &count,
                "BLOCK",
                &block_ms,
                "STREAMS",
                &self.stream,
                id,
            ];
            self.client
                .do_blocking(&args, Some(block_dur + CONSUMER_RESPONSE_MARGIN))
                .await
        } else {
            let args = [
                "XREADGROUP",
                "GROUP",
                CONSUMER_GROUP,
                &self.consumer,
                "COUNT",
                &count,
                "STREAMS",
                &self.stream,
                id,
            ];
            tokio::time::timeout(CONSUMER_COMMAND_TIMEOUT, self.client.do_args(&args))
                .await
                .map_err(|_| "XREADGROUP timed out".to_owned())?
        };
        let value = match reply {
            Ok(v) => v,
            Err(err) => {
                if err.contains("NOGROUP") {
                    self.group_lost = true;
                }
                return Err(err);
            }
        };
        parse_read_reply(&value, &self.stream, self.policy.batch_size)
            .map_err(|err| err.to_string())
    }

    async fn eval_script(&self, sha: &str, source: &str, args: &[&str]) -> Result<Value, String> {
        let mut cached = Vec::with_capacity(args.len() + 3);
        cached.extend_from_slice(&["EVALSHA", sha, "1"]);
        cached.extend_from_slice(args);
        let res = tokio::time::timeout(CONSUMER_COMMAND_TIMEOUT, self.client.do_args(&cached))
            .await
            .map_err(|_| "EVALSHA timed out".to_owned())?;
        match res {
            Err(err) if err.contains("NOSCRIPT") => {
                let mut uncached = Vec::with_capacity(args.len() + 3);
                uncached.extend_from_slice(&["EVAL", source, "1"]);
                uncached.extend_from_slice(args);
                tokio::time::timeout(CONSUMER_COMMAND_TIMEOUT, self.client.do_args(&uncached))
                    .await
                    .map_err(|_| "EVAL timed out".to_owned())?
            }
            other => other,
        }
    }

    async fn auto_claim(&mut self, start: &str) -> Result<AutoClaimPage, String> {
        let idle = self.policy.reclaim_idle.as_millis().to_string();
        let count = self.policy.batch_size.to_string();
        let args = [
            self.stream.as_str(),
            CONSUMER_GROUP,
            self.consumer.as_str(),
            idle.as_str(),
            start,
            count.as_str(),
        ];
        let res = self
            .eval_script(&self.claim_sha, CLAIM_REQUEST_METADATA_LUA, &args)
            .await;
        let value = match res {
            Ok(v) => v,
            Err(err) => {
                if err.contains("NOGROUP") {
                    self.group_lost = true;
                }
                return Err(err);
            }
        };
        parse_auto_claim_reply(&value, self.policy.batch_size).map_err(|err| err.to_string())
    }

    pub(super) async fn acknowledge(&self, id: &str) -> Result<(), String> {
        let reply = self
            .eval_script(
                &self.ack_sha,
                ACK_DELETE_LUA,
                &[self.stream.as_str(), CONSUMER_GROUP, id],
            )
            .await?;
        let Value::Array(counts) = reply else {
            return Err("invalid stream acknowledgement reply".to_owned());
        };
        if counts.len() != 2
            || counts
                .iter()
                .any(|v| !matches!(v, Value::Int(n) if (0..=1).contains(n)))
        {
            return Err("invalid stream acknowledgement reply".to_owned());
        }
        Ok(())
    }

    async fn drain_own_pending(
        &mut self,
        stop: &watch::Receiver<bool>,
        start: &str,
    ) -> RecoveryPass {
        let entries = match self.read_group(start, None).await {
            Ok(e) => e,
            Err(err) => {
                warn!(error = %err, "request metadata pending replay failed");
                return RecoveryPass {
                    cursor: start.to_owned(),
                    due: Instant::now() + self.policy.own_pending_interval,
                    more: false,
                    retry: true,
                };
            }
        };
        let len = entries.len();
        let last_id = entries.last().map(|e| e.id.clone());
        let summary = self.process_entries(stop, &entries).await;
        self.report_activity(&summary, true, len < self.policy.batch_size)
            .await;
        if len == self.policy.batch_size
            && let Some(cursor) = last_id
        {
            return RecoveryPass {
                cursor,
                due: Instant::now(),
                more: true,
                retry: summary.retry,
            };
        }
        RecoveryPass {
            cursor: "0-0".to_owned(),
            due: Instant::now() + self.policy.own_pending_interval,
            more: false,
            retry: summary.retry,
        }
    }

    async fn reclaim_stale(&mut self, stop: &watch::Receiver<bool>, start: &str) -> RecoveryPass {
        let page = match self.auto_claim(start).await {
            Ok(p) => p,
            Err(err) => {
                warn!(error = %err, "request metadata reclaim failed");
                return RecoveryPass {
                    cursor: start.to_owned(),
                    due: Instant::now() + self.policy.recovery_interval,
                    more: false,
                    retry: true,
                };
            }
        };
        for id in &page.deleted_ids {
            let now = Utc::now();
            let gap = Gap {
                gateway_instance: self.consumer.clone(),
                event_count: 1,
                reason: "missing_stream_event".to_owned(),
                first_observed_at: now,
                last_observed_at: now,
            };
            let key = format!("request-metadata-stream:{id}:missing");
            if let Err(err) = report_gap_once(&self.pool, &gap, &key).await {
                warn!(error = %err, "missing request metadata deliveries were not recorded");
                return RecoveryPass {
                    cursor: start.to_owned(),
                    due: Instant::now() + self.policy.recovery_interval,
                    more: false,
                    retry: true,
                };
            }
        }
        self.pending_activity.reclaimed += i64::try_from(page.entries.len()).unwrap_or(0);
        let summary = self.process_entries(stop, &page.entries).await;
        let more = page.next_start != "0-0";
        self.report_activity(&summary, true, !more).await;
        RecoveryPass {
            cursor: page.next_start,
            due: if more {
                Instant::now()
            } else {
                Instant::now() + self.policy.recovery_interval
            },
            more,
            retry: summary.retry,
        }
    }

    async fn settle_new(
        &mut self,
        stop: &mut watch::Receiver<bool>,
        own_start: &mut String,
        own_due: &mut Instant,
        block: Duration,
        retry_delay: &mut Duration,
    ) -> bool {
        let entries = match self.read_group(">", Some(block)).await {
            Ok(e) => e,
            Err(err) => {
                if *stop.borrow() {
                    return true;
                }
                warn!(error = %err, "request metadata stream read failed");
                if wait_retry(stop, *retry_delay).await {
                    return true;
                }
                *retry_delay = (*retry_delay * 2).min(CONSUMER_RETRY_CEILING);
                return false;
            }
        };
        let len = entries.len();
        let summary = self.process_entries(stop, &entries).await;
        self.report_activity(&summary, false, len < self.policy.batch_size)
            .await;
        if summary.stopped {
            return true;
        }
        if summary.retry {
            "0-0".clone_into(own_start);
            *own_due = Instant::now() + *retry_delay;
            if wait_retry(stop, *retry_delay).await {
                return true;
            }
            *retry_delay = (*retry_delay * 2).min(CONSUMER_RETRY_CEILING);
        }
        false
    }
}

async fn wait_retry(stop: &mut watch::Receiver<bool>, delay: Duration) -> bool {
    tokio::select! {
        _ = stop.changed() => true,
        () = tokio::time::sleep(delay) => false,
    }
}
