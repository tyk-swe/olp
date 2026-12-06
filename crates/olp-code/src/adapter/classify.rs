use chrono::{DateTime, Duration, Utc};
use olp_platform::upstream::{
    Acceptance, Class as UpstreamClass, Classifier, Evidence, UpstreamError,
};

use crate::adapter::classify_antigravity::{
    lookup_text, parse_unit_float, parse_unix_seconds, rejection_document, rejection_retry_at,
    retry_at_from, retry_at_with_default, simple_classification,
};
use crate::adapter::{Classification, CooldownScope, Endpoint, ObservationPolicy, Rejection};
use crate::cooldowns::CooldownClass;
use crate::headers::Headers;

const EDGE_MIN_COOLDOWN_SECS: i64 = 10;

pub fn classify_edge(
    status: u16,
    body: &[u8],
    headers: &Headers,
    now: DateTime<Utc>,
) -> Option<Classification> {
    if is_cloudflare_challenge(status, headers, body) {
        let min_retry = now + Duration::seconds(EDGE_MIN_COOLDOWN_SECS);
        let retry_at = retry_at_with_default(
            None,
            headers,
            now,
            Duration::seconds(EDGE_MIN_COOLDOWN_SECS),
        )
        .max(min_retry);
        return Some(Classification {
            class: CooldownClass::Rate,
            scope: CooldownScope::Credential,
            retry_at: Some(retry_at),
            envelope: "edge_cloudflare_challenge".to_owned(),
            not_executed: false,
            suppress_fallback: false,
            evict_edge_pool: true,
            deactivate_credential: false,
            retry_in_place: false,
        });
    }
    if is_region_blocked(status, body) {
        return Some(Classification {
            class: CooldownClass::Capacity,
            scope: CooldownScope::Credential,
            retry_at: Some(now + Duration::seconds(EDGE_MIN_COOLDOWN_SECS)),
            envelope: "edge_region_blocked".to_owned(),
            not_executed: false,
            suppress_fallback: false,
            evict_edge_pool: true,
            deactivate_credential: false,
            retry_in_place: false,
        });
    }
    None
}

fn is_cloudflare_challenge(status: u16, headers: &Headers, body: &[u8]) -> bool {
    if (520..=526).contains(&status) || status != 403 {
        return false;
    }
    if headers
        .single_trimmed("Cf-Mitigated")
        .is_some_and(|v| !v.is_empty())
    {
        return true;
    }
    let lower = String::from_utf8_lossy(body).to_ascii_lowercase();
    lower.contains("challenge-platform")
        || (lower.contains("just a moment") && lower.contains("cloudflare"))
}

fn is_region_blocked(status: u16, body: &[u8]) -> bool {
    if !matches!(status, 400 | 403) {
        return false;
    }
    String::from_utf8_lossy(body)
        .to_ascii_lowercase()
        .contains("user location is not supported")
}

pub(crate) fn classify_codex(
    endpoint: &Endpoint,
    status: u16,
    body: &[u8],
    headers: &Headers,
    now: DateTime<Utc>,
) -> Option<Classification> {
    if endpoint.observation != ObservationPolicy::CodexAllowance || status != 429 {
        return None;
    }
    let (doc, type_name, code, single) = rejection_document(body)?;
    if type_name == "usage_limit_reached" {
        let not_executed = if single {
            let outcome = Classifier {
                at_most_once: true,
                ..Classifier::default()
            }
            .classify(&Evidence {
                reached: true,
                status: Some(status),
                error: Some(UpstreamError {
                    kind: type_name,
                    code,
                    message: String::new(),
                }),
                ..Evidence::default()
            });
            outcome.acceptance == Acceptance::Terminal && outcome.class == UpstreamClass::RateLimit
        } else {
            false
        };
        return Some(Classification {
            class: CooldownClass::Quota,
            scope: CooldownScope::Credential,
            retry_at: Some(rejection_retry_at(&doc, headers, now)),
            envelope: "codex_usage_limit_reached".to_owned(),
            not_executed,
            suppress_fallback: false,
            evict_edge_pool: false,
            deactivate_credential: false,
            retry_in_place: false,
        });
    }
    let capacity_codes = [
        "turn_rate_limit_exceeded",
        "model_at_capacity",
        "model_is_at_capacity",
    ];
    if capacity_codes.contains(&type_name.as_str()) || capacity_codes.contains(&code.as_str()) {
        let envelope =
            if type_name == "turn_rate_limit_exceeded" || code == "turn_rate_limit_exceeded" {
                "codex_turn_rate_limit_exceeded"
            } else {
                "codex_model_at_capacity"
            };
        return Some(Classification {
            class: CooldownClass::Capacity,
            scope: CooldownScope::Model,
            retry_at: Some(rejection_retry_at(&doc, headers, now)),
            envelope: envelope.to_owned(),
            not_executed: false,
            suppress_fallback: false,
            evict_edge_pool: false,
            deactivate_credential: false,
            retry_in_place: false,
        });
    }
    None
}

