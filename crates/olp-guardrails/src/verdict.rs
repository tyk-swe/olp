use std::collections::{BTreeMap, HashSet};

use olp_domain::guardrail::{Evidence, Phase, valid_identifier};
use olp_domain::oif::decode_strict;
use olp_platform::httpwire::{JsonLimits, validate_unique_json};
use serde::de::DeserializeOwned;
use serde::{Deserialize, Serialize};

use crate::engine::Engine;
use crate::types::{
    GuardrailError, MAX_CONTENT_BYTES, MAX_SEGMENTS, PolicyRevision, Revision, Segment,
};

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct Redaction {
    pub segment: String,
    pub start: usize,
    pub end: usize,
    pub replacement: String,
}

#[derive(Debug, Clone, Default, PartialEq, Eq)]
pub struct Verdict {
    pub(crate) flagged: bool,
    pub(crate) categories: Vec<String>,
    pub(crate) redactions: Vec<Redaction>,
    pub(crate) pending_words: Vec<String>,
}

impl Verdict {
    pub fn pass() -> Self {
        Self::default()
    }

    pub fn flag<I, S>(categories: I) -> Self
    where
        I: IntoIterator<Item = S>,
        S: Into<String>,
    {
        Self {
            flagged: true,
            categories: categories.into_iter().map(Into::into).collect(),
            redactions: Vec::new(),
            pending_words: Vec::new(),
        }
    }

    pub fn flag_category(category: impl Into<String>) -> Self {
        Self::flag([category.into()])
    }

    pub fn flag_if(flagged: bool, category: impl Into<String>) -> Self {
        if flagged {
            Self::flag_category(category)
        } else {
            Self::pass()
        }
    }

    pub fn redacting<I, S>(redactions: Vec<Redaction>, categories: I) -> Self
    where
        I: IntoIterator<Item = S>,
        S: Into<String>,
    {
        if redactions.is_empty() {
            return Self::pass();
        }
        Self {
            flagged: true,
            categories: categories.into_iter().map(Into::into).collect(),
            redactions,
            pending_words: Vec::new(),
        }
    }

    pub fn with_redactions(categories: Vec<String>, redactions: Vec<Redaction>) -> Self {
        Self {
            flagged: true,
            categories,
            redactions,
            pending_words: Vec::new(),
        }
    }

    pub const fn flagged(&self) -> bool {
        self.flagged
    }

    pub fn categories(&self) -> &[String] {
        &self.categories
    }

