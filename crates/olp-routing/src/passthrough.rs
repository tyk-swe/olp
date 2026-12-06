use std::sync::LazyLock;

use regex::Regex;
use serde::{Deserialize, Serialize};

use crate::behavior_validate::{distinct, distinct_members};
use crate::error::RoutingError;
use crate::fidelity::FIDELITY_TRANSFORMED;
use crate::types::Route;

pub const PASSTHROUGH_OPERATION: &str = "passthrough";

pub const PASSTHROUGH_METHODS: [&str; 6] = ["GET", "HEAD", "POST", "PUT", "PATCH", "DELETE"];

static PASSTHROUGH_DIALECT_RE: LazyLock<Regex> =
    LazyLock::new(|| Regex::new(r"^[a-z0-9][a-z0-9-]{0,63}$").unwrap_or_else(|_| unreachable!()));

const FORBIDDEN_PASSTHROUGH_HEADERS: [&str; 16] = [
    "Host",
    "Connection",
    "Keep-Alive",
    "Proxy-Connection",
    "Te",
    "Trailer",
    "Transfer-Encoding",
    "Upgrade",
    "Proxy-Authenticate",
    "Proxy-Authorization",
    "Authorization",
    "Cookie",
    "Api-Key",
    "X-Api-Key",
    "X-Goog-Api-Key",
    "Content-Length",
];

#[derive(Debug, Clone, Default, PartialEq, Eq, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct PassthroughConfig {
    pub dialect: String,
    #[serde(default)]
    pub methods: Vec<String>,
    #[serde(default)]
    pub paths: Vec<String>,
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub query: Vec<String>,
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub headers: Vec<String>,
    #[serde(default)]
    pub acknowledge_opaque_unmetered: bool,
}

pub fn canonical_mime_header_key(name: &str) -> String {
    let mut out = String::with_capacity(name.len());
    let mut upper = true;
    for b in name.bytes() {
        if upper {
            out.push(b.to_ascii_uppercase() as char);
            upper = false;
        } else {
            out.push(b.to_ascii_lowercase() as char);
        }
        if b == b'-' {
            upper = true;
        }
    }
    out
}

pub fn hop_by_hop_or_credential_header(name: &str) -> bool {
    let key = canonical_mime_header_key(name);
    FORBIDDEN_PASSTHROUGH_HEADERS.contains(&key.as_str()) || key.starts_with("X-Olp-")
}

impl PassthroughConfig {
    pub fn validate(&self) -> Result<(), RoutingError> {
        if !self.acknowledge_opaque_unmetered {
            return Err(RoutingError::refusal(
                "passthrough_acknowledgement_required",
                "Publishing a pass-through route requires acknowledging opaque provider state and unmetered work.",
            ));
        }
        if !PASSTHROUGH_DIALECT_RE.is_match(&self.dialect) {
            return Err(RoutingError::validation(
                "passthrough.dialect",
                "Use a lowercase dialect name of letters, digits and hyphens for the pass-through namespace.",
            ));
        }
        if self.methods.is_empty()
            || self.methods.len() > PASSTHROUGH_METHODS.len()
            || !distinct_members(&self.methods, &PASSTHROUGH_METHODS)
        {
            return Err(RoutingError::validation(
                "passthrough.methods",
                "Name distinct pass-through methods among GET, HEAD, POST, PUT, PATCH and DELETE.",
            ));
        }
        if self.paths.is_empty() || self.paths.len() > 32 || !distinct(&self.paths) {
            return Err(RoutingError::validation(
                "passthrough.paths",
                "Declare 1 to 32 distinct pass-through path patterns.",
            ));
        }
        for pattern in &self.paths {
            parse_passthrough_pattern(pattern)?;
        }
        if self.query.len() > 32 || !distinct(&self.query) {
            return Err(RoutingError::validation(
                "passthrough.query",
                "Allow at most 32 distinct pass-through query names.",
            ));
        }
        for name in &self.query {
            if !valid_passthrough_query_name(name) {
                return Err(RoutingError::validation(
                    "passthrough.query",
                    "Pass-through query names use letters, digits, dot, underscore or hyphen.",
                ));
            }
        }
        if self.headers.len() > 32 || !distinct(&self.headers) {
            return Err(RoutingError::validation(
                "passthrough.headers",
                "Allow at most 32 pass-through headers.",
            ));
        }
        for name in &self.headers {
            let key = canonical_mime_header_key(name);
            if key != *name || hop_by_hop_or_credential_header(&key) || !valid_header_name(&key) {
                return Err(RoutingError::validation(
                    "passthrough.headers",
                    "Allow distinct canonical pass-through headers; hop-by-hop and credential headers are never forwarded.",
                ));
            }
        }
        Ok(())
    }

