use std::future::Future;
use std::pin::Pin;
use std::time::Duration;

use olp_platform::coordination::{Client as ValkeyClient, CommandError};
use redis::Value;

use crate::completeness::RECOVERY_INTERVAL;

use super::{BATCH_SIZE, RECLAIM_IDLE};

pub(super) const CONSUMER_BLOCK_INTERVAL: Duration = Duration::from_secs(1);
pub(super) const CONSUMER_ACTIVE_RECOVERY_BLOCK: Duration = Duration::from_millis(10);
pub(super) const CONSUMER_OWN_PENDING_INTERVAL: Duration = Duration::from_secs(1);
pub(super) const CONSUMER_HEALTH_INTERVAL: Duration = Duration::from_secs(5);

#[derive(Debug, Clone, Copy)]
pub struct ConsumerPolicy {
    pub batch_size: usize,
    pub block_interval: Duration,
    pub active_recovery_block: Duration,
    pub own_pending_interval: Duration,
    pub reclaim_idle: Duration,
    pub recovery_interval: Duration,
    pub health_interval: Duration,
}

impl Default for ConsumerPolicy {
    fn default() -> Self {
        Self {
            batch_size: BATCH_SIZE,
            block_interval: CONSUMER_BLOCK_INTERVAL,
            active_recovery_block: CONSUMER_ACTIVE_RECOVERY_BLOCK,
            own_pending_interval: CONSUMER_OWN_PENDING_INTERVAL,
            reclaim_idle: RECLAIM_IDLE,
            recovery_interval: RECOVERY_INTERVAL,
            health_interval: CONSUMER_HEALTH_INTERVAL,
        }
    }
}

impl ConsumerPolicy {
    pub fn validate(&self, stream: &str, consumer: &str) -> Result<(), String> {
        if stream.trim().is_empty() {
            return Err("request metadata stream name is empty".to_owned());
        }
        if consumer.trim().is_empty() {
            return Err("request metadata consumer name is empty".to_owned());
        }
        if self.batch_size < 1 || self.batch_size > 1000 {
            return Err("request metadata batch size is out of range".to_owned());
        }
        if self.block_interval.is_zero()
            || self.active_recovery_block.is_zero()
            || self.own_pending_interval.is_zero()
            || self.recovery_interval.is_zero()
            || self.health_interval.is_zero()
        {
            return Err("request metadata consumer intervals must be positive".to_owned());
        }
        Ok(())
    }
}

pub type StreamReplyFuture<'a> = Pin<Box<dyn Future<Output = Result<Value, String>> + Send + 'a>>;

pub trait StreamClient: Send + Sync {
    fn do_args<'a>(&'a self, args: &'a [&'a str]) -> StreamReplyFuture<'a>;

    fn do_blocking<'a>(
        &'a self,
        args: &'a [&'a str],
        timeout: Option<Duration>,
    ) -> StreamReplyFuture<'a>;
}

impl StreamClient for ValkeyClient {
    fn do_args<'a>(&'a self, args: &'a [&'a str]) -> StreamReplyFuture<'a> {
        Box::pin(async move {
            self.do_args(args)
                .await
                .map_err(|err| command_error_text(&err))
        })
    }

    fn do_blocking<'a>(
        &'a self,
        args: &'a [&'a str],
        timeout: Option<Duration>,
    ) -> StreamReplyFuture<'a> {
        Box::pin(async move {
            self.do_blocking(args, timeout)
                .await
                .map_err(|err| command_error_text(&err))
        })
    }
}

fn command_error_text(err: &CommandError) -> String {
    use std::error::Error;
    err.source()
        .map_or_else(|| err.to_string(), ToString::to_string)
}
