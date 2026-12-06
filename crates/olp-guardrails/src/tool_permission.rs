use std::collections::{BTreeMap, HashMap, HashSet};
use std::time::Instant;

use olp_domain::guardrail::valid_identifier;
use regex::Regex;
use serde::Deserialize;

use crate::surface::json_tool_segments;
use crate::types::{Evaluation, GuardrailError, MAX_CONTENT_BYTES, MAX_FINDINGS, SegmentKind};
use crate::verdict::{Verdict, decode_config_value};

#[derive(Debug, Deserialize)]
#[serde(deny_unknown_fields)]
struct ToolPermissionConfig {
    #[serde(default)]
    rules: Vec<ToolPermissionRule>,
    #[serde(default)]
    default_action: String,
}

#[derive(Debug, Deserialize)]
#[serde(deny_unknown_fields)]
struct ToolPermissionRule {
    id: String,
    #[serde(default)]
    tool_name: Option<String>,
    #[serde(default)]
    tool_type: Option<String>,
    decision: String,
    #[serde(default)]
    allowed_param_patterns: BTreeMap<String, String>,
}

#[derive(Debug, Clone)]
struct CompiledRule {
    name: Option<Regex>,
    kind: Option<Regex>,
    allow: bool,
    parameters: Vec<(String, Regex)>,
}

#[derive(Debug, Clone)]
pub(crate) struct ToolPermissionDetector {
    rules: Vec<CompiledRule>,
    default_allow: bool,
}

pub(crate) fn compile_tool_permission(
    raw: &serde_json::Value,
) -> Result<ToolPermissionDetector, GuardrailError> {
    let config: ToolPermissionConfig = decode_config_value(raw)?;
    let default_action = if config.default_action.is_empty() {
        "deny".to_owned()
    } else {
        config.default_action.to_ascii_lowercase()
    };
    if !matches!(default_action.as_str(), "allow" | "deny") || config.rules.len() > 256 {
        return Err(GuardrailError::invalid_config(
            "invalid tool permission configuration",
        ));
    }
    let mut seen_ids = HashSet::with_capacity(config.rules.len());
    let mut rules = Vec::with_capacity(config.rules.len());
    for rule in config.rules {
        if !valid_identifier(&rule.id)
            || !seen_ids.insert(rule.id.clone())
            || rule.allowed_param_patterns.len() > 64
        {
            return Err(GuardrailError::invalid_config(
                "invalid tool permission rule",
            ));
        }
        let decision = rule.decision.to_ascii_lowercase();
        if !matches!(decision.as_str(), "allow" | "deny") {
            return Err(GuardrailError::invalid_config(
                "invalid tool permission decision",
            ));
        }
        if !rule.allowed_param_patterns.is_empty() && rule.tool_name.is_none() {
            return Err(GuardrailError::invalid_config(
                "tool parameter patterns require a tool name",
            ));
        }
        let name = rule
            .tool_name
            .as_deref()
            .map(compile_anchored_pattern)
            .transpose()?;
        let kind = rule
            .tool_type
            .as_deref()
            .map(compile_anchored_pattern)
            .transpose()?;
        let mut parameters = Vec::with_capacity(rule.allowed_param_patterns.len());
        for (path, pattern) in rule.allowed_param_patterns {
            if path.is_empty() || path.len() > 256 {
                return Err(GuardrailError::invalid_config(
                    "invalid tool parameter path",
                ));
            }
            parameters.push((path, compile_anchored_pattern(&pattern)?));
        }
        rules.push(CompiledRule {
            name,
            kind,
            allow: decision == "allow",
            parameters,
        });
    }
    Ok(ToolPermissionDetector {
        rules,
        default_allow: default_action == "allow",
    })
}

fn compile_anchored_pattern(pattern: &str) -> Result<Regex, GuardrailError> {
    if pattern.len() > 2048 {
        return Err(GuardrailError::invalid_config(
            "invalid tool permission pattern",
        ));
    }
    Regex::new(&format!(r"\A(?:{pattern})\z"))
        .map_err(|_| GuardrailError::invalid_config("invalid tool permission pattern"))
}

