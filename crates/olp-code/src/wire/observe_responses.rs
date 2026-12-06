use std::collections::BTreeSet;

use chrono::{DateTime, Utc};
use olp_domain::code::{
    Allowance, AllowanceEvidence, AllowanceUnit, AllowanceWindow, Credits, Usage,
    normalize_limit_id,
};
use olp_domain::oif::{self, Kind, Limits, Value};

use crate::contract::{Observation, Outcome};
use crate::cooldowns::normalize_allowance;
use crate::headers::Headers;
use crate::wire::observe::{allowance_charge, rejection_body};
use crate::wire::{MAX_BODY, Observer, count_int, is_terminal_response_event};

const MAX_RESET_UNIX: i64 = 253_402_300_800;

pub struct ResponsesObserver {
    allowance: bool,
}

impl ResponsesObserver {
    pub const fn new(observe_allowance: bool) -> Self {
        Self {
            allowance: observe_allowance,
        }
    }

    fn strip(&self, mut obs: Observation) -> Observation {
        if !self.allowance {
            obs.allowance = None;
        }
        obs
    }
}

impl Observer for ResponsesObserver {
    fn event(&mut self, data: &[u8]) -> Observation {
        self.strip(observe_responses(data, false))
    }

    fn unary(&mut self, body: &[u8]) -> Observation {
        self.strip(observe_responses(body, true))
    }

    fn finish(&mut self) -> Option<Observation> {
        None
    }
}

pub fn observe_responses(body: &[u8], unary: bool) -> Observation {
    let Ok(doc) = oif::parse_json(
        body,
        Limits {
            max_bytes: MAX_BODY,
            ..Limits::default()
        },
    ) else {
        return Observation::default();
    };
    let mut root = doc.root();
    let now = Utc::now();
    let kind = root
        .lookup("type")
        .and_then(|v| v.text())
        .unwrap_or_default();
    if kind == "codex.rate_limits" {
        return Observation {
            allowance: event_allowance(&root, now),
            ..Observation::default()
        };
    }
    if kind == "error" {
        return observe_responses_error(&root, body, now);
    }
    if unary
        && root.len() == 1
        && root
            .lookup("error")
            .is_some_and(|v| v.kind() == Kind::Object)
    {
        return Observation {
            rejection_body: rejection_body(body),
            ..Observation::default()
        };
    }
    let mut terminal = is_terminal_response_event(&kind);
    let mut successful = kind == "response.completed";
    let mut outcome_kind = kind.strip_prefix("response.").unwrap_or(&kind).to_owned();
    if terminal && let Some(resp) = root.lookup("response") {
        root = resp;
    }
    if unary {
        let (t, s, ok_kind) = unary_responses_outcome(&root);
        terminal = t;
        successful = s;
        outcome_kind = ok_kind;
    }
    if !terminal {
        return Observation::default();
    }
    let id = root.lookup("id").and_then(|v| v.text()).unwrap_or_default();
    let usage_node = root.lookup("usage");
    let mut u = usage_node
        .as_ref()
        .map_or_else(Usage::default, |usage| Usage {
            total: usage.lookup("total_tokens").as_ref().and_then(count_int),
            input: usage.lookup("input_tokens").as_ref().and_then(count_int),
            output: usage.lookup("output_tokens").as_ref().and_then(count_int),
            cached: usage
                .lookup("input_tokens_details")
                .and_then(|d| d.lookup("cached_tokens"))
                .as_ref()
                .and_then(count_int),
            reasoning: usage
                .lookup("output_tokens_details")
                .and_then(|d| d.lookup("reasoning_tokens"))
                .as_ref()
                .and_then(count_int),
        });
    if u.validate().is_err() {
        u = Usage::default();
    }
    Observation {
        terminal: true,
        successful,
        outcome: Some(Outcome {
            origin: "upstream".to_owned(),
            kind: outcome_kind,
            upstream_status: None,
            observed_at: now,
        }),
        usage: u,
        response_id: id,
        allowance_charge: usage_node.as_ref().and_then(allowance_charge),
        ..Observation::default()
    }
}