pub(crate) fn codex_initial_rejection(
    endpoint: &Endpoint,
    status: u16,
    body: &[u8],
    headers: &Headers,
    now: DateTime<Utc>,
) -> Option<Rejection> {
    if endpoint.observation != ObservationPolicy::CodexAllowance || status != 401 {
        return None;
    }
    let (doc, type_name, code, single) = rejection_document(body)?;
    if !single || type_name != "authentication_error" || code != "invalid_api_key" {
        return None;
    }
    let outcome = Classifier {
        at_most_once: true,
        ..Classifier::default()
    }
    .classify(&Evidence {
        reached: true,
        status: Some(status),
        error: Some(UpstreamError {
            kind: type_name,
            code,
            message: String::new(),
        }),
        ..Evidence::default()
    });
    if outcome.acceptance != Acceptance::Terminal || outcome.class != UpstreamClass::Credential {
        return None;
    }
    Some(Rejection {
        class: outcome.class,
        envelope: "codex_invalid_api_key".to_owned(),
        retry_at: Some(rejection_retry_at(&doc, headers, now)),
    })
}

struct ClaudeRateLimit {
    status: String,
    five_hour_status: String,
    seven_day_status: String,
    seven_day_oi: String,
    overage_status: String,
    five_hour_util: Option<f64>,
    seven_day_util: Option<f64>,
    reset_at: Option<DateTime<Utc>>,
    five_hour_reset_at: Option<DateTime<Utc>>,
    seven_day_reset_at: Option<DateTime<Utc>>,
}

fn parse_claude_rate_limit(headers: &Headers) -> Option<ClaudeRateLimit> {
    let h = |name: &str| {
        headers
            .single_trimmed(name)
            .unwrap_or_default()
            .to_ascii_lowercase()
    };
    let info = ClaudeRateLimit {
        status: h("Anthropic-Ratelimit-Unified-Status"),
        five_hour_status: h("Anthropic-Ratelimit-Unified-5h-Status"),
        seven_day_status: h("Anthropic-Ratelimit-Unified-7d-Status"),
        seven_day_oi: h("Anthropic-Ratelimit-Unified-7d_oi-Status"),
        overage_status: h("Anthropic-Ratelimit-Unified-Overage-Status"),
        five_hour_util: parse_unit_float(
            &headers
                .single_trimmed("Anthropic-Ratelimit-Unified-5h-Utilization")
                .unwrap_or_default(),
        ),
        seven_day_util: parse_unit_float(
            &headers
                .single_trimmed("Anthropic-Ratelimit-Unified-7d-Utilization")
                .unwrap_or_default(),
        ),
        reset_at: parse_unix_seconds(
            &headers
                .single_trimmed("Anthropic-Ratelimit-Unified-Reset")
                .unwrap_or_default(),
        ),
        five_hour_reset_at: parse_unix_seconds(
            &headers
                .single_trimmed("Anthropic-Ratelimit-Unified-5h-Reset")
                .unwrap_or_default(),
        ),
        seven_day_reset_at: parse_unix_seconds(
            &headers
                .single_trimmed("Anthropic-Ratelimit-Unified-7d-Reset")
                .unwrap_or_default(),
        ),
    };
    let present = !info.status.is_empty()
        || !info.five_hour_status.is_empty()
        || !info.seven_day_status.is_empty()
        || !info.seven_day_oi.is_empty()
        || !info.overage_status.is_empty()
        || info.five_hour_util.is_some()
        || info.seven_day_util.is_some()
        || info.reset_at.is_some();
    present.then_some(info)
}