impl ToolPermissionDetector {
    pub(crate) fn detect(
        &self,
        deadline: Option<Instant>,
        evaluation: &Evaluation,
    ) -> Result<Verdict, GuardrailError> {
        let segments = json_tool_segments(&evaluation.segments)?;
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
            let mut allowed = self.default_allow;
            let mut parsed_values: Option<HashMap<String, Vec<String>>> = None;
            for rule in &self.rules {
                if deadline.is_some_and(|limit| Instant::now() >= limit) {
                    return Err(GuardrailError::EvaluationFailed);
                }
                if rule
                    .name
                    .as_ref()
                    .is_some_and(|re| !re.is_match(&segment.tool_name))
                {
                    continue;
                }
                if rule
                    .kind
                    .as_ref()
                    .is_some_and(|re| !re.is_match("function"))
                {
                    continue;
                }
                if segment.kind == SegmentKind::ToolCall && !rule.parameters.is_empty() {
                    if parsed_values.is_none() {
                        match tool_permission_values(&segment.text) {
                            Ok(values) => parsed_values = Some(values),
                            Err(_) => return Ok(Verdict::flag_category("tool.arguments_invalid")),
                        }
                    }
                    let Some(ref values) = parsed_values else {
                        return Ok(Verdict::flag_category("tool.arguments_invalid"));
                    };
                    let matches = rule.parameters.iter().all(|(path, pattern)| {
                        values.get(path).is_some_and(|leaves| {
                            !leaves.is_empty() && leaves.iter().all(|leaf| pattern.is_match(leaf))
                        })
                    });
                    if !matches {
                        continue;
                    }
                }
                allowed = rule.allow;
                break;
            }
            if !allowed {
                return Ok(Verdict::flag_category("tool.denied"));
            }
        }
        Ok(Verdict::pass())
    }
}

pub(crate) fn tool_permission_values(
    raw: &str,
) -> Result<HashMap<String, Vec<String>>, GuardrailError> {
    if raw.len() > MAX_CONTENT_BYTES {
        return Err(GuardrailError::EvaluationFailed);
    }
    let mut deserializer = serde_json::Deserializer::from_str(raw);
    let value = serde_json::Value::deserialize(&mut deserializer)
        .map_err(|_| GuardrailError::EvaluationFailed)?;
    deserializer
        .end()
        .map_err(|_| GuardrailError::EvaluationFailed)?;
    let Some(map) = value.as_object() else {
        return Err(GuardrailError::EvaluationFailed);
    };
    if map.is_empty() {
        return Err(GuardrailError::EvaluationFailed);
    }
    let mut result = HashMap::new();
    let mut count = 0usize;
    walk_tool_value(&value, "", 0, &mut count, &mut result)?;
    Ok(result)
}

fn walk_tool_value(
    current: &serde_json::Value,
    path: &str,
    depth: usize,
    count: &mut usize,
    result: &mut HashMap<String, Vec<String>>,
) -> Result<(), GuardrailError> {
    if depth > 64 {
        return Err(GuardrailError::EvaluationFailed);
    }
    match current {
        serde_json::Value::Object(map) => {
            for (key, child) in map {
                if key.is_empty() || key.contains(['.', '[', ']']) {
                    return Err(GuardrailError::EvaluationFailed);
                }
                let next = if path.is_empty() {
                    key.clone()
                } else {
                    format!("{path}.{key}")
                };
                walk_tool_value(child, &next, depth + 1, count, result)?;
            }
        }
        serde_json::Value::Array(items) => {
            let next = format!("{path}[]");
            for child in items {
                walk_tool_value(child, &next, depth + 1, count, result)?;
            }
        }
        serde_json::Value::Null => push_leaf(path, "None".to_owned(), count, result)?,
        serde_json::Value::Bool(true) => push_leaf(path, "True".to_owned(), count, result)?,
        serde_json::Value::Bool(false) => push_leaf(path, "False".to_owned(), count, result)?,
        serde_json::Value::Number(num) => push_leaf(path, num.to_string(), count, result)?,
        serde_json::Value::String(text) => push_leaf(path, text.clone(), count, result)?,
    }
    Ok(())
}

fn push_leaf(
    path: &str,
    leaf: String,
    count: &mut usize,
    result: &mut HashMap<String, Vec<String>>,
) -> Result<(), GuardrailError> {
    *count += 1;
    if *count > MAX_FINDINGS {
        return Err(GuardrailError::EvaluationFailed);
    }
    result.entry(path.to_owned()).or_default().push(leaf);
    Ok(())
}
