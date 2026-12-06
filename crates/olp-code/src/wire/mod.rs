pub mod identity;
pub mod observe;
pub mod observe_responses;
pub mod portability;

use std::collections::BTreeSet;
use std::io::Cursor;

use olp_domain::code::{self, Identity, Protocol, Refusal};
use olp_domain::oif::{self, Kind, Limits, Value};
use olp_platform::httpwire::{self, HOP_BY_HOP_HEADERS, PROXY_LEAK_HEADERS, WireError};

use crate::contract::{Observation, Operation, Request};
use crate::headers::Headers;

use identity::codex_identity_from;
pub use identity::{
    IdentityFamily, client_identity, codex_connection_identity, codex_headers, generic_identity,
    request_identity, validate_generic_request,
};
pub use observe::{ChatObserver, MessagesObserver, allowance_charge, rejection_body};
pub use observe_responses::{ResponsesObserver, codex_allowance, observe_responses};
pub use portability::{
    portable_initial_request, rewrite_event_frame, rewrite_event_model, rewrite_request_model,
    rewrite_response_model,
};

pub const MAX_BODY: usize = 16 << 20;
const MAX_SAFE_INT: i64 = (1_i64 << 53) - 1;
const REQUEST_AUTH_STRIP: &[&str] = &[
    "authorization",
    "chatgpt-account-id",
    "cookie",
    "x-api-key",
    "x-goog-api-key",
];

pub trait Observer: Send {
    fn event(&mut self, data: &[u8]) -> Observation;
    fn unary(&mut self, body: &[u8]) -> Observation;
    fn finish(&mut self) -> Option<Observation>;
}

pub fn decode(raw: &[u8], encoding: &str, limit: usize) -> Result<Vec<u8>, Refusal> {
    if raw.len() > limit {
        return Err(Refusal::new(413, "code_body_too_large"));
    }
    let limit_u64 = u64::try_from(limit).unwrap_or(u64::MAX);
    httpwire::decode(Cursor::new(raw.to_vec()), encoding, limit_u64)
        .map_err(|err| decode_refusal(&err))
}

fn decode_refusal(err: &WireError) -> Refusal {
    match err {
        WireError::BodyTooLarge { .. } => Refusal::new(413, "code_body_too_large"),
        WireError::EncodingUnsupported(_) => Refusal::new(415, "code_encoding_unsupported"),
        WireError::EncodingInvalid(_) | WireError::Io(_) => {
            Refusal::new(400, "code_encoding_invalid")
        }
    }
}

pub fn forward_headers(source: &Headers, is_request: bool) -> Headers {
    forward_with_connection_source(source, source, is_request)
}

pub fn forward_trailers(source: &Headers, headers: &Headers, is_request: bool) -> Headers {
    forward_with_connection_source(source, headers, is_request)
}

fn forward_with_connection_source(
    source: &Headers,
    connection_source: &Headers,
    is_request: bool,
) -> Headers {
    let mut stripped: BTreeSet<String> = HOP_BY_HOP_HEADERS
        .iter()
        .chain(PROXY_LEAK_HEADERS.iter())
        .map(|&s| s.to_owned())
        .collect();
    if is_request {
        for &name in REQUEST_AUTH_STRIP {
            stripped.insert(name.to_owned());
        }
    }
    for conn in connection_source.values("connection") {
        for token in conn.split(',') {
            let trimmed = token.trim().to_ascii_lowercase();
            if !trimmed.is_empty() {
                stripped.insert(trimmed);
            }
        }
    }
    let mut out = Headers::new();
    for (name, values) in source.iter() {
        let lower = name.to_ascii_lowercase();
        if stripped.contains(&lower) || lower.starts_with("x-olp-") {
            continue;
        }
        out.as_map_mut().insert(name.clone(), values.clone());
    }
    out
}

pub struct Events<F> {
    line: Vec<u8>,
    data: Vec<u8>,
    overflow: bool,
    carriage_return: bool,
    limit: usize,
    emit: F,
}

impl<F: FnMut(&[u8])> Events<F> {
    pub const fn new(limit: usize, emit: F) -> Self {
        Self {
            line: Vec::new(),
            data: Vec::new(),
            overflow: false,
            carriage_return: false,
            limit,
            emit,
        }
    }

