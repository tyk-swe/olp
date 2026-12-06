use std::collections::BTreeMap;

use chrono::{DateTime, TimeZone, Utc};
use olp_domain::code::{Allowance, AllowanceEvidence, AllowanceUnit, AllowanceWindow};
use olp_domain::oif::{self, Kind, Limits, Value};

use crate::cooldowns::normalize_allowance;
use crate::sessions::allowance::MAX_USAGE_BYTES;

pub const MINIMAX_REMAINS_URL: &str = "https://api.minimax.io/v1/token_plan/remains";
pub const MINIMAX_REMAINS_URL_CN: &str = "https://api.minimax.cn/v1/token_plan/remains";

const MAX_EPOCH_SECONDS: i64 = 253_402_300_800;
const MAX_EPOCH_MILLIS: i64 = MAX_EPOCH_SECONDS * 1000;

const REMAINS_REQUIRED_INT_FIELDS: [&str; 10] = [
    "start_time",
    "end_time",
    "remains_time",
    "current_interval_total_count",
    "current_interval_usage_count",
    "current_weekly_total_count",
    "current_weekly_usage_count",
    "weekly_start_time",
    "weekly_end_time",
    "weekly_remains_time",
];

pub fn parse_minimax_remains(
    body: &[u8],
    account_models: &[String],
    now: DateTime<Utc>,
) -> Option<Allowance> {
    let doc = oif::parse_json(
        body,
        Limits {
            max_bytes: MAX_USAGE_BYTES,
            ..Limits::default()
        },
    )
    .ok()?;
    let root = doc.root();
    if root.kind() != Kind::Object || !remains_base_ok(&root) {
        return None;
    }
    let remains = unique_member(&root, "model_remains").ok()??;
    if remains.kind() != Kind::Array {
        return None;
    }
    let elements = remains.elements();
    if !elements.iter().all(remains_row_types_valid) {
        return None;
    }
    let bucket = select_coding_bucket(&elements, account_models)?;
    let windows = remains_windows(bucket, now)?;
    if windows.is_empty() {
        return None;
    }
    let mut allowance = Allowance {
        observed_at: now,
        windows,
        credits: None,
        remaining_tokens: None,
        remaining_requests: None,
        token_observation: None,
        request_observation: None,
    };
    normalize_allowance(&mut allowance);
    allowance.validate().ok()?;
    Some(allowance)
}

fn remains_base_ok(root: &Value) -> bool {
    let Ok(maybe_base) = unique_member(root, "base_resp") else {
        return false;
    };
    let Some(base) = maybe_base else {
        return true;
    };
    if base.kind() != Kind::Object {
        return false;
    }
    if required_i64(&base, "status_code") != Some(0) {
        return false;
    }
    match unique_member(&base, "status_msg") {
        Err(FieldError) => false,
        Ok(None) => true,
        Ok(Some(msg)) => msg.kind() == Kind::String,
    }
}

fn remains_row_types_valid(element: &Value) -> bool {
    if element.kind() != Kind::Object {
        return false;
    }
    for name in REMAINS_REQUIRED_INT_FIELDS {
        if required_i64(element, name).is_none() {
            return false;
        }
    }
    for name in [
        "current_interval_status",
        "current_weekly_status",
        "weekly_boost_permille",
    ] {
        if optional_i64(element, name).is_err() {
            return false;
        }
    }
    for name in [
        "current_interval_remaining_percent",
        "current_weekly_remaining_percent",
    ] {
        let Ok(maybe_val) = unique_member(element, name) else {
            return false;
        };
        if let Some(value) = maybe_val {
            if value.kind() != Kind::Number {
                return false;
            }
            let Ok(parsed) = value.raw().parse::<f64>() else {
                return false;
            };
            if !parsed.is_finite() {
                return false;
            }
        }
    }
    true
}

