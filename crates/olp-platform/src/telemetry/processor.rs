use std::future::Future;
use std::pin::Pin;
use std::sync::Arc;
use std::sync::atomic::{AtomicBool, AtomicU64, AtomicUsize, Ordering};
use std::time::Duration;

use opentelemetry::{Context, KeyValue};
use opentelemetry_sdk::Resource;
use opentelemetry_sdk::error::{OTelSdkError, OTelSdkResult};
use opentelemetry_sdk::trace::{Span, SpanData, SpanProcessor};

use super::otlp::{EXPORT_TIMEOUT, OtlpJsonExporter};

pub const EXPORT_QUEUE_CAPACITY: usize = 2048;
pub const EXPORT_BATCH_SIZE: usize = 256;
pub const EXPORT_SCHEDULE_DELAY: Duration = Duration::from_millis(200);

#[derive(Debug, Clone, Copy, Default, PartialEq, Eq)]
pub struct DroppedCounts {
    pub queue_full: u64,
    pub export_error: u64,
    pub trace_limit: u64,
}

#[derive(Debug, Default)]
pub struct DropTracker {
    queue_full: AtomicU64,
    export_error: AtomicU64,
    trace_limit: AtomicU64,
}

impl DropTracker {
    pub fn inc_queue_full(&self) {
        self.queue_full.fetch_add(1, Ordering::Relaxed);
    }

    pub fn add_export_error(&self, count: u64) {
        self.export_error.fetch_add(count, Ordering::Relaxed);
    }

    pub fn inc_trace_limit(&self) {
        self.trace_limit.fetch_add(1, Ordering::Relaxed);
    }

    pub fn snapshot(&self) -> DroppedCounts {
        DroppedCounts {
            queue_full: self.queue_full.load(Ordering::Relaxed),
            export_error: self.export_error.load(Ordering::Relaxed),
            trace_limit: self.trace_limit.load(Ordering::Relaxed),
        }
    }
}

pub type ExportFuture<'a> = Pin<Box<dyn Future<Output = OTelSdkResult> + Send + 'a>>;

pub trait BatchExporter: Send + Sync + std::fmt::Debug {
    fn export_spans(&self, spans: Vec<SpanData>) -> ExportFuture<'_>;
    fn set_resource(&self, _resource: &Resource) {}
    fn shutdown(&self) -> OTelSdkResult {
        Ok(())
    }
}

impl BatchExporter for OtlpJsonExporter {
    fn export_spans(&self, spans: Vec<SpanData>) -> ExportFuture<'_> {
        Box::pin(async move { self.export_batch(&spans).await })
    }

    fn set_resource(&self, resource: &Resource) {
        let attrs = resource
            .iter()
            .map(|(k, v)| KeyValue::new(k.clone(), v.clone()))
            .collect();
        self.set_resource_attributes(attrs);
    }

    fn shutdown(&self) -> OTelSdkResult {
        opentelemetry_sdk::trace::SpanExporter::shutdown(self)
    }
}

enum WorkerMessage {
    Span(Box<SpanData>),
    Flush(std::sync::mpsc::SyncSender<OTelSdkResult>),
    Shutdown(std::sync::mpsc::SyncSender<OTelSdkResult>),
}

#[derive(Debug)]
pub struct BoundedSpanProcessor {
    tx: tokio::sync::mpsc::Sender<WorkerMessage>,
    queued: Arc<AtomicUsize>,
    capacity: usize,
    stopped: AtomicBool,
    tracker: Arc<DropTracker>,
    exporter: Arc<dyn BatchExporter>,
}

impl BoundedSpanProcessor {
    pub fn new(exporter: Arc<dyn BatchExporter>, tracker: Arc<DropTracker>) -> Self {
        Self::with_capacity(exporter, tracker, EXPORT_QUEUE_CAPACITY)
    }

    pub fn with_capacity(
        exporter: Arc<dyn BatchExporter>,
        tracker: Arc<DropTracker>,
        capacity: usize,
    ) -> Self {
        let (tx, rx) = tokio::sync::mpsc::channel(capacity + 16);
        let queued = Arc::new(AtomicUsize::new(0));
        spawn_export_worker(
            rx,
            Arc::clone(&exporter),
            Arc::clone(&tracker),
            Arc::clone(&queued),
        );
        Self {
            tx,
            queued,
            capacity,
            stopped: AtomicBool::new(false),
            tracker,
            exporter,
        }
    }

    pub fn queued_len(&self) -> usize {
        self.queued.load(Ordering::Acquire)
    }

    pub const fn capacity(&self) -> usize {
        self.capacity
    }

    pub fn enqueue(&self, span: SpanData) -> bool {
        if self.stopped.load(Ordering::Acquire) {
            self.tracker.inc_queue_full();
            return false;
        }
        let prev = self.queued.fetch_add(1, Ordering::AcqRel);
        if prev >= self.capacity {
            self.queued.fetch_sub(1, Ordering::AcqRel);
            self.tracker.inc_queue_full();
            return false;
        }
        if self
            .tx
            .try_send(WorkerMessage::Span(Box::new(span)))
            .is_err()
        {
            self.queued.fetch_sub(1, Ordering::AcqRel);
            self.tracker.inc_queue_full();
            return false;
        }
        true
    }

