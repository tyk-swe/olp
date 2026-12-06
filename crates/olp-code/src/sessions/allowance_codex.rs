use chrono::{DateTime, TimeZone, Utc};
use olp_domain::code::{
    Allowance, AllowanceEvidence, AllowanceUnit, AllowanceWindow, Credits, normalize_limit_id,
};
use olp_domain::oif::{self, Kind, Limits, Value};

use crate::cooldowns::normalize_allowance;
use crate::sessions::allowance::MAX_USAGE_BYTES;
use crate::sessions::allowance_minimax::{FieldError, optional_i32, required_i32, unique_member};

pub fn parse_codex_usage(body: &[u8], now: DateTime<Utc>) -> Option<Allowance> {
    let doc = oif::parse_json(
        body,
        Limits {
            max_bytes: MAX_USAGE_BYTES,
            ..Limits::default()
        },
    )
    .ok()?;
    let root = doc.root();
    let plan = unique_member(&root, "plan_type").ok()??;
    if plan.text().is_none_or(|t| t.is_empty()) {
        return None;
    }
    let mut windows = parse_codex_rate_limit(&root, "codex", now)?;
    let credits = parse_codex_credits(&root, now).ok()?;
    if let Some(additional) = unique_member(&root, "additional_rate_limits").ok()? {
        match additional.kind() {
            Kind::Null => {}
            Kind::Array => {
                for entry in additional.elements() {
                    if let Some(extra) = parse_codex_additional(&entry, now).ok()? {
                        windows.extend(extra);
                    }
                }
            }
            _ => return None,
        }
    }
    let mut allowance = Allowance {
        observed_at: now,
        windows,
        credits,
        remaining_tokens: None,
        remaining_requests: None,
        token_observation: None,
        request_observation: None,
    };
    normalize_allowance(&mut allowance);
    if allowance.windows.is_empty() && allowance.credits.is_none() {
        return None;
    }
    allowance.validate().ok()?;
    Some(allowance)
}

fn parse_codex_rate_limit(
    parent: &Value,
    limit: &str,
    now: DateTime<Utc>,
) -> Option<Vec<AllowanceWindow>> {
    let Some(value) = unique_member(parent, "rate_limit").ok()? else {
        return Some(Vec::new());
    };
    if value.kind() == Kind::Null {
        return Some(Vec::new());
    }
    if value.kind() != Kind::Object {
        return None;
    }
    for flag_name in ["allowed", "limit_reached"] {
        let flag = unique_member(&value, flag_name).ok()??;
        if flag.kind() != Kind::Boolean {
            return None;
        }
    }
    let mut windows = Vec::new();
    for name in ["primary", "secondary"] {
        let key = format!("{name}_window");
        if let Some(snapshot) = unique_member(&value, &key).ok()?
            && snapshot.kind() != Kind::Null
        {
            windows.push(parse_codex_window(&snapshot, limit, name, now)?);
        }
    }
    Some(windows)
}

fn parse_codex_additional(
    entry: &Value,
    now: DateTime<Utc>,
) -> Result<Option<Vec<AllowanceWindow>>, FieldError> {
    if entry.kind() != Kind::Object {
        return Err(FieldError);
    }
    let Some(name_val) = unique_member(entry, "limit_name")? else {
        return Ok(None);
    };
    let Some(text) = name_val.text() else {
        return Ok(None);
    };
    let Some(limit) = normalize_limit_id(&text) else {
        return Ok(None);
    };
    if let Some(feature) = unique_member(entry, "metered_feature")?
        && feature.kind() != Kind::String
    {
        return Err(FieldError);
    }
    parse_codex_rate_limit(entry, &limit, now)
        .map(Some)
        .ok_or(FieldError)
}

fn parse_codex_window(
    snapshot: &Value,
    limit: &str,
    name: &str,
    now: DateTime<Utc>,
) -> Option<AllowanceWindow> {
    if snapshot.kind() != Kind::Object {
        return None;
    }
    let used = required_i32(snapshot, "used_percent")?;
    let seconds = required_i32(snapshot, "limit_window_seconds")?;
    let reset_at = required_i32(snapshot, "reset_at")?;
    if used < 0 || seconds < 0 || reset_at <= 0 {
        return None;
    }
    if let Some(after) = optional_i32(snapshot, "reset_after_seconds").ok()?
        && after < 0
    {
        return None;
    }
    let reset = Utc.timestamp_opt(i64::from(reset_at), 0).single()?;
    let used_f64 = f64::from(used);
    let window_minutes = (seconds > 0 && seconds % 60 == 0).then(|| i64::from(seconds / 60));
    let window = AllowanceWindow {
        limit_id: limit.to_owned(),
        window: name.to_owned(),
        unit: AllowanceUnit::Percent,
        evidence: AllowanceEvidence::Active,
        used_percent: used_f64,
        remaining_percent: (100.0 - used_f64).max(0.0),
        used_value: None,
        remaining_value: None,
        window_minutes,
        resets_at: Some(reset),
        observed_at: now,
    };
    window.validate().ok()?;
    Some(window)
}

fn parse_codex_credits(root: &Value, now: DateTime<Utc>) -> Result<Option<Credits>, FieldError> {
    let Some(value) = unique_member(root, "credits")? else {
        return Ok(None);
    };
    if value.kind() == Kind::Null {
        return Ok(None);
    }
    if value.kind() != Kind::Object {
        return Err(FieldError);
    }
    let has_credits = unique_member(&value, "has_credits")?.ok_or(FieldError)?;
    let unlimited = unique_member(&value, "unlimited")?.ok_or(FieldError)?;
    if has_credits.kind() != Kind::Boolean || unlimited.kind() != Kind::Boolean {
        return Err(FieldError);
    }
    let balance = match unique_member(&value, "balance")? {
        None => None,
        Some(v) if v.kind() == Kind::Null => None,
        Some(v) => Some(v.text().ok_or(FieldError)?),
    };
    let credits = Credits {
        has_credits: has_credits.raw() == "true",
        unlimited: unlimited.raw() == "true",
        balance,
        observed_at: now,
    };
    credits.validate().map_err(|_| FieldError)?;
    Ok(Some(credits))
}