pub(crate) fn classify_claude(
    _endpoint: &Endpoint,
    status: u16,
    body: &[u8],
    headers: &Headers,
    now: DateTime<Utc>,
) -> Option<Classification> {
    if status == 529 {
        return Some(simple_classification(
            CooldownClass::Capacity,
            CooldownScope::Model,
            retry_at_from(None, headers, now),
            "claude_overloaded",
        ));
    }
    if status != 429 {
        return None;
    }
    if let Some(unified) = parse_claude_rate_limit(headers)
        && let Some(c) = classify_claude_unified(&unified, headers, now)
    {
        return Some(c);
    }
    let (doc, type_name, _, _) = rejection_document(body)?;
    let message = lookup_text(&doc, "/error/message").unwrap_or_default();
    match type_name.as_str() {
        "overloaded_error" => Some(simple_classification(
            CooldownClass::Capacity,
            CooldownScope::Model,
            retry_at_from(None, headers, now),
            "claude_overloaded",
        )),
        "rate_limit_error" => Some(simple_classification(
            CooldownClass::Rate,
            CooldownScope::Credential,
            retry_at_from(None, headers, now),
            "claude_rate_limit",
        )),
        "billing_error" => Some(simple_classification(
            CooldownClass::Quota,
            CooldownScope::Credential,
            retry_at_from(None, headers, now),
            "claude_billing_error",
        )),
        _ if message.to_ascii_lowercase().contains("overloaded") => Some(simple_classification(
            CooldownClass::Capacity,
            CooldownScope::Model,
            retry_at_from(None, headers, now),
            "claude_overloaded",
        )),
        _ => None,
    }
}

fn classify_claude_unified(
    u: &ClaudeRateLimit,
    headers: &Headers,
    now: DateTime<Utc>,
) -> Option<Classification> {
    if u.seven_day_status == "rejected"
        || (u.status == "rejected" && u.seven_day_util.is_some_and(|v| v >= 1.0))
    {
        let reset = u.seven_day_reset_at.or(u.reset_at);
        return Some(simple_classification(
            CooldownClass::Quota,
            CooldownScope::Credential,
            retry_at_from(reset, headers, now),
            "claude_unified_7d",
        ));
    }
    if u.five_hour_status == "rejected"
        || (u.status == "rejected" && u.five_hour_util.is_some_and(|v| v >= 1.0))
    {
        let reset = u.five_hour_reset_at.or(u.reset_at);
        return Some(simple_classification(
            CooldownClass::Quota,
            CooldownScope::Credential,
            retry_at_from(reset, headers, now),
            "claude_unified_5h",
        ));
    }
    if u.seven_day_oi == "rejected" {
        return Some(simple_classification(
            CooldownClass::Quota,
            CooldownScope::Model,
            retry_at_from(u.reset_at, headers, now),
            "claude_unified_7d_oi",
        ));
    }
    if u.overage_status == "rejected" {
        return Some(simple_classification(
            CooldownClass::Quota,
            CooldownScope::Model,
            retry_at_from(u.reset_at, headers, now),
            "claude_unified_overage",
        ));
    }
    if u.status == "rejected" {
        return Some(simple_classification(
            CooldownClass::Quota,
            CooldownScope::Credential,
            retry_at_from(u.reset_at, headers, now),
            "claude_unified_quota",
        ));
    }
    None
}
