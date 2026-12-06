use std::fmt;
use std::io::Write;

use chrono::{SecondsFormat, Utc};
use serde_json::{Map, Value};
use tracing::field::{Field, Visit};
use tracing::span::{Attributes, Id, Record};
use tracing::{Event, Subscriber};
use tracing_subscriber::EnvFilter;
use tracing_subscriber::fmt::MakeWriter;
use tracing_subscriber::layer::{Context, Layer, SubscriberExt};
use tracing_subscriber::registry::LookupSpan;

#[derive(Default)]
struct StoredFields {
    fields: Map<String, Value>,
}

struct JsonFieldVisitor<'a> {
    target: &'a mut Map<String, Value>,
    message: Option<String>,
}

impl<'a> JsonFieldVisitor<'a> {
    const fn new(target: &'a mut Map<String, Value>) -> Self {
        Self {
            target,
            message: None,
        }
    }

    fn insert(&mut self, field: &Field, value: Value) {
        if field.name() == "message" {
            self.message = match value {
                Value::String(s) => Some(s),
                other => Some(other.to_string()),
            };
        } else {
            self.target.insert(field.name().to_owned(), value);
        }
    }
}

impl Visit for JsonFieldVisitor<'_> {
    fn record_i64(&mut self, field: &Field, value: i64) {
        self.insert(field, Value::from(value));
    }

    fn record_u64(&mut self, field: &Field, value: u64) {
        self.insert(field, Value::from(value));
    }

    fn record_f64(&mut self, field: &Field, value: f64) {
        let json_val = serde_json::Number::from_f64(value)
            .map_or_else(|| Value::String(value.to_string()), Value::Number);
        self.insert(field, json_val);
    }

    fn record_bool(&mut self, field: &Field, value: bool) {
        self.insert(field, Value::Bool(value));
    }

    fn record_str(&mut self, field: &Field, value: &str) {
        self.insert(field, Value::String(value.to_owned()));
    }

    fn record_error(&mut self, field: &Field, value: &(dyn std::error::Error + 'static)) {
        self.insert(field, Value::String(value.to_string()));
    }

    fn record_debug(&mut self, field: &Field, value: &dyn fmt::Debug) {
        let rendered = format!("{value:?}");
        let unquoted = rendered
            .strip_prefix('"')
            .and_then(|s| s.strip_suffix('"'))
            .unwrap_or(&rendered);
        self.insert(field, Value::String(unquoted.to_owned()));
    }
}

pub struct OlpJsonLayer<W> {
    make_writer: W,
}

impl<W> OlpJsonLayer<W> {
    pub const fn new(make_writer: W) -> Self {
        Self { make_writer }
    }
}

impl<S, W> Layer<S> for OlpJsonLayer<W>
where
    S: Subscriber + for<'lookup> LookupSpan<'lookup>,
    W: for<'writer> MakeWriter<'writer> + 'static,
{
    fn on_new_span(&self, attrs: &Attributes<'_>, id: &Id, ctx: Context<'_, S>) {
        if let Some(span) = ctx.span(id) {
            let mut stored = StoredFields::default();
            let mut visitor = JsonFieldVisitor::new(&mut stored.fields);
            attrs.record(&mut visitor);
            span.extensions_mut().insert(stored);
        }
    }

    fn on_record(&self, id: &Id, values: &Record<'_>, ctx: Context<'_, S>) {
        if let Some(span) = ctx.span(id) {
            let mut extensions = span.extensions_mut();
            if let Some(stored) = extensions.get_mut::<StoredFields>() {
                let mut visitor = JsonFieldVisitor::new(&mut stored.fields);
                values.record(&mut visitor);
            } else {
                let mut stored = StoredFields::default();
                let mut visitor = JsonFieldVisitor::new(&mut stored.fields);
                values.record(&mut visitor);
                extensions.insert(stored);
            }
        }
    }

    fn on_event(&self, event: &Event<'_>, ctx: Context<'_, S>) {
        let mut extra = Map::new();
        if let Some(scope) = ctx.event_scope(event) {
            for span in scope.from_root() {
                if let Some(stored) = span.extensions().get::<StoredFields>() {
                    for (k, v) in &stored.fields {
                        extra.insert(k.clone(), v.clone());
                    }
                }
            }
        }

        let mut visitor = JsonFieldVisitor::new(&mut extra);
        event.record(&mut visitor);
        let msg = visitor.message.unwrap_or_default();

        let mut record = Map::with_capacity(extra.len() + 3);
        record.insert(
            "time".to_owned(),
            Value::String(Utc::now().to_rfc3339_opts(SecondsFormat::Nanos, true)),
        );
        record.insert(
            "level".to_owned(),
            Value::String(event.metadata().level().as_str().to_owned()),
        );
        record.insert("msg".to_owned(), Value::String(msg));
        for (k, v) in extra {
            if !matches!(k.as_str(), "time" | "level" | "msg") {
                record.insert(k, v);
            }
        }

        if let Ok(mut line) = serde_json::to_vec(&Value::Object(record)) {
            line.push(b'\n');
            let mut writer = self.make_writer.make_writer_for(event.metadata());
            let _ = writer.write_all(&line);
        }
    }
}

