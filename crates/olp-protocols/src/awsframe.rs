use std::collections::HashSet;
use std::io::Read;

use thiserror::Error;

#[derive(Debug, Clone, PartialEq, Eq)]
pub enum HeaderValue {
    BoolTrue,
    BoolFalse,
    Int8(i8),
    Int16(i16),
    Int32(i32),
    Int64(i64),
    Bytes(Vec<u8>),
    String(String),
    Timestamp(i64),
    Uuid([u8; 16]),
}

impl HeaderValue {
    pub const fn type_tag(&self) -> u8 {
        match self {
            Self::BoolTrue => 0,
            Self::BoolFalse => 1,
            Self::Int8(_) => 2,
            Self::Int16(_) => 3,
            Self::Int32(_) => 4,
            Self::Int64(_) => 5,
            Self::Bytes(_) => 6,
            Self::String(_) => 7,
            Self::Timestamp(_) => 8,
            Self::Uuid(_) => 9,
        }
    }

    pub fn as_str(&self) -> Option<&str> {
        match self {
            Self::String(s) => Some(s.as_str()),
            _ => None,
        }
    }
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct Header {
    pub name: String,
    pub value: HeaderValue,
}

impl Header {
    pub fn string(name: impl Into<String>, value: impl Into<String>) -> Self {
        Self {
            name: name.into(),
            value: HeaderValue::String(value.into()),
        }
    }
}

#[derive(Debug, Clone, PartialEq, Eq, Default)]
pub struct EventStreamMessage {
    pub headers: Vec<Header>,
    pub payload: Vec<u8>,
}

impl EventStreamMessage {
    pub fn header(&self, name: &str) -> Option<&HeaderValue> {
        self.headers
            .iter()
            .find(|h| h.name == name)
            .map(|h| &h.value)
    }

