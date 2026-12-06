use std::collections::BTreeMap;

use chrono::{DateTime, Utc};
use olp_domain::oif::{Kind, Value};

use crate::adapter::classify_antigravity::{
    parse_error_document, retry_at_from, simple_classification,
};
use crate::adapter::{Classification, CooldownScope, Endpoint};
use crate::cooldowns::CooldownClass;
use crate::headers::Headers;

pub(crate) fn classify_glm(
    _endpoint: &Endpoint,
    status: u16,
    body: &[u8],
    headers: &Headers,
    now: DateTime<Utc>,
) -> Option<Classification> {
    if status != 429 {
        return None;
    }
    let (code, message) = glm_envelope(body)?;
    match code.as_str() {
        "1308" | "1310" | "1316" | "1317" | "1318" | "1319" | "1320" | "1321" => {
            let reset = glm_reset(&code, &message);
            Some(simple_classification(
                CooldownClass::Quota,
                CooldownScope::Credential,
                retry_at_from(reset, headers, now),
                format!("glm_{code}"),
            ))
        }
        "1311" => Some(simple_classification(
            CooldownClass::Entitlement,
            CooldownScope::Model,
            retry_at_from(None, headers, now),
            "glm_1311",
        )),
        "1302" => Some(simple_classification(
            CooldownClass::Rate,
            CooldownScope::Credential,
            retry_at_from(None, headers, now),
            "glm_1302",
        )),
        "1305" => Some(simple_classification(
            CooldownClass::Capacity,
            CooldownScope::Model,
            retry_at_from(None, headers, now),
            "glm_1305",
        )),
        "1309" | "1314" => Some(Classification {
            class: CooldownClass::Quota,
            scope: CooldownScope::Credential,
            retry_at: None,
            envelope: format!("glm_{code}"),
            not_executed: false,
            suppress_fallback: true,
            evict_edge_pool: false,
            deactivate_credential: false,
            retry_in_place: false,
        }),
        _ => None,
    }
}

fn glm_envelope(body: &[u8]) -> Option<(String, String)> {
    let doc = parse_error_document(body)?;
    let root_members = doc.root().members();
    if root_members.len() != 1
        || root_members[0].name != "error"
        || root_members[0].value.kind() != Kind::Object
    {
        return None;
    }
    let members = root_members[0].value.members();
    if members.len() != 2 {
        return None;
    }
    let mut code = None;
    let mut message = None;
    for member in members {
        let text = member.value.text()?;
        match member.name.as_str() {
            "code" => code = Some(text),
            "message" => message = Some(text),
            _ => return None,
        }
    }
    match (code, message) {
        (Some(c), Some(m)) if !c.is_empty() && !m.is_empty() => Some((c, m)),
        _ => None,
    }
}

fn glm_reset(code: &str, message: &str) -> Option<DateTime<Utc>> {
    if code == "1308" {
        return glm_reset_1308(message);
    }
    let (prefix, suffix) = match code {
        "1310" => (
            "Weekly/Monthly Limit Exhausted. Your limit will reset at ",
            "",
        ),
        "1316" => (
            "Usage limit reached for the past 5 hours. Insufficient balance for extra usage. Resets at ",
            ".",
        ),
        "1317" => (
            "Usage limit reached for the past 7 days. Insufficient balance for extra usage. Resets at ",
            ".",
        ),
        "1318" | "1320" => (
            "Usage limit reached for the past 5 hours. Extra usage is not available due to monthly spend limit. Resets at ",
            ".",
        ),
        "1319" | "1321" => (
            "Usage limit reached for the past 7 days. Extra usage is not available due to monthly spend limit. Resets at ",
            ".",
        ),
        _ => return None,
    };
    let rest = message.strip_prefix(prefix)?;
    let token = rest.strip_suffix(suffix)?;
    glm_timestamp(token)
}

fn glm_reset_1308(message: &str) -> Option<DateTime<Utc>> {
    let rest = message.strip_prefix("Usage limit reached for ")?;
    let (middle, token) = rest.split_once(". Your limit will reset at ")?;
    if !glm_number_unit(middle) {
        return None;
    }
    glm_timestamp(token)
}

fn glm_number_unit(middle: &str) -> bool {
    let parts: Vec<&str> = middle.split_whitespace().collect();
    if parts.len() != 2 {
        return false;
    }
    let number = glm_untick(parts[0]);
    let unit = glm_untick(parts[1]);
    !number.is_empty()
        && !unit.is_empty()
        && number.bytes().all(|b| b.is_ascii_digit())
        && unit.bytes().all(|b| b.is_ascii_lowercase())
}

fn glm_timestamp(token: &str) -> Option<DateTime<Utc>> {
    let unticked = glm_untick(token);
    if unticked.is_empty() || unticked.contains([' ', '\t']) {
        return None;
    }
    DateTime::parse_from_rfc3339(unticked)
        .ok()
        .map(|dt| dt.with_timezone(&Utc))
}

fn glm_untick(value: &str) -> &str {
    value
        .strip_prefix('`')
        .and_then(|s| s.strip_suffix('`'))
        .unwrap_or(value)
}

const KIMI_QUOTA_CODES: &[&str] = &["exceeded_current_quota_error", "insufficient_quota"];
const KIMI_OVERLOAD_CODES: &[&str] = &["overloaded_error", "engine_overloaded_error"];
const KIMI_RATE_CODES: &[&str] = &[
    "rate_limit_exceeded",
    "rate_limit_reached_error",
    "rate_limit_error",
];

