use std::collections::{BTreeMap, HashSet};
use std::sync::LazyLock;
use std::time::Instant;

use olp_domain::guardrail::valid_identifier;
use regex::Regex;
use serde::{Deserialize, Serialize};

use crate::code_execution::CodeExecutionDetector;
use crate::entities::{EntityTemplate, PII_PATTERNS, SECRET_PATTERNS};
use crate::keywords::KeywordDetector;
use crate::regex_width::maximum_pattern_width;
use crate::schema_tools::{SchemaDetector, ToolsDetector};
use crate::tool_permission::ToolPermissionDetector;
use crate::types::{Evaluation, GuardrailError, MAX_FINDINGS};
use crate::verdict::{Redaction, Verdict, decode_config_value};

const MAX_PATTERN_RULES: usize = 64;
const MAX_PATTERN_BYTES: usize = 512;
const MAX_TOTAL_PATTERN_BYTES: usize = 16 << 10;
const MAX_REPLACEMENT_CHARS: usize = 128;
const DEFAULT_REPLACEMENT: &str = "[REDACTED]";

static PATTERN_ID: LazyLock<Regex> =
    LazyLock::new(|| match Regex::new(r"^[A-Za-z][A-Za-z0-9_-]{0,63}$") {
        Ok(re) => re,
        Err(err) => panic!("invalid pattern id regex: {err}"),
    });

#[derive(Debug, Clone, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct PatternRule {
    pub id: String,
    pub pattern: String,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub replacement: Option<String>,
}

#[derive(Debug, Deserialize)]
#[serde(deny_unknown_fields)]
struct RegexConfig {
    rules: Vec<PatternRule>,
}

#[derive(Debug, Deserialize)]
#[serde(deny_unknown_fields)]
struct EntityConfig {
    #[serde(default)]
    categories: Vec<String>,
    #[serde(default)]
    patterns: Vec<PatternRule>,
    #[serde(default)]
    replacement: String,
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct TypeSafeConfig {
    pub route: String,
}

#[derive(Debug, Clone)]
pub(crate) enum LocalDetector {
    Pattern(PatternDetector),
    Keywords(KeywordDetector),
    CodeExecution(CodeExecutionDetector),
    ToolPermission(ToolPermissionDetector),
    Schema(SchemaDetector),
    Tools(ToolsDetector),
    TypeSafe(TypeSafeConfig),
}

impl LocalDetector {
    pub(crate) const fn width(&self) -> usize {
        match self {
            Self::Pattern(d) => d.width(),
            Self::Keywords(d) => d.width(),
            Self::CodeExecution(_)
            | Self::ToolPermission(_)
            | Self::Schema(_)
            | Self::Tools(_)
            | Self::TypeSafe(_) => 0,
        }
    }

    pub(crate) fn detect(
        &self,
        deadline: Option<Instant>,
        evaluation: &Evaluation,
    ) -> Result<Verdict, GuardrailError> {
        match self {
            Self::Pattern(d) => d.detect(deadline, evaluation),
            Self::Keywords(d) => d.detect(deadline, evaluation),
            Self::CodeExecution(d) => d.detect(deadline, evaluation),
            Self::ToolPermission(d) => d.detect(deadline, evaluation),
            Self::Schema(d) => d.detect(deadline, evaluation),
            Self::Tools(d) => d.detect(deadline, evaluation),
            Self::TypeSafe(_) => Ok(Verdict::pass()),
        }
    }

    pub(crate) const fn as_typesafe(&self) -> Option<&TypeSafeConfig> {
        match self {
            Self::TypeSafe(cfg) => Some(cfg),
            _ => None,
        }
    }
}

#[derive(Debug, Clone)]
pub(crate) struct EntityPattern {
    pub(crate) re: Regex,
    pub(crate) category: String,
    pub(crate) replacement: String,
    pub(crate) check: Option<fn(&str) -> bool>,
    pub(crate) prefilter: Option<fn(&str) -> bool>,
    pub(crate) width_override: Option<usize>,
}

#[derive(Debug, Clone)]
pub(crate) struct PatternDetector {
    patterns: Vec<EntityPattern>,
    max_width: usize,
}

impl PatternDetector {
    pub(crate) const fn width(&self) -> usize {
        self.max_width
    }