    pub fn header_str(&self, name: &str) -> Option<&str> {
        self.header(name).and_then(HeaderValue::as_str)
    }
}

#[derive(Debug, Error)]
pub enum EventStreamError {
    #[error("malformed or ambiguous AWS event headers")]
    MalformedHeaders,
    #[error("invalid AWS event length")]
    InvalidLength,
    #[error("invalid AWS header length")]
    InvalidHeaderLength,
    #[error("AWS event frame exceeds byte limit")]
    EventTooLarge,
    #[error("AWS event prelude CRC mismatch")]
    PreludeCrcMismatch,
    #[error("AWS event message CRC mismatch")]
    MessageCrcMismatch,
    #[error("truncated AWS event frame")]
    Truncated,
    #[error("I/O error reading AWS event stream: {0}")]
    Io(#[from] std::io::Error),
}

pub fn validate_headers(mut data: &[u8]) -> Result<(), EventStreamError> {
    let mut seen: HashSet<&str> = HashSet::new();
    while !data.is_empty() {
        let name_len = usize::from(data[0]);
        data = &data[1..];
        if name_len == 0 || data.len() < name_len + 1 {
            return Err(EventStreamError::MalformedHeaders);
        }
        let name = std::str::from_utf8(&data[..name_len])
            .map_err(|_| EventStreamError::MalformedHeaders)?;
        let kind = data[name_len];
        data = &data[name_len + 1..];
        if !seen.insert(name) {
            return Err(EventStreamError::MalformedHeaders);
        }
        if matches!(
            name,
            ":message-type" | ":event-type" | ":exception-type" | ":content-type"
        ) && kind != 7
        {
            return Err(EventStreamError::MalformedHeaders);
        }
        let width = header_value_width(kind, data)?;
        if data.len() < width {
            return Err(EventStreamError::MalformedHeaders);
        }
        data = &data[width..];
    }
    Ok(())
}

fn header_value_width(kind: u8, data: &[u8]) -> Result<usize, EventStreamError> {
    match kind {
        0 | 1 => Ok(0),
        2 => Ok(1),
        3 => Ok(2),
        4 => Ok(4),
        5 | 8 => Ok(8),
        9 => Ok(16),
        6 | 7 => {
            if data.len() < 2 {
                return Err(EventStreamError::MalformedHeaders);
            }
            let len = u16::from_be_bytes([data[0], data[1]]);
            Ok(2 + usize::from(len))
        }
        _ => Err(EventStreamError::MalformedHeaders),
    }
}

fn decode_headers(mut data: &[u8]) -> Result<Vec<Header>, EventStreamError> {
    validate_headers(data)?;
    let mut out = Vec::new();
    while !data.is_empty() {
        let name_len = usize::from(data[0]);
        let name = std::str::from_utf8(&data[1..=name_len])
            .map_err(|_| EventStreamError::MalformedHeaders)?
            .to_owned();
        let kind = data[1 + name_len];
        data = &data[2 + name_len..];
        let (value, consumed) = decode_header_value(kind, data)?;
        data = &data[consumed..];
        out.push(Header { name, value });
    }
    Ok(out)
}

fn decode_header_value(kind: u8, data: &[u8]) -> Result<(HeaderValue, usize), EventStreamError> {
    match kind {
        0 => Ok((HeaderValue::BoolTrue, 0)),
        1 => Ok((HeaderValue::BoolFalse, 0)),
        2 => Ok((HeaderValue::Int8(i8::from_be_bytes([data[0]])), 1)),
        3 => Ok((
            HeaderValue::Int16(i16::from_be_bytes([data[0], data[1]])),
            2,
        )),
        4 => Ok((
            HeaderValue::Int32(i32::from_be_bytes([data[0], data[1], data[2], data[3]])),
            4,
        )),
        5 => {
            let mut b = [0u8; 8];
            b.copy_from_slice(&data[..8]);
            Ok((HeaderValue::Int64(i64::from_be_bytes(b)), 8))
        }
        6 => {
            let len = usize::from(u16::from_be_bytes([data[0], data[1]]));
            Ok((HeaderValue::Bytes(data[2..2 + len].to_vec()), 2 + len))
        }
        7 => {
            let len = usize::from(u16::from_be_bytes([data[0], data[1]]));
            let s = std::str::from_utf8(&data[2..2 + len])
                .map_err(|_| EventStreamError::MalformedHeaders)?
                .to_owned();
            Ok((HeaderValue::String(s), 2 + len))
        }
        8 => {
            let mut b = [0u8; 8];
            b.copy_from_slice(&data[..8]);
            Ok((HeaderValue::Timestamp(i64::from_be_bytes(b)), 8))
        }
        9 => {
            let mut b = [0u8; 16];
            b.copy_from_slice(&data[..16]);
            Ok((HeaderValue::Uuid(b), 16))
        }
        _ => Err(EventStreamError::MalformedHeaders),
    }
}

pub fn decode_message(frame: &[u8]) -> Result<EventStreamMessage, EventStreamError> {
    if frame.len() < 16 {
        return Err(EventStreamError::InvalidLength);
    }
    let total_len = u32::from_be_bytes([frame[0], frame[1], frame[2], frame[3]]) as usize;
    if total_len != frame.len() || total_len < 16 {
        return Err(EventStreamError::InvalidLength);
    }
    let header_len = u32::from_be_bytes([frame[4], frame[5], frame[6], frame[7]]) as usize;
    if header_len > total_len - 16 {
        return Err(EventStreamError::InvalidHeaderLength);
    }
    let prelude_crc = u32::from_be_bytes([frame[8], frame[9], frame[10], frame[11]]);
    if crc32fast::hash(&frame[..8]) != prelude_crc {
        return Err(EventStreamError::PreludeCrcMismatch);
    }
    let msg_crc = u32::from_be_bytes([
        frame[total_len - 4],
        frame[total_len - 3],
        frame[total_len - 2],
        frame[total_len - 1],
    ]);
    if crc32fast::hash(&frame[..total_len - 4]) != msg_crc {
        return Err(EventStreamError::MessageCrcMismatch);
    }
    let headers = decode_headers(&frame[12..12 + header_len])?;
    let payload = frame[12 + header_len..total_len - 4].to_vec();
    Ok(EventStreamMessage { headers, payload })
}

pub fn read_message<R: Read>(
    reader: &mut R,
    max_event_bytes: usize,
) -> Result<Option<(EventStreamMessage, Vec<u8>)>, EventStreamError> {
    let mut prelude = [0u8; 12];
    let mut read = 0usize;
    while read < 12 {
        let n = reader.read(&mut prelude[read..])?;
        if n == 0 {
            return if read == 0 {
                Ok(None)
            } else {
                Err(EventStreamError::Truncated)
            };
        }
        read += n;
    }
    let total_len = u32::from_be_bytes([prelude[0], prelude[1], prelude[2], prelude[3]]) as usize;
    if total_len > max_event_bytes {
        return Err(EventStreamError::EventTooLarge);
    }
    if total_len < 16 {
        return Err(EventStreamError::InvalidLength);
    }
    let header_len = u32::from_be_bytes([prelude[4], prelude[5], prelude[6], prelude[7]]) as usize;
    if header_len > total_len - 16 {
        return Err(EventStreamError::InvalidHeaderLength);
    }
    let mut frame = vec![0u8; total_len];
    frame[..12].copy_from_slice(&prelude);
    let mut pos = 12usize;
    while pos < total_len {
        let n = reader.read(&mut frame[pos..])?;
        if n == 0 {
            return Err(EventStreamError::Truncated);
        }
        pos += n;
    }
    let msg = decode_message(&frame)?;
    Ok(Some((msg, frame)))
}

pub fn encode_message(msg: &EventStreamMessage) -> Result<Vec<u8>, EventStreamError> {
    let mut header_bytes = Vec::new();
    for h in &msg.headers {
        let name_len =
            u8::try_from(h.name.len()).map_err(|_| EventStreamError::MalformedHeaders)?;
        if name_len == 0 {
            return Err(EventStreamError::MalformedHeaders);
        }
        header_bytes.push(name_len);
        header_bytes.extend_from_slice(h.name.as_bytes());
        header_bytes.push(h.value.type_tag());
        encode_header_value(&h.value, &mut header_bytes)?;
    }
    validate_headers(&header_bytes)?;
    let total_len = 16usize
        .checked_add(header_bytes.len())
        .and_then(|v| v.checked_add(msg.payload.len()))
        .ok_or(EventStreamError::InvalidLength)?;
    let total_u32 = u32::try_from(total_len).map_err(|_| EventStreamError::InvalidLength)?;
    let header_u32 =
        u32::try_from(header_bytes.len()).map_err(|_| EventStreamError::InvalidHeaderLength)?;

    let mut frame = Vec::with_capacity(total_len);
    frame.extend_from_slice(&total_u32.to_be_bytes());
    frame.extend_from_slice(&header_u32.to_be_bytes());
    let prelude_crc = crc32fast::hash(&frame[..8]);
    frame.extend_from_slice(&prelude_crc.to_be_bytes());
    frame.extend_from_slice(&header_bytes);
    frame.extend_from_slice(&msg.payload);
    let msg_crc = crc32fast::hash(&frame);
    frame.extend_from_slice(&msg_crc.to_be_bytes());
    Ok(frame)
}

fn encode_header_value(value: &HeaderValue, out: &mut Vec<u8>) -> Result<(), EventStreamError> {
    match value {
        HeaderValue::BoolTrue | HeaderValue::BoolFalse => {}
        HeaderValue::Int8(v) => out.extend_from_slice(&v.to_be_bytes()),
        HeaderValue::Int16(v) => out.extend_from_slice(&v.to_be_bytes()),
        HeaderValue::Int32(v) => out.extend_from_slice(&v.to_be_bytes()),
        HeaderValue::Int64(v) | HeaderValue::Timestamp(v) => {
            out.extend_from_slice(&v.to_be_bytes());
        }
        HeaderValue::Bytes(bytes) => {
            let len = u16::try_from(bytes.len()).map_err(|_| EventStreamError::MalformedHeaders)?;
            out.extend_from_slice(&len.to_be_bytes());
            out.extend_from_slice(bytes);
        }
        HeaderValue::String(s) => {
            let len = u16::try_from(s.len()).map_err(|_| EventStreamError::MalformedHeaders)?;
            out.extend_from_slice(&len.to_be_bytes());
            out.extend_from_slice(s.as_bytes());
        }
        HeaderValue::Uuid(bytes) => out.extend_from_slice(bytes),
    }
    Ok(())
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn round_trips_event_stream_messages_and_checks_crc() {
        let msg = EventStreamMessage {
            headers: vec![
                Header::string(":message-type", "event"),
                Header::string(":event-type", "contentBlockDelta"),
                Header::string(":content-type", "application/json"),
                Header {
                    name: "flag".to_owned(),
                    value: HeaderValue::BoolTrue,
                },
                Header {
                    name: "count".to_owned(),
                    value: HeaderValue::Int32(7),
                },
            ],
            payload: br#"{"contentBlockIndex":0,"delta":{"text":"hi"}}"#.to_vec(),
        };
        let encoded = encode_message(&msg).expect("encode");
        let decoded = decode_message(&encoded).expect("decode");
        assert_eq!(decoded, msg);

        let mut corrupted = encoded.clone();
        corrupted[15] ^= 0xFF;
        assert!(matches!(
            decode_message(&corrupted),
            Err(EventStreamError::MessageCrcMismatch)
        ));

        let mut cursor = encoded.as_slice();
        let (streamed, raw) = read_message(&mut cursor, 4096)
            .expect("read")
            .expect("some");
        assert_eq!(streamed, msg);
        assert_eq!(raw, encoded);
        assert!(read_message(&mut cursor, 4096).expect("eof").is_none());
    }

    #[test]
    fn rejects_duplicate_and_typed_system_headers() {
        let dup = EventStreamMessage {
            headers: vec![
                Header::string(":message-type", "event"),
                Header::string(":message-type", "exception"),
            ],
            payload: Vec::new(),
        };
        assert!(encode_message(&dup).is_err());

        let bad_kind = EventStreamMessage {
            headers: vec![Header {
                name: ":event-type".to_owned(),
                value: HeaderValue::Int32(1),
            }],
            payload: Vec::new(),
        };
        assert!(encode_message(&bad_kind).is_err());
    }
}