    pub fn redactions(&self) -> &[Redaction] {
        &self.redactions
    }
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct WireVerdict {
    pub action: String,
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub categories: Vec<String>,
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub redactions: Vec<Redaction>,
}

impl WireVerdict {
    pub fn into_verdict(self) -> Result<Verdict, GuardrailError> {
        match self.action.as_str() {
            "pass" => {
                if !self.categories.is_empty() || !self.redactions.is_empty() {
                    return Err(GuardrailError::EvaluationFailed);
                }
                Ok(Verdict::pass())
            }
            "block" | "redact" | "mask" | "annotate" => Ok(Verdict {
                flagged: true,
                categories: self.categories,
                redactions: self.redactions,
                pending_words: Vec::new(),
            }),
            _ => Err(GuardrailError::EvaluationFailed),
        }
    }
}

#[derive(Debug, Clone, Default, PartialEq, Eq)]
pub struct EvaluationResult {
    pub segments: Vec<Segment>,
    pub decisions: Vec<Evidence>,
    pub changed: bool,
    pub recovery: Vec<Segment>,
    pub(crate) pending_words: HashSet<String>,
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct Application {
    pub policy_revision_id: String,
    pub phase: Phase,
    pub segments: Vec<Segment>,
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct Pinned {
    pub policy: PolicyRevision,
    pub definitions: BTreeMap<String, Revision>,
}

impl Pinned {
    pub fn compile(&self) -> Result<(PolicyRevision, Option<Engine>), GuardrailError> {
        let engine = crate::engine::compile(&self.policy.entries, &self.definitions)?;
        Ok((self.policy.clone(), engine))
    }
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct PinnedApplication {
    pub pinned: Pinned,
    pub application: Application,
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct AppliedResult {
    pub segments: Vec<Segment>,
    pub decisions: Vec<Evidence>,
    pub blocked: bool,
}

pub fn applied(result: EvaluationResult, err: Option<&GuardrailError>) -> AppliedResult {
    AppliedResult {
        segments: result.segments,
        decisions: result.decisions,
        blocked: matches!(err, Some(GuardrailError::Blocked)),
    }
}

pub fn decode_config<T: DeserializeOwned>(raw: &[u8]) -> Result<T, GuardrailError> {
    if raw.is_empty() || raw.len() > (128 << 10) {
        return Err(GuardrailError::invalid_config(
            "invalid guardrail configuration",
        ));
    }
    let trimmed = trim_ascii_start(raw);
    if !trimmed.starts_with(b"{") {
        return Err(GuardrailError::invalid_config(
            "invalid guardrail configuration",
        ));
    }
    validate_unique_json(raw, JsonLimits::with_max_bytes(128 << 10))
        .map_err(|_| GuardrailError::invalid_config("invalid guardrail configuration"))?;
    decode_strict(raw)
        .map_err(|_| GuardrailError::invalid_config("invalid guardrail configuration"))
}

pub(crate) fn decode_config_value<T: DeserializeOwned>(
    value: &serde_json::Value,
) -> Result<T, GuardrailError> {
    if !value.is_object() {
        return Err(GuardrailError::invalid_config(
            "invalid guardrail configuration",
        ));
    }
    let encoded = serde_json::to_vec(value)
        .map_err(|_| GuardrailError::invalid_config("invalid guardrail configuration"))?;
    decode_config(&encoded)
}

fn trim_ascii_start(bytes: &[u8]) -> &[u8] {
    let idx = bytes
        .iter()
        .position(|b| !matches!(b, b' ' | b'\t' | b'\r' | b'\n'))
        .unwrap_or(bytes.len());
    &bytes[idx..]
}

pub fn validate_segments(segments: &[Segment]) -> Result<(), GuardrailError> {
    if segments.len() > MAX_SEGMENTS {
        return Err(GuardrailError::SurfaceUnavailable);
    }
    let mut seen = HashSet::with_capacity(segments.len());
    let mut total = 0usize;
    for segment in segments {
        total = total.saturating_add(segment.text.len());
        if !valid_identifier(&segment.id)
            || !seen.insert(segment.id.as_str())
            || total > MAX_CONTENT_BYTES
            || segment.role.as_str().len() > 32
            || segment.kind.as_str().len() > 32
            || segment.tool_name.len() > 128
        {
            return Err(GuardrailError::SurfaceUnavailable);
        }
    }
    Ok(())
}

pub fn rename_credentials<F>(
    raw: &serde_json::Value,
    rename: F,
) -> Result<serde_json::Value, GuardrailError>
where
    F: Fn(&str) -> Result<String, GuardrailError>,
{
    let Some(map) = raw.as_object() else {
        return Err(GuardrailError::invalid_config(
            "invalid guardrail configuration",
        ));
    };
    let mut out = map.clone();
    rename_string_field(&mut out, "credential_ref", &rename)?;
    if let Some(network) = out.get("network")
        && !network.is_null()
    {
        let Some(net_map) = network.as_object() else {
            return Err(GuardrailError::invalid_config(
                "invalid guardrail configuration",
            ));
        };
        let mut net_out = net_map.clone();
        rename_string_field(&mut net_out, "credential_id", &rename)?;
        out.insert("network".to_owned(), serde_json::Value::Object(net_out));
    }
    Ok(serde_json::Value::Object(out))
}

fn rename_string_field<F>(
    fields: &mut serde_json::Map<String, serde_json::Value>,
    key: &str,
    rename: &F,
) -> Result<(), GuardrailError>
where
    F: Fn(&str) -> Result<String, GuardrailError>,
{
    let Some(current) = fields.get(key) else {
        return Ok(());
    };
    let Some(text) = current.as_str() else {
        return Err(GuardrailError::invalid_config(
            "invalid guardrail configuration",
        ));
    };
    if text.is_empty() {
        return Ok(());
    }
    let next = rename(text)?;
    fields.insert(key.to_owned(), serde_json::Value::String(next));
    Ok(())
}
