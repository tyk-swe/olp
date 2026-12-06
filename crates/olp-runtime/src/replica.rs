use std::time::{Duration, Instant};

use chrono::{DateTime, Utc};
use sqlx::PgPool;

use crate::error::RuntimeError;

pub const POLL_INTERVAL: Duration = Duration::from_secs(5);
pub const AUTHORITY_STALE_AFTER: Duration = Duration::from_secs(60);

#[derive(Debug, Clone, Copy)]
struct WalCheckpoint {
    lsn: u64,
    at: Instant,
}

#[derive(Debug, Default)]
pub struct ReplicaProgress {
    pending: Vec<WalCheckpoint>,
    confirmed: Option<WalCheckpoint>,
}

impl ReplicaProgress {
    pub fn observe(
        &mut self,
        now: Instant,
        primary: u64,
        replay: u64,
    ) -> Result<Instant, RuntimeError> {
        if let Some(conf) = self.confirmed
            && (replay < conf.lsn || primary < conf.lsn)
        {
            return Err(RuntimeError::StaleAuthority);
        }
        if primary <= replay {
            self.confirmed = Some(WalCheckpoint {
                lsn: primary,
                at: now,
            });
        } else if self
            .pending
            .last()
            .is_none_or(|last| now.saturating_duration_since(last.at) >= POLL_INTERVAL)
        {
            self.pending.push(WalCheckpoint {
                lsn: primary,
                at: now,
            });
        }
        let mut remaining = Vec::with_capacity(self.pending.len());
        for checkpoint in self.pending.drain(..) {
            if checkpoint.lsn <= replay {
                if self.confirmed.is_none_or(|c| checkpoint.at > c.at) {
                    self.confirmed = Some(checkpoint);
                }
            } else if now.saturating_duration_since(checkpoint.at) <= AUTHORITY_STALE_AFTER {
                remaining.push(checkpoint);
            }
        }
        self.pending = remaining;
        let Some(confirmed) = self.confirmed else {
            return Err(RuntimeError::StaleAuthority);
        };
        if now.saturating_duration_since(confirmed.at) > AUTHORITY_STALE_AFTER {
            return Err(RuntimeError::StaleAuthority);
        }
        Ok(confirmed.at)
    }
}

pub fn parse_lsn(raw: &str) -> Result<u64, RuntimeError> {
    let Some((high_str, low_str)) = raw.split_once('/') else {
        return Err(RuntimeError::invalid("invalid PostgreSQL WAL position"));
    };
    if high_str.is_empty() || low_str.is_empty() {
        return Err(RuntimeError::invalid("invalid PostgreSQL WAL position"));
    }
    let high = u32::from_str_radix(high_str, 16)
        .map_err(|_| RuntimeError::invalid("invalid PostgreSQL WAL position"))?;
    let low = u32::from_str_radix(low_str, 16)
        .map_err(|_| RuntimeError::invalid("invalid PostgreSQL WAL position"))?;
    Ok((u64::from(high) << 32) | u64::from(low))
}

pub async fn authority_read_time(
    pool: &PgPool,
    read_pool: Option<&PgPool>,
    replica: &tokio::sync::Mutex<ReplicaProgress>,
) -> Result<(Instant, DateTime<Utc>), RuntimeError> {
    let at_mono = Instant::now();
    let at_utc = Utc::now();
    let Some(read) = read_pool else {
        return Ok((at_mono, at_utc));
    };
    let primary: String = sqlx::query_scalar("SELECT pg_current_wal_lsn()::text")
        .fetch_one(pool)
        .await?;
    let replay: String = sqlx::query_scalar(
        "SELECT CASE WHEN pg_is_in_recovery() THEN pg_last_wal_replay_lsn() ELSE pg_current_wal_lsn() END::text",
    )
    .fetch_one(read)
    .await?;
    let head = parse_lsn(&primary)?;
    let applied = parse_lsn(&replay)?;
    let confirmed_mono = {
        let mut guard = replica.lock().await;
        guard.observe(at_mono, head, applied)?
    };
    let lag = at_mono.saturating_duration_since(confirmed_mono);
    let confirmed_utc =
        at_utc - chrono::Duration::from_std(lag).unwrap_or_else(|_| chrono::Duration::zero());
    Ok((confirmed_mono, confirmed_utc))
}
