use olp_domain::guardrail::{Phase, valid_category, valid_identifier};
use olp_domain::ids::valid_plugin_digest;
use serde::{Deserialize, Serialize};

use crate::code_execution::compile_code_execution;
use crate::detectors::{
    LocalDetector, compile_pii, compile_regex, compile_secrets, compile_typesafe,
};
use crate::keywords::compile_keywords;
use crate::schema_tools::{compile_schema_detector, compile_tools};
use crate::semantic::{ModelRule, SemanticRule, validate_semantic};
use crate::tool_permission::compile_tool_permission;
use crate::types::{GuardrailError, Revision};
use crate::vendor::{
    Connection, PhaseSupport, References, VendorSpec, lookup as lookup_vendor,
    parse as parse_vendor, parse_connection,
};
use crate::verdict::decode_config_value;

#[derive(Debug, Clone, PartialEq)]
pub enum Judge {
    Rule(ModelRule),
    Semantic(SemanticRule),
}

#[derive(Debug, Clone, PartialEq)]
pub struct ModelSpec {
    pub route: String,
    pub judge: Judge,
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct PluginSpec {
    pub plugin_id: String,
    pub plugin_version: String,
}

#[derive(Debug, Clone)]
pub enum ExternalSpec {
    Webhook(Connection),
    Plugin(PluginSpec),
    Model(ModelSpec),
    Vendor(Box<VendorSpec>),
}

impl ExternalSpec {
    pub fn references(&self) -> References {
        match self {
            Self::Webhook(conn) => conn.references(),
            Self::Vendor(spec) => spec.references(),
            Self::Plugin(_) | Self::Model(_) => References::default(),
        }
    }
}

#[derive(Debug, Clone)]
pub struct BuiltinSpec {
    pub(crate) detector: Box<LocalDetector>,
}

#[derive(Debug, Clone)]
pub enum Spec {
    Builtin(BuiltinSpec),
    External(Box<ExternalSpec>),
}

impl Spec {
    pub fn references(&self) -> References {
        match self {
            Self::Builtin(_) => References::default(),
            Self::External(ext) => ext.references(),
        }
    }

    pub fn as_plugin(&self) -> Option<&PluginSpec> {
        match self {
            Self::External(ext) => match ext.as_ref() {
                ExternalSpec::Plugin(p) => Some(p),
                _ => None,
            },
            Self::Builtin(_) => None,
        }
    }

    pub fn as_model(&self) -> Option<&ModelSpec> {
        match self {
            Self::External(ext) => match ext.as_ref() {
                ExternalSpec::Model(m) => Some(m),
                _ => None,
            },
            Self::Builtin(_) => None,
        }
    }

    pub fn as_webhook(&self) -> Option<&Connection> {
        match self {
            Self::External(ext) => match ext.as_ref() {
                ExternalSpec::Webhook(c) => Some(c),
                _ => None,
            },
            Self::Builtin(_) => None,
        }
    }

    pub fn as_vendor(&self) -> Option<&VendorSpec> {
        match self {
            Self::External(ext) => match ext.as_ref() {
                ExternalSpec::Vendor(v) => Some(v.as_ref()),
                _ => None,
            },
            Self::Builtin(_) => None,
        }
    }
}

#[allow(
    clippy::struct_excessive_bools,
    reason = "mirrors the exact 4 capability flags from internal/guardrails/spec.go"
)]
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub struct KindInfo {
    pub phases: PhaseSupport,
    pub transforms: bool,
    pub model: bool,
    pub compresses: bool,
    pub redacts: bool,
}

impl KindInfo {
    pub const fn supports(self, phase: Phase) -> bool {
        self.phases.supports(phase)
    }
}

pub fn lookup_kind(kind: &str) -> Option<KindInfo> {
    match kind {
        "builtin.regex" | "builtin.pii" | "builtin.secrets" | "builtin.keywords" => {
            Some(KindInfo {
                phases: PhaseSupport::All,
                transforms: true,
                model: false,
                compresses: false,
                redacts: true,
            })
        }
        "builtin.code_execution" | "webhook" | "plugin" => Some(KindInfo {
            phases: PhaseSupport::All,
            transforms: true,
            model: false,
            compresses: false,
            redacts: false,
        }),
        "builtin.tool_permission" | "builtin.schema" | "builtin.tools" => Some(KindInfo {
            phases: PhaseSupport::All,
            transforms: false,
            model: false,
            compresses: false,
            redacts: false,
        }),
        "typesafe" | "model" | "decision_model" | "semantic_guard" => Some(KindInfo {
            phases: PhaseSupport::All,
            transforms: false,
            model: true,
            compresses: false,
            redacts: false,
        }),
        other => lookup_vendor(other).map(|v| KindInfo {
            phases: v.phases,
            transforms: v.transforms,
            model: false,
            compresses: v.compresses,
            redacts: false,
        }),
    }
}

