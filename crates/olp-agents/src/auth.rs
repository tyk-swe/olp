use std::future::Future;
use std::net::IpAddr;
use std::pin::Pin;

use chrono::{DateTime, Utc};
use http::{HeaderMap, StatusCode};
use ipnet::IpNet;
use olp_domain::agent::{Definition as AgentDefinition, OAuth};
use olp_domain::authority::{Authority, valid_end_user_identifier};
use olp_routing::McpToolsetTool;
use serde::{Deserialize, Serialize};
use sha2::{Digest, Sha256};

pub use crate::boundaries::{AggregateAccount, CostBoundaries, CostBoundary, cost_boundaries_for};

pub type BoxFuture<'a, T> = Pin<Box<dyn Future<Output = T> + Send + 'a>>;

#[derive(Debug, Clone, PartialEq, Eq)]
pub enum AuthError {
    StaleAuthority,
    PausedKey,
    InvalidKey,
    TaskAttemptLimit,
    PermissionDenied,
    Unavailable(String),
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct AuthFailure {
    pub status: StatusCode,
    pub code: String,
    pub message: String,
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct UserAssertion {
    pub subject: String,
    pub issuer: String,
    pub audience: String,
    pub raw_token: String,
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct GrantHandoff {
    pub enrollment_id: String,
    pub handoff_token: String,
    pub expires_at: DateTime<Utc>,
}

#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum GrantIdentityKind {
    ApiKey,
    EndUser,
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct GrantIdentity {
    pub kind: GrantIdentityKind,
    pub id: String,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub workload_issuer_id: String,
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct PersonalGrantBinding {
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub server_id: String,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub agent_id: String,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub entra_credential_id: String,
    pub project_id: String,
    pub endpoint: String,
    pub oauth: OAuth,
    pub identity: GrantIdentity,
}

impl PersonalGrantBinding {
    pub fn digest(&self) -> String {
        let Ok(encoded) = serde_json::to_vec(self) else {
            return String::new();
        };
        hex::encode(Sha256::digest(&encoded))
    }
}

pub fn bind_mcp_grant(
    authority: &Authority,
    tool: &McpToolsetTool,
) -> Option<PersonalGrantBinding> {
    let project_id = authority.project_id.as_deref()?;
    let oauth = tool.oauth.as_ref().filter(|o| o.is_valid())?;
    let identity = grant_identity_of(authority)?;
    Some(build_grant_binding(
        &tool.server_id,
        "",
        "",
        project_id,
        &tool.endpoint,
        oauth,
        identity,
    ))
}

pub fn bind_agent_grant(
    authority: &Authority,
    publication_id: &str,
    definition: &AgentDefinition,
) -> Option<PersonalGrantBinding> {
    let project_id = authority.project_id.as_deref()?;
    if publication_id.is_empty() {
        return None;
    }
    let oauth = definition.oauth.as_ref().filter(|o| o.is_valid())?;
    if oauth.entra_obo.is_none() && definition.credential_id.is_some() {
        return None;
    }
    if oauth.entra_obo.is_some() && definition.credential_id.is_none() {
        return None;
    }
    let identity = grant_identity_of(authority)?;
    let entra_cred = if oauth.entra_obo.is_some() {
        definition.credential_id.as_deref().unwrap_or_default()
    } else {
        ""
    };
    Some(build_grant_binding(
        "",
        publication_id,
        entra_cred,
        project_id,
        &definition.endpoint,
        oauth,
        identity,
    ))
}

fn grant_identity_of(authority: &Authority) -> Option<GrantIdentity> {
    if let Some(issuer) = authority.workload_issuer_id.as_deref()
        && !authority.end_user_digest.is_empty()
    {
        return Some(GrantIdentity {
            kind: GrantIdentityKind::EndUser,
            id: authority.end_user_digest.clone(),
            workload_issuer_id: issuer.to_owned(),
        });
    }
    if authority.id.is_empty() {
        return None;
    }
    Some(GrantIdentity {
        kind: GrantIdentityKind::ApiKey,
        id: authority.id.clone(),
        workload_issuer_id: String::new(),
    })
}

fn build_grant_binding(
    server_id: &str,
    agent_id: &str,
    entra_credential_id: &str,
    project_id: &str,
    endpoint: &str,
    oauth: &OAuth,
    identity: GrantIdentity,
) -> PersonalGrantBinding {
    let mut scopes = oauth.scopes.clone();
    scopes.sort();
    scopes.dedup();
    PersonalGrantBinding {
        server_id: server_id.to_owned(),
        agent_id: agent_id.to_owned(),
        entra_credential_id: entra_credential_id.to_owned(),
        project_id: project_id.to_owned(),
        endpoint: endpoint.to_owned(),
        oauth: OAuth {
            entra_obo: oauth.entra_obo.clone(),
            client_id: oauth.client_id.clone(),
            audience: oauth.audience.clone(),
            scopes,
            authorization_endpoint: oauth.authorization_endpoint.clone(),
            token_endpoint: oauth.token_endpoint.clone(),
            device_authorization_endpoint: oauth.device_authorization_endpoint.clone(),
        },
        identity,
    }
}

pub trait ConsumerAuth: Send + Sync {
    fn authenticate(&self, secret: &str) -> Result<Authority, AuthError>;

    fn authenticate_task_capability<'a>(
        &'a self,
        _token: &'a str,
    ) -> BoxFuture<'a, Result<Authority, AuthError>> {
        Box::pin(async { Err(AuthError::InvalidKey) })
    }

    fn authenticate_delegation<'a>(
        &'a self,
        _token: &'a str,
        _assertion: &'a str,
    ) -> BoxFuture<'a, Result<Authority, AuthError>> {
        Box::pin(async { Err(AuthError::InvalidKey) })
    }

