use chrono::{DateTime, Duration, Utc};
use olp_domain::oif::{self, Document, Kind, Limits, Value};
use olp_platform::upstream::parse_retry_after;

use crate::adapter::{Classification, CooldownScope, Endpoint};
use crate::cooldowns::CooldownClass;
use crate::headers::Headers;

const MAX_RESET_UNIX: i64 = 253_402_300_800;

pub(crate) fn classify_antigravity(
    _endpoint: &Endpoint,
    status: u16,
    body: &[u8],
    headers: &Headers,
    now: DateTime<Utc>,
) -> Option<Classification> {
    let doc = parse_error_document(body)?;
    let rpc_status = lookup_text(&doc, "/error/status").unwrap_or_default();
    let message = lookup_text(&doc, "/error/message").unwrap_or_default();
    let (reason, reset) = doc
        .lookup("/error/details")
        .map_or((String::new(), None), |d| antigravity_details(&d, now));
    if status == 403
        && rpc_status.eq_ignore_ascii_case("PERMISSION_DENIED")
        && is_antigravity_tos_violation(&reason, &message)
    {
        return Some(Classification {
            class: CooldownClass::Entitlement,
            scope: CooldownScope::Credential,
            retry_at: None,
            envelope: "antigravity_tos_violation".to_owned(),
            not_executed: false,
            suppress_fallback: true,
            evict_edge_pool: false,
            deactivate_credential: true,
            retry_in_place: false,
        });
    }
    if status != 429 {
        return None;
    }
    if reason.eq_ignore_ascii_case("MODEL_CAPACITY_EXHAUSTED")
        || message.to_ascii_lowercase().contains("model capacity")
    {
        return Some(simple_classification(
            CooldownClass::Capacity,
            CooldownScope::Model,
            retry_at_from(reset, headers, now),
            "antigravity_model_capacity",
        ));
    }
    if rpc_status.eq_ignore_ascii_case("RESOURCE_EXHAUSTED")
        || reason.eq_ignore_ascii_case("QUOTA_EXHAUSTED")
        || reason.eq_ignore_ascii_case("RATE_LIMIT_EXCEEDED")
    {
        let (class, envelope) = if reason.eq_ignore_ascii_case("RATE_LIMIT_EXCEEDED") {
            (CooldownClass::Rate, "antigravity_rate_limit")
        } else {
            (CooldownClass::Quota, "antigravity_resource_exhausted")
        };
        return Some(simple_classification(
            class,
            CooldownScope::Credential,
            retry_at_from(reset, headers, now),
            envelope,
        ));
    }
    None
}

fn is_antigravity_tos_violation(reason: &str, message: &str) -> bool {
    if reason.eq_ignore_ascii_case("TOS_VIOLATION")
        || reason.eq_ignore_ascii_case("ACCOUNT_SUSPENDED")
    {
        return true;
    }
    let upper = message.to_ascii_uppercase();
    upper.contains("TOS_VIOLATION") || upper.contains("TERMS OF SERVICE")
}

fn antigravity_details(details: &Value, now: DateTime<Utc>) -> (String, Option<DateTime<Utc>>) {
    if details.kind() != Kind::Array {
        return (String::new(), None);
    }
    let mut reason = String::new();
    let mut reset = None;
    for entry in details.elements() {
        if entry.kind() != Kind::Object {
            continue;
        }
        if reason.is_empty()
            && let Some(text) = entry.lookup("reason").and_then(|v| v.text())
            && !text.is_empty()
        {
            reason = text;
        }
        if reset.is_none() {
            reset = antigravity_detail_reset(&entry, now);
        }
    }
    (reason, reset)
}

fn antigravity_detail_reset(entry: &Value, now: DateTime<Utc>) -> Option<DateTime<Utc>> {
    if let Some(text) = entry.lookup("retryDelay").and_then(|v| v.text())
        && let Some(dur) = parse_go_duration(&text)
        && dur > Duration::zero()
    {
        return Some(now + dur);
    }
    let metadata = entry
        .lookup("metadata")
        .filter(|v| v.kind() == Kind::Object)?;
    if let Some(text) = metadata
        .lookup("quotaResetTimeStamp")
        .and_then(|v| v.text())
        && let Ok(parsed) = DateTime::parse_from_rfc3339(&text)
    {
        let utc = parsed.with_timezone(&Utc);
        if utc > now {
            return Some(utc);
        }
    }
    if let Some(text) = metadata.lookup("quotaResetDelay").and_then(|v| v.text())
        && let Some(dur) = parse_go_duration(&text)
        && dur > Duration::zero()
    {
        return Some(now + dur);
    }
    None
}

