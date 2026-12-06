use std::collections::HashMap;
use std::sync::{Arc, Mutex};
use std::time::Duration;

use opentelemetry::trace::{
    Link, Span as _, SpanId, SpanKind, TraceContextExt, TraceId, TracerProvider as _,
};
use opentelemetry::{Context, KeyValue, Value};
use opentelemetry_sdk::Resource;
use opentelemetry_sdk::error::OTelSdkResult;
use opentelemetry_sdk::trace::{
    Sampler, SamplingDecision, SamplingResult, SdkTracer, SdkTracerProvider, ShouldSample, Span,
    SpanData, SpanProcessor,
};

use super::otlp::{
    OtlpJsonExporter, TelemetryError, load_otlp_headers_file, reject_ambient_otlp_headers,
    validate_otlp_endpoint,
};
use super::processor::{BatchExporter, BoundedSpanProcessor, DropTracker, DroppedCounts};
use super::span::{ATTR_ERROR_CLASS, ATTR_STATUS};

pub const MAX_HELD_TRACE_SPANS: usize = 64;

#[derive(Debug, Clone, Copy, Default, PartialEq, Eq)]
pub struct Propagation {
    pub upstream: bool,
    pub accept_inbound: bool,
}

#[derive(Debug, Clone, Copy, Default, PartialEq, Eq)]
pub struct RetentionPolicy {
    pub keep_errors: bool,
    pub slower_than: Duration,
}

impl RetentionPolicy {
    pub const fn is_enabled(self) -> bool {
        self.keep_errors || !self.slower_than.is_zero()
    }

    pub fn should_keep(&self, root: &SpanData) -> bool {
        if !self.slower_than.is_zero()
            && root
                .end_time
                .duration_since(root.start_time)
                .is_ok_and(|elapsed| elapsed > self.slower_than)
        {
            return true;
        }
        if self.keep_errors {
            for attr in &root.attributes {
                if attr.key.as_str() == ATTR_ERROR_CLASS && !attr.value.as_str().is_empty() {
                    return true;
                }
                if attr.key.as_str() == ATTR_STATUS
                    && matches!(attr.value, Value::I64(code) if code >= 400)
                {
                    return true;
                }
            }
        }
        false
    }
}

#[derive(Debug, Clone)]
pub struct TelemetryConfig {
    pub endpoint: String,
    pub headers_file: String,
    pub sample_ratio: f64,
    pub retention: RetentionPolicy,
    pub propagation: Propagation,
    pub mode: String,
    pub version: String,
}

impl Default for TelemetryConfig {
    fn default() -> Self {
        Self {
            endpoint: String::new(),
            headers_file: String::new(),
            sample_ratio: 0.0,
            retention: RetentionPolicy::default(),
            propagation: Propagation::default(),
            mode: "all".to_owned(),
            version: "dev".to_owned(),
        }
    }
}

#[derive(Clone, Debug)]
pub struct RetentionSampler {
    head: Box<dyn ShouldSample>,
}

impl RetentionSampler {
    pub fn new(head: impl ShouldSample + 'static) -> Self {
        Self {
            head: Box::new(head),
        }
    }
}

impl ShouldSample for RetentionSampler {
    fn should_sample(
        &self,
        parent_context: Option<&Context>,
        trace_id: TraceId,
        name: &str,
        span_kind: &SpanKind,
        attributes: &[KeyValue],
        links: &[Link],
    ) -> SamplingResult {
        let mut result =
            self.head
                .should_sample(parent_context, trace_id, name, span_kind, attributes, links);
        if result.decision != SamplingDecision::Drop {
            return result;
        }
        let (local_root, recording_parent) =
            parent_context.map_or((name == "request", false), |cx| {
                let parent_span = cx.span();
                let sc = parent_span.span_context();
                let is_local_root = !sc.is_valid() && name == "request";
                let is_recording_local_parent = parent_span.is_recording() && !sc.is_remote();
                (is_local_root, is_recording_local_parent)
            });
        if local_root || recording_parent {
            result.decision = SamplingDecision::RecordOnly;
        }
        result
    }
}

