use std::collections::HashMap;
use std::future::Future;
use std::sync::Mutex;
use std::time::Duration;

use chrono::{DateTime, Utc};
use olp_domain::authority::SecretOverlap;
use serde::Serialize;
use sqlx::PgPool;

const OBSERVATION_INTERVAL: Duration = Duration::from_secs(1);
const OBSERVATION_WRITE_TIMEOUT: Duration = Duration::from_secs(1);

const RECORD_OVERLAP_USE: &str = "\
UPDATE olp.api_key_overlaps o SET last_observed_use = sample.at \
 FROM jsonb_to_recordset($1::jsonb) AS sample(key_id uuid, lookup_id text, at timestamptz) \
 JOIN olp.api_keys k ON k.id = sample.key_id \
 WHERE o.api_key_id = k.id AND o.lookup_id = sample.lookup_id AND k.revoked_at IS NULL \
   AND LEAST(o.expires_at, k.expires_at) > clock_timestamp() \
   AND sample.at < LEAST(o.expires_at, k.expires_at) \
   AND (o.last_observed_use IS NULL OR o.last_observed_use < sample.at)";

const RECORD_OVERLAP_FAILURE: &str = "\
UPDATE olp.api_key_overlaps o SET last_recording_error_at = sample.at \
 FROM jsonb_to_recordset($1::jsonb) AS sample(key_id uuid, lookup_id text, at timestamptz) \
 JOIN olp.api_keys k ON k.id = sample.key_id \
 WHERE o.api_key_id = k.id AND o.lookup_id = sample.lookup_id AND k.revoked_at IS NULL \
   AND LEAST(o.expires_at, k.expires_at) > clock_timestamp() \
   AND sample.at < LEAST(o.expires_at, k.expires_at) \
   AND (o.last_recording_error_at IS NULL OR o.last_recording_error_at < sample.at)";

#[derive(Debug, Clone, PartialEq, Eq, Hash)]
struct OverlapId {
    key_id: String,
    lookup_id: String,
}

#[derive(Debug, Clone)]
struct OverlapObservation {
    id: OverlapId,
    at: DateTime<Utc>,
    expires_at: DateTime<Utc>,
}

#[derive(Serialize)]
struct OverlapSample<'a> {
    key_id: &'a str,
    lookup_id: &'a str,
    at: DateTime<Utc>,
}

#[derive(Default)]
struct RecorderState {
    pending: HashMap<OverlapId, OverlapObservation>,
    failed: HashMap<OverlapId, OverlapObservation>,
}

pub struct OverlapRecorder {
    pool: PgPool,
    state: Mutex<RecorderState>,
}

impl OverlapRecorder {
    pub fn new(pool: PgPool) -> Self {
        Self {
            pool,
            state: Mutex::new(RecorderState::default()),
        }
    }

    pub fn observe(&self, key_id: &str, overlap: SecretOverlap, at: DateTime<Utc>) {
        let id = OverlapId {
            key_id: key_id.to_owned(),
            lookup_id: overlap.lookup_id,
        };
        let item = OverlapObservation {
            id,
            at,
            expires_at: overlap.expires_at,
        };
        if let Ok(mut guard) = self.state.lock() {
            keep_latest(&mut guard.pending, item);
        }
    }

    pub async fn run(&self, shutdown: impl Future<Output = ()> + Send) {
        let mut ticker = tokio::time::interval(OBSERVATION_INTERVAL);
        ticker.set_missed_tick_behavior(tokio::time::MissedTickBehavior::Delay);
        tokio::pin!(shutdown);
        loop {
            tokio::select! {
                () = &mut shutdown => return,
                _ = ticker.tick() => {
                    self.flush().await;
                }
            }
        }
    }

    pub async fn flush(&self) {
        let pending = self.take_pending();
        if let Err(err) = self.write_samples(RECORD_OVERLAP_USE, &pending).await {
            tracing::warn!(cause = err, "API key overlap observation write failed");
            self.mark_failed(pending);
        }
        let failed = self.failure_batch();
        if let Err(err) = self.write_samples(RECORD_OVERLAP_FAILURE, &failed).await {
            tracing::warn!(cause = err, "API key overlap recording health write failed");
            return;
        }
        if let Ok(mut guard) = self.state.lock() {
            guard.failed.clear();
        }
    }

    pub fn pending_failures(&self, key_id: &str) -> HashMap<String, DateTime<Utc>> {
        let Ok(guard) = self.state.lock() else {
            return HashMap::new();
        };
        guard
            .failed
            .iter()
            .filter(|(id, _)| id.key_id == key_id)
            .map(|(id, item)| (id.lookup_id.clone(), item.at))
            .collect()
    }

    fn take_pending(&self) -> Vec<OverlapObservation> {
        let Ok(mut guard) = self.state.lock() else {
            return Vec::new();
        };
        std::mem::take(&mut guard.pending).into_values().collect()
    }

    fn mark_failed(&self, items: Vec<OverlapObservation>) {
        if let Ok(mut guard) = self.state.lock() {
            for item in items {
                keep_latest(&mut guard.failed, item);
            }
        }
    }

    fn failure_batch(&self) -> Vec<OverlapObservation> {
        let Ok(mut guard) = self.state.lock() else {
            return Vec::new();
        };
        let now = Utc::now();
        guard.failed.retain(|_, item| item.expires_at > now);
        guard.failed.values().cloned().collect()
    }

    async fn write_samples(
        &self,
        statement: &'static str,
        items: &[OverlapObservation],
    ) -> Result<(), &'static str> {
        if items.is_empty() {
            return Ok(());
        }
        let samples: Vec<OverlapSample<'_>> = items
            .iter()
            .map(|item| OverlapSample {
                key_id: &item.id.key_id,
                lookup_id: &item.id.lookup_id,
                at: item.at,
            })
            .collect();
        let payload = serde_json::to_value(&samples).map_err(|_| "encode_error")?;
        let exec = sqlx::query(statement).bind(payload).execute(&self.pool);
        match tokio::time::timeout(OBSERVATION_WRITE_TIMEOUT, exec).await {
            Ok(Ok(_)) => Ok(()),
            Ok(Err(_)) => Err("store_error"),
            Err(_) => Err("timeout"),
        }
    }
}

fn keep_latest(dst: &mut HashMap<OverlapId, OverlapObservation>, item: OverlapObservation) {
    match dst.get(&item.id) {
        Some(existing) if existing.at >= item.at => {}
        _ => {
            dst.insert(item.id.clone(), item);
        }
    }
}