    pub(crate) fn detect(
        &self,
        deadline: Option<Instant>,
        evaluation: &Evaluation,
    ) -> Result<Verdict, GuardrailError> {
        let mut categories = Vec::new();
        let mut redactions = Vec::new();
        for segment in &evaluation.segments {
            let has_digits = segment.text.bytes().any(|b| b.is_ascii_digit());
            let has_colon = segment.text.contains(':');
            let has_at = segment.text.contains('@');
            for rule in &self.patterns {
                if !passes_prefilter(rule, &segment.text, has_digits, has_colon, has_at) {
                    continue;
                }
                if deadline.is_some_and(|limit| Instant::now() >= limit) {
                    return Err(GuardrailError::EvaluationFailed);
                }
                scan_pattern(
                    rule,
                    &segment.id,
                    &segment.text,
                    &mut categories,
                    &mut redactions,
                )?;
            }
        }
        Ok(Verdict::redacting(merge_redactions(redactions), categories))
    }
}

fn passes_prefilter(
    rule: &EntityPattern,
    text: &str,
    has_digits: bool,
    has_colon: bool,
    has_at: bool,
) -> bool {
    if rule.prefilter.is_some_and(|pre| !pre(text)) {
        return false;
    }
    if rule.category.starts_with("pii.")
        && rule.category != "pii.email"
        && rule.category != "pii.custom"
        && !has_digits
        && !has_colon
    {
        return false;
    }
    if rule.category == "pii.email" && !has_at {
        return false;
    }
    true
}

fn scan_pattern(
    rule: &EntityPattern,
    segment_id: &str,
    text: &str,
    categories: &mut Vec<String>,
    redactions: &mut Vec<Redaction>,
) -> Result<(), GuardrailError> {
    let mut match_count = 0usize;
    for m in rule.re.find_iter(text) {
        match_count += 1;
        if match_count > MAX_FINDINGS {
            return Err(GuardrailError::EvaluationFailed);
        }
        let start = m.start();
        let mut end = m.end();
        let value = &text[start..end];
        if let Some(check) = rule.check
            && !check(value)
        {
            let mut accepted = false;
            if matches!(rule.category.as_str(), "pii.iban" | "pii.payment_card") {
                for cut in (1..value.len()).rev() {
                    if !value.is_char_boundary(cut) {
                        continue;
                    }
                    let candidate = value[..cut].trim_end_matches(' ');
                    if check(candidate) {
                        end = start + candidate.len();
                        accepted = true;
                        break;
                    }
                }
            }
            if !accepted {
                continue;
            }
        }
        push_unique_category(categories, &rule.category);
        redactions.push(Redaction {
            segment: segment_id.to_owned(),
            start,
            end,
            replacement: rule.replacement.clone(),
        });
        if redactions.len() > MAX_FINDINGS {
            return Err(GuardrailError::EvaluationFailed);
        }
    }
    Ok(())
}

pub(crate) fn compile_regex(raw: &serde_json::Value) -> Result<PatternDetector, GuardrailError> {
    let config: RegexConfig = decode_config_value(raw)?;
    if config.rules.len() > MAX_PATTERN_RULES {
        return Err(GuardrailError::invalid_config("too many regex rules"));
    }
    compile_patterns(&config.rules, "regex", "")
}

pub(crate) fn compile_pii(raw: &serde_json::Value) -> Result<PatternDetector, GuardrailError> {
    compile_entities(raw, &PII_PATTERNS)
}

pub(crate) fn compile_secrets(raw: &serde_json::Value) -> Result<PatternDetector, GuardrailError> {
    compile_entities(raw, &SECRET_PATTERNS)
}

fn compile_entities(
    raw: &serde_json::Value,
    available: &BTreeMap<&'static str, EntityTemplate>,
) -> Result<PatternDetector, GuardrailError> {
    let config: EntityConfig = decode_config_value(raw)?;
    let categories: Vec<String> = if config.categories.is_empty() {
        available.keys().map(|k| (*k).to_owned()).collect()
    } else {
        config.categories
    };
    if categories.len() > 32 || config.replacement.len() > 512 {
        return Err(GuardrailError::invalid_config(
            "invalid entity configuration",
        ));
    }
    let replacement = if config.replacement.is_empty() {
        DEFAULT_REPLACEMENT
    } else {
        config.replacement.as_str()
    };
    let mut patterns = Vec::with_capacity(categories.len() + config.patterns.len());
    for name in categories {
        let Some(template) = available.get(name.as_str()) else {
            return Err(GuardrailError::invalid_config("unknown detector category"));
        };
        patterns.push(EntityPattern {
            re: template.re.clone(),
            category: name,
            replacement: replacement.to_owned(),
            check: template.check,
            prefilter: template.prefilter,
            width_override: template.width_override,
        });
    }
    let custom = compile_patterns(&config.patterns, "pii.custom", &config.replacement)?;
    patterns.extend(custom.patterns);
    let max_width = maximum_pattern_width(&patterns);
    Ok(PatternDetector {
        patterns,
        max_width,
    })
}

pub(crate) fn compile_patterns(
    rules: &[PatternRule],
    category: &str,
    replacement: &str,
) -> Result<PatternDetector, GuardrailError> {
    if rules.len() > MAX_PATTERN_RULES {
        return Err(GuardrailError::invalid_config("too many entity patterns"));
    }
    let mut patterns = Vec::with_capacity(rules.len());
    let mut seen = HashSet::with_capacity(rules.len());
    let mut total = 0usize;
    for rule in rules {
        total = total.saturating_add(rule.pattern.len());
        let bad_replacement = rule
            .replacement
            .as_ref()
            .is_some_and(|r| r.chars().count() > MAX_REPLACEMENT_CHARS);
        if !PATTERN_ID.is_match(&rule.id)
            || !seen.insert(rule.id.as_str())
            || rule.pattern.is_empty()
            || rule.pattern.len() > MAX_PATTERN_BYTES
            || total > MAX_TOTAL_PATTERN_BYTES
            || bad_replacement
        {
            return Err(GuardrailError::invalid_config(
                "invalid bounded entity pattern",
            ));
        }
        let re = Regex::new(&rule.pattern)
            .map_err(|_| GuardrailError::invalid_config("invalid bounded entity pattern"))?;
        if re.is_match("") {
            return Err(GuardrailError::invalid_config(
                "invalid bounded entity pattern",
            ));
        }
        let value = match &rule.replacement {
            Some(custom) => custom.clone(),
            None if !replacement.is_empty() => replacement.to_owned(),
            None => DEFAULT_REPLACEMENT.to_owned(),
        };
        patterns.push(EntityPattern {
            re,
            category: category.to_owned(),
            replacement: value,
            check: None,
            prefilter: None,
            width_override: None,
        });
    }
    let max_width = maximum_pattern_width(&patterns);
    Ok(PatternDetector {
        patterns,
        max_width,
    })
}

pub(crate) fn compile_typesafe(raw: &serde_json::Value) -> Result<TypeSafeConfig, GuardrailError> {
    let config: TypeSafeConfig = decode_config_value(raw)?;
    if !valid_identifier(&config.route) {
        return Err(GuardrailError::invalid_config(
            "typesafe requires a decision route",
        ));
    }
    Ok(config)
}

pub(crate) fn push_unique_category(categories: &mut Vec<String>, category: &str) {
    if !categories.iter().any(|existing| existing == category) {
        categories.push(category.to_owned());
    }
}

pub(crate) fn merge_redactions(mut values: Vec<Redaction>) -> Vec<Redaction> {
    values.sort_by(|a, b| {
        a.segment
            .cmp(&b.segment)
            .then_with(|| a.start.cmp(&b.start))
    });
    let mut out: Vec<Redaction> = Vec::with_capacity(values.len());
    for item in values {
        if let Some(last) = out.last_mut()
            && item.segment == last.segment
            && item.start < last.end
        {
            last.end = last.end.max(item.end);
            continue;
        }
        out.push(item);
    }
    out
}
