use olp_access::{AccessError, valid_role};
use olp_domain::problem::{Problem, validate_text};
use olp_platform::secrets::SealPurpose;
use serde::{Deserialize, Serialize};
use sha2::{Digest, Sha256};
use sqlx::PgExecutor;
use sqlx::types::Json;

use crate::federated::{RoleMapping, validate_role_mappings};

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct OidcRoleClaims {
    pub client_id: String,
    pub scopes: Vec<String>,
    pub email_claim: String,
    pub groups_claim: String,
    pub email: String,
    pub groups: Vec<String>,
}

#[derive(Debug, Default, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct OidcConfiguration {
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub discovery_binding: String,
    #[serde(default)]
    pub id: String,
    #[serde(default)]
    pub discovery_url: String,
    #[serde(default)]
    pub issuer: String,
    #[serde(default)]
    pub client_id: String,
    #[serde(default)]
    pub enabled: bool,
    #[serde(default)]
    pub scopes: Vec<String>,
    #[serde(default)]
    pub email_claim: String,
    #[serde(default)]
    pub groups_claim: String,
    #[serde(default)]
    pub default_role: Option<String>,
    #[serde(default)]
    pub email_role_mappings: Vec<RoleMapping>,
    #[serde(default)]
    pub group_role_mappings: Vec<RoleMapping>,
    #[serde(default)]
    pub has_client_secret: bool,
    #[serde(default)]
    pub etag: String,
    #[serde(default)]
    pub updated_by_email: String,
}

#[derive(Debug, Default, Clone, Deserialize)]
pub struct OidcConfigInput {
    #[serde(default)]
    pub discovery_url: String,
    #[serde(default)]
    pub issuer: String,
    #[serde(default)]
    pub client_id: String,
    #[serde(default)]
    pub client_secret: Option<String>,
    #[serde(default)]
    pub enabled: Option<bool>,
    #[serde(default)]
    pub scopes: Vec<String>,
    #[serde(default)]
    pub email_claim: String,
    #[serde(default)]
    pub groups_claim: String,
    #[serde(default)]
    pub default_role: Option<String>,
    #[serde(default)]
    pub email_role_mappings: Vec<RoleMapping>,
    #[serde(default)]
    pub group_role_mappings: Vec<RoleMapping>,
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct OidcDiscoveryMetadata {
    #[serde(default)]
    pub issuer: String,
    #[serde(default)]
    pub authorization_endpoint: String,
    #[serde(default)]
    pub token_endpoint: String,
    #[serde(default)]
    pub jwks_uri: String,
    #[serde(default)]
    pub token_endpoint_auth_methods_supported: Option<Vec<String>>,
}

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum OidcAuthStyle {
    InParams = 1,
    InHeader = 2,
}

impl OidcAuthStyle {
    pub const fn as_go_int(self) -> i64 {
        self as i64
    }
}

#[derive(Debug, Clone)]
pub struct DiscoveredOidc {
    pub metadata: OidcDiscoveryMetadata,
    pub auth_style: OidcAuthStyle,
    pub binding: String,
    pub redirect_uri: String,
}

type OidcConfigRow = (Json<OidcConfiguration>, String, String, String, bool);

const LOAD_OIDC_SQL: &str = "\
SELECT c.document, c.id::text, c.etag::text, u.email, \
       EXISTS(SELECT 1 FROM olp.secrets s WHERE s.id = c.id AND s.purpose = $1) \
FROM olp.oidc_configuration c \
JOIN olp.users u ON u.id = c.updated_by \
WHERE singleton";

pub async fn load_oidc<'e, E>(executor: E) -> Result<OidcConfiguration, AccessError>
where
    E: PgExecutor<'e>,
{
    let (Json(mut cfg), id, etag, updated_by_email, has_client_secret): OidcConfigRow =
        sqlx::query_as(LOAD_OIDC_SQL)
            .bind(SealPurpose::OidcClientSecret.as_str())
            .fetch_one(executor)
            .await?;
    cfg.id = id;
    cfg.etag = etag;
    cfg.updated_by_email = updated_by_email;
    cfg.has_client_secret = has_client_secret;
    Ok(cfg)
}

pub async fn load_oidc_optional<'e, E>(
    executor: E,
) -> Result<Option<OidcConfiguration>, AccessError>
where
    E: PgExecutor<'e>,
{
    let row: Option<OidcConfigRow> = sqlx::query_as(LOAD_OIDC_SQL)
        .bind(SealPurpose::OidcClientSecret.as_str())
        .fetch_optional(executor)
        .await?;
    Ok(row.map(
        |(Json(mut cfg), id, etag, updated_by_email, has_client_secret)| {
            cfg.id = id;
            cfg.etag = etag;
            cfg.updated_by_email = updated_by_email;
            cfg.has_client_secret = has_client_secret;
            cfg
        },
    ))
}

