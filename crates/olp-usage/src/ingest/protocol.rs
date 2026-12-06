use std::collections::{HashMap, HashSet};

use chrono::{DateTime, Utc};
use redis::Value;

#[derive(Debug, Clone, PartialEq, Eq, thiserror::Error)]
#[error("unexpected request metadata stream reply: {0}")]
pub struct ProtocolError(pub &'static str);

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct StreamEntry {
    pub id: String,
    pub payload: Option<Vec<u8>>,
    pub deleted_pending_id: Option<String>,
    milliseconds: u64,
    sequence: u64,
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct AutoClaimPage {
    pub next_start: String,
    pub entries: Vec<StreamEntry>,
    pub deleted_ids: Vec<String>,
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct PendingSummary {
    pub count: i64,
    pub oldest: Option<DateTime<Utc>>,
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct GroupProgress {
    pub last_delivered: String,
    pub entries: i64,
    pub includes_pending: bool,
}

impl GroupProgress {
    pub fn lag(&self, pending: i64) -> i64 {
        if self.includes_pending {
            (self.entries - pending).max(0)
        } else {
            self.entries
        }
    }
}

pub fn parse_stream_id(id: &str) -> Result<(u64, u64), ProtocolError> {
    let Some((ms_str, seq_str)) = id.split_once('-') else {
        return Err(ProtocolError("stream reply contained an invalid ID"));
    };
    if ms_str.is_empty()
        || seq_str.is_empty()
        || !ms_str.bytes().all(|b| b.is_ascii_digit())
        || !seq_str.bytes().all(|b| b.is_ascii_digit())
    {
        return Err(ProtocolError("stream reply contained an invalid ID"));
    }
    let ms = ms_str
        .parse::<u64>()
        .map_err(|_| ProtocolError("stream reply contained an overflowing ID"))?;
    let seq = seq_str
        .parse::<u64>()
        .map_err(|_| ProtocolError("stream reply contained an overflowing ID"))?;
    Ok((ms, seq))
}

pub fn parse_read_reply(
    reply: &Value,
    expected_stream: &str,
    batch_size: usize,
) -> Result<Vec<StreamEntry>, ProtocolError> {
    let (name, entries) = match reply {
        Value::Nil => return Ok(Vec::new()),
        Value::Array(items) if items.is_empty() => return Ok(Vec::new()),
        Value::Array(items) => {
            if items.len() != 1 {
                return Err(ProtocolError("invalid XREADGROUP reply"));
            }
            let Value::Array(pair) = &items[0] else {
                return Err(ProtocolError("invalid XREADGROUP stream tuple"));
            };
            if pair.len() != 2 {
                return Err(ProtocolError("invalid XREADGROUP stream tuple"));
            }
            (value_as_string(&pair[0]), &pair[1])
        }
        Value::Map(items) => {
            if items.len() != 1 {
                return Err(ProtocolError("invalid XREADGROUP reply"));
            }
            (value_as_string(&items[0].0), &items[0].1)
        }
        _ => return Err(ProtocolError("invalid XREADGROUP reply")),
    };
    if name.as_deref() != Some(expected_stream) {
        return Err(ProtocolError("XREADGROUP returned an unexpected stream"));
    }
    parse_stream_entries(entries, batch_size)
}

pub fn parse_auto_claim_reply(
    reply: &Value,
    batch_size: usize,
) -> Result<AutoClaimPage, ProtocolError> {
    let Value::Array(items) = reply else {
        return Err(ProtocolError("invalid XAUTOCLAIM reply"));
    };
    if items.len() != 3 {
        return Err(ProtocolError("invalid XAUTOCLAIM reply length"));
    }
    let next_start = value_as_string(&items[0])
        .ok_or(ProtocolError("stream reply contained a non-string value"))?;
    let _ = parse_stream_id(&next_start)?;
    let entries = parse_stream_entries(&items[1], batch_size)?;
    let deleted_ids = parse_id_list(&items[2])?;
    if deleted_ids.len() > batch_size * 10 {
        return Err(ProtocolError(
            "XAUTOCLAIM deleted-ID scan exceeded its protocol bound",
        ));
    }
    let claimed: HashSet<&str> = entries.iter().map(|e| e.id.as_str()).collect();
    if deleted_ids.iter().any(|id| claimed.contains(id.as_str())) {
        return Err(ProtocolError(
            "XAUTOCLAIM returned overlapping claimed and deleted IDs",
        ));
    }
    Ok(AutoClaimPage {
        next_start,
        entries,
        deleted_ids,
    })
}

pub fn parse_stream_entries(
    value: &Value,
    batch_size: usize,
) -> Result<Vec<StreamEntry>, ProtocolError> {
    let mut entries = match value {
        Value::Nil => return Ok(Vec::new()),
        Value::Array(page) => {
            if page.len() > batch_size {
                return Err(ProtocolError(
                    "stream reply exceeded the requested batch size",
                ));
            }
            let mut out = Vec::with_capacity(page.len());
            let mut seen = HashSet::with_capacity(page.len());
            for item in page {
                let Value::Array(tuple) = item else {
                    return Err(ProtocolError("invalid stream entry tuple"));
                };
                if tuple.len() != 2 {
                    return Err(ProtocolError("invalid stream entry tuple length"));
                }
                let id = value_as_string(&tuple[0])
                    .ok_or(ProtocolError("stream reply contained a non-string value"))?;
                if !seen.insert(id.clone()) {
                    return Err(ProtocolError("stream reply contained a duplicate entry ID"));
                }
                out.push(parse_stream_entry(id, &tuple[1])?);
            }
            out
        }
        Value::Map(page) => {
            if page.len() > batch_size {
                return Err(ProtocolError(
                    "stream reply exceeded the requested batch size",
                ));
            }
            let mut out = Vec::with_capacity(page.len());
            for (k, v) in page {
                let id = value_as_string(k)
                    .ok_or(ProtocolError("stream reply contained a non-string value"))?;
                out.push(parse_stream_entry(id, v)?);
            }
            out
        }
        _ => return Err(ProtocolError("invalid stream entry list")),
    };
    entries.sort_by(|a, b| {
        a.milliseconds
            .cmp(&b.milliseconds)
            .then_with(|| a.sequence.cmp(&b.sequence))
    });
    Ok(entries)
}

fn parse_stream_entry(id: String, fields: &Value) -> Result<StreamEntry, ProtocolError> {
    let (milliseconds, sequence) = parse_stream_id(&id)?;
    let (payload, deleted_pending_id) = parse_entry_fields(fields)?;
    Ok(StreamEntry {
        id,
        payload,
        deleted_pending_id,
        milliseconds,
        sequence,
    })
}

fn parse_entry_fields(value: &Value) -> Result<(Option<Vec<u8>>, Option<String>), ProtocolError> {
    let pairs = extract_field_pairs(value)?;
    if pairs.len() != 1 {
        return Ok((None, None));
    }
    let Some(name) = value_as_string(pairs[0].0) else {
        return Ok((None, None));
    };
    match name.as_str() {
        "event" => Ok((value_as_bytes(pairs[0].1), None)),
        "deleted_pending_id" => {
            let id = value_as_string(pairs[0].1)
                .ok_or(ProtocolError("stream reply contained a non-string value"))?;
            let _ = parse_stream_id(&id)?;
            Ok((None, Some(id)))
        }
        _ => Ok((None, None)),
    }
}

fn extract_field_pairs(value: &Value) -> Result<Vec<(&Value, &Value)>, ProtocolError> {
    match value {
        Value::Nil => Ok(Vec::new()),
        Value::Map(entries) => Ok(entries.iter().map(|(k, v)| (k, v)).collect()),
        Value::Array(items) if items.is_empty() => Ok(Vec::new()),
        Value::Array(items) => {
            if matches!(items[0], Value::Array(_)) {
                let mut out = Vec::with_capacity(items.len());
                for item in items {
                    let Value::Array(pair) = item else {
                        return Err(ProtocolError("invalid stream field pair"));
                    };
                    if pair.len() != 2 {
                        return Err(ProtocolError("invalid stream field pair"));
                    }
                    out.push((&pair[0], &pair[1]));
                }
                return Ok(out);
            }
            if items.len() % 2 != 0 {
                return Err(ProtocolError("stream field list has odd length"));
            }
            Ok(items
                .as_chunks::<2>()
                .0
                .iter()
                .map(|[k, v]| (k, v))
                .collect())
        }
        _ => Err(ProtocolError("invalid stream field container")),
    }
}

fn parse_id_list(value: &Value) -> Result<Vec<String>, ProtocolError> {
    let Value::Array(list) = value else {
        if matches!(value, Value::Nil) {
            return Ok(Vec::new());
        }
        return Err(ProtocolError("invalid XAUTOCLAIM deleted-ID list"));
    };
    let mut ids = Vec::with_capacity(list.len());
    let mut seen = HashSet::with_capacity(list.len());
    for item in list {
        let id = value_as_string(item)
            .ok_or(ProtocolError("stream reply contained a non-string value"))?;
        let _ = parse_stream_id(&id)?;
        if !seen.insert(id.clone()) {
            return Err(ProtocolError("XAUTOCLAIM returned a duplicate deleted ID"));
        }
        ids.push(id);
    }
    Ok(ids)
}

pub fn parse_pending_summary(reply: &Value) -> Result<PendingSummary, ProtocolError> {
    let Value::Array(items) = reply else {
        return Err(ProtocolError("unrecognized pending stream reply"));
    };
    if items.len() != 4 {
        return Err(ProtocolError("unrecognized pending stream reply"));
    }
    let Value::Int(count) = items[0] else {
        return Err(ProtocolError("unrecognized pending stream reply"));
    };
    if count < 0 {
        return Err(ProtocolError("unrecognized pending stream reply"));
    }
    if count == 0 {
        return Ok(PendingSummary {
            count: 0,
            oldest: None,
        });
    }
    let start =
        value_as_string(&items[1]).ok_or(ProtocolError("unrecognized pending stream reply"))?;
    let (ms, _) = parse_stream_id(&start)?;
    if ms > (1_u64 << 62) {
        return Err(ProtocolError("pending stream ID overflow"));
    }
    #[allow(clippy::cast_possible_wrap, reason = "bounded by 1<<62")]
    let oldest = DateTime::from_timestamp_millis(ms as i64);
    Ok(PendingSummary { count, oldest })
}

pub fn parse_group_progress(
    reply: &Value,
    expected_group: &str,
) -> Result<Option<GroupProgress>, ProtocolError> {
    let Value::Array(groups) = reply else {
        return Err(ProtocolError("invalid XINFO GROUPS reply"));
    };
    for item in groups {
        let fields = reply_fields(item)?;
        if fields
            .get("name")
            .and_then(|v| value_as_string(v))
            .as_deref()
            != Some(expected_group)
        {
            continue;
        }
        let last_delivered = fields
            .get("last-delivered-id")
            .and_then(|v| value_as_string(v))
            .unwrap_or_default();
        if let Some(Value::Int(reported)) = fields.get("lag") {
            return Ok(Some(GroupProgress {
                last_delivered,
                entries: (*reported).max(0),
                includes_pending: false,
            }));
        }
        return Ok(Some(GroupProgress {
            last_delivered,
            entries: 0,
            includes_pending: true,
        }));
    }
    Err(ProtocolError("consumer group disappeared"))
}

pub(crate) fn reply_fields(reply: &Value) -> Result<HashMap<String, &Value>, ProtocolError> {
    match reply {
        Value::Map(entries) => {
            let mut map = HashMap::with_capacity(entries.len());
            for (k, v) in entries {
                let name =
                    value_as_string(k).ok_or(ProtocolError("field list has a non-string name"))?;
                map.insert(name, v);
            }
            Ok(map)
        }
        Value::Array(items) => {
            if items.len() % 2 != 0 {
                return Err(ProtocolError("field list has odd length"));
            }
            let mut map = HashMap::with_capacity(items.len() / 2);
            for [k, v] in items.as_chunks::<2>().0 {
                let name =
                    value_as_string(k).ok_or(ProtocolError("field list has a non-string name"))?;
                map.insert(name, v);
            }
            Ok(map)
        }
        _ => Err(ProtocolError("invalid field container")),
    }
}

pub(crate) fn value_as_string(value: &Value) -> Option<String> {
    match value {
        Value::SimpleString(s) => Some(s.clone()),
        Value::BulkString(b) => String::from_utf8(b.clone()).ok(),
        _ => None,
    }
}

fn value_as_bytes(value: &Value) -> Option<Vec<u8>> {
    match value {
        Value::BulkString(b) => Some(b.clone()),
        Value::SimpleString(s) => Some(s.as_bytes().to_vec()),
        _ => None,
    }
}