    pub fn write(&mut self, bytes: &[u8]) {
        for &b in bytes {
            if self.carriage_return && b == b'\n' {
                self.carriage_return = false;
                continue;
            }
            self.carriage_return = b == b'\r';
            if b != b'\n' && b != b'\r' {
                if self.line.len() < self.limit {
                    self.line.push(b);
                } else {
                    self.overflow = true;
                }
                continue;
            }
            let line = self.line.strip_suffix(b"\r").unwrap_or(&self.line);
            if line.is_empty() {
                if !self.overflow && !self.data.is_empty() {
                    let payload = self.data.strip_suffix(b"\n").unwrap_or(&self.data);
                    (self.emit)(payload);
                }
                self.data.clear();
                self.overflow = false;
            } else if let Some(rest) = line.strip_prefix(b"data:")
                && !self.overflow
            {
                let value = rest.strip_prefix(b" ").unwrap_or(rest);
                if self.data.len() + value.len() + 1 > self.limit {
                    self.overflow = true;
                } else {
                    self.data.extend_from_slice(value);
                    self.data.push(b'\n');
                }
            }
            self.line.clear();
        }
    }
}

pub fn classify_messages(body: &[u8], headers: &Headers) -> Result<Request, Refusal> {
    classify_generic(body, headers, "messages", &["max_tokens"])
}

pub fn classify_chat(body: &[u8], headers: &Headers) -> Result<Request, Refusal> {
    classify_generic(
        body,
        headers,
        "chat",
        &["max_completion_tokens", "max_tokens"],
    )
}

fn classify_generic(
    body: &[u8],
    headers: &Headers,
    operation: &str,
    caps: &[&str],
) -> Result<Request, Refusal> {
    let doc = oif::parse_json(
        body,
        Limits {
            max_bytes: MAX_BODY,
            ..Limits::default()
        },
    )
    .map_err(|_| Refusal::new(400, "code_body_invalid"))?;
    let root = doc.root();
    if root.kind() != Kind::Object {
        return Err(Refusal::new(400, "code_body_invalid"));
    }
    let model = root
        .lookup("model")
        .and_then(|v| v.text())
        .ok_or_else(|| Refusal::new(400, "code_model_invalid"))?;
    if code::validate_models(std::slice::from_ref(&model)).is_err() {
        return Err(Refusal::new(400, "code_model_invalid"));
    }
    let identity = request_identity(headers, Some(&root))?;
    let mut request = Request {
        operation: Operation {
            name: operation.to_owned(),
            model,
            requested_model: String::new(),
            identity,
        },
        chat_choices: 0,
        recoverable: false,
        previous_response: String::new(),
        estimate: 0,
        output_cap: 0,
    };
    if operation == "chat" {
        request.chat_choices = 1;
        if let Some(choices) = root.lookup("n").as_ref().and_then(count_int)
            && choices > 0
        {
            request.chat_choices = choices;
        }
    }
    validate_generic_request(&root, headers, &request)?;
    request.estimate = i64::try_from(body.len() / 4).unwrap_or(i64::MAX).max(1);
    for &cap_name in caps {
        if let Some(val) = root.lookup(cap_name)
            && let Ok(cap) = val.raw().parse::<i64>()
            && cap > 0
            && cap <= (1_i64 << 32)
        {
            request.output_cap = cap;
            request.estimate += cap;
            break;
        }
    }
    Ok(request)
}

pub fn classify_responses(
    body: &[u8],
    headers: &Headers,
    path: &str,
    websocket: bool,
) -> Result<Request, Refusal> {
    classify_responses_with(body, path, websocket, headers, |root| {
        codex_identity_from(headers, Some(root))
    })
}

