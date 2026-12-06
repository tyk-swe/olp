pub mod codec;
pub mod store;

use std::collections::BTreeMap;

use chrono::{DateTime, Utc};
use olp_domain::ids::{
    RETRIEVAL_AZURE, RETRIEVAL_BEDROCK, RETRIEVAL_VERTEX, valid_or_nil, valid_retrieval_resource,
};
use olp_domain::problem::{Problem, validate_text};
use serde::{Deserialize, Serialize};
use serde_json::{Number, Value};
use thiserror::Error;
use uuid::Uuid;

pub use codec::{decode_results, encode_query};
pub use store::RetrievalStore;

#[derive(Debug, Error)]
pub enum RetrievalError {
    #[error("{0}")]
    Problem(#[from] Problem),
    #[error("retrieval binding not found")]
    NotFound,
    #[error("retrieval binding is retired")]
    Retired,
    #[error("retrieval binding already exists")]
    AlreadyExists,
    #[error("invalid retrieval query: {0}")]
    InvalidQuery(String),
    #[error("invalid retrieval response: {0}")]
    InvalidResponse(String),
    #[error("database error: {0}")]
    Database(#[from] sqlx::Error),
    #[error("serialization error: {0}")]
    Json(#[from] serde_json::Error),
}

#[derive(Debug, Clone, Default, PartialEq, Eq, Serialize, Deserialize)]
pub struct RetrievalFields {
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub text: String,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub id: String,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub title: String,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub url: String,
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub search: Vec<String>,
    #[serde(default, skip_serializing_if = "BTreeMap::is_empty")]
    pub metadata: BTreeMap<String, String>,
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct RetrievalFilter {
    #[serde(rename = "type")]
    pub kind: String,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub key: String,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub value: Option<Value>,
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub filters: Vec<Self>,
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct RetrievalQuery {
    pub query: String,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub max_num_results: Option<i64>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub filters: Option<RetrievalFilter>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub vector_distance_threshold: Option<Number>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub vector_similarity_threshold: Option<Number>,
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct RetrievalResult {
    pub text: String,
    pub score: Number,
    pub score_kind: String,
    pub citation: Value,
    #[serde(default, skip_serializing_if = "BTreeMap::is_empty")]
    pub attributes: BTreeMap<String, Value>,
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct RetrievalBindingInput {
    pub project_id: String,
    pub name: String,
    pub route: String,
    pub target_id: String,
    pub backend: String,
    pub backend_resource: String,
    #[serde(default)]
    pub fields: RetrievalFields,
    #[serde(default)]
    pub key_grants: Vec<String>,
    #[serde(default)]
    pub enabled: bool,
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct RetrievalBinding {
    #[serde(flatten)]
    pub input: RetrievalBindingInput,
    pub provider_id: String,
    pub id: String,
    pub revision_id: String,
    pub revision: i64,
    pub etag: String,
    pub retired_at: Option<DateTime<Utc>>,
}

impl RetrievalBinding {
    pub fn allows_caller(&self, api_key_id: &str, project_id: Option<&str>) -> bool {
        self.retired_at.is_none()
            && self.input.enabled
            && project_id == Some(self.input.project_id.as_str())
            && self.input.key_grants.iter().any(|k| k == api_key_id)
    }
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct RetrievalRevisionDetail {
    pub binding_id: String,
    pub definition: RetrievalBindingInput,
    pub id: String,
    pub revision: i64,
}

pub fn provider_kind(backend: &str) -> &'static str {
    match backend {
        RETRIEVAL_BEDROCK => "bedrock",
        RETRIEVAL_VERTEX => "vertex_ai",
        RETRIEVAL_AZURE => RETRIEVAL_AZURE,
        _ => "",
    }
}

pub fn valid_field_path(name: &str) -> bool {
    if name.is_empty() {
        return false;
    }
    name.split('/').all(|seg| {
        let bytes = seg.as_bytes();
        !bytes.is_empty()
            && (bytes[0].is_ascii_alphabetic() || bytes[0] == b'_')
            && bytes[1..]
                .iter()
                .all(|&b| b.is_ascii_alphanumeric() || b == b'_')
    })
}

pub fn validate_fields(backend: &str, fields: &RetrievalFields) -> Result<(), RetrievalError> {
    if fields.metadata.len() > 64 || fields.search.len() > 32 {
        return Err(RetrievalError::InvalidQuery(
            "too many field mappings".to_owned(),
        ));
    }
    for name in [&fields.text, &fields.id, &fields.title, &fields.url]
        .into_iter()
        .chain(fields.search.iter())
    {
        if !name.is_empty() && !valid_field_path(name) {
            return Err(RetrievalError::InvalidQuery(
                "invalid backend field mapping".to_owned(),
            ));
        }
    }
    for (key, name) in &fields.metadata {
        if key.is_empty() || key.len() > 128 || !valid_field_path(name) {
            return Err(RetrievalError::InvalidQuery(
                "invalid metadata field mapping".to_owned(),
            ));
        }
    }
    if backend == RETRIEVAL_AZURE && (fields.text.is_empty() || fields.id.is_empty()) {
        return Err(RetrievalError::InvalidQuery(
            "Azure search requires text and id field mappings".to_owned(),
        ));
    }
    if backend != RETRIEVAL_AZURE
        && (!fields.text.is_empty()
            || !fields.id.is_empty()
            || !fields.title.is_empty()
            || !fields.url.is_empty()
            || !fields.search.is_empty())
    {
        return Err(RetrievalError::InvalidQuery(
            "this backend uses native text and citation fields".to_owned(),
        ));
    }
    Ok(())
}

pub fn normalize_input(
    input: &RetrievalBindingInput,
) -> Result<RetrievalBindingInput, RetrievalError> {
    let name = input.name.trim().to_owned();
    let route = input.route.trim().to_owned();
    validate_text("name", &name, 100)?;
    if Uuid::parse_str(&input.project_id).is_err() {
        return Err(Problem::invalid("project_id", "Choose an owning project.").into());
    }
    if Uuid::parse_str(&input.target_id).is_err() {
        return Err(Problem::invalid("target_id", "Choose one route target.").into());
    }
    if route.is_empty()
        || route.len() > 128
        || !valid_retrieval_resource(&input.backend, &input.backend_resource)
    {
        return Err(Problem::invalid(
            "backend_resource",
            "Choose a supported backend, route and native resource.",
        )
        .into());
    }
    if let Err(err) = validate_fields(&input.backend, &input.fields) {
        return Err(Problem::invalid("fields", err.to_string()).into());
    }
    if input.key_grants.len() > 2000 {
        return Err(
            Problem::invalid("key_grants", "Use at most 2000 explicit API-key grants.").into(),
        );
    }
    for key in &input.key_grants {
        if !valid_or_nil(key) {
            return Err(Problem::invalid("key_grants", "Use canonical API-key UUIDs.").into());
        }
    }
    let mut grants = input.key_grants.clone();
    grants.sort();
    grants.dedup();
    Ok(RetrievalBindingInput {
        project_id: input.project_id.clone(),
        name,
        route,
        target_id: input.target_id.clone(),
        backend: input.backend.clone(),
        backend_resource: input.backend_resource.clone(),
        fields: input.fields.clone(),
        key_grants: grants,
        enabled: input.enabled,
    })
}