    pub fn allows_method(&self, method: &str) -> bool {
        self.methods.iter().any(|m| m == method)
    }

    pub fn matches(&self, method: &str, escaped_path: &str) -> Result<bool, RoutingError> {
        let normalized = normalize_passthrough_path(escaped_path)?;
        if !self.allows_method(method) {
            return Ok(false);
        }
        let segments: Vec<&str> = normalized.trim_start_matches('/').split('/').collect();
        for pattern in &self.paths {
            let parts = parse_passthrough_pattern(pattern)?;
            if parts.len() != segments.len() {
                continue;
            }
            if parts
                .iter()
                .zip(&segments)
                .all(|(part, seg)| *part == "*" || part == seg)
            {
                return Ok(true);
            }
        }
        Ok(false)
    }
}

fn valid_header_name(name: &str) -> bool {
    !name.is_empty()
        && name.len() <= 128
        && name
            .chars()
            .all(|c| c.is_ascii_alphanumeric() || "!#$%&'*+-.^_`|~".contains(c))
}

fn valid_passthrough_query_name(name: &str) -> bool {
    !name.is_empty()
        && name.len() <= 64
        && name
            .chars()
            .all(|c| c.is_ascii_alphanumeric() || matches!(c, '.' | '_' | '-'))
}

fn parse_passthrough_pattern(pattern: &str) -> Result<Vec<&str>, RoutingError> {
    if pattern.is_empty()
        || pattern.len() > 512
        || !pattern.starts_with('/')
        || pattern.starts_with("//")
        || pattern.contains(['?', '#', '\\', '%'])
    {
        return Err(RoutingError::validation(
            "passthrough.paths",
            "Pass-through path patterns are anchored slash paths without query, fragment, backslash or escapes.",
        ));
    }
    let segments: Vec<&str> = pattern.trim_start_matches('/').split('/').collect();
    if segments.is_empty() || segments.len() > 16 {
        return Err(RoutingError::validation(
            "passthrough.paths",
            "Pass-through path patterns have 1 to 16 segments.",
        ));
    }
    for segment in &segments {
        if segment.is_empty() || *segment == "." || *segment == ".." {
            return Err(RoutingError::validation(
                "passthrough.paths",
                "Pass-through path patterns have no empty or dot segments.",
            ));
        }
        if *segment == "*" {
            continue;
        }
        if segment.contains('*') {
            return Err(RoutingError::validation(
                "passthrough.paths",
                "A pass-through wildcard is a whole path segment.",
            ));
        }
        if !segment.bytes().all(|b| (0x21..=0x7e).contains(&b)) {
            return Err(RoutingError::validation(
                "passthrough.paths",
                "Pass-through path patterns use printable ASCII segments.",
            ));
        }
    }
    Ok(segments)
}

pub fn normalize_passthrough_path(escaped: &str) -> Result<String, RoutingError> {
    if escaped.is_empty()
        || escaped.len() > 4096
        || !escaped.starts_with('/')
        || escaped.starts_with("//")
        || escaped.contains("://")
        || escaped.contains(['?', '#', '\\'])
    {
        return Err(RoutingError::validation(
            "passthrough.path",
            "The pass-through path is not an anchored slash path.",
        ));
    }
    let raw: Vec<&str> = escaped.trim_start_matches('/').split('/').collect();
    if raw.is_empty() || raw.len() > 16 {
        return Err(RoutingError::validation(
            "passthrough.path",
            "The pass-through path has too many segments.",
        ));
    }
    let mut segments = Vec::with_capacity(raw.len());
    for segment in raw {
        if segment.is_empty() {
            return Err(RoutingError::validation(
                "passthrough.path",
                "The pass-through path has an empty segment.",
            ));
        }
        let decoded = percent_decode_segment(segment).ok_or_else(|| {
            RoutingError::validation(
                "passthrough.path",
                "The pass-through path has an encoded separator or dot segment.",
            )
        })?;
        if decoded.is_empty()
            || decoded == "."
            || decoded == ".."
            || decoded.contains(['/', '\\', '#', '?', '\0'])
        {
            return Err(RoutingError::validation(
                "passthrough.path",
                "The pass-through path has an encoded separator or dot segment.",
            ));
        }
        if decoded.chars().any(|r| (r as u32) < 0x20 || r == '\x7f') {
            return Err(RoutingError::validation(
                "passthrough.path",
                "The pass-through path has a control character.",
            ));
        }
        if has_reserved_escape(&decoded) {
            return Err(RoutingError::validation(
                "passthrough.path",
                "The pass-through path has a doubly encoded separator or dot segment.",
            ));
        }
        segments.push(decoded);
    }
    Ok(format!("/{}", segments.join("/")))
}

