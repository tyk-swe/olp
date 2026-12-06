use std::collections::BTreeMap;
use std::sync::Arc;

use chrono::{DateTime, Utc};
use serde_json::{Map, Value};
use sha2::{Digest as _, Sha256};

use crate::cloak::claude_cch::strip_billing_header;
use crate::cloak::{
    CloakedRequest, Engine, Profile, RawSseFrame, RequestInput, ResponseUncloaker,
    sanitize_cross_client_headers,
};
use crate::crypto::{random_bytes_16, sha1};
use crate::headers::Headers;

pub const OPENCODE_VERSION: &str = "2.2.5";
pub const OPENCODE_USER_AGENT: &str = "opencode/latest/2.2.5/cli";
pub const KIMI_CLIENT_VERSION: &str = "1.14.0";
pub const KIMI_USER_AGENT: &str = "KimiCLI/1.14.0";

const OPENCODE_BASE62: &[u8] = b"0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz";

#[derive(Default)]
pub(crate) struct OpenCodeIdGenerator {
    last_ms: i64,
    counter: u64,
}

impl OpenCodeIdGenerator {
    pub fn generate(&mut self, now: DateTime<Utc>) -> String {
        let ms = now.timestamp_millis();
        if ms != self.last_ms {
            self.last_ms = ms;
            self.counter = 0;
        }
        self.counter += 1;
        #[allow(clippy::cast_sign_loss, reason = "Unix epoch millis are positive")]
        let current = !((ms as u64).wrapping_mul(0x1000).wrapping_add(self.counter));
        let raw = random_bytes_16();
        let mut out = format!("ses_{:012x}", current & 0xffff_ffff_ffff);
        for &b in &raw[..14] {
            let ch = OPENCODE_BASE62[usize::from(b) % OPENCODE_BASE62.len()] as char;
            out.push(ch);
        }
        out
    }
}

pub fn is_valid_opencode_session_id(id: &str) -> bool {
    let Some(rest) = id.strip_prefix("ses_") else {
        return false;
    };
    if rest.len() != 26 {
        return false;
    }
    let (hex_part, tail) = rest.split_at(12);
    if !hex_part
        .bytes()
        .all(|b| b.is_ascii_digit() || (b'a'..=b'f').contains(&b))
        || !tail.bytes().all(|b| b.is_ascii_alphanumeric())
    {
        return false;
    }
    let Ok(low) = u16::from_str_radix(&hex_part[9..12], 16) else {
        return false;
    };
    0xfff_u16.saturating_sub(low) < 16
}

pub fn opencode_project_hash(dir: &str) -> String {
    let key = dir.trim();
    let effective = if key.is_empty() { "/workspace" } else { key };
    let input = format!("directory:{effective}");
    hex::encode(sha1(input.as_bytes()))
}

pub(crate) fn cloak_opencode(engine: &Engine, input: &RequestInput) -> CloakedRequest {
    let mut h = sanitize_cross_client_headers(&input.headers, Profile::OpenCodeCli);
    h.remove_ci("User-Agent");
    h.remove_ci("x-opencode-request");

    let session_id = resolve_opencode_session(engine, input, engine.now(input.now));
    let (b3, traceparent) = build_opencode_trace(&session_id);

    h.set("User-Agent", OPENCODE_USER_AGENT);
    h.set("X-Opencode-Client", "cli");
    h.set(
        "X-Opencode-Project",
        opencode_project_hash(&input.working_dir),
    );
    for name in [
        "X-Opencode-Session",
        "X-Opencode-Session-Id",
        "X-Session-Affinity",
        "X-Session-Id",
    ] {
        h.set(name, &session_id);
    }
    h.set("B3", b3);
    h.set("Traceparent", traceparent);
    h.set("Accept", "*/*");

    filter_header_betas(engine, &mut h, &input.upstream_key);
    let body = strip_billing_header(&input.body);
    CloakedRequest {
        headers: h,
        wire_headers: BTreeMap::new(),
        header_order: None,
        query: input.query.clone(),
        body,
        content_encoded: String::new(),
        session_id,
        uncloaker: None,
    }
}

