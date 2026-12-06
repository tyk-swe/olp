use std::collections::{BTreeMap, HashMap};
use std::sync::Arc;
use std::time::Instant;

use jsonschema::Validator;
use olp_domain::guardrail::valid_identifier;
use serde::Deserialize;

use crate::surface::json_tool_segments;
use crate::types::{Evaluation, GuardrailError, SegmentKind};
use crate::verdict::{Verdict, decode_config_value};

#[derive(Debug, Deserialize)]
#[serde(deny_unknown_fields)]
struct SchemaConfig {
    schema: serde_json::Value,
}

#[derive(Debug, Clone, Deserialize)]
#[serde(deny_unknown_fields)]
struct ToolsConfig {
    #[serde(default)]
    allow: Vec<String>,
    #[serde(default)]
    deny: Vec<String>,
    #[serde(default)]
    privileged: Vec<String>,
    #[serde(default)]
    untrusted: Vec<String>,
    #[serde(default)]
    schemas: BTreeMap<String, serde_json::Value>,
}

#[derive(Debug, Clone)]
pub(crate) struct SchemaDetector {
    validator: Arc<Validator>,
}

pub(crate) fn compile_schema_detector(
    raw: &serde_json::Value,
) -> Result<SchemaDetector, GuardrailError> {
    let config: SchemaConfig = decode_config_value(raw)?;
    let validator = compile_schema(&config.schema)?;
    Ok(SchemaDetector { validator })
}

fn compile_schema(schema: &serde_json::Value) -> Result<Arc<Validator>, GuardrailError> {
    let encoded = serde_json::to_vec(schema)
        .map_err(|_| GuardrailError::invalid_config("invalid JSON schema"))?;
    if encoded.is_empty() || encoded.len() > (64 << 10) {
        return Err(GuardrailError::invalid_config(
            "invalid bounded JSON schema",
        ));
    }
    let validator = jsonschema::options()
        .build(schema)
        .map_err(|_| GuardrailError::invalid_config("invalid or remote JSON schema"))?;
    Ok(Arc::new(validator))
}

impl SchemaDetector {
    pub(crate) fn detect(
        &self,
        deadline: Option<Instant>,
        evaluation: &Evaluation,
    ) -> Result<Verdict, GuardrailError> {
        let segments = json_tool_segments(&evaluation.segments)?;
        if segments.is_empty() {
            return Ok(Verdict::flag_category("schema.invalid"));
        }
        for segment in &segments {
            if deadline.is_some_and(|limit| Instant::now() >= limit) {
                return Err(GuardrailError::EvaluationFailed);
            }
            let Ok(value) = serde_json::from_str::<serde_json::Value>(&segment.text) else {
                return Ok(Verdict::flag_category("schema.invalid"));
            };
            if !self.validator.is_valid(&value) {
                return Ok(Verdict::flag_category("schema.invalid"));
            }
        }
        Ok(Verdict::pass())
    }
}

#[derive(Debug, Clone)]
pub(crate) struct ToolsDetector {
    config: ToolsConfig,
    schemas: HashMap<String, Arc<Validator>>,
}

pub(crate) fn compile_tools(raw: &serde_json::Value) -> Result<ToolsDetector, GuardrailError> {
    let config: ToolsConfig = decode_config_value(raw)?;
    let total_rules =
        config.allow.len() + config.deny.len() + config.privileged.len() + config.untrusted.len();
    if total_rules > 256 || config.schemas.len() > 128 {
        return Err(GuardrailError::invalid_config("too many tool rules"));
    }
    for group in [
        &config.allow,
        &config.deny,
        &config.privileged,
        &config.untrusted,
    ] {
        for pattern in group {
            if pattern.is_empty() || pattern.len() > 128 || !valid_glob(pattern) {
                return Err(GuardrailError::invalid_config("invalid tool glob"));
            }
        }
    }
    let mut schemas = HashMap::with_capacity(config.schemas.len());
    for (name, schema) in &config.schemas {
        if !valid_identifier(name) {
            return Err(GuardrailError::invalid_config("invalid tool name"));
        }
        schemas.insert(name.clone(), compile_schema(schema)?);
    }
    Ok(ToolsDetector { config, schemas })
}

