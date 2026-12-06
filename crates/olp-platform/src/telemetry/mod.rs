mod log;
mod metrics;
mod metrics_encode;
mod otlp;
mod processor;
mod retention;
mod span;

pub use log::{OlpJsonLayer, init_json_logging, make_json_subscriber};
pub use metrics::{
    BusinessLabels, BusinessMetrics, DEFAULT_SERIES_CAP, TenantLabel, parse_metrics_tenant_labels,
};
pub use otlp::{
    AMBIENT_OTLP_HEADER_VARS, OtlpJsonExporter, TelemetryError, encode_otlp_json,
    load_otlp_headers_file, reject_ambient_otlp_headers, validate_otlp_endpoint,
};
pub use processor::{
    BatchExporter, BoundedSpanProcessor, DropTracker, DroppedCounts, EXPORT_BATCH_SIZE,
    EXPORT_QUEUE_CAPACITY, EXPORT_SCHEDULE_DELAY, ExportFuture,
};
pub use retention::{
    MAX_HELD_TRACE_SPANS, Propagation, RetainingSpanProcessor, RetentionPolicy, RetentionSampler,
    TelemetryConfig, TelemetryHandle,
};
pub use span::{
    ATTR_ERROR_CLASS, ATTR_FIRST_BYTE_MS, ATTR_STATUS, ATTR_TOTAL_MS, ERROR_CLASS_CLIENT_CANCELLED,
    StageName, error_class_attributes, gen_ai_operation, gen_ai_provider, status_class,
};