#[derive(Debug, Default)]
struct HeldTraces {
    by_trace: HashMap<TraceId, Vec<SpanData>>,
    reserved: usize,
}

#[derive(Debug)]
pub struct RetainingSpanProcessor {
    inner: BoundedSpanProcessor,
    policy: RetentionPolicy,
    tracker: Arc<DropTracker>,
    held: Mutex<HeldTraces>,
}

impl RetainingSpanProcessor {
    pub fn new(
        inner: BoundedSpanProcessor,
        policy: RetentionPolicy,
        tracker: Arc<DropTracker>,
    ) -> Self {
        Self {
            inner,
            policy,
            tracker,
            held: Mutex::new(HeldTraces::default()),
        }
    }

    fn is_full(&self, guard: &HeldTraces) -> bool {
        guard.reserved + self.inner.queued_len() >= self.inner.capacity()
    }
}

impl SpanProcessor for RetainingSpanProcessor {
    fn on_start(&self, span: &mut Span, cx: &Context) {
        let sc = span.span_context();
        let has_parent = cx.span().span_context().is_valid();
        if sc.is_sampled() || has_parent {
            return;
        }
        let mut guard = self
            .held
            .lock()
            .unwrap_or_else(std::sync::PoisonError::into_inner);
        if !self.is_full(&guard) {
            guard.by_trace.entry(sc.trace_id()).or_default();
            guard.reserved += 1;
        }
    }

    fn on_end(&self, span: SpanData) {
        let mut guard = self
            .held
            .lock()
            .unwrap_or_else(std::sync::PoisonError::into_inner);
        if span.span_context.is_sampled() {
            if self.is_full(&guard) {
                self.tracker.inc_queue_full();
                return;
            }
            let _ = self.inner.enqueue(span);
            return;
        }
        let trace_id = span.span_context.trace_id();
        if !guard.by_trace.contains_key(&trace_id) {
            self.tracker.inc_queue_full();
            return;
        }
        if span.parent_span_id == SpanId::INVALID {
            let children = guard.by_trace.remove(&trace_id).unwrap_or_default();
            guard.reserved = guard.reserved.saturating_sub(children.len() + 1);
            if self.policy.should_keep(&span) {
                let _ = self.inner.enqueue(span);
                for child in children {
                    let _ = self.inner.enqueue(child);
                }
            }
            return;
        }
        let child_len = guard.by_trace.get(&trace_id).map_or(0, Vec::len);
        if child_len + 1 >= MAX_HELD_TRACE_SPANS {
            self.tracker.inc_trace_limit();
            return;
        }
        if self.is_full(&guard) {
            self.tracker.inc_queue_full();
            return;
        }
        if let Some(children) = guard.by_trace.get_mut(&trace_id) {
            children.push(span);
            guard.reserved += 1;
        }
    }

    fn force_flush(&self) -> OTelSdkResult {
        self.inner.force_flush()
    }

    fn shutdown_with_timeout(&self, timeout: Duration) -> OTelSdkResult {
        self.inner.shutdown_with_timeout(timeout)
    }

    fn set_resource(&mut self, resource: &Resource) {
        self.inner.set_resource(resource);
    }
}

pub struct TelemetryHandle {
    provider: Option<SdkTracerProvider>,
    propagation: Propagation,
    tracker: Arc<DropTracker>,
}

