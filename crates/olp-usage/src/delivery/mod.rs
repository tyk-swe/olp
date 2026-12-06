mod valkey;

pub use valkey::{StreamWriter, WriteBatchFuture, WriteFuture};

use std::sync::atomic::{AtomicBool, AtomicI64, Ordering};
use std::sync::{Arc, Mutex};
use std::time::{Duration, SystemTime, UNIX_EPOCH};

use chrono::{DateTime, Utc};
use olp_domain::ids;
use sqlx::PgPool;
use tokio::sync::{mpsc, watch};
use tokio::task::JoinHandle;
use tracing::{error, info, warn};

use crate::completeness::{
    LossCounters, Snapshot, SnapshotSource, check_budget_accounting, checkpoint_epoch,
    record_budget_loss,
};
use crate::event::validate::validate;
use crate::event::{Event, EventError, encode};

const STREAM_WRITE_TIMEOUT: Duration = Duration::from_secs(1);
const WRITER_RETRY_FLOOR: Duration = Duration::from_millis(25);
const WRITER_RETRY_CEILING: Duration = Duration::from_secs(5);
const WRITER_BATCH_LIMIT: usize = 64;
const BUDGET_HEALTH_CACHE_TTL_NS: i64 = 500_000_000;
const LOSS_REPORTER_INTERVAL: Duration = Duration::from_secs(1);

#[derive(Debug, thiserror::Error)]
pub enum DeliveryError {
    #[error("the bounded request metadata buffer is full")]
    Full,
    #[error("the request metadata stream writer is not running")]
    Closed,
    #[error("{0}")]
    InvalidEvent(#[from] EventError),
}

pub struct Delivery {
    pool: Option<PgPool>,
    instance: String,
    region: String,
    counters: Option<Arc<LossCounters>>,
    process_epoch: String,
    started_at: DateTime<Utc>,
    sender: Mutex<Option<mpsc::Sender<Event>>>,
    receiver: Mutex<Option<mpsc::Receiver<Event>>>,
    started: AtomicBool,
    closed: AtomicBool,
    healthy_until_ns: AtomicI64,
    accepted: AtomicI64,
    persisted: AtomicI64,
    dropped: AtomicI64,
    abandoned: AtomicI64,
    retrying: AtomicBool,
    unclean: AtomicBool,
    first_loss_ms: AtomicI64,
    last_loss_ms: AtomicI64,
}

impl Delivery {
    pub fn new(
        pool: Option<PgPool>,
        instance: impl Into<String>,
        region: impl Into<String>,
        capacity: usize,
        counters: Option<Arc<LossCounters>>,
    ) -> Arc<Self> {
        let (tx, rx) = mpsc::channel(capacity.max(1));
        Arc::new(Self {
            pool,
            instance: instance.into(),
            region: region.into(),
            counters,
            process_epoch: ids::new_uuid_v7(),
            started_at: Utc::now(),
            sender: Mutex::new(Some(tx)),
            receiver: Mutex::new(Some(rx)),
            started: AtomicBool::new(false),
            closed: AtomicBool::new(false),
            healthy_until_ns: AtomicI64::new(0),
            accepted: AtomicI64::new(0),
            persisted: AtomicI64::new(0),
            dropped: AtomicI64::new(0),
            abandoned: AtomicI64::new(0),
            retrying: AtomicBool::new(false),
            unclean: AtomicBool::new(false),
            first_loss_ms: AtomicI64::new(0),
            last_loss_ms: AtomicI64::new(0),
        })
    }

    pub fn emit(&self, event: Event) -> Result<(), DeliveryError> {
        if let Err(err) = validate(&event) {
            self.reject(&event.request_id, &err.to_string());
            return Err(DeliveryError::InvalidEvent(err));
        }
        self.enqueue(event)
    }

    pub fn reject(&self, request_id: &str, cause: &str) {
        self.count_loss(&self.dropped, 1);
        warn!(request_id, error = cause, "usage event dropped");
    }