    fn reauthenticate_delegation<'a>(
        &'a self,
        token: &'a str,
        assertion: &'a str,
    ) -> BoxFuture<'a, Result<Authority, AuthError>> {
        self.authenticate_delegation(token, assertion)
    }

    fn end_user_digest(&self, _project_id: Option<&str>, _identifier: &str) -> Option<String> {
        None
    }
}

pub fn bearer_token(headers: &HeaderMap) -> Option<String> {
    let raw = headers.get(http::header::AUTHORIZATION)?.to_str().ok()?;
    if raw.len() < 7 || !raw[..7].eq_ignore_ascii_case("Bearer ") {
        return None;
    }
    Some(raw[7..].trim().to_owned())
}

pub fn client_ip(remote_addr: Option<IpAddr>, headers: &HeaderMap, trusted: &[IpNet]) -> String {
    let Some(mut addr) = remote_addr else {
        return String::new();
    };
    let is_trusted = |ip: IpAddr| {
        let normalized = unmap_ip(ip);
        trusted.iter().any(|net| net.contains(&normalized))
    };
    if !is_trusted(addr) {
        return addr.to_string();
    }
    let joined = headers
        .get_all("x-forwarded-for")
        .iter()
        .filter_map(|v| v.to_str().ok())
        .collect::<Vec<_>>()
        .join(",");
    for hop in joined.split(',').rev() {
        let Ok(parsed) = hop.trim().parse::<IpAddr>() else {
            break;
        };
        if !is_trusted(parsed) {
            return parsed.to_string();
        }
        addr = parsed;
    }
    addr.to_string()
}

fn unmap_ip(ip: IpAddr) -> IpAddr {
    match ip {
        IpAddr::V6(v6) => v6.to_ipv4_mapped().map_or(IpAddr::V6(v6), IpAddr::V4),
        IpAddr::V4(v4) => IpAddr::V4(v4),
    }
}

pub async fn authenticate_request(
    auth: &dyn ConsumerAuth,
    headers: &HeaderMap,
    remote_addr: Option<IpAddr>,
    scope: &str,
    trusted: &[IpNet],
    reauth_delegation: bool,
    now: DateTime<Utc>,
) -> Result<Authority, AuthFailure> {
    let token = bearer_token(headers).unwrap_or_default();
    if token.is_empty() {
        return Err(AuthFailure {
            status: StatusCode::UNAUTHORIZED,
            code: "invalid_api_key".to_owned(),
            message: "Provide an API key as a Bearer [REDACTED] in the Authorization header."
                .to_owned(),
        });
    }
    let resolved = dispatch_token_auth(auth, headers, &token, scope, reauth_delegation).await;
    let authority = match resolved {
        Ok(a) => a,
        Err(AuthError::StaleAuthority) => {
            return Err(AuthFailure {
                status: StatusCode::SERVICE_UNAVAILABLE,
                code: "authority_unavailable".to_owned(),
                message: "Key authority is unavailable; retry shortly.".to_owned(),
            });
        }
        Err(AuthError::PausedKey) => {
            return Err(AuthFailure {
                status: StatusCode::FORBIDDEN,
                code: "api_key_paused".to_owned(),
                message: "This API key is paused.".to_owned(),
            });
        }
        Err(_) => {
            return Err(AuthFailure {
                status: StatusCode::UNAUTHORIZED,
                code: "invalid_api_key".to_owned(),
                message: "Incorrect API key provided.".to_owned(),
            });
        }
    };
    validate_authenticated_authority(&authority, headers, remote_addr, scope, trusted, now)?;
    Ok(authority)
}

