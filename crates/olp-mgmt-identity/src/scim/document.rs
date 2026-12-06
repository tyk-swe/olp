use std::collections::HashSet;
use std::fmt;

use olp_access::AccessError;
use olp_domain::problem::Problem;
use olp_platform::httpwire::{JsonLimits, validate_unique_json};
use serde_json::{Map, Value};

pub const USER_SCHEMA: &str = "urn:ietf:params:scim:schemas:core:2.0:User";
pub const GROUP_SCHEMA: &str = "urn:ietf:params:scim:schemas:core:2.0:Group";
pub const USER_EXTENSION: &str = "urn:openllmproxy:params:scim:schemas:extension:2.0:User";
pub const GROUP_EXTENSION: &str = "urn:openllmproxy:params:scim:schemas:extension:2.0:Group";
pub const PATCH_SCHEMA: &str = "urn:ietf:params:scim:api:messages:2.0:PatchOp";
pub const LIST_SCHEMA: &str = "urn:ietf:params:scim:api:messages:2.0:ListResponse";
pub const SEARCH_SCHEMA: &str = "urn:ietf:params:scim:api:messages:2.0:SearchRequest";
pub const ERROR_SCHEMA: &str = "urn:ietf:params:scim:api:messages:2.0:Error";
pub const SCIM_MEDIA_TYPE: &str = "application/scim+json";
pub const MAX_BODY: usize = 128 * 1024;
pub const SCIM_PROBLEM_CODE_PREFIX: &str = "scim:";

pub type Document = Map<String, Value>;

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct ScimError {
    pub status: u16,
    pub scim_type: String,
    pub detail: String,
}

impl ScimError {
    pub fn fail(status: u16, scim_type: impl Into<String>, detail: impl Into<String>) -> Self {
        Self {
            status,
            scim_type: scim_type.into(),
            detail: detail.into(),
        }
    }

    pub fn invalid(detail: impl Into<String>) -> Self {
        Self::fail(400, "invalidValue", detail)
    }

    pub fn into_access_error(self) -> AccessError {
        Problem::fail(
            self.status,
            format!("{SCIM_PROBLEM_CODE_PREFIX}{}", self.scim_type),
            self.detail,
        )
        .into()
    }
}

impl fmt::Display for ScimError {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        if self.scim_type.is_empty() {
            f.write_str(&self.detail)
        } else {
            f.write_str(&self.scim_type)
        }
    }
}

impl std::error::Error for ScimError {}

pub const fn name_subattributes() -> &'static [&'static str] {
    &[
        "formatted",
        "familyName",
        "givenName",
        "middleName",
        "honorificPrefix",
        "honorificSuffix",
    ]
}

const CANONICAL_NAMES: &[&str] = &[
    "schemas",
    "id",
    "externalId",
    "userName",
    "displayName",
    "display",
    "active",
    "name",
    "emails",
    "value",
    "type",
    "primary",
    "roles",
    "groups",
    "members",
    "$ref",
    "meta",
    "resourceType",
    "created",
    "lastModified",
    "location",
    "version",
    "password",
    "role",
    "accessScope",
    "projects",
    "operations",
    "op",
    "path",
    "filter",
    "startIndex",
    "count",
    "attributes",
    "excludedAttributes",
    "sortBy",
    "sortOrder",
    USER_EXTENSION,
    GROUP_EXTENSION,
    "formatted",
    "familyName",
    "givenName",
    "middleName",
    "honorificPrefix",
    "honorificSuffix",
];

pub fn canonical_attribute_name(name: &str) -> String {
    for &canonical in CANONICAL_NAMES {
        if canonical.eq_ignore_ascii_case(name) {
            return canonical.to_owned();
        }
    }
    name.to_owned()
}

pub fn is_multi_valued_complex(name: &str) -> bool {
    matches!(name, "emails" | "roles" | "groups" | "members" | "projects")
}

pub fn decode_document(data: &[u8]) -> Result<Document, ScimError> {
    if data.len() > MAX_BODY {
        return Err(ScimError::fail(
            413,
            "tooLarge",
            "SCIM documents are limited to 128 KiB.",
        ));
    }
    let limits = JsonLimits {
        max_bytes: MAX_BODY,
        max_depth: 24,
        max_nodes: 16_384,
    };
    validate_unique_json(data, limits).map_err(|_| {
        ScimError::fail(400, "invalidSyntax", "Provide one unambiguous JSON object.")
    })?;
    let raw: Value = serde_json::from_slice(data)
        .map_err(|_| ScimError::fail(400, "invalidSyntax", "Provide one JSON object."))?;
    let Value::Object(map) = raw else {
        return Err(ScimError::fail(
            400,
            "invalidSyntax",
            "Provide one JSON object.",
        ));
    };
    normalize_object(&map)
}

pub fn normalize_object(obj: &Document) -> Result<Document, ScimError> {
    let mut out = Map::with_capacity(obj.len());
    let mut seen = HashSet::with_capacity(obj.len());
    for (key, value) in obj {
        let folded = key.to_lowercase();
        if !seen.insert(folded) {
            return Err(ScimError::fail(
                400,
                "invalidSyntax",
                "Attribute names must be unambiguous ignoring case.",
            ));
        }
        let normalized = normalize_value(value)?;
        out.insert(canonical_attribute_name(key), normalized);
    }
    Ok(out)
}

pub fn normalize_value(value: &Value) -> Result<Value, ScimError> {
    match value {
        Value::Object(map) => normalize_object(map).map(Value::Object),
        Value::Array(items) => {
            let mut out = Vec::with_capacity(items.len());
            for item in items {
                out.push(normalize_value(item)?);
            }
            Ok(Value::Array(out))
        }
        _ => Ok(value.clone()),
    }
}

pub fn doc_str<'a>(doc: &'a Document, key: &str) -> &'a str {
    doc.get(key).and_then(Value::as_str).unwrap_or_default()
}

pub fn require_schema(doc: &Document, required: &str) -> Result<(), ScimError> {
    let Some(values) = doc.get("schemas").and_then(Value::as_array) else {
        return Err(ScimError::invalid("Provide the resource schemas."));
    };
    if values.len() > 8 {
        return Err(ScimError::invalid("Provide the resource schemas."));
    }
    if values
        .iter()
        .any(|item| item.as_str().is_some_and(|s| s == required))
    {
        return Ok(());
    }
    Err(ScimError::invalid("The resource schema is missing."))
}

pub fn format_weak_etag(etag: &str) -> String {
    format!("W/\"{etag}\"")
}

pub fn parse_etag(raw: &str) -> Option<&str> {
    let trimmed = raw.trim();
    let stripped = trimmed.strip_prefix("W/").unwrap_or(trimmed);
    let inner = stripped.strip_prefix('"')?.strip_suffix('"')?;
    (!inner.is_empty()).then_some(inner)
}

pub fn matches_if_match(header: Option<&str>, etag: &str) -> bool {
    let Some(raw) = header.filter(|s| !s.is_empty()) else {
        return true;
    };
    if raw == "*" {
        return true;
    }
    raw == format!("\"{etag}\"") || raw == format_weak_etag(etag)
}