    fn send_control(
        &self,
        make_msg: impl FnOnce(std::sync::mpsc::SyncSender<OTelSdkResult>) -> WorkerMessage,
        timeout: Duration,
    ) -> OTelSdkResult {
        let (ack_tx, ack_rx) = std::sync::mpsc::sync_channel(1);
        self.tx.try_send(make_msg(ack_tx)).map_err(|_| {
            OTelSdkError::InternalFailure("trace export worker unavailable".to_owned())
        })?;
        ack_rx
            .recv_timeout(timeout)
            .map_err(|_| OTelSdkError::Timeout(timeout))?
    }
}

impl SpanProcessor for BoundedSpanProcessor {
    fn on_start(&self, _span: &mut Span, _cx: &Context) {}

    fn on_end(&self, span: SpanData) {
        if !span.span_context.is_sampled() {
            return;
        }
        let _ = self.enqueue(span);
    }

    fn force_flush(&self) -> OTelSdkResult {
        if self.stopped.load(Ordering::Acquire) {
            return Err(OTelSdkError::AlreadyShutdown);
        }
        self.send_control(WorkerMessage::Flush, EXPORT_TIMEOUT)
    }

    fn shutdown_with_timeout(&self, timeout: Duration) -> OTelSdkResult {
        if self.stopped.swap(true, Ordering::AcqRel) {
            return Ok(());
        }
        self.send_control(WorkerMessage::Shutdown, timeout)
    }

    fn set_resource(&mut self, resource: &Resource) {
        self.exporter.set_resource(resource);
    }
}

fn spawn_export_worker(
    mut rx: tokio::sync::mpsc::Receiver<WorkerMessage>,
    exporter: Arc<dyn BatchExporter>,
    tracker: Arc<DropTracker>,
    queued: Arc<AtomicUsize>,
) {
    let _ = std::thread::Builder::new()
        .name("olp-otlp-exporter".to_owned())
        .spawn(move || {
            let Ok(rt) = tokio::runtime::Builder::new_current_thread()
                .enable_all()
                .build()
            else {
                return;
            };
            rt.block_on(async move {
                run_export_loop(&mut rx, exporter.as_ref(), &tracker, &queued).await;
            });
        });
}

async fn run_export_loop(
    rx: &mut tokio::sync::mpsc::Receiver<WorkerMessage>,
    exporter: &dyn BatchExporter,
    tracker: &DropTracker,
    queued: &AtomicUsize,
) {
    let mut pending = Vec::with_capacity(EXPORT_BATCH_SIZE);
    let mut interval = tokio::time::interval(EXPORT_SCHEDULE_DELAY);
    interval.set_missed_tick_behavior(tokio::time::MissedTickBehavior::Delay);

    loop {
        tokio::select! {
            maybe_msg = rx.recv() => {
                match maybe_msg {
                    Some(WorkerMessage::Span(span)) => {
                        queued.fetch_sub(1, Ordering::AcqRel);
                        pending.push(*span);
                        if pending.len() >= EXPORT_BATCH_SIZE {
                            let _ = flush_batch(&mut pending, exporter, tracker).await;
                        }
                    }
                    Some(WorkerMessage::Flush(ack)) => {
                        let res = drain_queue(rx, &mut pending, exporter, tracker, queued).await;
                        let _ = ack.send(res);
                    }
                    Some(WorkerMessage::Shutdown(ack)) => {
                        let drain_res = drain_queue(rx, &mut pending, exporter, tracker, queued).await;
                        let shut_res = exporter.shutdown();
                        let _ = ack.send(drain_res.and(shut_res));
                        return;
                    }
                    None => {
                        let _ = flush_batch(&mut pending, exporter, tracker).await;
                        return;
                    }
                }
            }
            _ = interval.tick() => {
                if !pending.is_empty() {
                    let _ = flush_batch(&mut pending, exporter, tracker).await;
                }
            }
        }
    }
}

async fn flush_batch(
    pending: &mut Vec<SpanData>,
    exporter: &dyn BatchExporter,
    tracker: &DropTracker,
) -> OTelSdkResult {
    if pending.is_empty() {
        return Ok(());
    }
    let batch = std::mem::take(pending);
    let count = batch.len() as u64;
    let res = exporter.export_spans(batch).await;
    if res.is_err() {
        tracker.add_export_error(count);
    }
    res
}

async fn drain_queue(
    rx: &mut tokio::sync::mpsc::Receiver<WorkerMessage>,
    pending: &mut Vec<SpanData>,
    exporter: &dyn BatchExporter,
    tracker: &DropTracker,
    queued: &AtomicUsize,
) -> OTelSdkResult {
    let mut first_err: OTelSdkResult = Ok(());
    while let Ok(msg) = rx.try_recv() {
        if let WorkerMessage::Span(span) = msg {
            queued.fetch_sub(1, Ordering::AcqRel);
            pending.push(*span);
            if pending.len() >= EXPORT_BATCH_SIZE
                && let Err(err) = flush_batch(pending, exporter, tracker).await
                && first_err.is_ok()
            {
                first_err = Err(err);
            }
        }
    }
    if let Err(err) = flush_batch(pending, exporter, tracker).await
        && first_err.is_ok()
    {
        first_err = Err(err);
    }
    first_err
}