pub fn make_json_subscriber<W>(
    level_filter: &str,
    make_writer: W,
) -> Result<impl Subscriber + Send + Sync, String>
where
    W: for<'writer> MakeWriter<'writer> + Send + Sync + 'static,
{
    let filter = EnvFilter::try_new(level_filter).map_err(|err| err.to_string())?;
    Ok(tracing_subscriber::registry()
        .with(filter)
        .with(OlpJsonLayer::new(make_writer)))
}

pub fn init_json_logging(level_filter: &str) -> Result<(), String> {
    let subscriber = make_json_subscriber(level_filter, std::io::stderr)?;
    tracing::subscriber::set_global_default(subscriber).map_err(|err| err.to_string())
}

#[cfg(test)]
mod tests {
    use std::sync::{Arc, Mutex};

    use super::*;

    #[derive(Clone, Default)]
    struct BufferWriter(Arc<Mutex<Vec<u8>>>);

    struct GuardWriter(Arc<Mutex<Vec<u8>>>);

    impl Write for GuardWriter {
        fn write(&mut self, buf: &[u8]) -> std::io::Result<usize> {
            let mut guard = self
                .0
                .lock()
                .unwrap_or_else(std::sync::PoisonError::into_inner);
            guard.extend_from_slice(buf);
            Ok(buf.len())
        }

        fn flush(&mut self) -> std::io::Result<()> {
            Ok(())
        }
    }

    impl<'a> MakeWriter<'a> for BufferWriter {
        type Writer = GuardWriter;

        fn make_writer(&'a self) -> Self::Writer {
            GuardWriter(Arc::clone(&self.0))
        }
    }

    #[test]
    fn emits_olp_json_log_contract_including_listener_started_and_span_context() {
        let buf = BufferWriter::default();
        let Ok(subscriber) = make_json_subscriber("info", buf.clone()) else {
            panic!("subscriber build failed");
        };
        tracing::subscriber::with_default(subscriber, || {
            tracing::info!(
                mode = "all",
                listener = "public",
                address = "127.0.0.1:8080",
                "listener started"
            );

            let span = tracing::info_span!(
                "request",
                request_id = "req-123",
                trace_id = "0123456789abcdef0123456789abcdef",
                span_id = "0123456789abcdef",
                component = "gateway"
            );
            let _entered = span.enter();
            tracing::info!("received");
        });

        let raw = {
            let guard = buf
                .0
                .lock()
                .unwrap_or_else(std::sync::PoisonError::into_inner);
            String::from_utf8_lossy(&guard).into_owned()
        };
        let lines: Vec<&str> = raw.lines().collect();
        assert_eq!(lines.len(), 2);
        assert!(
            lines[0].contains(r#""msg":"listener started""#),
            "expected listener started contract, got {}",
            lines[0]
        );
        let Ok(first) = serde_json::from_str::<Map<String, Value>>(lines[0]) else {
            panic!("first line must be valid JSON");
        };
        assert_eq!(first.get("level"), Some(&Value::String("INFO".to_owned())));
        assert_eq!(
            first.get("listener"),
            Some(&Value::String("public".to_owned()))
        );
        assert!(first.contains_key("time"));

        let Ok(second) = serde_json::from_str::<Map<String, Value>>(lines[1]) else {
            panic!("second line must be valid JSON");
        };
        assert_eq!(
            second.get("msg"),
            Some(&Value::String("received".to_owned()))
        );
        assert_eq!(
            second.get("request_id"),
            Some(&Value::String("req-123".to_owned()))
        );
        assert_eq!(
            second.get("trace_id"),
            Some(&Value::String(
                "0123456789abcdef0123456789abcdef".to_owned()
            ))
        );
        assert_eq!(
            second.get("span_id"),
            Some(&Value::String("0123456789abcdef".to_owned()))
        );
        assert_eq!(
            second.get("component"),
            Some(&Value::String("gateway".to_owned()))
        );
    }
}
