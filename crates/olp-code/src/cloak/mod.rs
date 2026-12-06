pub mod antigravity;
pub mod beta_guard;
pub mod claude;
pub mod claude_betas;
pub mod claude_cch;
pub mod claude_mcp_alias;
pub mod claude_prompt;
pub mod codex;
pub mod plans;

use std::collections::BTreeMap;
use std::sync::{Arc, Mutex};

use chrono::{DateTime, Utc};
use olp_platform::egress::{FingerprintConfig, TlsProfile};
use olp_platform::httpwire::RequestHeaderOrder;
use serde::{Deserialize, Serialize};

use crate::headers::Headers;

use beta_guard::BetaSuppressionCache;
use claude_prompt::DatePinStore;
use codex::TurnStateStore;
use plans::OpenCodeIdGenerator;

#[derive(Debug, Clone, Copy, Default, PartialEq, Eq, Hash, Serialize, Deserialize)]
pub enum Profile {
    #[default]
    #[serde(rename = "none")]
    None,
    #[serde(rename = "claude-code-cli")]
    ClaudeCodeCli,
    #[serde(rename = "codex-cli")]
    CodexCli,
    #[serde(rename = "antigravity")]
    Antigravity,
    #[serde(rename = "opencode-cli")]
    OpenCodeCli,
    #[serde(rename = "kimi-code")]
    KimiCode,
    #[serde(rename = "zhipu-glm")]
    ZhipuGlm,
    #[serde(rename = "qwen-plan")]
    QwenPlan,
    #[serde(rename = "minimax-plan")]
    MiniMaxPlan,
}

impl Profile {
    pub const fn tls_profile(self) -> TlsProfile {
        match self {
            Self::ClaudeCodeCli => TlsProfile::ClaudeCodeNodeTls,
            Self::CodexCli | Self::Antigravity => TlsProfile::ChromeAuto,
            Self::None
            | Self::OpenCodeCli
            | Self::KimiCode
            | Self::ZhipuGlm
            | Self::QwenPlan
            | Self::MiniMaxPlan => TlsProfile::Default,
        }
    }

    pub fn fingerprint_config(self) -> FingerprintConfig {
        let (header_order, header_order_key) = match self {
            Self::ClaudeCodeCli => (
                Some(Arc::new(claude::ClaudeHeaderOrder) as Arc<dyn RequestHeaderOrder>),
                "claude-code-cli".to_owned(),
            ),
            _ => (None, String::new()),
        };
        FingerprintConfig {
            profile: self.tls_profile(),
            header_order,
            header_order_key,
            disable_compression: false,
            raw_redirects: false,
        }
    }
}

#[allow(
    clippy::struct_excessive_bools,
    reason = "mirrors Go cloak.RequestInput orthogonal feature flags"
)]
#[derive(Debug, Clone, Default)]
pub struct RequestInput {
    pub profile: Profile,
    pub method: String,
    pub path: String,
    pub query: String,
    pub headers: Headers,
    pub body: Vec<u8>,
    pub account_id: String,
    pub account_uuid: String,
    pub session_id: String,
    pub conversation_id: String,
    pub upstream_key: String,
    pub model: String,
    pub service_tier: String,
    pub project_id: String,
    pub working_dir: String,
    pub prev_request_id: String,
    pub turn_state: String,
    pub is_oauth: bool,
    pub is_translated: bool,
    pub is_websocket: bool,
    pub is_subagent: bool,
    pub stream: bool,
    pub compress_zstd: bool,
    pub keep_caller_system: bool,
    pub claude_code_native: bool,
    pub now: Option<DateTime<Utc>>,
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct RawSseFrame {
    pub bytes: Vec<u8>,
    pub data: Vec<u8>,
    pub has_data: bool,
    pub data_spans: Vec<(usize, usize)>,
}

impl RawSseFrame {
    pub fn from_bytes(raw: Vec<u8>) -> Self {
        let mut data = Vec::new();
        let mut spans = Vec::new();
        let mut has_data = false;
        let mut offset = 0;
        while offset < raw.len() {
            let line_start = offset;
            while offset < raw.len() && raw[offset] != b'\n' && raw[offset] != b'\r' {
                offset += 1;
            }
            let line_end = offset;
            if offset < raw.len() && raw[offset] == b'\r' {
                offset += 1;
                if offset < raw.len() && raw[offset] == b'\n' {
                    offset += 1;
                }
            } else if offset < raw.len() && raw[offset] == b'\n' {
                offset += 1;
            }
            let line = &raw[line_start..line_end];
            if let Some(rest) = line.strip_prefix(b"data:") {
                let value_offset = if rest.starts_with(b" ") { 6 } else { 5 };
                let val_start = line_start + value_offset;
                if has_data {
                    data.push(b'\n');
                }
                data.extend_from_slice(&raw[val_start..line_end]);
                spans.push((val_start, line_end));
                has_data = true;
            }
        }
        Self {
            bytes: raw,
            data,
            has_data,
            data_spans: spans,
        }
    }