    fn enqueue(&self, event: Event) -> Result<(), DeliveryError> {
        let guard = self
            .sender
            .lock()
            .unwrap_or_else(std::sync::PoisonError::into_inner);
        let Some(ref tx) = *guard else {
            self.count_loss(&self.dropped, 1);
            return Err(DeliveryError::Closed);
        };
        match tx.try_send(event) {
            Ok(()) => {
                self.accepted.fetch_add(1, Ordering::Relaxed);
                Ok(())
            }
            Err(mpsc::error::TrySendError::Full(_)) => {
                self.count_loss(&self.dropped, 1);
                Err(DeliveryError::Full)
            }
            Err(mpsc::error::TrySendError::Closed(_)) => {
                self.count_loss(&self.dropped, 1);
                Err(DeliveryError::Closed)
            }
        }
    }

    pub fn mark_unclean(&self) {
        self.unclean.store(true, Ordering::Relaxed);
    }

    pub fn close_intake(&self) {
        let mut guard = self
            .sender
            .lock()
            .unwrap_or_else(std::sync::PoisonError::into_inner);
        self.closed.store(true, Ordering::Release);
        *guard = None;
    }

    pub async fn check(&self) -> Result<(), crate::completeness::CompletenessError> {
        let degraded = self.dropped.load(Ordering::Relaxed) > 0
            || self.abandoned.load(Ordering::Relaxed) > 0
            || self.retrying.load(Ordering::Relaxed);
        if !degraded
            && self.started.load(Ordering::Acquire)
            && now_nanos() < self.healthy_until_ns.load(Ordering::Relaxed)
        {
            return Ok(());
        }
        if degraded {
            self.healthy_until_ns.store(0, Ordering::Relaxed);
        }
        let result = check_budget_accounting(self.pool.as_ref(), Some(self)).await;
        if result.is_ok()
            && self.started.load(Ordering::Acquire)
            && self.dropped.load(Ordering::Relaxed) == 0
            && self.abandoned.load(Ordering::Relaxed) == 0
            && !self.retrying.load(Ordering::Relaxed)
        {
            self.healthy_until_ns
                .store(now_nanos() + BUDGET_HEALTH_CACHE_TTL_NS, Ordering::Relaxed);
        } else {
            self.healthy_until_ns.store(0, Ordering::Relaxed);
        }
        result
    }

    pub async fn start<W: StreamWriter>(
        self: &Arc<Self>,
        writer: Arc<W>,
        stream: impl Into<String>,
    ) -> Result<DeliveryRun, crate::completeness::CompletenessError> {
        if let Some(ref pool) = self.pool {
            let _ = checkpoint_epoch(pool, &self.instance, &self.snapshot(), false).await?;
        }
        self.healthy_until_ns.store(0, Ordering::Relaxed);
        self.started.store(true, Ordering::Release);
        info!(gateway_instance = %self.instance, "request metadata gateway registered");

        let rx = self
            .receiver
            .lock()
            .unwrap_or_else(std::sync::PoisonError::into_inner)
            .take();
        let (stop_tx, stop_rx) = watch::channel(false);
        let stream_name = stream.into();
        let writer_delivery = Arc::clone(self);
        let writer_stop = stop_rx.clone();
        let writer_handle = tokio::spawn(async move {
            if let Some(rx) = rx {
                writer_delivery
                    .run_writer(rx, writer, &stream_name, writer_stop)
                    .await;
            }
        });
        let report_delivery = Arc::clone(self);
        let report_handle = tokio::spawn(async move {
            report_delivery.run_loss_reporter(stop_rx).await;
        });
        Ok(DeliveryRun {
            delivery: Arc::clone(self),
            writer_handle,
            report_handle,
            stop_tx,
        })
    }

    async fn run_writer<W: StreamWriter>(
        &self,
        mut rx: mpsc::Receiver<Event>,
        writer: Arc<W>,
        stream: &str,
        mut stop: watch::Receiver<bool>,
    ) {
        loop {
            let (batch, closed, cancelled) = self.next_batch(&mut rx, &mut stop).await;
            if cancelled {
                self.abandon_remaining(&mut rx, 0);
                return;
            }
            if batch.len() == 1 {
                if !self.write_one(&*writer, stream, &batch[0], &mut stop).await {
                    self.abandon_remaining(&mut rx, 1);
                    return;
                }
                self.persisted.fetch_add(1, Ordering::Relaxed);
            } else if batch.len() > 1 {
                let unwritten = self.write_batch(&*writer, stream, batch, &mut stop).await;
                if unwritten > 0 {
                    self.abandon_remaining(&mut rx, unwritten);
                    return;
                }
            }
            if closed {
                return;
            }
        }
    }