pub fn classify_responses_with<F>(
    body: &[u8],
    path: &str,
    websocket: bool,
    headers: &Headers,
    identity_fn: F,
) -> Result<Request, Refusal>
where
    F: FnOnce(&Value) -> Result<Identity, Refusal>,
{
    let doc = oif::parse_json(
        body,
        Limits {
            max_bytes: MAX_BODY,
            ..Limits::default()
        },
    )
    .map_err(|_| Refusal::new(400, "code_body_invalid"))?;
    let root = doc.root();
    if root.kind() != Kind::Object {
        return Err(Refusal::new(400, "code_body_invalid"));
    }
    if root
        .lookup("conversation")
        .is_some_and(|v| v.kind() != Kind::Null)
    {
        return Err(Refusal::new(409, "code_parent_unresolved"));
    }
    let compact = scan_responses_input(&root)?;
    let model = root
        .lookup("model")
        .and_then(|v| v.text())
        .ok_or_else(|| Refusal::new(400, "code_model_invalid"))?;
    if code::validate_models(std::slice::from_ref(&model)).is_err() {
        return Err(Refusal::new(400, "code_model_invalid"));
    }
    let op_name = responses_operation_name(&root, path, compact, websocket)?;
    for flag in ["background", "store"] {
        if let Some(val) = root.lookup(flag) {
            if val.kind() != Kind::Boolean {
                return Err(Refusal::new(400, "code_body_invalid"));
            }
            if flag == "background" && val.raw() == "true" {
                return Err(Refusal::new(422, "code_operation_unsupported"));
            }
        }
    }
    let identity = identity_fn(&root)?;
    let previous_response = extract_previous_response(&root)?;
    let mut request = Request {
        operation: Operation {
            name: op_name,
            model,
            requested_model: String::new(),
            identity,
        },
        previous_response,
        ..Request::default()
    };
    validate_generic_request(&root, headers, &request)?;
    request.estimate = i64::try_from(body.len() / 4).unwrap_or(i64::MAX).max(1);
    if let Some(val) = root.lookup("max_output_tokens")
        && let Ok(cap) = val.raw().parse::<i64>()
        && cap > 0
        && cap <= (1_i64 << 32)
    {
        request.output_cap = cap;
        request.estimate += cap;
    }
    Ok(request)
}

fn scan_responses_input(root: &Value) -> Result<bool, Refusal> {
    let mut compact = false;
    if let Some(input) = root.lookup("input") {
        for item in input.elements() {
            let kind = item
                .lookup("type")
                .and_then(|v| v.text())
                .unwrap_or_default();
            compact = compact || kind == "compaction_trigger";
            let has_id = item.lookup("id").is_some();
            if is_responses_item_reference(&kind, has_id) {
                return Err(Refusal::new(409, "code_parent_unresolved"));
            }
        }
    }
    Ok(compact)
}

fn extract_previous_response(root: &Value) -> Result<String, Refusal> {
    let Some(prev) = root.lookup("previous_response_id") else {
        return Ok(String::new());
    };
    if prev.kind() == Kind::Null {
        return Ok(String::new());
    }
    let Some(text) = prev.text() else {
        return Err(Refusal::new(400, "code_reference_invalid"));
    };
    let probe = Identity {
        conversation: text.clone(),
        parent: String::new(),
    };
    if probe.validate().is_err() {
        return Err(Refusal::new(400, "code_reference_invalid"));
    }
    Ok(text)
}

fn responses_operation_name(
    root: &Value,
    path: &str,
    compact: bool,
    websocket: bool,
) -> Result<String, Refusal> {
    let name = if (path == "responses/compact" && !websocket) || (path == "responses" && compact) {
        "compact"
    } else if path == "responses" {
        "responses"
    } else {
        return Err(Refusal::new(400, "code_operation_unsupported"));
    };
    if !websocket {
        return Ok(name.to_owned());
    }
    let typ = root
        .lookup("type")
        .and_then(|v| v.text())
        .unwrap_or_default();
    if typ != "response.create" {
        return Err(Refusal::new(400, "code_operation_unsupported"));
    }
    if let Some(generate) = root.lookup("generate") {
        if generate.kind() != Kind::Boolean {
            return Err(Refusal::new(400, "code_body_invalid"));
        }
        if generate.raw() == "false" {
            return Ok("prewarm".to_owned());
        }
    }
    Ok(name.to_owned())
}

pub(crate) fn count_int(value: &Value) -> Option<i64> {
    if value.kind() != Kind::Number {
        return None;
    }
    let n: i64 = value.raw().parse().ok()?;
    (0..=MAX_SAFE_INT).contains(&n).then_some(n)
}

pub(crate) fn is_responses_item_reference(kind: &str, has_id: bool) -> bool {
    kind == "item_reference" || (kind.is_empty() && has_id)
}

pub(crate) fn is_terminal_response_event(kind: &str) -> bool {
    matches!(
        kind,
        "response.completed" | "response.incomplete" | "response.failed" | "response.cancelled"
    )
}

pub(crate) fn is_response_lifecycle_event(kind: &str) -> bool {
    matches!(
        kind,
        "response.created"
            | "response.in_progress"
            | "response.queued"
            | "response.completed"
            | "response.incomplete"
            | "response.failed"
            | "response.cancelled"
    )
}

pub fn protocol_name(protocol: Protocol) -> &'static str {
    match protocol {
        Protocol::Responses => "responses",
        Protocol::Messages => "messages",
        Protocol::Chat => "chat",
    }
}