fn select_coding_bucket<'a>(elements: &'a [Value], account_models: &[String]) -> Option<&'a Value> {
    let mut rows = Vec::with_capacity(elements.len());
    for element in elements {
        let name_val = unique_member(element, "model_name").ok()??;
        let name = name_val.text()?;
        rows.push((element, name));
    }
    let candidates: Vec<(&'a Value, String)> = rows
        .into_iter()
        .filter(|(_, name)| {
            name == "general"
                || name == "MiniMax-M*"
                || (name.starts_with("MiniMax-M") && account_models.iter().any(|m| m == name))
        })
        .collect();
    if candidates.len() == 1 {
        return Some(candidates[0].0);
    }
    if candidates.is_empty() {
        return None;
    }
    let exact: Vec<(&'a Value, String)> = candidates
        .into_iter()
        .filter(|(_, name)| account_models.iter().any(|m| m == name))
        .collect();
    if exact.len() == 1 {
        Some(exact[0].0)
    } else {
        None
    }
}

fn remains_windows(bucket: &Value, now: DateTime<Utc>) -> Option<Vec<AllowanceWindow>> {
    let mut required = BTreeMap::new();
    for name in REMAINS_REQUIRED_INT_FIELDS {
        let value = required_i64(bucket, name)?;
        if value < 0 {
            return None;
        }
        required.insert(name, value);
    }
    if let Some(boost) = optional_i64(bucket, "weekly_boost_permille").ok()?
        && boost < 0
    {
        return None;
    }
    let specs = [
        (
            "primary",
            required["start_time"],
            required["end_time"],
            "current_interval_remaining_percent",
            "current_interval_status",
        ),
        (
            "weekly",
            required["weekly_start_time"],
            required["weekly_end_time"],
            "current_weekly_remaining_percent",
            "current_weekly_status",
        ),
    ];
    let mut windows = Vec::new();
    for (name, start, end, pct_field, status_field) in specs {
        let pct = optional_percent(bucket, pct_field).ok()?;
        let status = optional_i64(bucket, status_field).ok()?;
        if let Some(code) = status
            && !(1..=3).contains(&code)
        {
            return None;
        }
        let remaining = if status == Some(2) { Some(0.0) } else { pct };
        let Some(remaining) = remaining else {
            continue;
        };
        if !(1..MAX_EPOCH_MILLIS).contains(&end) || !(0..MAX_EPOCH_MILLIS).contains(&start) {
            return None;
        }
        let reset = Utc.timestamp_millis_opt(end).single()?;
        let span = end - start;
        let window_minutes = (span > 0 && span % 60_000 == 0).then_some(span / 60_000);
        let window = AllowanceWindow {
            limit_id: "minimax".to_owned(),
            window: name.to_owned(),
            unit: AllowanceUnit::Percent,
            evidence: AllowanceEvidence::Active,
            used_percent: 100.0 - remaining,
            remaining_percent: remaining,
            used_value: None,
            remaining_value: None,
            window_minutes,
            resets_at: Some(reset),
            observed_at: now,
        };
        window.validate().ok()?;
        windows.push(window);
    }
    Some(windows)
}

pub(crate) struct FieldError;

pub(crate) fn unique_member(object: &Value, name: &str) -> Result<Option<Value>, FieldError> {
    if object.kind() != Kind::Object {
        return Err(FieldError);
    }
    let mut found = None;
    for member in object.members() {
        if member.name == name {
            if found.is_some() {
                return Err(FieldError);
            }
            found = Some(member.value);
        }
    }
    Ok(found)
}

pub(crate) fn required_i32(object: &Value, name: &str) -> Option<i32> {
    optional_i32(object, name).ok()?
}

pub(crate) fn optional_i32(object: &Value, name: &str) -> Result<Option<i32>, FieldError> {
    let Some(val) = unique_member(object, name)? else {
        return Ok(None);
    };
    if val.kind() != Kind::Number {
        return Err(FieldError);
    }
    val.raw().parse::<i32>().map(Some).map_err(|_| FieldError)
}

pub(crate) fn required_i64(object: &Value, name: &str) -> Option<i64> {
    optional_i64(object, name).ok()?
}

pub(crate) fn optional_i64(object: &Value, name: &str) -> Result<Option<i64>, FieldError> {
    let Some(val) = unique_member(object, name)? else {
        return Ok(None);
    };
    if val.kind() != Kind::Number {
        return Err(FieldError);
    }
    val.raw().parse::<i64>().map(Some).map_err(|_| FieldError)
}

fn optional_percent(object: &Value, name: &str) -> Result<Option<f64>, FieldError> {
    let Some(val) = unique_member(object, name)? else {
        return Ok(None);
    };
    if val.kind() != Kind::Number {
        return Err(FieldError);
    }
    let parsed = val.raw().parse::<f64>().map_err(|_| FieldError)?;
    if !parsed.is_finite() || !(0.0..=100.0).contains(&parsed) {
        return Err(FieldError);
    }
    Ok(Some(parsed))
}
