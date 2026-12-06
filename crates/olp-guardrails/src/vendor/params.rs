use std::collections::BTreeMap;
use std::sync::LazyLock;

use regex::Regex;
use reqwest::Url;
use serde::Deserialize;

use crate::types::GuardrailError;
use crate::vendor::schema::{FieldRule, param_schema};
use crate::vendor::{Connection, VendorType};
use crate::verdict::decode_config_value;

static IDENTIFIER: LazyLock<Regex> =
    LazyLock::new(
        || match Regex::new(r"^[A-Za-z0-9][A-Za-z0-9_.:/-]{0,127}$") {
            Ok(re) => re,
            Err(err) => panic!("invalid vendor identifier regex: {err}"),
        },
    );

static MODEL_ARMOR_TEMPLATE: LazyLock<Regex> = LazyLock::new(|| {
    let label = r"[A-Za-z0-9](?:[A-Za-z0-9-]{0,61}[A-Za-z0-9])?";
    let pattern = format!(
        r"^projects/(?:((?:{label}\.)*{label}):)?[a-z0-9][a-z0-9-]{{0,62}}/locations/[a-z0-9][a-z0-9-]{{0,62}}/templates/[A-Za-z0-9_][A-Za-z0-9_-]{{0,62}}$"
    );
    match Regex::new(&pattern) {
        Ok(re) => re,
        Err(err) => panic!("invalid model armor regex: {err}"),
    }
});

#[derive(Debug, Clone, Default)]
pub struct VendorConfig {
    pub params: BTreeMap<String, serde_json::Value>,
    pub region: String,
    pub guardrail: String,
    pub version: String,
    pub threshold: i32,
    pub template: String,
    pub language: String,
    pub anonymizer_endpoint: String,
    pub auth_endpoint: String,
}

impl VendorConfig {
    pub fn str_param(&self, key: &str) -> &str {
        self.params
            .get(key)
            .and_then(serde_json::Value::as_str)
            .unwrap_or("")
    }

    pub fn bool_param(&self, key: &str) -> bool {
        self.params
            .get(key)
            .and_then(serde_json::Value::as_bool)
            .unwrap_or(false)
    }

    pub fn f64_param(&self, key: &str) -> Option<f64> {
        self.params.get(key).and_then(serde_json::Value::as_f64)
    }

    pub fn i64_param(&self, key: &str) -> i64 {
        self.params
            .get(key)
            .and_then(serde_json::Value::as_i64)
            .unwrap_or(0)
    }