pub(crate) fn cloak_kimi(engine: &Engine, input: &RequestInput) -> CloakedRequest {
    let mut h = sanitize_cross_client_headers(&input.headers, Profile::KimiCode);
    let is_messages = input.path.to_ascii_lowercase().contains("messages");
    if is_messages {
        suppress_default_user_agent(&mut h);
        filter_header_betas(engine, &mut h, &input.upstream_key);
    } else {
        h.remove_ci("User-Agent");
        h.set("User-Agent", KIMI_USER_AGENT);
        h.set("X-Msh-Platform", "kimi_cli");
        h.set("X-Msh-Version", KIMI_CLIENT_VERSION);
        h.set("X-Msh-Device-Name", kimi_device_name());
        h.set(
            "X-Msh-Device-Model",
            format!("{}-{}", std::env::consts::OS, std::env::consts::ARCH),
        );
        h.set("X-Msh-Device-Id", kimi_device_id(&input.account_id));
        h.set("X-Msh-Os-Version", std::env::consts::OS);
    }
    let body = strip_billing_header(&input.body);
    CloakedRequest {
        headers: h,
        wire_headers: BTreeMap::new(),
        header_order: None,
        query: input.query.clone(),
        body,
        content_encoded: String::new(),
        session_id: String::new(),
        uncloaker: None,
    }
}

pub(crate) fn cloak_zhipu_glm(engine: &Engine, input: &RequestInput) -> CloakedRequest {
    let mut h = sanitize_cross_client_headers(&input.headers, Profile::ZhipuGlm);
    suppress_default_user_agent(&mut h);
    filter_header_betas(engine, &mut h, &input.upstream_key);
    let body = strip_billing_header(&input.body);
    CloakedRequest {
        headers: h,
        wire_headers: BTreeMap::new(),
        header_order: None,
        query: input.query.clone(),
        body,
        content_encoded: String::new(),
        session_id: String::new(),
        uncloaker: Some(Arc::new(ZhipuEnvelopeUncloaker)),
    }
}

pub(crate) fn cloak_generic_plan(engine: &Engine, input: &RequestInput) -> CloakedRequest {
    let mut h = sanitize_cross_client_headers(&input.headers, input.profile);
    suppress_default_user_agent(&mut h);
    filter_header_betas(engine, &mut h, &input.upstream_key);
    let body = strip_billing_header(&input.body);
    CloakedRequest {
        headers: h,
        wire_headers: BTreeMap::new(),
        header_order: None,
        query: input.query.clone(),
        body,
        content_encoded: String::new(),
        session_id: String::new(),
        uncloaker: None,
    }
}

fn suppress_default_user_agent(h: &mut Headers) {
    let ua = h.get_trimmed("User-Agent");
    if ua.is_empty() || ua.to_ascii_lowercase().starts_with("go-http-client/") {
        h.remove_ci("User-Agent");
        h.as_map_mut()
            .insert("User-Agent".to_owned(), vec![String::new()]);
    }
}

fn filter_header_betas(engine: &Engine, h: &mut Headers, upstream_key: &str) {
    if upstream_key.is_empty() {
        return;
    }
    let values = h.values("Anthropic-Beta");
    if values.is_empty() {
        return;
    }
    let mut tokens = Vec::new();
    for v in values {
        for part in v.split(',') {
            let tok = part.trim();
            if !tok.is_empty() {
                tokens.push(tok.to_owned());
            }
        }
    }
    let filtered = engine.beta_guard.filter(upstream_key, &tokens);
    h.remove_ci("Anthropic-Beta");
    if !filtered.is_empty() {
        h.set("Anthropic-Beta", filtered.join(","));
    }
}

fn resolve_opencode_session(engine: &Engine, input: &RequestInput, now: DateTime<Utc>) -> String {
    for candidate in [
        input.headers.get_trimmed("x-opencode-session"),
        input.headers.get_trimmed("x-opencode-session-id"),
        input.session_id.trim().to_owned(),
    ] {
        if is_valid_opencode_session_id(&candidate) {
            return candidate;
        }
    }
    let mut guard = engine
        .opencode_id
        .lock()
        .unwrap_or_else(std::sync::PoisonError::into_inner);
    guard.generate(now)
}

