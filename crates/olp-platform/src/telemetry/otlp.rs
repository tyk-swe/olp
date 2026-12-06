use std::collections::HashMap;
use std::fs;
use std::path::Path;
use std::sync::Mutex;
use std::sync::atomic::{AtomicBool, Ordering};
use std::time::{Duration, SystemTime, UNIX_EPOCH};

use http::header::{HeaderMap, HeaderName, HeaderValue};
use opentelemetry::trace::{SpanId, SpanKind, Status};
use opentelemetry::{Array, KeyValue, Value};
use opentelemetry_sdk::Resource;
use opentelemetry_sdk::error::{OTelSdkError, OTelSdkResult};
use opentelemetry_sdk::trace::{SpanData, SpanExporter};
use serde_json::{Value as JsonValue, json};
use thiserror::Error;
use url::Url;

use crate::egress::{TlsProfile, build_rustls_config};

pub const EXPORT_TIMEOUT: Duration = Duration::from_secs(2);

pub const AMBIENT_OTLP_HEADER_VARS: &[&str] = &[
    "OTEL_EXPORTER_OTLP_TRACES_HEADERS",
    "OTEL_EXPORTER_OTLP_HEADERS",
];

#[derive(Debug, Error)]
pub enum TelemetryError {
    #[error("{0}")]
    InvalidConfig(String),
    #[error("OLP_OTLP_HEADERS_FILE: {0}")]
    HeadersFile(String),
    #[error("otlp exporter error: {0}")]
    Exporter(String),
}

pub fn validate_otlp_endpoint(endpoint: &str) -> Result<Url, TelemetryError> {
    let parsed = Url::parse(endpoint).map_err(|_| {
        TelemetryError::InvalidConfig("OLP_OTLP_TRACES_ENDPOINT must be a valid URL".to_owned())
    })?;
    if !matches!(parsed.scheme(), "http" | "https") || parsed.host_str().is_none() {
        return Err(TelemetryError::InvalidConfig(
            "OLP_OTLP_TRACES_ENDPOINT must be an HTTP or HTTPS URL with a host".to_owned(),
        ));
    }
    if !parsed.username().is_empty() || parsed.password().is_some() || parsed.fragment().is_some() {
        return Err(TelemetryError::InvalidConfig(
            "OLP_OTLP_TRACES_ENDPOINT must not contain credentials or a fragment".to_owned(),
        ));
    }
    Ok(parsed)
}

pub fn reject_ambient_otlp_headers<F>(lookup_env: F) -> Result<(), TelemetryError>
where
    F: Fn(&str) -> Option<String>,
{
    for &name in AMBIENT_OTLP_HEADER_VARS {
        if lookup_env(name).is_some() {
            return Err(TelemetryError::InvalidConfig(format!(
                "{name} is not supported; use OLP_OTLP_HEADERS_FILE"
            )));
        }
    }
    Ok(())
}

pub fn load_otlp_headers_file(path: &str) -> Result<HashMap<String, String>, TelemetryError> {
    if path.is_empty() {
        return Ok(HashMap::new());
    }
    check_secret_file_mode(Path::new(path))?;
    let raw = fs::read(path).map_err(|err| TelemetryError::HeadersFile(err.to_string()))?;
    let parsed: HashMap<String, String> = serde_json::from_slice(&raw).map_err(|_| {
        TelemetryError::InvalidConfig(
            "OLP_OTLP_HEADERS_FILE must contain a JSON object of string values".to_owned(),
        )
    })?;
    for (name, value) in &parsed {
        if HeaderName::from_bytes(name.as_bytes()).is_err() {
            return Err(TelemetryError::InvalidConfig(
                "OLP_OTLP_HEADERS_FILE contains an invalid header name".to_owned(),
            ));
        }
        if HeaderValue::from_str(value).is_err() {
            return Err(TelemetryError::InvalidConfig(
                "OLP_OTLP_HEADERS_FILE contains an invalid header value".to_owned(),
            ));
        }
    }
    Ok(parsed)
}

#[cfg(unix)]
fn check_secret_file_mode(path: &Path) -> Result<(), TelemetryError> {
    use std::os::unix::fs::PermissionsExt;
    let metadata =
        fs::metadata(path).map_err(|err| TelemetryError::HeadersFile(err.to_string()))?;
    let mode = metadata.permissions().mode() & 0o777;
    if !matches!(mode, 0o400 | 0o440 | 0o600 | 0o640) {
        return Err(TelemetryError::HeadersFile(format!(
            "secret file permissions {mode:04o} must be 0400, 0440, 0600 or 0640"
        )));
    }
    Ok(())
}