    pub fn str_list_param(&self, key: &str) -> Vec<String> {
        self.params
            .get(key)
            .and_then(serde_json::Value::as_array)
            .map(|items| {
                items
                    .iter()
                    .filter_map(serde_json::Value::as_str)
                    .map(str::to_owned)
                    .collect()
            })
            .unwrap_or_default()
    }
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct ParamEnvelope {
    #[serde(flatten)]
    connection: Connection,
    #[serde(default)]
    parameters: Option<serde_json::Value>,
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct BedrockWire {
    #[serde(flatten)]
    connection: Connection,
    #[serde(default)]
    region: String,
    #[serde(default)]
    guardrail: String,
    #[serde(default)]
    version: String,
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct ContentSafetyWire {
    #[serde(flatten)]
    connection: Connection,
    #[serde(default)]
    threshold: i32,
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct ModelArmorWire {
    #[serde(flatten)]
    connection: Connection,
    #[serde(default)]
    template: String,
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct PresidioWire {
    #[serde(flatten)]
    connection: Connection,
    #[serde(default)]
    language: String,
    #[serde(default)]
    anonymizer_endpoint: String,
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct HiddenlayerWire {
    #[serde(flatten)]
    connection: Connection,
    #[serde(default)]
    auth_endpoint: String,
    #[serde(default)]
    parameters: Option<serde_json::Value>,
}

pub fn parse_vendor_config(
    kind: VendorType,
    raw: &serde_json::Value,
) -> Result<(Connection, Vec<String>, VendorConfig), GuardrailError> {
    match kind {
        VendorType::AzurePromptShields | VendorType::Lakera => {
            let conn: Connection = decode_config_value(raw)?;
            conn.validate()?;
            let endpoints = vec![conn.endpoint.clone()];
            Ok((conn, endpoints, VendorConfig::default()))
        }
        VendorType::Bedrock => parse_bedrock(raw),
        VendorType::AzureContentSafety => parse_content_safety(raw),
        VendorType::ModelArmor => parse_model_armor(raw),
        VendorType::Presidio => parse_presidio(raw),
        VendorType::Hiddenlayer => parse_hiddenlayer(raw),
        _ => {
            let env: ParamEnvelope = decode_config_value(raw)?;
            env.connection.validate()?;
            let params = validate_params(kind, env.parameters)?;
            let endpoints = vec![env.connection.endpoint.clone()];
            Ok((
                env.connection,
                endpoints,
                VendorConfig {
                    params,
                    ..VendorConfig::default()
                },
            ))
        }
    }
}

fn parse_bedrock(
    raw: &serde_json::Value,
) -> Result<(Connection, Vec<String>, VendorConfig), GuardrailError> {
    let wire: BedrockWire = decode_config_value(raw)?;
    wire.connection.validate()?;
    if wire.region.is_empty()
        || !IDENTIFIER.is_match(&wire.guardrail)
        || !IDENTIFIER.is_match(&wire.version)
    {
        return Err(GuardrailError::invalid_config(
            "Bedrock requires region, guardrail and version",
        ));
    }
    let endpoints = vec![wire.connection.endpoint.clone()];
    Ok((
        wire.connection,
        endpoints,
        VendorConfig {
            region: wire.region,
            guardrail: wire.guardrail,
            version: wire.version,
            ..VendorConfig::default()
        },
    ))
}

fn parse_content_safety(
    raw: &serde_json::Value,
) -> Result<(Connection, Vec<String>, VendorConfig), GuardrailError> {
    let wire: ContentSafetyWire = decode_config_value(raw)?;
    wire.connection.validate()?;
    if !(0..=7).contains(&wire.threshold) {
        return Err(GuardrailError::invalid_config(
            "invalid content safety threshold",
        ));
    }
    let endpoints = vec![wire.connection.endpoint.clone()];
    Ok((
        wire.connection,
        endpoints,
        VendorConfig {
            threshold: wire.threshold,
            ..VendorConfig::default()
        },
    ))
}

fn parse_model_armor(
    raw: &serde_json::Value,
) -> Result<(Connection, Vec<String>, VendorConfig), GuardrailError> {
    let wire: ModelArmorWire = decode_config_value(raw)?;
    wire.connection.validate()?;
    let ok = MODEL_ARMOR_TEMPLATE
        .captures(&wire.template)
        .is_some_and(|caps| {
            caps.get(1)
                .is_none_or(|domain| domain.as_str().len() <= 253)
        });
    if !ok {
        return Err(GuardrailError::invalid_config(
            "Model Armor requires a template resource in the form projects/{project}/locations/{location}/templates/{template}",
        ));
    }
    let endpoints = vec![wire.connection.endpoint.clone()];
    Ok((
        wire.connection,
        endpoints,
        VendorConfig {
            template: wire.template,
            ..VendorConfig::default()
        },
    ))
}

fn parse_presidio(
    raw: &serde_json::Value,
) -> Result<(Connection, Vec<String>, VendorConfig), GuardrailError> {
    let wire: PresidioWire = decode_config_value(raw)?;
    wire.connection.validate()?;
    if !wire.anonymizer_endpoint.is_empty() && !valid_url(&wire.anonymizer_endpoint) {
        return Err(GuardrailError::invalid_config(
            "invalid Presidio anonymizer endpoint",
        ));
    }
    let mut endpoints = vec![wire.connection.endpoint.clone()];
    if !wire.anonymizer_endpoint.is_empty() {
        endpoints.push(wire.anonymizer_endpoint.clone());
    }
    Ok((
        wire.connection,
        endpoints,
        VendorConfig {
            language: wire.language,
            anonymizer_endpoint: wire.anonymizer_endpoint,
            ..VendorConfig::default()
        },
    ))
}

fn parse_hiddenlayer(
    raw: &serde_json::Value,
) -> Result<(Connection, Vec<String>, VendorConfig), GuardrailError> {
    let wire: HiddenlayerWire = decode_config_value(raw)?;
    wire.connection.validate()?;
    if !wire.auth_endpoint.is_empty() && !valid_url(&wire.auth_endpoint) {
        return Err(GuardrailError::invalid_config(
            "invalid guardrail authentication endpoint",
        ));
    }
    let params = validate_params(VendorType::Hiddenlayer, wire.parameters)?;
    let mut endpoints = vec![wire.connection.endpoint.clone()];
    if !wire.auth_endpoint.is_empty() {
        endpoints.push(wire.auth_endpoint.clone());
    }
    Ok((
        wire.connection,
        endpoints,
        VendorConfig {
            params,
            auth_endpoint: wire.auth_endpoint,
            ..VendorConfig::default()
        },
    ))
}

fn validate_params(
    kind: VendorType,
    raw: Option<serde_json::Value>,
) -> Result<BTreeMap<String, serde_json::Value>, GuardrailError> {
    let schema = param_schema(kind);
    let map = match raw {
        None | Some(serde_json::Value::Null) => serde_json::Map::new(),
        Some(serde_json::Value::Object(obj)) => obj,
        Some(_) => {
            return Err(GuardrailError::invalid_config(
                "invalid guardrail vendor parameters",
            ));
        }
    };
    for key in map.keys() {
        if !schema.iter().any(|spec| spec.name == key) {
            return Err(GuardrailError::invalid_config(
                "invalid guardrail vendor parameters",
            ));
        }
    }
    let mut out = BTreeMap::new();
    for spec in schema {
        match map.get(spec.name) {
            None | Some(serde_json::Value::Null) => {
                if spec.mandatory {
                    return Err(GuardrailError::invalid_config(
                        "invalid guardrail vendor parameters",
                    ));
                }
            }
            Some(val) => {
                if !check_field(spec.rule, val) {
                    return Err(GuardrailError::invalid_config(
                        "invalid guardrail vendor parameters",
                    ));
                }
                out.insert(spec.name.to_owned(), val.clone());
            }
        }
    }
    if kind == VendorType::Qualifire && !qualifire_has_check(&out) {
        return Err(GuardrailError::invalid_config(
            "invalid guardrail vendor parameters",
        ));
    }
    Ok(out)
}

fn check_field(rule: FieldRule, val: &serde_json::Value) -> bool {
    match rule {
        FieldRule::Required => val.as_str().is_some_and(required),
        FieldRule::Optional => val.as_str().is_some_and(optional),
        FieldRule::Label => val.as_str().is_some_and(label),
        FieldRule::RequiredLabel => val.as_str().is_some_and(|s| !s.is_empty() && label(s)),
        FieldRule::Labels => val.as_array().is_some_and(|a| {
            a.len() <= 64
                && a.iter()
                    .all(|v| v.as_str().is_some_and(|s| !s.is_empty() && label(s)))
        }),
        FieldRule::Names(limit) => val.as_array().is_some_and(|a| {
            a.len() <= 64
                && a.iter().all(|v| {
                    v.as_str()
                        .is_some_and(|s| !s.is_empty() && bounded(s, limit))
                })
        }),
        FieldRule::Text(limit) => val.as_str().is_some_and(|s| s.len() <= limit),
        FieldRule::RequiredText(limit) => val
            .as_str()
            .is_some_and(|s| !s.is_empty() && s.len() <= limit),
        FieldRule::Bool => val.is_boolean(),
        FieldRule::UnitFloat => val.as_f64().is_some_and(unit),
        FieldRule::NonNegInt => val.as_i64().is_some_and(|n| n >= 0),
        FieldRule::JsonObject => val.is_object(),
        FieldRule::Enum(allowed) => val.as_str().is_some_and(|s| allowed.contains(&s)),
        FieldRule::StringMap { max_len, max_val } => val.as_object().is_some_and(|m| {
            m.len() <= max_len
                && m.iter()
                    .all(|(k, v)| optional(k) && v.as_str().is_some_and(|s| s.len() <= max_val))
        }),
        FieldRule::UnitFloatMap(keys) => val.as_object().is_some_and(|m| {
            m.iter()
                .all(|(k, v)| keys.contains(&k.as_str()) && v.as_f64().is_some_and(unit))
        }),
        FieldRule::Assertions => val.as_array().is_some_and(|a| {
            a.len() <= 64
                && a.iter()
                    .all(|v| v.as_str().is_some_and(|s| !s.is_empty() && s.len() <= 8192))
        }),
        FieldRule::CiscoRules => val
            .as_array()
            .is_some_and(|a| a.len() <= 64 && a.iter().all(valid_cisco_rule)),
    }
}

fn valid_cisco_rule(val: &serde_json::Value) -> bool {
    let Some(obj) = val.as_object() else {
        return false;
    };
    let allowed = ["rule_name", "rule_id", "entity_types", "classification"];
    if obj.keys().any(|k| !allowed.contains(&k.as_str())) {
        return false;
    }
    let name = obj
        .get("rule_name")
        .and_then(serde_json::Value::as_str)
        .unwrap_or("");
    let id = obj
        .get("rule_id")
        .and_then(serde_json::Value::as_str)
        .unwrap_or("");
    let class = obj
        .get("classification")
        .and_then(serde_json::Value::as_str)
        .unwrap_or("");
    let types_ok = obj.get("entity_types").is_none_or(|v| {
        v.as_array().is_some_and(|a| {
            a.len() <= 64
                && a.iter()
                    .all(|x| x.as_str().is_some_and(|s| !s.is_empty() && label(s)))
        })
    });
    (!name.is_empty() || !id.is_empty()) && label(name) && label(id) && label(class) && types_ok
}

fn qualifire_has_check(params: &BTreeMap<String, serde_json::Value>) -> bool {
    let has_eval = params
        .get("evaluation_id")
        .and_then(serde_json::Value::as_str)
        .is_some_and(|s| !s.is_empty());
    let has_assert = params
        .get("assertions")
        .and_then(serde_json::Value::as_array)
        .is_some_and(|a| !a.is_empty());
    let has_flag = [
        "prompt_injections",
        "hallucinations_check",
        "grounding_check",
        "pii_check",
        "content_moderation_check",
    ]
    .iter()
    .any(|k| params.get(*k).and_then(serde_json::Value::as_bool) == Some(true));
    has_eval || has_assert || has_flag
}

pub(crate) fn valid_url(raw: &str) -> bool {
    let Ok(parsed) = Url::parse(raw) else {
        return false;
    };
    matches!(parsed.scheme(), "https" | "http")
        && parsed.host_str().is_some()
        && parsed.username().is_empty()
        && parsed.password().is_none()
        && parsed.query().is_none()
        && parsed.fragment().is_none()
        && raw.len() <= 2048
}

pub(crate) fn bounded(value: &str, limit: usize) -> bool {
    value.len() <= limit && !value.contains(['\r', '\n', '\0'])
}

fn required(value: &str) -> bool {
    !value.is_empty() && bounded(value, 256)
}

fn optional(value: &str) -> bool {
    value.is_empty() || required(value)
}

fn label(value: &str) -> bool {
    bounded(value, 512)
}

pub(crate) fn unit(value: f64) -> bool {
    !value.is_nan() && (0.0..=1.0).contains(&value)
}