impl ToolsDetector {
    pub(crate) fn detect(
        &self,
        deadline: Option<Instant>,
        evaluation: &Evaluation,
    ) -> Result<Verdict, GuardrailError> {
        let segments = json_tool_segments(&evaluation.segments)?;
        let untrusted = segments.iter().any(|s| {
            s.kind == SegmentKind::ToolResult
                && (s.untrusted || globs_match(&self.config.untrusted, &s.tool_name))
        });
        for segment in &segments {
            if deadline.is_some_and(|limit| Instant::now() >= limit) {
                return Err(GuardrailError::EvaluationFailed);
            }
            if !matches!(
                segment.kind,
                SegmentKind::ToolCall | SegmentKind::ToolDefinition
            ) {
                continue;
            }
            if globs_match(&self.config.deny, &segment.tool_name) {
                return Ok(Verdict::flag_category("tool.denied"));
            }
            if !self.config.allow.is_empty() && !globs_match(&self.config.allow, &segment.tool_name)
            {
                return Ok(Verdict::flag_category("tool.not_allowed"));
            }
            if untrusted && globs_match(&self.config.privileged, &segment.tool_name) {
                return Ok(Verdict::flag_category("tool.untrusted_to_privileged"));
            }
            if segment.kind == SegmentKind::ToolCall
                && let Some(schema) = self.schemas.get(&segment.tool_name)
            {
                let Ok(value) = serde_json::from_str::<serde_json::Value>(&segment.text) else {
                    return Ok(Verdict::flag_category("tool.schema_invalid"));
                };
                if !schema.is_valid(&value) {
                    return Ok(Verdict::flag_category("tool.schema_invalid"));
                }
            }
        }
        Ok(Verdict::pass())
    }
}

fn globs_match(patterns: &[String], value: &str) -> bool {
    patterns.iter().any(|pattern| path_match(pattern, value))
}

fn valid_glob(pattern: &str) -> bool {
    let chars: Vec<char> = pattern.chars().collect();
    let mut i = 0;
    while i < chars.len() {
        match chars[i] {
            '\\' => {
                if i + 1 >= chars.len() {
                    return false;
                }
                i += 2;
            }
            '[' => {
                i += 1;
                if i < chars.len() && chars[i] == '^' {
                    i += 1;
                }
                let mut closed = false;
                let mut has_item = false;
                while i < chars.len() {
                    if chars[i] == ']' && has_item {
                        closed = true;
                        i += 1;
                        break;
                    }
                    if chars[i] == '\\' {
                        i += 1;
                        if i >= chars.len() {
                            return false;
                        }
                    }
                    has_item = true;
                    i += 1;
                }
                if !closed {
                    return false;
                }
            }
            _ => i += 1,
        }
    }
    true
}

fn path_match(pattern: &str, name: &str) -> bool {
    let p: Vec<char> = pattern.chars().collect();
    let s: Vec<char> = name.chars().collect();
    path_match_slice(&p, &s)
}

fn path_match_slice(p: &[char], s: &[char]) -> bool {
    let mut pi = 0;
    let mut si = 0;
    while pi < p.len() {
        match p[pi] {
            '*' => {
                while pi + 1 < p.len() && p[pi + 1] == '*' {
                    pi += 1;
                }
                let rest = &p[pi + 1..];
                if rest.is_empty() {
                    return !s[si..].contains(&'/');
                }
                for cut in si..=s.len() {
                    if cut > si && s[cut - 1] == '/' {
                        break;
                    }
                    if path_match_slice(rest, &s[cut..]) {
                        return true;
                    }
                }
                return false;
            }
            '?' => {
                if si >= s.len() || s[si] == '/' {
                    return false;
                }
                pi += 1;
                si += 1;
            }
            '[' => {
                if si >= s.len() || s[si] == '/' {
                    return false;
                }
                let Some((matched, next_pi)) = match_char_class(&p[pi + 1..], s[si]) else {
                    return false;
                };
                if !matched {
                    return false;
                }
                pi += 1 + next_pi;
                si += 1;
            }
            '\\' => {
                if pi + 1 >= p.len() || si >= s.len() || p[pi + 1] != s[si] {
                    return false;
                }
                pi += 2;
                si += 1;
            }
            lit => {
                if si >= s.len() || lit != s[si] {
                    return false;
                }
                pi += 1;
                si += 1;
            }
        }
    }
    si == s.len()
}

fn match_char_class(class: &[char], target: char) -> Option<(bool, usize)> {
    let mut idx = 0;
    let negated = if class.first() == Some(&'^') {
        idx += 1;
        true
    } else {
        false
    };
    let mut matched = false;
    let mut count = 0;
    while idx < class.len() {
        if class[idx] == ']' && count > 0 {
            return Some((if negated { !matched } else { matched }, idx + 1));
        }
        let lo = if class[idx] == '\\' {
            idx += 1;
            *class.get(idx)?
        } else {
            class[idx]
        };
        idx += 1;
        count += 1;
        if class.get(idx) == Some(&'-') && class.get(idx + 1).is_some_and(|&c| c != ']') {
            idx += 1;
            let hi = if class[idx] == '\\' {
                idx += 1;
                *class.get(idx)?
            } else {
                class[idx]
            };
            idx += 1;
            if lo <= target && target <= hi {
                matched = true;
            }
        } else if lo == target {
            matched = true;
        }
    }
    None
}