#[cfg(not(unix))]
fn check_secret_file_mode(_path: &Path) -> Result<(), TelemetryError> {
    Ok(())
}

#[derive(Debug)]
pub struct OtlpJsonExporter {
    endpoint: String,
    client: reqwest::Client,
    headers: HeaderMap,
    resource: Mutex<Vec<KeyValue>>,
    shutdown: AtomicBool,
}

impl OtlpJsonExporter {
    pub fn new(endpoint: &str, headers: &HashMap<String, String>) -> Result<Self, TelemetryError> {
        let parsed = validate_otlp_endpoint(endpoint)?;
        let tls_config = build_rustls_config(TlsProfile::Default, None, None)
            .map_err(|err| TelemetryError::Exporter(err.to_string()))?;
        let client = reqwest::Client::builder()
            .no_proxy()
            .timeout(EXPORT_TIMEOUT)
            .use_preconfigured_tls(tls_config)
            .build()
            .map_err(|err| TelemetryError::Exporter(err.to_string()))?;

        let mut header_map = HeaderMap::new();
        for (name, value) in headers {
            let hname = HeaderName::from_bytes(name.as_bytes()).map_err(|_| {
                TelemetryError::InvalidConfig(
                    "OLP_OTLP_HEADERS_FILE contains an invalid header name".to_owned(),
                )
            })?;
            let hval = HeaderValue::from_str(value).map_err(|_| {
                TelemetryError::InvalidConfig(
                    "OLP_OTLP_HEADERS_FILE contains an invalid header value".to_owned(),
                )
            })?;
            header_map.insert(hname, hval);
        }

        Ok(Self {
            endpoint: parsed.to_string(),
            client,
            headers: header_map,
            resource: Mutex::new(Vec::new()),
            shutdown: AtomicBool::new(false),
        })
    }

    pub fn set_resource_attributes(&self, attrs: Vec<KeyValue>) {
        let mut guard = self
            .resource
            .lock()
            .unwrap_or_else(std::sync::PoisonError::into_inner);
        *guard = attrs;
    }

    pub async fn export_batch(&self, batch: &[SpanData]) -> OTelSdkResult {
        if self.shutdown.load(Ordering::Acquire) {
            return Err(OTelSdkError::AlreadyShutdown);
        }
        if batch.is_empty() {
            return Ok(());
        }
        let resource_attrs = {
            let guard = self
                .resource
                .lock()
                .unwrap_or_else(std::sync::PoisonError::into_inner);
            guard.clone()
        };
        let payload = encode_otlp_json(&resource_attrs, batch);
        let body = serde_json::to_vec(&payload)
            .map_err(|err| OTelSdkError::InternalFailure(err.to_string()))?;

        let response = self
            .client
            .post(&self.endpoint)
            .headers(self.headers.clone())
            .header(http::header::CONTENT_TYPE, "application/json")
            .body(body)
            .send()
            .await
            .map_err(|err| OTelSdkError::InternalFailure(err.to_string()))?;

        if !response.status().is_success() {
            return Err(OTelSdkError::InternalFailure(format!(
                "otlp endpoint returned HTTP {}",
                response.status().as_u16()
            )));
        }
        Ok(())
    }
}

impl SpanExporter for OtlpJsonExporter {
    async fn export(&self, batch: Vec<SpanData>) -> OTelSdkResult {
        self.export_batch(&batch).await
    }

    fn shutdown_with_timeout(&self, _timeout: Duration) -> OTelSdkResult {
        self.shutdown.store(true, Ordering::Release);
        Ok(())
    }

    fn set_resource(&mut self, resource: &Resource) {
        let attrs: Vec<KeyValue> = resource
            .iter()
            .map(|(k, v)| KeyValue::new(k.clone(), v.clone()))
            .collect();
        self.set_resource_attributes(attrs);
    }
}

pub fn encode_otlp_json(resource_attrs: &[KeyValue], spans: &[SpanData]) -> JsonValue {
    let resource_json: Vec<JsonValue> = resource_attrs.iter().map(encode_kv).collect();
    let encoded_spans: Vec<JsonValue> = spans.iter().map(encode_span).collect();
    let scope_name = spans
        .first()
        .map_or("openllmproxy", |s| s.instrumentation_scope.name());
    json!({
        "resourceSpans": [{
            "resource": {
                "attributes": resource_json,
            },
            "scopeSpans": [{
                "scope": {
                    "name": scope_name,
                },
                "spans": encoded_spans,
            }],
        }],
    })
}