fn percent_decode_segment(segment: &str) -> Option<String> {
    let bytes = segment.as_bytes();
    let mut out = Vec::with_capacity(bytes.len());
    let mut i = 0;
    while i < bytes.len() {
        if bytes[i] == b'%' {
            if i + 2 >= bytes.len() {
                return None;
            }
            let hi = hex_nibble(bytes[i + 1])?;
            let lo = hex_nibble(bytes[i + 2])?;
            out.push((hi << 4) | lo);
            i += 3;
        } else {
            out.push(bytes[i]);
            i += 1;
        }
    }
    String::from_utf8(out).ok()
}

const fn hex_nibble(b: u8) -> Option<u8> {
    match b {
        b'0'..=b'9' => Some(b - b'0'),
        b'a'..=b'f' => Some(b - b'a' + 10),
        b'A'..=b'F' => Some(b - b'A' + 10),
        _ => None,
    }
}

fn has_reserved_escape(segment: &str) -> bool {
    let bytes = segment.as_bytes();
    let mut i = 0;
    while i + 2 < bytes.len() {
        if bytes[i] == b'%' {
            let Some(hi) = hex_nibble(bytes[i + 1]) else {
                return true;
            };
            let Some(lo) = hex_nibble(bytes[i + 2]) else {
                return true;
            };
            let ch = (hi << 4) | lo;
            if matches!(ch, b'/' | b'\\' | b'#' | b'?' | b'.' | 0) {
                return true;
            }
        }
        i += 1;
    }
    false
}

impl Route {
    pub fn validate_passthrough(&self) -> Result<(), RoutingError> {
        let Some(cfg) = &self.behavior.passthrough else {
            if self.operations.iter().any(|op| op == PASSTHROUGH_OPERATION) {
                return Err(RoutingError::refusal(
                    "passthrough_conflict",
                    "The passthrough operation requires a pass-through route binding.",
                ));
            }
            return Ok(());
        };
        let conflict = |msg: &str| Err(RoutingError::refusal("passthrough_conflict", msg));
        cfg.validate()?;
        if self.operations.len() != 1 || self.operations[0] != PASSTHROUGH_OPERATION {
            return conflict("A pass-through route serves only the passthrough operation.");
        }
        if self.targets.len() != 1 {
            return conflict("A pass-through route binds exactly one connection.");
        }
        if self.targets[0].shadow.is_some() {
            return conflict("A pass-through route cannot mirror traffic to a shadow target.");
        }
        if self.fidelity.mode == FIDELITY_TRANSFORMED {
            return conflict(
                "A pass-through route is neither strict nor transformed and cannot declare translation.",
            );
        }
        if self.behavior.cache.is_some() || self.behavior.prompt_cache.is_some() {
            return conflict("A pass-through route cannot use response caching.");
        }
        if !self.behavior.fallbacks.is_empty() {
            return conflict("A pass-through route cannot fall back to another route.");
        }
        if !self.behavior.selectors.is_empty() || self.behavior.affinity.is_some() {
            return conflict(
                "A pass-through route cannot steer requests with selectors or affinity.",
            );
        }
        if !self.behavior.retry.is_empty() || self.max_attempts != 1 {
            return conflict(
                "A pass-through route makes exactly one attempt and cannot retry opaque work.",
            );
        }
        Ok(())
    }
}