async fn dispatch_token_auth(
    auth: &dyn ConsumerAuth,
    headers: &HeaderMap,
    token: &str,
    scope: &str,
    reauth_delegation: bool,
) -> Result<Authority, AuthError> {
    if token.starts_with("olpt_") {
        if !matches!(scope, "inference" | "tools") {
            return Err(AuthError::InvalidKey);
        }
        return auth.authenticate_task_capability(token).await;
    }
    if token.starts_with("olpd_") {
        if !matches!(scope, "inference" | "tools" | "agents") {
            return Err(AuthError::InvalidKey);
        }
        let assertion = headers
            .get("x-olp-agent-identity")
            .and_then(|v| v.to_str().ok())
            .map(str::trim)
            .unwrap_or_default();
        return if reauth_delegation {
            auth.reauthenticate_delegation(token, assertion).await
        } else {
            auth.authenticate_delegation(token, assertion).await
        };
    }
    auth.authenticate(token)
}

fn validate_authenticated_authority(
    authority: &Authority,
    headers: &HeaderMap,
    remote_addr: Option<IpAddr>,
    scope: &str,
    trusted: &[IpNet],
    now: DateTime<Utc>,
) -> Result<(), AuthFailure> {
    if authority.revoked_at.is_some() {
        return Err(AuthFailure {
            status: StatusCode::UNAUTHORIZED,
            code: "invalid_api_key".to_owned(),
            message: "This API key has been revoked.".to_owned(),
        });
    }
    if authority.paused_at.is_some() {
        return Err(AuthFailure {
            status: StatusCode::FORBIDDEN,
            code: "api_key_paused".to_owned(),
            message: "This API key is paused.".to_owned(),
        });
    }
    if authority.expires_at.is_some_and(|exp| exp <= now) {
        return Err(AuthFailure {
            status: StatusCode::UNAUTHORIZED,
            code: "invalid_api_key".to_owned(),
            message: "This API key has expired.".to_owned(),
        });
    }
    if !authority.policy.scopes.iter().any(|s| s == scope) {
        return Err(AuthFailure {
            status: StatusCode::FORBIDDEN,
            code: "permission_denied".to_owned(),
            message: format!("This API key does not have the {scope} scope."),
        });
    }
    if !authority.policy.allowed_cidrs.is_empty()
        && !authority.allows_client_ip(&client_ip(remote_addr, headers, trusted))
    {
        return Err(AuthFailure {
            status: StatusCode::FORBIDDEN,
            code: "ip_not_allowed".to_owned(),
            message: "This API key does not allow the client address.".to_owned(),
        });
    }
    Ok(())
}

pub fn header_end_user_digest(
    auth: &dyn ConsumerAuth,
    headers: &HeaderMap,
    authority: &Authority,
) -> Result<String, AuthFailure> {
    let values: Vec<&str> = headers
        .get_all("x-olp-end-user")
        .iter()
        .filter_map(|v| v.to_str().ok())
        .collect();
    if authority.policy.end_user_source.as_deref() != Some("header")
        || values.len() != 1
        || !valid_end_user_identifier(values[0])
    {
        return Err(AuthFailure {
            status: StatusCode::BAD_REQUEST,
            code: "invalid_end_user".to_owned(),
            message: "Provide an end-user machine token of 1-128 characters in the key's configured source.".to_owned(),
        });
    }
    auth.end_user_digest(authority.project_id.as_deref(), values[0])
        .ok_or_else(|| AuthFailure {
            status: StatusCode::SERVICE_UNAVAILABLE,
            code: "authority_unavailable".to_owned(),
            message: "End-user identity is unavailable.".to_owned(),
        })
}