fn observe_responses_error(root: &Value, body: &[u8], now: DateTime<Utc>) -> Observation {
    let raw_status = root
        .lookup("status")
        .and_then(|v| v.raw().parse::<u16>().ok())
        .filter(|&s| s != 0)
        .or_else(|| {
            root.lookup("status_code")
                .and_then(|v| v.raw().parse::<u16>().ok())
        })
        .unwrap_or(0);
    let status = if (400..=599).contains(&raw_status) {
        raw_status
    } else {
        0
    };
    let mut headers = Headers::new();
    if let Some(h) = root.lookup("headers") {
        for member in h.members() {
            if let Some(text) = member.value.text() {
                headers.add(member.name, text);
            } else if member.value.kind() == Kind::Number {
                headers.add(member.name, member.value.raw());
            }
        }
    }
    Observation {
        terminal: true,
        status,
        retry_after: headers.values("Retry-After"),
        outcome: Some(Outcome {
            origin: "upstream".to_owned(),
            kind: "failed".to_owned(),
            upstream_status: (status != 0).then_some(i32::from(status)),
            observed_at: now,
        }),
        allowance: codex_allowance(&headers, now),
        rejection_body: rejection_body(body),
        ..Observation::default()
    }
}

fn unary_responses_outcome(root: &Value) -> (bool, bool, String) {
    let status = root
        .lookup("status")
        .and_then(|v| v.text())
        .unwrap_or_default();
    let mut terminal = is_terminal_response_event(&format!("response.{status}"));
    let mut successful = status == "completed";
    let mut outcome_kind = status.clone();
    let object = root
        .lookup("object")
        .and_then(|v| v.text())
        .unwrap_or_default();
    if object == "response.compaction" && (status.is_empty() || status == "completed") {
        terminal = true;
        successful = root.lookup("error").is_none_or(|v| v.kind() == Kind::Null);
        outcome_kind = if successful {
            "completed".to_owned()
        } else {
            "failed".to_owned()
        };
    }
    (terminal, successful, outcome_kind)
}

pub fn codex_allowance(headers: &Headers, now: DateTime<Utc>) -> Option<Allowance> {
    let mut result = Allowance {
        windows: Vec::new(),
        credits: None,
        remaining_tokens: None,
        remaining_requests: None,
        token_observation: None,
        request_observation: None,
        observed_at: now,
    };
    let mut prefixes = BTreeSet::from(["x-codex".to_owned()]);
    for (name, _) in headers.iter() {
        let lower = name.to_ascii_lowercase();
        for window in ["primary", "secondary"] {
            let suffix = format!("-{window}-used-percent");
            if lower.starts_with("x-")
                && let Some(prefix) = lower.strip_suffix(&suffix)
            {
                prefixes.insert(prefix.to_owned());
            }
        }
    }
    for prefix in prefixes {
        let Some(id) = normalize_limit_id(prefix.strip_prefix("x-").unwrap_or(&prefix)) else {
            continue;
        };
        for kind in ["primary", "secondary"] {
            let base = format!("{prefix}-{kind}");
            let used = headers
                .single_raw(&format!("{base}-used-percent"))
                .unwrap_or_default();
            let mins = headers
                .single_raw(&format!("{base}-window-minutes"))
                .unwrap_or_default();
            let reset = headers
                .single_raw(&format!("{base}-reset-at"))
                .unwrap_or_default();
            if let Some(w) = parse_allowance_window(&id, kind, &used, &mins, &reset, now)
                && (w.used_percent != 0.0
                    || w.window_minutes.is_some_and(|m| m != 0)
                    || w.resets_at.is_some())
            {
                result.windows.push(w);
            }
        }
    }
    result.credits = parse_codex_credits(
        &headers
            .single_raw("x-codex-credits-has-credits")
            .unwrap_or_default(),
        &headers
            .single_raw("x-codex-credits-unlimited")
            .unwrap_or_default(),
        &headers
            .single_raw("x-codex-credits-balance")
            .unwrap_or_default(),
        now,
    );
    finish_allowance(result)
}