impl TelemetryHandle {
    pub fn install<F>(cfg: &TelemetryConfig, lookup_env: F) -> Result<Self, TelemetryError>
    where
        F: Fn(&str) -> Option<String>,
    {
        let tracker = Arc::new(DropTracker::default());
        if cfg.endpoint.is_empty() {
            return Ok(Self {
                provider: None,
                propagation: cfg.propagation,
                tracker,
            });
        }
        validate_otlp_endpoint(&cfg.endpoint)?;
        reject_ambient_otlp_headers(lookup_env)?;
        let headers = load_otlp_headers_file(&cfg.headers_file)?;
        let exporter = Arc::new(OtlpJsonExporter::new(&cfg.endpoint, &headers)?);
        Ok(Self::with_exporter(cfg, exporter, tracker))
    }

    pub fn with_exporter(
        cfg: &TelemetryConfig,
        exporter: Arc<dyn BatchExporter>,
        tracker: Arc<DropTracker>,
    ) -> Self {
        let version = if cfg.version.is_empty() {
            "dev".to_owned()
        } else {
            cfg.version.clone()
        };
        let resource = Resource::builder_empty()
            .with_attributes([
                KeyValue::new("service.name", "openllmproxy"),
                KeyValue::new("service.version", version),
                KeyValue::new("olp.process.mode", cfg.mode.clone()),
            ])
            .build();
        exporter.set_resource(&resource);

        let base_sampler =
            Sampler::ParentBased(Box::new(Sampler::TraceIdRatioBased(cfg.sample_ratio)));
        let bounded = BoundedSpanProcessor::new(exporter, Arc::clone(&tracker));

        let mut builder = SdkTracerProvider::builder().with_resource(resource);
        if cfg.retention.is_enabled() {
            builder = builder
                .with_sampler(RetentionSampler::new(base_sampler))
                .with_span_processor(RetainingSpanProcessor::new(
                    bounded,
                    cfg.retention,
                    Arc::clone(&tracker),
                ));
        } else {
            builder = builder
                .with_sampler(base_sampler)
                .with_span_processor(bounded);
        }

        Self {
            provider: Some(builder.build()),
            propagation: cfg.propagation,
            tracker,
        }
    }

    pub const fn propagation(&self) -> Propagation {
        self.propagation
    }

    pub fn tracer(&self) -> Option<SdkTracer> {
        self.provider.as_ref().map(|p| p.tracer("openllmproxy"))
    }

    pub fn dropped_counts(&self) -> DroppedCounts {
        self.tracker.snapshot()
    }

    pub fn force_flush(&self) -> OTelSdkResult {
        if let Some(ref provider) = self.provider {
            return provider.force_flush();
        }
        Ok(())
    }

    pub fn shutdown(&self) -> OTelSdkResult {
        if let Some(ref provider) = self.provider {
            return provider.shutdown();
        }
        Ok(())
    }
}

#[cfg(test)]
mod tests {
    use std::time::SystemTime;

    use opentelemetry::trace::Tracer as _;
    use tokio::io::{AsyncReadExt, AsyncWriteExt};
    use tokio::net::TcpListener;

    use super::*;
    use crate::telemetry::processor::ExportFuture;

    #[derive(Debug, Default)]
    struct MemoryExporter {
        spans: Mutex<Vec<SpanData>>,
    }

    impl MemoryExporter {
        fn exported(&self) -> Vec<SpanData> {
            self.spans
                .lock()
                .unwrap_or_else(std::sync::PoisonError::into_inner)
                .clone()
        }
    }