pub(crate) fn parse_go_duration(raw: &str) -> Option<Duration> {
    if raw.is_empty() || raw.starts_with('-') {
        return None;
    }
    let bytes = raw.as_bytes();
    let mut i = 0;
    let mut total_nanos: i128 = 0;
    while i < bytes.len() {
        let num_start = i;
        while i < bytes.len() && (bytes[i].is_ascii_digit() || bytes[i] == b'.') {
            i += 1;
        }
        if i == num_start {
            return None;
        }
        let num: f64 = raw[num_start..i].parse().ok()?;
        if !num.is_finite() || num < 0.0 {
            return None;
        }
        let unit_start = i;
        while i < bytes.len() && !bytes[i].is_ascii_digit() && bytes[i] != b'.' {
            i += 1;
        }
        let scale: f64 = match &raw[unit_start..i] {
            "ns" => 1.0,
            "us" | "µs" | "μs" => 1_000.0,
            "ms" => 1_000_000.0,
            "s" => 1_000_000_000.0,
            "m" => 60.0 * 1_000_000_000.0,
            "h" => 3600.0 * 1_000_000_000.0,
            _ => return None,
        };
        #[allow(
            clippy::cast_possible_truncation,
            reason = "duration nanoseconds bounded by i64 range"
        )]
        let part = (num * scale) as i128;
        total_nanos = total_nanos.checked_add(part)?;
    }
    let nanos = i64::try_from(total_nanos).ok()?;
    Some(Duration::nanoseconds(nanos))
}

pub(crate) fn simple_classification(
    class: CooldownClass,
    scope: CooldownScope,
    retry_at: DateTime<Utc>,
    envelope: impl Into<String>,
) -> Classification {
    Classification {
        class,
        scope,
        retry_at: Some(retry_at),
        envelope: envelope.into(),
        not_executed: false,
        suppress_fallback: false,
        evict_edge_pool: false,
        deactivate_credential: false,
        retry_in_place: false,
    }
}

pub(crate) fn retry_at_from(
    reset: Option<DateTime<Utc>>,
    headers: &Headers,
    now: DateTime<Utc>,
) -> DateTime<Utc> {
    retry_at_with_default(reset, headers, now, Duration::minutes(1))
}

pub(crate) fn retry_at_with_default(
    reset: Option<DateTime<Utc>>,
    headers: &Headers,
    now: DateTime<Utc>,
    fallback: Duration,
) -> DateTime<Utc> {
    if let Some(r) = reset
        && r > now
    {
        return r;
    }
    if let Some(raw) = headers.single_raw("Retry-After")
        && let Some(delay) = parse_retry_after(&raw, now)
        && let Ok(delta) = Duration::from_std(delay)
    {
        return now + delta;
    }
    now + fallback
}

pub(crate) fn parse_error_document(body: &[u8]) -> Option<Document> {
    let doc = oif::parse_json(
        body,
        Limits {
            max_bytes: 64 << 10,
            ..Limits::default()
        },
    )
    .ok()?;
    (doc.root().kind() == Kind::Object).then_some(doc)
}

pub(crate) fn lookup_text(doc: &Document, pointer: &str) -> Option<String> {
    doc.lookup(pointer).and_then(|v| v.text())
}

pub(crate) fn rejection_document(body: &[u8]) -> Option<(Document, String, String, bool)> {
    let doc = parse_error_document(body)?;
    let type_name = lookup_text(&doc, "/error/type").unwrap_or_default();
    let code = lookup_text(&doc, "/error/code")
        .filter(|s| !s.is_empty())
        .or_else(|| lookup_text(&doc, "/code"))
        .unwrap_or_default();
    let single = doc.root().len() == 1;
    Some((doc, type_name, code, single))
}

pub(crate) fn rejection_retry_at(
    doc: &Document,
    headers: &Headers,
    now: DateTime<Utc>,
) -> DateTime<Utc> {
    let mut candidates = Vec::new();
    if let Some(raw) = headers.single_raw("Retry-After")
        && let Some(delay) = parse_retry_after(&raw, now)
        && let Ok(delta) = Duration::from_std(delay)
    {
        candidates.push(now + delta);
    }
    if let Some(reset) = doc.lookup("/error/resets_at")
        && let Ok(secs) = reset.raw().parse::<i64>()
        && let Some(ts) = DateTime::from_timestamp(secs, 0)
        && ts > now
    {
        candidates.push(ts);
    }
    if let Some(delay) = doc.lookup("/error/resets_in_seconds")
        && let Ok(secs) = delay.raw().parse::<i32>()
        && secs >= 0
    {
        candidates.push(now + Duration::seconds(i64::from(secs)));
    }
    if candidates.is_empty() {
        return now + Duration::minutes(1);
    }
    candidates.push(now);
    candidates.into_iter().max().unwrap_or(now)
}

pub(crate) fn parse_unit_float(raw: &str) -> Option<f64> {
    if raw.is_empty() {
        return None;
    }
    let value: f64 = raw.parse().ok()?;
    (value.is_finite() && value >= 0.0).then_some(value)
}

pub(crate) fn parse_unix_seconds(raw: &str) -> Option<DateTime<Utc>> {
    if raw.is_empty() {
        return None;
    }
    let secs: i64 = raw.parse().ok()?;
    if secs <= 0 || secs >= MAX_RESET_UNIX {
        return None;
    }
    DateTime::from_timestamp(secs, 0)
}
