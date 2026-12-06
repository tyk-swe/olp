use chrono::{DateTime, Duration, Utc};
use olp_domain::oif::{Kind, Value};

use crate::adapter::classify_antigravity::{
    lookup_text, parse_error_document, rejection_document, retry_at_from, retry_at_with_default,
    simple_classification,
};
use crate::adapter::{Classification, CooldownScope, Endpoint};
use crate::cooldowns::CooldownClass;
use crate::headers::Headers;

pub(crate) const QWEN_QUOTA_ENVELOPE: &str = "qwen_insufficient_quota";
const QWEN_RATE_ENVELOPE: &str = "qwen_requests_rate_limit_exceeded";
const QWEN_CONCURRENCY_ENVELOPE: &str = "qwen_allocated_quota_busy";
const QWEN_QUOTA_MESSAGE: &str = "Your token-plan quota has been exhausted.";
const QWEN_RATE_CODE: &str = "Throttling.RateQuota";
const QWEN_RATE_PREFIX: &str = "Requests rate limit exceeded";
const QWEN_ALLOCATED_PREFIX: &str = "Allocated quota exceeded";

const OPENCODE_QUOTA_CODES: &[&str] = &[
    "insufficient_quota",
    "quota_exceeded",
    "plan_limit_exceeded",
    "allowance_exceeded",
];
const OPENCODE_RATE_CODES: &[&str] = &[
    "rate_limit_error",
    "rate_limit_exceeded",
    "too_many_requests",
];
const OPENCODE_OVERLOAD_CODES: &[&str] = &[
    "overloaded_error",
    "server_overloaded",
    "service_unavailable",
];
const OPENCODE_DENIED_CODES: &[&str] = &[
    "forbidden",
    "permission_error",
    "invalid_session",
    "client_unsupported",
];

pub(crate) fn classify_minimax(
    _endpoint: &Endpoint,
    status: u16,
    body: &[u8],
    headers: &Headers,
    now: DateTime<Utc>,
) -> Option<Classification> {
    if status != 429 {
        return None;
    }
    let code = minimax_business_code(body)?;
    match code.as_str() {
        "2056" | "2067" => Some(simple_classification(
            CooldownClass::Quota,
            CooldownScope::Credential,
            retry_at_from(None, headers, now),
            format!("minimax_{code}"),
        )),
        "2061" => Some(simple_classification(
            CooldownClass::Entitlement,
            CooldownScope::Model,
            retry_at_from(None, headers, now),
            "minimax_2061",
        )),
        "2062" | "1002" | "1039" => Some(simple_classification(
            CooldownClass::Rate,
            CooldownScope::Credential,
            retry_at_from(None, headers, now),
            format!("minimax_{code}"),
        )),
        _ => None,
    }
}

fn minimax_business_code(body: &[u8]) -> Option<String> {
    let doc = parse_error_document(body)?;
    let root = doc.root();
    if let Some(code) = minimax_declared_code(&root) {
        return Some(code);
    }
    minimax_envelope(&root)
}

fn minimax_declared_code(root: &Value) -> Option<String> {
    let status_code = root
        .lookup("base_resp")
        .and_then(|v| minimax_base_resp_code(&v));
    let error_code = root.lookup("error").and_then(|v| minimax_error_code(&v));
    if let Some(c) = status_code
        && c != 0
    {
        return Some(c.to_string());
    }
    if let Some(c) = error_code
        && c != 0
    {
        return Some(c.to_string());
    }
    None
}

fn minimax_base_resp_code(value: &Value) -> Option<i64> {
    if value.kind() != Kind::Object {
        return None;
    }
    let mut code = None;
    for m in value.members() {
        match m.name.as_str() {
            "status_code" => code = Some(minimax_number(&m.value)?),
            "status_msg" => {
                m.value.text()?;
            }
            _ => {}
        }
    }
    code
}

fn minimax_error_code(value: &Value) -> Option<i64> {
    if value.kind() != Kind::Object {
        return None;
    }
    let mut code = None;
    for m in value.members() {
        match m.name.as_str() {
            "code" => code = Some(minimax_number(&m.value)?),
            "message" | "type" => {
                m.value.text()?;
            }
            "http_code" if m.value.text().is_none() && m.value.kind() != Kind::Number => {
                return None;
            }
            _ => {}
        }
    }
    code
}

#[allow(
    clippy::cast_possible_truncation,
    reason = "bounds check ensures integer fits in i64"
)]
fn minimax_number(value: &Value) -> Option<i64> {
    if value.kind() != Kind::Number {
        return None;
    }
    if let Ok(int_val) = value.raw().parse::<i64>() {
        return Some(int_val);
    }
    let parsed: f64 = value.raw().parse().ok()?;
    if !parsed.is_finite()
        || parsed.fract().abs().to_bits() != 0
        || parsed < -9_223_372_036_854_775_808.0
        || parsed >= 9_223_372_036_854_775_808.0
    {
        return None;
    }
    Some(parsed as i64)
}