fn event_allowance(root: &Value, now: DateTime<Utc>) -> Option<Allowance> {
    let raw_id = root
        .lookup("metered_limit_name")
        .and_then(|v| v.text())
        .filter(|s| !s.is_empty())
        .or_else(|| {
            root.lookup("limit_name")
                .and_then(|v| v.text())
                .filter(|s| !s.is_empty())
        })
        .unwrap_or_else(|| "codex".to_owned());
    let limit = normalize_limit_id(&raw_id)?;
    let mut result = Allowance {
        windows: Vec::new(),
        credits: None,
        remaining_tokens: None,
        remaining_requests: None,
        token_observation: None,
        request_observation: None,
        observed_at: now,
    };
    if let Some(rate_limits) = root.lookup("rate_limits") {
        for kind in ["primary", "secondary"] {
            if let Some(val) = rate_limits.lookup(kind) {
                let used = val.lookup("used_percent");
                let mins = val.lookup("window_minutes");
                let reset = val.lookup("reset_at");
                let used_s = used.as_ref().map_or("", Value::raw);
                let mins_s = mins.as_ref().map_or("", Value::raw);
                let reset_s = reset.as_ref().map_or("", Value::raw);
                if let Some(w) = parse_allowance_window(&limit, kind, used_s, mins_s, reset_s, now)
                {
                    result.windows.push(w);
                }
            }
        }
    }
    if let Some(c) = root.lookup("credits") {
        let has = c.lookup("has_credits");
        let unlim = c.lookup("unlimited");
        let bal = c
            .lookup("balance")
            .and_then(|v| v.text())
            .unwrap_or_default();
        result.credits = parse_codex_credits(
            has.as_ref().map_or("", Value::raw),
            unlim.as_ref().map_or("", Value::raw),
            &bal,
            now,
        );
    }
    finish_allowance(result)
}

fn parse_allowance_window(
    id: &str,
    kind: &str,
    used_text: &str,
    minutes_text: &str,
    reset_text: &str,
    now: DateTime<Utc>,
) -> Option<AllowanceWindow> {
    let used: f64 = used_text.parse().ok()?;
    #[allow(
        clippy::cast_precision_loss,
        reason = "2^53 - 1 is exact in IEEE-754 f64"
    )]
    let max_safe = ((1_i64 << 53) - 1) as f64;
    if !used.is_finite() || used < 0.0 || used > max_safe {
        return None;
    }
    let window_minutes = minutes_text
        .parse::<i64>()
        .ok()
        .filter(|&m| (0..=((1_i64 << 53) - 1)).contains(&m));
    let resets_at = reset_text
        .parse::<i64>()
        .ok()
        .filter(|&s| s > 0 && s < MAX_RESET_UNIX)
        .and_then(|s| DateTime::from_timestamp(s, 0));
    let w = AllowanceWindow {
        limit_id: id.to_owned(),
        window: kind.to_owned(),
        unit: AllowanceUnit::Percent,
        evidence: AllowanceEvidence::Passive,
        used_percent: used,
        remaining_percent: (100.0 - used).max(0.0),
        used_value: None,
        remaining_value: None,
        window_minutes,
        resets_at,
        observed_at: now,
    };
    w.validate().ok()?;
    Some(w)
}

fn parse_codex_credits(
    has_text: &str,
    unlimited_text: &str,
    balance: &str,
    now: DateTime<Utc>,
) -> Option<Credits> {
    let parse_bool = |s: &str| match s.to_ascii_lowercase().as_str() {
        "true" | "1" => Some(true),
        "false" | "0" => Some(false),
        _ => None,
    };
    let has_credits = parse_bool(has_text)?;
    let unlimited = parse_bool(unlimited_text)?;
    let mut credits = Credits {
        has_credits,
        unlimited,
        balance: None,
        observed_at: now,
    };
    let trimmed = balance.trim();
    if !trimmed.is_empty() {
        credits.balance = Some(trimmed.to_owned());
        if credits.validate().is_err() {
            credits.balance = None;
        }
    }
    Some(credits)
}

fn finish_allowance(mut a: Allowance) -> Option<Allowance> {
    normalize_allowance(&mut a);
    if (a.windows.is_empty() && a.credits.is_none()) || a.validate().is_err() {
        return None;
    }
    Some(a)
}