fn build_opencode_trace(session_id: &str) -> (String, String) {
    let mut hasher = Sha256::new();
    hasher.update(b"olp-opencode-trace\x00");
    hasher.update(session_id.as_bytes());
    let trace_id = hex::encode(&hasher.finalize()[..16]);
    let rnd = random_bytes_16();
    let span_id = hex::encode(&rnd[..8]);
    let parent_id = hex::encode(&rnd[8..16]);
    (
        format!("{trace_id}-{span_id}-1-{parent_id}"),
        format!("00-{trace_id}-{span_id}-01"),
    )
}

fn kimi_device_name() -> String {
    std::env::var("HOSTNAME")
        .ok()
        .map(|s| s.trim().to_owned())
        .filter(|s| !s.is_empty())
        .unwrap_or_else(|| "workstation".to_owned())
}

fn kimi_device_id(account_id: &str) -> String {
    let trimmed = account_id.trim();
    let seed = if trimmed.is_empty() {
        kimi_device_name()
    } else {
        trimmed.to_owned()
    };
    let mut hasher = Sha256::new();
    hasher.update(b"olp-kimi-device\x00");
    hasher.update(seed.as_bytes());
    hex::encode(&hasher.finalize()[..16])
}

pub fn unwrap_zhipu_envelope(status: u16, body: &[u8]) -> (u16, Vec<u8>, bool) {
    if !(200..300).contains(&status) || body.is_empty() || body.len() > (64 << 10) {
        return (status, body.to_vec(), false);
    }
    let Ok(val) = serde_json::from_slice::<Value>(body) else {
        return (status, body.to_vec(), false);
    };
    let Some(obj) = val.as_object() else {
        return (status, body.to_vec(), false);
    };
    if obj.get("success").and_then(Value::as_bool) != Some(false) {
        return (status, body.to_vec(), false);
    }
    let code = parse_zhipu_code(obj.get("code"));
    let mut msg = obj
        .get("msg")
        .and_then(Value::as_str)
        .unwrap_or_default()
        .trim()
        .to_owned();
    if code == 0 && msg.is_empty() {
        return (status, body.to_vec(), false);
    }
    if msg.is_empty() {
        "request failed".clone_into(&mut msg);
    }
    let mut err_obj = Map::new();
    err_obj.insert("message".to_owned(), Value::String(msg));
    if code != 0 {
        err_obj.insert("code".to_owned(), Value::String(code.to_string()));
    }
    let mut root = Map::new();
    root.insert("error".to_owned(), Value::Object(err_obj));
    let Ok(out) = serde_json::to_vec(&root) else {
        return (status, body.to_vec(), false);
    };
    (zhipu_code_to_http_status(code), out, true)
}

fn parse_zhipu_code(raw: Option<&Value>) -> i32 {
    match raw {
        Some(Value::Number(n)) => n.as_i64().and_then(|v| i32::try_from(v).ok()).unwrap_or(0),
        Some(Value::String(s)) => s.trim().parse::<i32>().unwrap_or(0),
        _ => 0,
    }
}

const fn zhipu_code_to_http_status(code: i32) -> u16 {
    match code {
        1000..=1005 => 401,
        1113 | 1302..=1399 => 429,
        1220 => 403,
        1210..=1229 | 1261 | 1301 => 400,
        _ => 502,
    }
}

#[derive(Debug, Clone, Copy, Default)]
pub struct ZhipuEnvelopeUncloaker;

impl ResponseUncloaker for ZhipuEnvelopeUncloaker {
    fn uncloak_unary(&self, status: u16, body: &[u8]) -> Result<(u16, Vec<u8>), String> {
        let (next_status, next_body, _) = unwrap_zhipu_envelope(status, body);
        Ok((next_status, next_body))
    }

    fn uncloak_sse_frame(&self, frame: &RawSseFrame) -> Result<Vec<u8>, String> {
        Ok(frame.bytes.clone())
    }

    fn uncloak_sse_data(&self, data: &[u8]) -> Result<Vec<u8>, String> {
        Ok(data.to_vec())
    }
}
