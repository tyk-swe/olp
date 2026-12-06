use olp_domain::oif::{self, Limits};
use serde::{Deserialize, Serialize};
use serde_json::value::RawValue;

pub const CODE_PARSE_ERROR: i32 = -32700;
pub const CODE_INVALID_REQUEST: i32 = -32600;
pub const CODE_METHOD_NOT_FOUND: i32 = -32601;
pub const CODE_INVALID_PARAMS: i32 = -32602;
pub const CODE_INTERNAL_ERROR: i32 = -32603;
pub const CODE_SERVER_ERROR: i32 = -32000;
pub const CODE_NOT_INITIALIZED: i32 = -32002;

pub const SUPPORTED_PROTOCOLS: &[&str] = &["2025-11-25", "2025-06-18", "2025-03-26"];

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum MessageKind {
    Request,
    Notification,
    Response,
}

#[derive(Debug, Clone)]
pub struct Message {
    pub kind: MessageKind,
    pub id: Option<Box<RawValue>>,
    pub method: String,
    pub params: Option<Box<RawValue>>,
    pub result: Option<Box<RawValue>>,
    pub error: Option<Box<RawValue>>,
}

#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct RpcRequest {
    pub jsonrpc: String,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub id: Option<Box<RawValue>>,
    pub method: String,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub params: Option<Box<RawValue>>,
}

impl RpcRequest {
    pub fn is_valid(&self) -> bool {
        self.jsonrpc == "2.0"
            && !self.method.is_empty()
            && self.id.as_deref().is_none_or(|id| valid_id(id.get()))
    }
}

#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct RpcError {
    pub code: i32,
    pub message: String,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub data: Option<Box<RawValue>>,
}

#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct RpcEnvelope {
    pub jsonrpc: String,
    pub id: Box<RawValue>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub result: Option<Box<RawValue>>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub error: Option<RpcError>,
}

pub fn id_or_null(id: Option<&RawValue>) -> Box<RawValue> {
    match id {
        Some(raw) if !raw.get().trim().is_empty() => raw.to_owned(),
        _ => RawValue::from_string("null".to_owned()).unwrap_or_else(|_| unreachable!()),
    }
}

pub fn valid_id(raw: &str) -> bool {
    let trimmed = raw.trim();
    if trimmed.is_empty() || serde_json::from_str::<serde_json::Value>(trimmed).is_err() {
        return false;
    }
    let first = trimmed.as_bytes()[0];
    first == b'"' || first == b'-' || first.is_ascii_digit()
}

pub fn parse_message(raw: &[u8], limits: Limits) -> Result<Message, i32> {
    let trimmed = trim_ascii_whitespace(raw);
    if trimmed.is_empty() || trimmed[0] == b'[' {
        return Err(CODE_INVALID_REQUEST);
    }
    let document = oif::parse_json(raw, limits).map_err(|_| CODE_PARSE_ERROR)?;
    let root = document.root();
    let version = root.lookup("jsonrpc").and_then(|v| v.text());
    if version.as_deref() != Some("2.0") {
        return Err(CODE_INVALID_REQUEST);
    }
    let id = match root.lookup("id") {
        Some(val) => {
            if !valid_id(val.raw()) {
                return Err(CODE_INVALID_REQUEST);
            }
            Some(RawValue::from_string(val.raw().to_owned()).map_err(|_| CODE_INVALID_REQUEST)?)
        }
        None => None,
    };
    let params = root
        .lookup("params")
        .and_then(|v| RawValue::from_string(v.raw().to_owned()).ok());

    if let Some(method_val) = root.lookup("method") {
        let Some(name) = method_val.text().filter(|s| !s.is_empty()) else {
            return Err(CODE_INVALID_REQUEST);
        };
        let kind = if id.is_some() {
            MessageKind::Request
        } else {
            MessageKind::Notification
        };
        return Ok(Message {
            kind,
            id,
            method: name,
            params,
            result: None,
            error: None,
        });
    }

    let result = root
        .lookup("result")
        .and_then(|v| RawValue::from_string(v.raw().to_owned()).ok());
    let error = root
        .lookup("error")
        .and_then(|v| RawValue::from_string(v.raw().to_owned()).ok());
    if id.is_none() || (result.is_none() && error.is_none()) {
        return Err(CODE_INVALID_REQUEST);
    }
    Ok(Message {
        kind: MessageKind::Response,
        id,
        method: String::new(),
        params: None,
        result,
        error,
    })
}

pub fn negotiate_protocol(requested: &str) -> &'static str {
    SUPPORTED_PROTOCOLS
        .iter()
        .copied()
        .find(|&supported| supported == requested)
        .unwrap_or(SUPPORTED_PROTOCOLS[0])
}

fn trim_ascii_whitespace(mut slice: &[u8]) -> &[u8] {
    while let Some((&first, rest)) = slice.split_first() {
        if first.is_ascii_whitespace() {
            slice = rest;
        } else {
            break;
        }
    }
    while let Some((&last, rest)) = slice.split_last() {
        if last.is_ascii_whitespace() {
            slice = rest;
        } else {
            break;
        }
    }
    slice
}