fn encode_span(span: &SpanData) -> JsonValue {
    let parent_span_id = if span.parent_span_id == SpanId::INVALID {
        String::new()
    } else {
        span.parent_span_id.to_string()
    };
    let status = match &span.status {
        Status::Unset => json!({ "code": 0 }),
        Status::Ok => json!({ "code": 1 }),
        Status::Error { description } => json!({ "code": 2, "message": description.as_ref() }),
    };
    json!({
        "traceId": span.span_context.trace_id().to_string(),
        "spanId": span.span_context.span_id().to_string(),
        "parentSpanId": parent_span_id,
        "name": span.name.as_ref(),
        "kind": span_kind_code(&span.span_kind),
        "startTimeUnixNano": system_time_nanos(span.start_time).to_string(),
        "endTimeUnixNano": system_time_nanos(span.end_time).to_string(),
        "attributes": span.attributes.iter().map(encode_kv).collect::<Vec<_>>(),
        "droppedAttributesCount": span.dropped_attributes_count,
        "status": status,
    })
}

const fn span_kind_code(kind: &SpanKind) -> u8 {
    match kind {
        SpanKind::Internal => 1,
        SpanKind::Server => 2,
        SpanKind::Client => 3,
        SpanKind::Producer => 4,
        SpanKind::Consumer => 5,
    }
}

fn system_time_nanos(time: SystemTime) -> u128 {
    time.duration_since(UNIX_EPOCH).map_or(0, |d| d.as_nanos())
}

fn encode_kv(kv: &KeyValue) -> JsonValue {
    json!({
        "key": kv.key.as_str(),
        "value": encode_any_value(&kv.value),
    })
}

fn encode_any_value(value: &Value) -> JsonValue {
    match value {
        Value::Bool(b) => json!({ "boolValue": b }),
        Value::I64(i) => json!({ "intValue": i.to_string() }),
        Value::F64(f) => json!({ "doubleValue": f }),
        Value::String(s) => json!({ "stringValue": s.as_str() }),
        Value::Array(arr) => {
            let values: Vec<JsonValue> = match arr {
                Array::Bool(xs) => xs.iter().map(|b| json!({ "boolValue": b })).collect(),
                Array::I64(xs) => xs
                    .iter()
                    .map(|i| json!({ "intValue": i.to_string() }))
                    .collect(),
                Array::F64(xs) => xs.iter().map(|f| json!({ "doubleValue": f })).collect(),
                Array::String(xs) => xs
                    .iter()
                    .map(|s| json!({ "stringValue": s.as_str() }))
                    .collect(),
                _ => Vec::new(),
            };
            json!({ "arrayValue": { "values": values } })
        }
        _ => json!({ "stringValue": value.as_str().as_ref() }),
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn validates_endpoint_rejects_ambient_headers_and_checks_header_file_mode() {
        assert!(validate_otlp_endpoint("https://collector.example.com/v1/traces").is_ok());
        assert!(validate_otlp_endpoint("http://127.0.0.1:4318/v1/traces").is_ok());
        assert!(validate_otlp_endpoint("grpc://127.0.0.1:4317").is_err());
        assert!(
            validate_otlp_endpoint("https://user:pass@collector.example.com/v1/traces").is_err()
        );
        assert!(validate_otlp_endpoint("https://collector.example.com/v1/traces#frag").is_err());

        assert!(reject_ambient_otlp_headers(|_| None).is_ok());
        assert!(
            reject_ambient_otlp_headers(
                |k| (k == "OTEL_EXPORTER_OTLP_HEADERS").then(|| "a=b".to_owned())
            )
            .is_err()
        );

        let path =
            std::env::temp_dir().join(format!("olp-otlp-headers-test-{}.json", std::process::id()));
        assert!(fs::write(&path, br#"{"Authorization":"Bearer tok"}"#).is_ok());
        #[cfg(unix)]
        {
            use std::os::unix::fs::PermissionsExt;
            let _ = fs::set_permissions(&path, fs::Permissions::from_mode(0o644));
            assert!(load_otlp_headers_file(path.to_str().unwrap_or("")).is_err());
            let _ = fs::set_permissions(&path, fs::Permissions::from_mode(0o600));
        }
        let Ok(loaded) = load_otlp_headers_file(path.to_str().unwrap_or("")) else {
            panic!("0600 header file should load");
        };
        assert_eq!(
            loaded.get("Authorization").map(String::as_str),
            Some("Bearer tok")
        );
        let _ = fs::remove_file(&path);
    }
}