fn kimi_message_outcome(message: &str) -> Option<(&'static str, CooldownClass, CooldownScope)> {
    match message {
        "You've reached your 5-hour usage limit. Your quota will reset when the current 5-hour window ends. To continue now, purchase extra usage or upgrade your plan: https://www.kimi.com/membership/subscription?tab=quota" => {
            Some((
                "kimi_quota_five_hour",
                CooldownClass::Quota,
                CooldownScope::Credential,
            ))
        }
        "You've reached your weekly (7-day) usage limit. Your quota will reset when the current 7-day window ends. To continue now, purchase extra usage or upgrade your plan: https://www.kimi.com/membership/subscription?tab=quota" => {
            Some((
                "kimi_quota_weekly",
                CooldownClass::Quota,
                CooldownScope::Credential,
            ))
        }
        "You've reached your monthly usage limit for this billing cycle. Your quota will be refreshed in the next cycle. To continue now, purchase extra usage or upgrade your plan: https://www.kimi.com/membership/subscription?tab=quota" => {
            Some((
                "kimi_quota_monthly",
                CooldownClass::Quota,
                CooldownScope::Credential,
            ))
        }
        "Your credit balance is insufficient. To continue, purchase extra usage or upgrade your plan: https://www.kimi.com/membership/subscription?tab=quota" => {
            Some((
                "kimi_credit_insufficient",
                CooldownClass::Quota,
                CooldownScope::Credential,
            ))
        }
        "Your organization's Extra Usage balance has run out. Please contact your organization admin to add more Extra Usage." => {
            Some((
                "kimi_org_extra_usage_exhausted",
                CooldownClass::Quota,
                CooldownScope::Credential,
            ))
        }
        "You've reached the Extra Usage limit set for your account by your organization. Please contact your organization admin to increase your limit." => {
            Some((
                "kimi_org_extra_usage_limit",
                CooldownClass::Quota,
                CooldownScope::Credential,
            ))
        }
        "You've reached your concurrent request limit. Please wait for your ongoing requests to finish and try again." => {
            Some((
                "kimi_concurrent_limit",
                CooldownClass::Concurrency,
                CooldownScope::Credential,
            ))
        }
        "We're receiving too many requests at the moment. Please wait a moment and try again." => {
            Some((
                "kimi_too_many_requests",
                CooldownClass::Rate,
                CooldownScope::Credential,
            ))
        }
        "The engine is currently overloaded, please try again later" => Some((
            "kimi_engine_overloaded",
            CooldownClass::Capacity,
            CooldownScope::Model,
        )),
        _ => None,
    }
}

pub(crate) fn classify_kimi(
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
    let (is_messages, failure) = extract_kimi_envelope(&doc.root())?;
    let retry_at = retry_at_from(None, headers, now);
    let fields = kimi_structured_fields(is_messages, &failure);
    if let Some(ref f) = fields {
        if let Some(code) = kimi_field_code(f, KIMI_QUOTA_CODES) {
            return Some(simple_classification(
                CooldownClass::Quota,
                CooldownScope::Credential,
                retry_at,
                format!("kimi_{code}"),
            ));
        }
        if let Some(code) = kimi_field_code(f, KIMI_OVERLOAD_CODES) {
            return Some(simple_classification(
                CooldownClass::Capacity,
                CooldownScope::Model,
                retry_at,
                format!("kimi_{code}"),
            ));
        }
    }
    if let Some(msg) = kimi_message(&failure)
        && let Some((env, class, scope)) = kimi_message_outcome(&msg)
    {
        return Some(simple_classification(class, scope, retry_at, env));
    }
    if let Some(ref f) = fields
        && let Some(code) = kimi_field_code(f, KIMI_RATE_CODES)
    {
        return Some(simple_classification(
            CooldownClass::Rate,
            CooldownScope::Credential,
            retry_at,
            format!("kimi_{code}"),
        ));
    }
    None
}

fn kimi_field_code<'a>(fields: &'a BTreeMap<String, String>, codes: &[&str]) -> Option<&'a str> {
    for name in ["code", "type"] {
        if let Some(val) = fields.get(name)
            && codes.contains(&val.as_str())
        {
            return Some(val.as_str());
        }
    }
    None
}

fn extract_kimi_envelope(root: &Value) -> Option<(bool, Value)> {
    let members = root.members();
    if !matches!(members.len(), 1 | 2) {
        return None;
    }
    let mut failure = None;
    for m in &members {
        match m.name.as_str() {
            "error" => failure = Some(m.value.clone()),
            "type" => {
                if members.len() != 2 || m.value.text().as_deref() != Some("error") {
                    return None;
                }
            }
            _ => return None,
        }
    }
    let fail = failure.filter(|v| v.kind() == Kind::Object)?;
    Some((members.len() == 2, fail))
}

fn kimi_structured_fields(is_messages: bool, failure: &Value) -> Option<BTreeMap<String, String>> {
    let mut fields = BTreeMap::new();
    for m in failure.members() {
        let text = m.value.text()?;
        if fields.insert(m.name.clone(), text).is_some() {
            return None;
        }
    }
    if fields.get("message").is_none_or(String::is_empty) {
        return None;
    }
    if is_messages {
        return (fields.len() == 2 && fields.contains_key("type")).then_some(fields);
    }
    fields
        .keys()
        .all(|k| matches!(k.as_str(), "code" | "type" | "message"))
        .then_some(fields)
}

fn kimi_message(failure: &Value) -> Option<String> {
    failure
        .lookup("message")
        .and_then(|v| v.text())
        .filter(|s| !s.is_empty())
}
