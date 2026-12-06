use chrono::{DateTime, SecondsFormat, Utc};
use uuid::Uuid;

use crate::util::sha256::{base64url_decode, base64url_encode};

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct Cursor {
    pub at: DateTime<Utc>,
    pub id: String,
}

#[derive(Debug, Clone, Copy, PartialEq, Eq, thiserror::Error)]
#[error("malformed cursor")]
pub struct MalformedCursor;

pub fn encode_cursor(at: DateTime<Utc>, id: &str) -> String {
    let payload = format!("{}|{id}", at.to_rfc3339_opts(SecondsFormat::AutoSi, true));
    base64url_encode(payload.as_bytes())
}

pub fn decode_cursor(raw: &str) -> Result<Cursor, MalformedCursor> {
    let decoded = base64url_decode(raw).ok_or(MalformedCursor)?;
    let text = std::str::from_utf8(&decoded).map_err(|_| MalformedCursor)?;
    let (timestamp, id) = text.split_once('|').ok_or(MalformedCursor)?;
    let at = DateTime::parse_from_rfc3339(timestamp)
        .map_err(|_| MalformedCursor)?
        .with_timezone(&Utc);
    let parsed = Uuid::parse_str(id).map_err(|_| MalformedCursor)?;
    Ok(Cursor {
        at,
        id: parsed.to_string(),
    })
}
