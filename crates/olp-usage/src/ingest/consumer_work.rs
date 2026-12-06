use std::time::Instant;

use chrono::{DateTime, Utc};
use redis::Value;
use tokio::sync::watch;
use tracing::{error, warn};

use crate::completeness::{Gap, report_consumer_health, report_gap_once};
use crate::event::lifecycle::{AccountingEvent, DecodeAccountingError};

use super::consumer::{ConsumerRunner, EntryOutcome, EntrySummary};
use super::persist::{PersistError, persist_event, report_consumer_activity};
use super::protocol::{
    StreamEntry, parse_group_progress, parse_pending_summary, parse_stream_id, value_as_string,
};
use super::stream_client::StreamClient;
use super::{Activity, CONSUMER_GROUP, PersistOutcome, Persisted};

impl<C: StreamClient> ConsumerRunner<C> {
    pub(super) async fn process_entries(
        &self,
        stop: &watch::Receiver<bool>,
        entries: &[StreamEntry],
    ) -> EntrySummary {
        let mut summary = EntrySummary::default();
        for entry in entries {
            if *stop.borrow() {
                summary.stopped = true;
                break;
            }
            match self.process_entry(entry).await {
                EntryOutcome::Retry => summary.retry = true,
                EntryOutcome::Completed => summary.completed += 1,
                EntryOutcome::Duplicate => {
                    summary.completed += 1;
                    summary.duplicates += 1;
                }
            }
        }
        summary
    }

    async fn process_entry(&self, entry: &StreamEntry) -> EntryOutcome {
        if let Some(ref deleted_id) = entry.deleted_pending_id {
            error!(stream_id = %deleted_id, "request metadata delivery disappeared from the stream");
            return self
                .finish_gap(
                    &entry.id,
                    "missing_stream_event",
                    &format!("request-metadata-stream:{deleted_id}:missing"),
                )
                .await;
        }
        let Some(ref payload) = entry.payload else {
            error!(stream_id = %entry.id, "request metadata stream event payload is missing");
            return self
                .finish_gap(
                    &entry.id,
                    "missing_stream_event",
                    &format!("request-metadata-stream:{}:missing", entry.id),
                )
                .await;
        };
        let accepted = match AccountingEvent::decode(payload) {
            Ok(ev) => ev,
            Err(DecodeAccountingError::UnsupportedVersion(v)) => {
                warn!(stream_id = %entry.id, version = v, "request metadata awaits a compatible consumer");
                return EntryOutcome::Retry;
            }
            Err(DecodeAccountingError::Invalid(inv)) => {
                error!(stream_id = %entry.id, error = %inv, "discarding permanently invalid request metadata event");
                return self
                    .finish_gap(
                        &entry.id,
                        "invalid_request_metadata_event",
                        &format!("request-metadata-event:{}:invalid", inv.event_id),
                    )
                    .await;
            }
            Err(DecodeAccountingError::Malformed(msg)) => {
                error!(stream_id = %entry.id, error = %msg, "discarding malformed request metadata stream event");
                return self
                    .finish_gap(
                        &entry.id,
                        "malformed_stream_event",
                        &format!("request-metadata-stream:{}:malformed", entry.id),
                    )
                    .await;
            }
        };
        match persist_event(&self.pool, &accepted, self.ledger.as_deref()).await {
            Ok(persisted) => self.settle(&entry.id, &persisted).await,
            Err(PersistError::InvalidEvent(err)) => {
                error!(stream_id = %entry.id, error = %err, "discarding permanently invalid request metadata event");
                self.finish_gap(
                    &entry.id,
                    "invalid_request_metadata_event",
                    &format!(
                        "request-metadata-event:{}:invalid",
                        accepted.event().event_id
                    ),
                )
                .await
            }
            Err(err) => {
                warn!(stream_id = %entry.id, error = %err, "request metadata persistence will retry");
                EntryOutcome::Retry
            }
        }
    }

    async fn settle(&self, stream_id: &str, result: &Persisted) -> EntryOutcome {
        if result.outcome == PersistOutcome::RejectedOutsideReplayWindow {
            warn!(
                stream_id,
                "request metadata event outside the replay window was recorded as a gap"
            );
        }
        if result.outcome == PersistOutcome::Persisted
            && let Some(ref limiter) = self.limiter
            && let Err(err) = limiter.install_snapshots(&result.cost_snapshots).await
        {
            warn!(stream_id, error = %err, "cost snapshot application failed; reconciliation will repair it");
        }
        if let Err(err) = self.acknowledge(stream_id).await {
            warn!(stream_id, error = %err, "request metadata delivery was not acknowledged");
            return EntryOutcome::Retry;
        }
        if result.outcome == PersistOutcome::Duplicate {
            EntryOutcome::Duplicate
        } else {
            EntryOutcome::Completed
        }
    }