pub fn is_redacting_kind(kind: &str) -> bool {
    matches!(
        kind,
        "builtin.regex" | "builtin.pii" | "builtin.secrets" | "builtin.keywords"
    )
}

pub fn parse_revision(definition: &Revision) -> Result<Spec, GuardrailError> {
    let (_, spec) = parse_revision_with_info(definition)?;
    Ok(spec)
}

pub(crate) fn parse_revision_with_info(
    definition: &Revision,
) -> Result<(KindInfo, Spec), GuardrailError> {
    if !(1..=300_000).contains(&definition.timeout_ms) {
        return Err(GuardrailError::invalid_config(
            "invalid guardrail timeout or failure policy",
        ));
    }
    let Some(info) = lookup_kind(&definition.kind) else {
        return Err(GuardrailError::invalid_config("unknown guardrail type"));
    };
    let raw = &definition.configuration;
    let builtin = |d: LocalDetector| {
        Spec::Builtin(BuiltinSpec {
            detector: Box::new(d),
        })
    };
    let spec = match definition.kind.as_str() {
        "builtin.regex" => builtin(LocalDetector::Pattern(compile_regex(raw)?)),
        "builtin.pii" => builtin(LocalDetector::Pattern(compile_pii(raw)?)),
        "builtin.secrets" => builtin(LocalDetector::Pattern(compile_secrets(raw)?)),
        "builtin.keywords" => builtin(LocalDetector::Keywords(compile_keywords(raw)?)),
        "builtin.code_execution" => {
            builtin(LocalDetector::CodeExecution(compile_code_execution(raw)?))
        }
        "builtin.tool_permission" => {
            builtin(LocalDetector::ToolPermission(compile_tool_permission(raw)?))
        }
        "builtin.schema" => builtin(LocalDetector::Schema(compile_schema_detector(raw)?)),
        "builtin.tools" => builtin(LocalDetector::Tools(compile_tools(raw)?)),
        "typesafe" => builtin(LocalDetector::TypeSafe(compile_typesafe(raw)?)),
        "webhook" => Spec::External(Box::new(ExternalSpec::Webhook(parse_connection(raw)?))),
        "plugin" => Spec::External(Box::new(ExternalSpec::Plugin(parse_plugin(raw)?))),
        "model" | "decision_model" => {
            Spec::External(Box::new(ExternalSpec::Model(parse_model(raw)?)))
        }
        "semantic_guard" => Spec::External(Box::new(ExternalSpec::Model(parse_semantic(raw)?))),
        other => Spec::External(Box::new(ExternalSpec::Vendor(Box::new(parse_vendor(
            other, raw,
        )?)))),
    };
    Ok((info, spec))
}

fn parse_plugin(raw: &serde_json::Value) -> Result<PluginSpec, GuardrailError> {
    let spec: PluginSpec = decode_config_value(raw)?;
    if !valid_identifier(&spec.plugin_id) || !valid_plugin_digest(&spec.plugin_version) {
        return Err(GuardrailError::invalid_config(
            "pin an approved plugin version",
        ));
    }
    Ok(spec)
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct ModelConfigWire {
    route: String,
    rule: Option<ModelRule>,
}

fn parse_model(raw: &serde_json::Value) -> Result<ModelSpec, GuardrailError> {
    let cfg: ModelConfigWire = decode_config_value(raw)?;
    let Some(rule) = cfg.rule else {
        return Err(GuardrailError::invalid_config(
            "invalid model guardrail route or verdict rule",
        ));
    };
    if !valid_identifier(&cfg.route)
        || !valid_category(&rule.category)
        || rule.pointer.len() > 512
        || rule.prompt.len() > 8192
    {
        return Err(GuardrailError::invalid_config(
            "invalid model guardrail route or verdict rule",
        ));
    }
    Ok(ModelSpec {
        route: cfg.route,
        judge: Judge::Rule(rule),
    })
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct SemanticConfigWire {
    route: String,
    semantic: Option<SemanticRule>,
}

fn parse_semantic(raw: &serde_json::Value) -> Result<ModelSpec, GuardrailError> {
    let cfg: SemanticConfigWire = decode_config_value(raw)?;
    let Some(rule) = cfg.semantic else {
        return Err(GuardrailError::invalid_config(
            "semantic guardrails require an embedding route and semantic rule",
        ));
    };
    if !valid_identifier(&cfg.route) {
        return Err(GuardrailError::invalid_config(
            "semantic guardrails require an embedding route and semantic rule",
        ));
    }
    validate_semantic(&rule)?;
    Ok(ModelSpec {
        route: cfg.route,
        judge: Judge::Semantic(rule),
    })
}
