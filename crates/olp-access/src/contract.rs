use std::collections::{BTreeMap, HashMap};
use std::sync::OnceLock;

use http::HeaderMap;
use olp_domain::problem::Problem;
use serde::{Deserialize, Serialize};
use serde_json::value::RawValue;
use thiserror::Error;

use crate::authz::{Operation, Principal, PrincipalKind};

pub const OPENAPI_DOCUMENT: &[u8] = include_bytes!("../../../management/management.json");
pub const OPERATIONS_DOCUMENT: &str = include_str!("../../../management/operations.gen.json");

#[derive(Debug, Error, Clone, PartialEq, Eq)]
pub enum ContractError {
    #[error("failed to parse contract JSON: {0}")]
    InvalidJson(String),
    #[error("{0}")]
    InvalidRequirement(String),
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct Requirement {
    pub public: bool,
    pub requires_csrf: bool,
    pub alternatives: Vec<Alternative>,
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct Alternative {
    pub kind: PrincipalKind,
    pub operations: Vec<Operation>,
    pub installation: bool,
}

impl Requirement {
    pub fn admits(&self, principal: &Principal) -> Result<(), Problem> {
        let mut refusal = Problem::forbidden();
        for alternative in &self.alternatives {
            if alternative.kind != principal.kind {
                continue;
            }
            let mut result = Ok(());
            for &op in &alternative.operations {
                if let Err(err) = principal.authorize(op) {
                    result = Err(err);
                    break;
                }
            }
            if result.is_ok() && alternative.installation && !principal.all_projects {
                result = Err(Problem::forbidden());
            }
            match result {
                Ok(()) => return Ok(()),
                Err(err) => refusal = err,
            }
        }
        Err(refusal)
    }

    pub fn allows_inference_key(&self) -> bool {
        self.alternatives
            .iter()
            .any(|alt| alt.kind == PrincipalKind::Key)
    }
}

static CONTRACT_REQUIREMENTS: OnceLock<Result<BTreeMap<String, Requirement>, ContractError>> =
    OnceLock::new();

pub fn contract_requirements() -> Result<&'static BTreeMap<String, Requirement>, ContractError> {
    CONTRACT_REQUIREMENTS
        .get_or_init(|| parse_requirements(OPENAPI_DOCUMENT))
        .as_ref()
        .map_err(Clone::clone)
}

#[derive(Deserialize)]
struct OpenApiContract {
    paths: BTreeMap<String, BTreeMap<String, Box<RawValue>>>,
}

#[derive(Deserialize)]
struct OpenApiOperation {
    security: Option<Vec<BTreeMap<String, Vec<String>>>>,
}

const HTTP_METHODS: &[&str] = &["get", "put", "post", "delete", "patch"];

pub fn parse_requirements(document: &[u8]) -> Result<BTreeMap<String, Requirement>, ContractError> {
    let contract: OpenApiContract = serde_json::from_slice(document)
        .map_err(|err| ContractError::InvalidJson(err.to_string()))?;
    let mut requirements = BTreeMap::new();
    for (path, item) in contract.paths {
        for (method, raw) in item {
            if !HTTP_METHODS.contains(&method.as_str()) {
                continue;
            }
            let operation: OpenApiOperation = serde_json::from_str(raw.get())
                .map_err(|err| ContractError::InvalidJson(err.to_string()))?;
            let pattern = format!("{} {path}", method.to_ascii_uppercase());
            let Some(security) = operation.security else {
                return Err(ContractError::InvalidRequirement(format!(
                    "{pattern} declares no security requirement"
                )));
            };
            let requirement = parse_requirement(&pattern, &security)?;
            requirements.insert(pattern, requirement);
        }
    }
    Ok(requirements)
}

fn parse_requirement(
    pattern: &str,
    security: &[BTreeMap<String, Vec<String>>],
) -> Result<Requirement, ContractError> {
    if security.is_empty()
        || (security.len() == 1
            && security[0].len() == 1
            && security[0].contains_key("bootstrapSetupToken"))
    {
        return Ok(Requirement {
            public: true,
            requires_csrf: false,
            alternatives: Vec::new(),
        });
    }
    let unsafe_method = !pattern.starts_with("GET ");
    let mut alternatives = Vec::with_capacity(security.len());
    let mut requires_csrf = false;
    for alternative in security {
        let (parsed, session_csrf) = parse_alternative(pattern, unsafe_method, alternative)?;
        requires_csrf = requires_csrf || session_csrf;
        alternatives.push(parsed);
    }
    Ok(Requirement {
        public: false,
        requires_csrf,
        alternatives,
    })
}

fn parse_alternative(
    pattern: &str,
    unsafe_method: bool,
    alternative: &BTreeMap<String, Vec<String>>,
) -> Result<(Alternative, bool), ContractError> {
    let (kind, scopes, session_csrf) = if let Some(scopes) = alternative.get("sessionCookie") {
        let proof = alternative.contains_key("csrfToken");
        if proof != unsafe_method || alternative.len() != 1 + usize::from(proof) {
            return Err(ContractError::InvalidRequirement(format!(
                "{pattern}: a session alternative needs a CSRF proof exactly for unsafe methods"
            )));
        }
        (PrincipalKind::User, scopes.as_slice(), proof)
    } else if let Some(scopes) = alternative.get("managementToken") {
        if alternative.len() != 1 {
            return Err(ContractError::InvalidRequirement(format!(
                "{pattern}: a management token alternative stands alone"
            )));
        }
        (PrincipalKind::Machine, scopes.as_slice(), false)
    } else if let Some(scopes) = alternative.get("apiKeyBearer") {
        let is_catalog =
            pattern == "GET /api/v1/catalog" || pattern.starts_with("GET /api/v1/catalog/");
        if !is_catalog
            || unsafe_method
            || alternative.len() != 1
            || scopes.len() != 1
            || scopes[0] != "models_read"
        {
            return Err(ContractError::InvalidRequirement(format!(
                "{pattern}: inference keys admit only safe models_read operations"
            )));
        }
        return Ok((
            Alternative {
                kind: PrincipalKind::Key,
                operations: vec![Operation::Read],
                installation: false,
            },
            false,
        ));
    } else {
        return Err(ContractError::InvalidRequirement(format!(
            "{pattern}: unknown security alternative {alternative:?}"
        )));
    };

    let mut installation = false;
    let mut needs_installation = false;
    let mut operations = Vec::with_capacity(scopes.len());
    for scope in scopes {
        if scope == "installation" {
            installation = true;
            continue;
        }
        let Some(op) = Operation::parse(scope) else {
            return Err(ContractError::InvalidRequirement(format!(
                "{pattern}: unknown operation {scope:?}"
            )));
        };
        if kind == PrincipalKind::Machine && !op.is_delegable() {
            return Err(ContractError::InvalidRequirement(format!(
                "{pattern}: {scope} cannot be a management token scope"
            )));
        }
        needs_installation = needs_installation || op.is_installation_wide();
        operations.push(op);
    }
    if operations.is_empty() {
        return Err(ContractError::InvalidRequirement(format!(
            "{pattern}: an alternative names no operation"
        )));
    }
    if needs_installation && !installation {
        return Err(ContractError::InvalidRequirement(format!(
            "{pattern}: an installation-wide operation must declare the installation scope"
        )));
    }
    Ok((
        Alternative {
            kind,
            operations,
            installation,
        },
        session_csrf,
    ))
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct ParameterSpec {
    pub name: String,
    #[serde(rename = "in")]
    pub location: String,
    pub required: bool,
    #[serde(rename = "type")]
    pub param_type: String,
}

#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct OperationSpec {
    pub name: String,
    pub group: String,
    pub method: String,
    #[serde(default)]
    pub read_only: bool,
    pub path: String,
    #[serde(default)]
    pub description: String,
    #[serde(default)]
    pub scopes: Vec<Vec<String>>,
    #[serde(default)]
    pub parameters: Vec<ParameterSpec>,
    #[serde(default)]
    pub body_required: bool,
    #[serde(default)]
    pub input_schema: Option<Box<RawValue>>,
    #[serde(default)]
    pub response_headers: BTreeMap<String, String>,
}

impl OperationSpec {
    pub fn response_metadata(&self, headers: &HeaderMap) -> BTreeMap<String, String> {
        let mut metadata = BTreeMap::new();
        for (header_name, field_name) in &self.response_headers {
            if let Some(value) = headers
                .get(header_name.as_str())
                .and_then(|v| v.to_str().ok())
                .filter(|v| !v.is_empty())
            {
                metadata.insert(field_name.clone(), value.to_owned());
            }
        }
        metadata
    }
}

struct ParsedOperations {
    list: Vec<OperationSpec>,
    by_name: HashMap<String, usize>,
}

static OPERATIONS_REGISTRY: OnceLock<Result<ParsedOperations, ContractError>> = OnceLock::new();

fn load_operations() -> Result<&'static ParsedOperations, ContractError> {
    OPERATIONS_REGISTRY
        .get_or_init(|| parse_operations_registry_indexed(OPERATIONS_DOCUMENT))
        .as_ref()
        .map_err(Clone::clone)
}

pub fn parse_operations_registry(raw: &str) -> Result<Vec<OperationSpec>, ContractError> {
    serde_json::from_str(raw).map_err(|err| ContractError::InvalidJson(err.to_string()))
}

fn parse_operations_registry_indexed(raw: &str) -> Result<ParsedOperations, ContractError> {
    let list = parse_operations_registry(raw)?;
    let mut by_name = HashMap::with_capacity(list.len());
    for (idx, op) in list.iter().enumerate() {
        by_name.entry(op.name.clone()).or_insert(idx);
    }
    Ok(ParsedOperations { list, by_name })
}

pub fn operations() -> Result<&'static [OperationSpec], ContractError> {
    Ok(&load_operations()?.list)
}

pub fn lookup_operation(name: &str) -> Result<Option<&'static OperationSpec>, ContractError> {
    let parsed = load_operations()?;
    Ok(parsed.by_name.get(name).map(|&idx| &parsed.list[idx]))
}