    async fn next_batch(
        &self,
        rx: &mut mpsc::Receiver<Event>,
        stop: &mut watch::Receiver<bool>,
    ) -> (Vec<Vec<u8>>, bool, bool) {
        loop {
            if *stop.borrow() {
                return (Vec::new(), false, true);
            }
            let event = tokio::select! {
                _ = stop.changed() => return (Vec::new(), false, true),
                item = rx.recv() => item,
            };
            let Some(first) = event else {
                return (Vec::new(), true, false);
            };
            let Ok(encoded) = encode(&first) else {
                error!("request metadata event could not be encoded");
                self.count_loss(&self.abandoned, 1);
                continue;
            };
            let mut batch = vec![encoded];
            let mut closed = false;
            while batch.len() < WRITER_BATCH_LIMIT {
                match rx.try_recv() {
                    Ok(ev) => match encode(&ev) {
                        Ok(payload) => batch.push(payload),
                        Err(err) => {
                            error!(error = %err, "request metadata event could not be encoded");
                            self.count_loss(&self.abandoned, 1);
                        }
                    },
                    Err(mpsc::error::TryRecvError::Empty) => break,
                    Err(mpsc::error::TryRecvError::Disconnected) => {
                        closed = true;
                        break;
                    }
                }
            }
            return (batch, closed, false);
        }
    }

    async fn write_one<W: StreamWriter>(
        &self,
        writer: &W,
        stream: &str,
        payload: &[u8],
        stop: &mut watch::Receiver<bool>,
    ) -> bool {
        let mut backoff = WRITER_RETRY_FLOOR;
        loop {
            let outcome = tokio::time::timeout(STREAM_WRITE_TIMEOUT, writer.xadd(stream, payload))
                .await
                .unwrap_or_else(|_| Err("stream write timeout".to_owned()));
            if outcome.is_ok() {
                self.retrying.store(false, Ordering::Relaxed);
                return true;
            }
            self.retrying.store(true, Ordering::Relaxed);
            self.healthy_until_ns.store(0, Ordering::Relaxed);
            warn!(error = ?outcome.err(), "request metadata stream write failed; retrying");
            tokio::select! {
                _ = stop.changed() => return false,
                () = tokio::time::sleep(backoff) => {}
            }
            backoff = (backoff * 2).min(WRITER_RETRY_CEILING);
        }
    }

    async fn write_batch<W: StreamWriter>(
        &self,
        writer: &W,
        stream: &str,
        mut remaining: Vec<Vec<u8>>,
        stop: &mut watch::Receiver<bool>,
    ) -> i64 {
        let mut backoff = WRITER_RETRY_FLOOR;
        while !remaining.is_empty() {
            let outcome =
                tokio::time::timeout(STREAM_WRITE_TIMEOUT, writer.xadd_batch(stream, &remaining))
                    .await
                    .unwrap_or_else(|_| Err("stream batch write timeout".to_owned()));
            if let Ok(replies) = outcome
                && replies.len() == remaining.len()
            {
                let mut failed = Vec::new();
                for (payload, reply) in remaining.into_iter().zip(replies) {
                    if reply.is_err() {
                        failed.push(payload);
                    } else {
                        self.persisted.fetch_add(1, Ordering::Relaxed);
                    }
                }
                if failed.is_empty() {
                    self.retrying.store(false, Ordering::Relaxed);
                    return 0;
                }
                remaining = failed;
            }
            self.retrying.store(true, Ordering::Relaxed);
            self.healthy_until_ns.store(0, Ordering::Relaxed);
            warn!(
                remaining = remaining.len(),
                "request metadata stream batch write failed; retrying"
            );
            tokio::select! {
                _ = stop.changed() => {
                    return i64::try_from(remaining.len()).unwrap_or(i64::MAX);
                }
                () = tokio::time::sleep(backoff) => {}
            }
            backoff = (backoff * 2).min(WRITER_RETRY_CEILING);
        }
        0
    }