    pub fn replace_data(
        &self,
        start: usize,
        end: usize,
        replacement: &[u8],
    ) -> Result<Vec<u8>, String> {
        if start > end || end > self.data.len() {
            return Err("invalid SSE replacement bounds".to_owned());
        }
        let mut cursor = 0;
        for &(span_start, span_end) in &self.data_spans {
            let line_len = span_end - span_start;
            let line_end = cursor + line_len;
            if start >= cursor && end <= line_end {
                let raw_start = span_start + (start - cursor);
                let raw_end = span_start + (end - cursor);
                let mut out = Vec::with_capacity(
                    self.bytes.len() - (raw_end - raw_start) + replacement.len(),
                );
                out.extend_from_slice(&self.bytes[..raw_start]);
                out.extend_from_slice(replacement);
                out.extend_from_slice(&self.bytes[raw_end..]);
                return Ok(out);
            }
            cursor = line_end + 1;
        }
        Err("replacement crosses SSE data lines".to_owned())
    }
}

pub trait ResponseUncloaker: Send + Sync {
    fn uncloak_unary(&self, status: u16, body: &[u8]) -> Result<(u16, Vec<u8>), String>;
    fn uncloak_sse_frame(&self, frame: &RawSseFrame) -> Result<Vec<u8>, String>;
    fn uncloak_sse_data(&self, data: &[u8]) -> Result<Vec<u8>, String>;
}

pub struct CloakedRequest {
    pub headers: Headers,
    pub wire_headers: BTreeMap<String, String>,
    pub header_order: Option<Arc<dyn RequestHeaderOrder>>,
    pub query: String,
    pub body: Vec<u8>,
    pub content_encoded: String,
    pub session_id: String,
    pub uncloaker: Option<Arc<dyn ResponseUncloaker>>,
}

impl CloakedRequest {
    pub fn apply_wire_header_casing(&self, headers: &mut Headers) {
        for (canonical, wire) in &self.wire_headers {
            if let Some(values) = headers.as_map_mut().remove(canonical) {
                headers.as_map_mut().insert(wire.clone(), values);
            }
        }
    }
}

pub struct Engine {
    pub(crate) turn_states: TurnStateStore,
    pub(crate) beta_guard: BetaSuppressionCache,
    pub(crate) date_pins: DatePinStore,
    pub(crate) opencode_id: Mutex<OpenCodeIdGenerator>,
    clock: Option<Arc<dyn Fn() -> DateTime<Utc> + Send + Sync>>,
}

impl Default for Engine {
    fn default() -> Self {
        Self::new(None)
    }
}

impl Engine {
    pub fn new(clock: Option<Arc<dyn Fn() -> DateTime<Utc> + Send + Sync>>) -> Self {
        Self {
            turn_states: TurnStateStore::new(clock.clone()),
            beta_guard: BetaSuppressionCache::new(),
            date_pins: DatePinStore::new(),
            opencode_id: Mutex::new(OpenCodeIdGenerator::default()),
            clock,
        }
    }

    pub fn cloak(&self, input: &RequestInput) -> Result<CloakedRequest, String> {
        match input.profile {
            Profile::None => Ok(passthrough_request(input)),
            Profile::ClaudeCodeCli => claude::cloak_claude(self, input),
            Profile::CodexCli => codex::cloak_codex(self, input),
            Profile::Antigravity => antigravity::cloak_antigravity(self, input),
            Profile::OpenCodeCli => Ok(plans::cloak_opencode(self, input)),
            Profile::KimiCode => Ok(plans::cloak_kimi(self, input)),
            Profile::ZhipuGlm => Ok(plans::cloak_zhipu_glm(self, input)),
            Profile::QwenPlan | Profile::MiniMaxPlan => Ok(plans::cloak_generic_plan(self, input)),
        }
    }