fn minimax_envelope(root: &Value) -> Option<String> {
    let members = root.members();
    if members.len() != 3 {
        return None;
    }
    let mut failure = None;
    let mut have_type = false;
    let mut have_request = false;
    for m in members {
        match m.name.as_str() {
            "type" if m.value.text().as_deref() == Some("error") => have_type = true,
            "error" if m.value.kind() == Kind::Object => failure = Some(m.value),
            "request_id" if m.value.text().is_some() => have_request = true,
            _ => return None,
        }
    }
    if !have_type || !have_request {
        return None;
    }
    let fail = failure?;
    let fields = fail.members();
    if fields.len() != 3 {
        return None;
    }
    let mut type_name = None;
    let mut message = None;
    let mut http_code = None;
    for m in fields {
        let text = m.value.text()?;
        match m.name.as_str() {
            "type" => type_name = Some(text),
            "message" => message = Some(text),
            "http_code" => http_code = Some(text),
            _ => return None,
        }
    }
    let (Some(tn), Some(msg), Some(hc)) = (type_name, message, http_code) else {
        return None;
    };
    if tn.is_empty() || hc != "429" {
        return None;
    }
    let open = msg.rfind(" (")?;
    if open == 0 || !msg.ends_with(')') {
        return None;
    }
    let code = &msg[open + 2..msg.len() - 1];
    (!code.is_empty() && code.bytes().all(|b| b.is_ascii_digit())).then(|| code.to_owned())
}

pub(crate) fn classify_opencode_go(
    _endpoint: &Endpoint,
    status: u16,
    body: &[u8],
    headers: &Headers,
    now: DateTime<Utc>,
) -> Option<Classification> {
    if !matches!(status, 429 | 403) {
        return None;
    }
    let (_, type_name, code, _) = rejection_document(body)?;
    let tn = type_name.to_ascii_lowercase();
    let cd = code.to_ascii_lowercase();
    let matches_any = |allowed: &[&str]| {
        (!cd.is_empty() && allowed.contains(&cd.as_str()))
            || (!tn.is_empty() && allowed.contains(&tn.as_str()))
    };
    if status == 403 {
        return matches_any(OPENCODE_DENIED_CODES).then(|| {
            simple_classification(
                CooldownClass::Entitlement,
                CooldownScope::Credential,
                retry_at_from(None, headers, now),
                "opencode_forbidden",
            )
        });
    }
    if matches_any(OPENCODE_QUOTA_CODES) {
        return Some(simple_classification(
            CooldownClass::Quota,
            CooldownScope::Credential,
            retry_at_from(None, headers, now),
            "opencode_quota_exceeded",
        ));
    }
    if matches_any(OPENCODE_OVERLOAD_CODES) {
        return Some(simple_classification(
            CooldownClass::Capacity,
            CooldownScope::Model,
            retry_at_from(None, headers, now),
            "opencode_overloaded",
        ));
    }
    if matches_any(OPENCODE_RATE_CODES) {
        return Some(simple_classification(
            CooldownClass::Rate,
            CooldownScope::Credential,
            retry_at_from(None, headers, now),
            "opencode_rate_limit",
        ));
    }
    None
}

pub(crate) fn classify_qwen(
    _endpoint: &Endpoint,
    status: u16,
    body: &[u8],
    headers: &Headers,
    now: DateTime<Utc>,
) -> Option<Classification> {
    if status != 429 {
        return None;
    }
    let doc = parse_error_document(body)?;
    let (code, message) = if let Some(msg) = lookup_text(&doc, "/error/message") {
        (lookup_text(&doc, "/error/code").unwrap_or_default(), msg)
    } else {
        (
            lookup_text(&doc, "/code").unwrap_or_default(),
            lookup_text(&doc, "/message")?,
        )
    };
    if message.is_empty() {
        return None;
    }
    if code == "insufficient_quota" && message == QWEN_QUOTA_MESSAGE {
        return Some(simple_classification(
            CooldownClass::Quota,
            CooldownScope::Credential,
            retry_at_from(None, headers, now),
            QWEN_QUOTA_ENVELOPE,
        ));
    }
    if code == QWEN_RATE_CODE && message.starts_with(QWEN_RATE_PREFIX) {
        return Some(simple_classification(
            CooldownClass::Rate,
            CooldownScope::Credential,
            retry_at_from(None, headers, now),
            QWEN_RATE_ENVELOPE,
        ));
    }
    if matches!(
        code.as_str(),
        "Throttling.AllocationQuota" | "insufficient_quota"
    ) && message.starts_with(QWEN_ALLOCATED_PREFIX)
    {
        return Some(Classification {
            class: CooldownClass::Concurrency,
            scope: CooldownScope::Credential,
            retry_at: Some(retry_at_with_default(
                None,
                headers,
                now,
                Duration::seconds(2),
            )),
            envelope: QWEN_CONCURRENCY_ENVELOPE.to_owned(),
            not_executed: false,
            suppress_fallback: false,
            evict_edge_pool: false,
            deactivate_credential: false,
            retry_in_place: true,
        });
    }
    None
}