    impl BatchExporter for MemoryExporter {
        fn export_spans(&self, spans: Vec<SpanData>) -> ExportFuture<'_> {
            Box::pin(async move {
                let mut guard = self
                    .spans
                    .lock()
                    .unwrap_or_else(std::sync::PoisonError::into_inner);
                guard.extend(spans);
                Ok(())
            })
        }
    }

    #[tokio::test]
    async fn tail_retention_drops_fast_success_and_retains_errors_and_slow_traces() {
        let exporter = Arc::new(MemoryExporter::default());
        let drops = Arc::new(DropTracker::default());
        let cfg = TelemetryConfig {
            endpoint: "http://127.0.0.1:4318/v1/traces".to_owned(),
            sample_ratio: 0.0,
            retention: RetentionPolicy {
                keep_errors: true,
                slower_than: Duration::from_secs(1),
            },
            ..TelemetryConfig::default()
        };
        let handle = TelemetryHandle::with_exporter(&cfg, exporter.clone(), drops);
        let Some(tracer) = handle.tracer() else {
            panic!("tracer should exist");
        };

        let now = SystemTime::now();
        let fast_root = tracer
            .span_builder("request")
            .with_start_time(now)
            .start(&tracer);
        let fast_cx = Context::current_with_span(fast_root);
        let mut fast_child = tracer.start_with_context("attempt", &fast_cx);
        fast_child.end();
        fast_cx
            .span()
            .end_with_timestamp(now + Duration::from_millis(50));

        let err_root = tracer
            .span_builder("request")
            .with_start_time(now)
            .start(&tracer);
        let err_cx = Context::current_with_span(err_root);
        let mut err_child = tracer.start_with_context("attempt", &err_cx);
        err_child.end();
        err_cx.span().set_attribute(KeyValue::new(ATTR_STATUS, 503));
        err_cx
            .span()
            .end_with_timestamp(now + Duration::from_millis(10));

        let slow_root = tracer
            .span_builder("request")
            .with_start_time(now)
            .start(&tracer);
        let slow_cx = Context::current_with_span(slow_root);
        slow_cx
            .span()
            .end_with_timestamp(now + Duration::from_secs(2));

        assert!(handle.force_flush().is_ok());
        drop(tracer);
        assert!(handle.shutdown().is_ok());

        let spans = exporter.exported();
        assert_eq!(spans.len(), 3, "expected 2 error-trace spans + 1 slow root");
    }

    #[tokio::test]
    async fn otlp_http_json_exporter_posts_valid_otlp_json_payload() {
        let Ok(listener) = TcpListener::bind("127.0.0.1:0").await else {
            panic!("bind otlp receiver");
        };
        let Ok(addr) = listener.local_addr() else {
            panic!("local addr");
        };
        let (tx, rx) = tokio::sync::oneshot::channel::<String>();
        let server = tokio::spawn(async move {
            if let Ok((mut socket, _)) = listener.accept().await {
                let mut buf = vec![0u8; 16384];
                if let Ok(n) = socket.read(&mut buf).await {
                    let _ = tx.send(String::from_utf8_lossy(&buf[..n]).into_owned());
                    let _ = socket
                        .write_all(b"HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nContent-Length: 2\r\n\r\n{}")
                        .await;
                }
            }
        });

        let cfg = TelemetryConfig {
            endpoint: format!("http://{addr}/v1/traces"),
            sample_ratio: 1.0,
            mode: "gateway".to_owned(),
            version: "0.1.0".to_owned(),
            ..TelemetryConfig::default()
        };
        let Ok(handle) = TelemetryHandle::install(&cfg, |_| None) else {
            panic!("install handle");
        };
        let Some(tracer) = handle.tracer() else {
            panic!("tracer");
        };
        let mut span = tracer.start("request");
        span.set_attribute(KeyValue::new("olp.status", 200));
        span.end();
        drop(tracer);

        let shutdown_task = tokio::task::spawn_blocking(move || handle.shutdown());
        let Ok(raw_req) = rx.await else {
            panic!("otlp receiver did not receive request");
        };
        let _ = shutdown_task.await;

        assert!(raw_req.contains("POST /v1/traces HTTP/1.1"));
        assert!(raw_req.contains("application/json"));
        let Some((_, body)) = raw_req.split_once("\r\n\r\n") else {
            panic!("missing HTTP body separator");
        };
        let Ok(json_body) = serde_json::from_str::<serde_json::Value>(body) else {
            panic!("OTLP body must be valid JSON: {body}");
        };
        assert!(json_body.get("resourceSpans").is_some());
        server.abort();
    }
}