    async fn finish_gap(&self, stream_id: &str, reason: &str, dedupe_key: &str) -> EntryOutcome {
        let now = Utc::now();
        let gap = Gap {
            gateway_instance: self.consumer.clone(),
            event_count: 1,
            reason: reason.to_owned(),
            first_observed_at: now,
            last_observed_at: now,
        };
        if let Err(err) = report_gap_once(&self.pool, &gap, dedupe_key).await {
            warn!(stream_id, error = %err, "request metadata gap persistence will retry");
            return EntryOutcome::Retry;
        }
        if let Err(err) = self.acknowledge(stream_id).await {
            warn!(stream_id, error = %err, "request metadata delivery was not acknowledged");
            return EntryOutcome::Retry;
        }
        EntryOutcome::Completed
    }

    pub(super) async fn report_activity(
        &mut self,
        summary: &EntrySummary,
        recovered: bool,
        flush_now: bool,
    ) {
        if summary.completed > 0 || summary.duplicates > 0 {
            self.pending_activity.duplicates += summary.duplicates;
            self.pending_activity.processed += summary.completed;
            if recovered {
                self.pending_activity.recovered += summary.completed;
            }
        }
        if !flush_now && Instant::now() < self.activity_due {
            return;
        }
        self.flush_activity().await;
    }

    pub(super) async fn flush_activity(&mut self) {
        if self.pending_activity.is_empty() {
            return;
        }
        if let Err(err) =
            report_consumer_activity(&self.pool, &self.region, self.pending_activity).await
        {
            warn!(error = %err, "request metadata consumer counters were not recorded");
            return;
        }
        self.pending_activity = Activity::default();
        self.activity_due = Instant::now() + self.policy.health_interval;
    }

    pub(super) async fn checkpoint_health(&mut self) -> Result<(), String> {
        let checked_at = Utc::now();
        let info_val = self
            .client
            .do_args(&["XINFO", "GROUPS", &self.stream])
            .await?;
        let mut progress = parse_group_progress(&info_val, CONSUMER_GROUP)
            .map_err(|err| err.to_string())?
            .ok_or_else(|| "consumer group disappeared".to_owned())?;
        if progress.includes_pending {
            let len_val = self.client.do_args(&["XLEN", &self.stream]).await?;
            let Value::Int(len) = len_val else {
                return Err("invalid XLEN reply".to_owned());
            };
            progress.entries = len.max(0);
        }
        let pending_val = self
            .client
            .do_args(&["XPENDING", &self.stream, CONSUMER_GROUP])
            .await
            .inspect_err(|err| {
                if err.contains("NOGROUP") {
                    self.group_lost = true;
                }
            })?;
        let pending = parse_pending_summary(&pending_val).map_err(|err| err.to_string())?;
        let lag = progress.lag(pending.count);
        let oldest_lagged = self
            .oldest_lagged_entry(&progress.last_delivered, lag)
            .await?;
        report_consumer_health(
            &self.pool,
            &self.region,
            pending.count,
            lag,
            pending.oldest,
            oldest_lagged,
            checked_at,
        )
        .await
        .map_err(|err| err.to_string())
    }

    async fn oldest_lagged_entry(
        &self,
        last_delivered: &str,
        lag: i64,
    ) -> Result<Option<DateTime<Utc>>, String> {
        if lag == 0 {
            return Ok(None);
        }
        let reply = if last_delivered.is_empty() {
            let count = lag.to_string();
            self.client
                .do_args(&["XREVRANGE", &self.stream, "+", "-", "COUNT", &count])
                .await?
        } else {
            let _ = parse_stream_id(last_delivered).map_err(|err| err.to_string())?;
            let start = if last_delivered == "0-0" {
                "-".to_owned()
            } else {
                format!("({last_delivered}")
            };
            self.client
                .do_args(&["XRANGE", &self.stream, &start, "+", "COUNT", "1"])
                .await?
        };
        let Value::Array(entries) = reply else {
            return Err("invalid lagged entries reply".to_owned());
        };
        let Some(Value::Array(oldest)) = entries.last() else {
            return Err("reported consumer lag has no entries".to_owned());
        };
        let id = oldest
            .first()
            .and_then(value_as_string)
            .ok_or_else(|| "invalid lagged entry id".to_owned())?;
        let (ms, _) = parse_stream_id(&id).map_err(|err| err.to_string())?;
        if ms > (1_u64 << 62) {
            return Err("lagged stream ID overflow".to_owned());
        }
        #[allow(clippy::cast_possible_wrap, reason = "bounded by 1<<62")]
        Ok(DateTime::from_timestamp_millis(ms as i64))
    }
}