    async fn run_loss_reporter(&self, mut stop: watch::Receiver<bool>) {
        let Some(ref pool) = self.pool else {
            let _ = stop.changed().await;
            return;
        };
        let mut interval = tokio::time::interval(LOSS_REPORTER_INTERVAL);
        interval.tick().await;
        loop {
            tokio::select! {
                _ = stop.changed() => {
                    let snap = self.snapshot();
                    let _ = checkpoint_epoch(pool, &self.instance, &snap, !snap.unclean).await;
                    return;
                }
                _ = interval.tick() => {
                    if let Err(err) = record_budget_loss(pool, self, &self.instance, self.counters.as_deref()).await {
                        warn!(error = %err, "request metadata loss could not be reported");
                    }
                }
            }
        }
    }

    fn abandon_remaining(&self, rx: &mut mpsc::Receiver<Event>, in_hand: i64) {
        self.close_intake();
        let mut count = in_hand;
        while rx.try_recv().is_ok() {
            count += 1;
        }
        self.count_loss(&self.abandoned, count);
    }

    fn count_loss(&self, counter: &AtomicI64, count: i64) {
        counter.fetch_add(count, Ordering::Relaxed);
        if count <= 0 {
            return;
        }
        self.healthy_until_ns.store(0, Ordering::Relaxed);
        let now_ms = Utc::now().timestamp_millis();
        let _ =
            self.first_loss_ms
                .compare_exchange(0, now_ms, Ordering::Relaxed, Ordering::Relaxed);
        self.last_loss_ms.store(now_ms, Ordering::Relaxed);
    }
}

impl SnapshotSource for Delivery {
    fn snapshot(&self) -> Snapshot {
        let persisted = self.persisted.load(Ordering::Relaxed);
        let abandoned = self.abandoned.load(Ordering::Relaxed);
        let accepted = self
            .accepted
            .load(Ordering::Relaxed)
            .max(persisted + abandoned);
        Snapshot {
            process_epoch: self.process_epoch.clone(),
            region: self.region.clone(),
            started_at: self.started_at,
            accepted,
            persisted,
            dropped: self.dropped.load(Ordering::Relaxed),
            abandoned,
            retrying: self.retrying.load(Ordering::Relaxed),
            unclean: self.unclean.load(Ordering::Relaxed),
            closed: self.closed.load(Ordering::Acquire),
            first_loss_at: loss_time(self.first_loss_ms.load(Ordering::Relaxed)),
            last_loss_at: loss_time(self.last_loss_ms.load(Ordering::Relaxed)),
        }
    }
}

pub struct DeliveryRun {
    delivery: Arc<Delivery>,
    writer_handle: JoinHandle<()>,
    report_handle: JoinHandle<()>,
    stop_tx: watch::Sender<bool>,
}

impl DeliveryRun {
    pub async fn drain(self, timeout: Duration) -> Result<(), String> {
        self.delivery.close_intake();
        let deadline = tokio::time::Instant::now() + timeout;
        if tokio::time::timeout_at(deadline, self.writer_handle)
            .await
            .is_err()
        {
            let _ = self.stop_tx.send(true);
            return Err("delivery writer drain timed out".to_owned());
        }
        let _ = self.stop_tx.send(true);
        if tokio::time::timeout_at(deadline, self.report_handle)
            .await
            .is_err()
        {
            return Err("delivery reporter drain timed out".to_owned());
        }
        Ok(())
    }
}

fn loss_time(ms: i64) -> Option<DateTime<Utc>> {
    (ms > 0)
        .then(|| DateTime::from_timestamp_millis(ms))
        .flatten()
}

fn now_nanos() -> i64 {
    SystemTime::now()
        .duration_since(UNIX_EPOCH)
        .map_or(0, |d| i64::try_from(d.as_nanos()).unwrap_or(i64::MAX))
}
