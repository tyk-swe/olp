use redis::Value;

use crate::types::MAX_COUNTER;

pub const LIMITS_RESPONSE_VERSION: i64 = 2;
pub const COST_RESPONSE_VERSION: i64 = 1;
pub const FIXED_WINDOW_MS: i64 = 60_000;
pub const DAY_MS: i64 = 86_400_000;
pub const MAX_MONTH_MS: i64 = 33 * DAY_MS;
pub const MAX_WINDOW_ID: i64 = MAX_COUNTER / FIXED_WINDOW_MS;
pub const HEAD_FIELDS: usize = 6;
pub const ALLOWANCE_FIELDS: usize = 5;

pub const fn reply_int(value: &Value) -> Option<i64> {
    match value {
        Value::Int(n) => Some(*n),
        _ => None,
    }
}

pub fn reply_string(value: &Value) -> Option<&str> {
    match value {
        Value::SimpleString(s) => Some(s.as_str()),
        Value::BulkString(bytes) => std::str::from_utf8(bytes).ok(),
        _ => None,
    }
}

pub const fn lua_safe(value: i64) -> bool {
    value >= 0 && value <= MAX_COUNTER
}

pub struct Head<'a> {
    pub status: i64,
    pub detail: &'a str,
    pub retry: i64,
    pub first: i64,
    pub second: i64,
}

pub fn decode_head(items: &[Value], want_version: i64) -> Option<Head<'_>> {
    if items.len() < HEAD_FIELDS {
        return None;
    }
    let version = reply_int(&items[0])?;
    let status = reply_int(&items[1])?;
    let detail = reply_string(&items[2])?;
    let retry = reply_int(&items[3])?;
    let first = reply_int(&items[4])?;
    let second = reply_int(&items[5])?;
    if version != want_version || !lua_safe(retry) || !lua_safe(first) || !lua_safe(second) {
        return None;
    }
    Some(Head {
        status,
        detail,
        retry,
        first,
        second,
    })
}

pub struct Flags<'a> {
    pub status: i64,
    pub detail: &'a str,
    pub first: i64,
    pub second: i64,
}

pub fn decode_flags(value: &Value) -> Option<Flags<'_>> {
    let Value::Array(items) = value else {
        return None;
    };
    if items.len() != 5 {
        return None;
    }
    let version = reply_int(&items[0])?;
    let status = reply_int(&items[1])?;
    let detail = reply_string(&items[2])?;
    let first = reply_int(&items[3])?;
    let second = reply_int(&items[4])?;
    if version != COST_RESPONSE_VERSION {
        return None;
    }
    Some(Flags {
        status,
        detail,
        first,
        second,
    })
}

pub const fn switch_arg(on: bool) -> &'static str {
    if on { "1" } else { "0" }
}