    pub fn capture_turn_state(&self, account_id: &str, session_id: &str, headers: &Headers) {
        self.turn_states.capture(account_id, session_id, headers);
    }

    pub fn record_beta_refusal(&self, upstream_key: &str, status: u16, body: &[u8]) -> Vec<String> {
        self.beta_guard.record_refusal(upstream_key, status, body)
    }

    pub fn suppressed_betas(&self, upstream_key: &str) -> Vec<String> {
        self.beta_guard.suppressed(upstream_key)
    }

    pub(crate) fn now(&self, override_time: Option<DateTime<Utc>>) -> DateTime<Utc> {
        if let Some(t) = override_time {
            return t;
        }
        if let Some(ref clock) = self.clock {
            return clock();
        }
        Utc::now()
    }
}

fn passthrough_request(input: &RequestInput) -> CloakedRequest {
    CloakedRequest {
        headers: input.headers.clone(),
        wire_headers: BTreeMap::new(),
        header_order: None,
        query: input.query.clone(),
        body: input.body.clone(),
        content_encoded: String::new(),
        session_id: String::new(),
        uncloaker: None,
    }
}

const CROSS_CLIENT_EXACT_HEADERS: &[&str] = &[
    "originator",
    "version",
    "session-id",
    "session_id",
    "thread-id",
    "conversation-id",
    "conversation_id",
    "chatgpt-account-id",
    "x-app",
    "x-client-app",
    "x-client-request-id",
    "x-session-affinity",
    "x-session-id",
    "b3",
    "traceparent",
    "tracestate",
];

const CROSS_CLIENT_PREFIXES: &[&str] = &[
    "x-claude-code-",
    "x-claude-remote-",
    "x-stainless-",
    "x-opencode-",
    "anthropic-",
    "x-anthropic-",
    "openai-",
    "x-openai-",
    "x-codex-",
    "x-msh-",
    "x-goog-",
];

pub(crate) fn sanitize_cross_client_headers(src: &Headers, target: Profile) -> Headers {
    let mut out = BTreeMap::new();
    for (k, vs) in src.iter() {
        if should_strip_cross_client_header(k, target) {
            continue;
        }
        out.insert(k.clone(), vs.clone());
    }
    Headers::from_map(out)
}

fn should_strip_cross_client_header(name: &str, target: Profile) -> bool {
    if target == Profile::None {
        return false;
    }
    let lower = name.trim().to_ascii_lowercase();
    if keep_header_for_target(&lower, target) {
        return false;
    }
    if CROSS_CLIENT_EXACT_HEADERS.contains(&lower.as_str()) {
        return true;
    }
    CROSS_CLIENT_PREFIXES
        .iter()
        .any(|prefix| lower.starts_with(prefix))
}

fn keep_header_for_target(lower: &str, target: Profile) -> bool {
    match target {
        Profile::ClaudeCodeCli => {
            lower.starts_with("anthropic-")
                || lower.starts_with("x-anthropic-")
                || lower.starts_with("x-claude-code-")
                || lower.starts_with("x-claude-remote-")
                || lower.starts_with("x-stainless-")
                || matches!(lower, "x-app" | "x-client-app" | "x-client-request-id")
        }
        Profile::CodexCli => {
            lower.starts_with("openai-")
                || lower.starts_with("x-openai-")
                || lower.starts_with("x-codex-")
                || matches!(
                    lower,
                    "originator"
                        | "version"
                        | "session-id"
                        | "thread-id"
                        | "chatgpt-account-id"
                        | "x-client-request-id"
                )
        }
        Profile::Antigravity => lower.starts_with("x-goog-"),
        Profile::OpenCodeCli => {
            lower.starts_with("x-opencode-")
                || matches!(
                    lower,
                    "b3" | "traceparent" | "x-session-affinity" | "x-session-id"
                )
        }
        Profile::KimiCode => lower.starts_with("x-msh-") || lower.starts_with("anthropic-"),
        Profile::ZhipuGlm | Profile::QwenPlan | Profile::MiniMaxPlan => {
            lower.starts_with("anthropic-")
        }
        Profile::None => false,
    }
}