pub fn select_oidc_auth_style(auth_methods: Option<&[String]>) -> Result<OidcAuthStyle, Problem> {
    match auth_methods {
        None => Ok(OidcAuthStyle::InHeader),
        Some(methods) if methods.iter().any(|m| m == "client_secret_basic") => {
            Ok(OidcAuthStyle::InHeader)
        }
        Some(methods) if methods.iter().any(|m| m == "client_secret_post") => {
            Ok(OidcAuthStyle::InParams)
        }
        Some(_) => Err(Problem::invalid(
            "discovery_url",
            "The token endpoint must support client_secret_basic or client_secret_post.",
        )),
    }
}

pub fn oidc_discovery_binding(
    issuer_url: &str,
    auth_url: &str,
    token_url: &str,
    jwks_url: &str,
    auth_style: OidcAuthStyle,
) -> Result<String, AccessError> {
    let mut buf = Vec::with_capacity(256);
    buf.push(b'[');
    for field in [issuer_url, auth_url, token_url, jwks_url] {
        let encoded = encode_go_json_string(field)?;
        buf.extend_from_slice(encoded.as_bytes());
        buf.push(b',');
    }
    buf.extend_from_slice(auth_style.as_go_int().to_string().as_bytes());
    buf.push(b']');
    let digest = Sha256::digest(&buf);
    Ok(hex::encode(digest))
}

fn encode_go_json_string(value: &str) -> Result<String, AccessError> {
    let encoded =
        serde_json::to_string(value).map_err(|_| AccessError::Unexpected("json_marshal_failed"))?;
    let mut out = String::with_capacity(encoded.len());
    for ch in encoded.chars() {
        match ch {
            '<' => out.push_str("\\u003c"),
            '>' => out.push_str("\\u003e"),
            '&' => out.push_str("\\u0026"),
            other => out.push(other),
        }
    }
    Ok(out)
}

pub fn normalize_oidc_scopes(raw: Vec<String>) -> Result<Vec<String>, Problem> {
    let scopes = if raw.is_empty() {
        vec![
            "openid".to_owned(),
            "email".to_owned(),
            "profile".to_owned(),
        ]
    } else {
        raw
    };
    if !scopes.iter().any(|s| s == "openid") || scopes.len() > 20 {
        return Err(Problem::invalid(
            "scopes",
            "Include openid and at most 20 scopes.",
        ));
    }
    for scope in &scopes {
        if validate_text("scopes", scope, 100).is_err()
            || scope.chars().any(|c| matches!(c, ' ' | '\t' | '\r' | '\n'))
        {
            return Err(Problem::invalid(
                "scopes",
                "Use individual valid scope names.",
            ));
        }
    }
    Ok(scopes)
}

pub fn validate_oidc_config_fields(
    cfg: &OidcConfiguration,
    client_secret: Option<&str>,
) -> Result<(), Problem> {
    for (field, value) in [
        ("client_id", cfg.client_id.as_str()),
        ("email_claim", cfg.email_claim.as_str()),
        ("groups_claim", cfg.groups_claim.as_str()),
    ] {
        validate_text(field, value, 255)?;
    }
    if let Some(default_role) = cfg.default_role.as_deref()
        && !valid_role(default_role)
    {
        return Err(Problem::invalid(
            "default_role",
            "Use a valid role or leave automatic provisioning disabled.",
        ));
    }
    validate_role_mappings(
        &cfg.email_role_mappings,
        &cfg.group_role_mappings,
        "role_mappings",
        "role_mappings",
        "Use unique claim values and valid roles.",
    )?;
    if let Some(secret) = client_secret
        && secret.len() > 4096
    {
        return Err(Problem::invalid("client_secret", "Use at most 4096 bytes."));
    }
    Ok(())
}

pub fn normalize_oidc_config_input(input: OidcConfigInput) -> Result<OidcConfiguration, Problem> {
    let scopes = normalize_oidc_scopes(input.scopes)?;
    let cfg = OidcConfiguration {
        discovery_binding: String::new(),
        id: String::new(),
        discovery_url: input.discovery_url,
        issuer: input.issuer,
        client_id: input.client_id,
        enabled: input.enabled.unwrap_or(true),
        scopes,
        email_claim: if input.email_claim.is_empty() {
            "email".to_owned()
        } else {
            input.email_claim
        },
        groups_claim: if input.groups_claim.is_empty() {
            "groups".to_owned()
        } else {
            input.groups_claim
        },
        default_role: input.default_role,
        email_role_mappings: input.email_role_mappings,
        group_role_mappings: input.group_role_mappings,
        has_client_secret: false,
        etag: String::new(),
        updated_by_email: String::new(),
    };
    validate_oidc_config_fields(&cfg, input.client_secret.as_deref())?;
    Ok(cfg)
}
