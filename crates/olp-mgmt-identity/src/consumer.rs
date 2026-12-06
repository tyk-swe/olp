use std::net::{IpAddr, SocketAddr};

use chrono::{DateTime, Utc};
use http::HeaderMap;
use ipnet::IpNet;
use olp_domain::authority::{Authority, valid_end_user_identifier};
use olp_runtime::RuntimeError;

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct Failure {
    pub status: u16,
    pub code: &'static str,
    pub message: String,
}

impl Failure {
    pub fn new(status: u16, code: &'static str, message: impl Into<String>) -> Self {
        Self {
            status,
            code,
            message: message.into(),
        }
    }
}

pub trait Authenticator: Send + Sync {
    fn authenticate(&self, secret: &str) -> Result<Option<Authority>, RuntimeError>;
    fn end_user_digest(&self, _project_id: Option<&str>, _end_user: &str) -> Option<String> {
        None
    }
}

pub fn bearer(header: &str) -> Option<&str> {
    let prefix = header.get(..7)?;
    if !prefix.eq_ignore_ascii_case("Bearer ") {
        return None;
    }
    Some(header[7..].trim())
}

pub fn client_ip(headers: &HeaderMap, peer: Option<SocketAddr>, trusted: &[IpNet]) -> String {
    let Some(peer_addr) = peer else {
        return String::new();
    };
    let mut addr = peer_addr.ip();
    if !is_trusted(addr, trusted) {
        return addr.to_string();
    }
    let forwarded: Vec<&str> = headers
        .get_all("x-forwarded-for")
        .iter()
        .filter_map(|v| v.to_str().ok())
        .flat_map(|v| v.split(','))
        .collect();
    for raw_hop in forwarded.into_iter().rev() {
        let Ok(hop) = raw_hop.trim().parse::<IpAddr>() else {
            break;
        };
        if !is_trusted(hop, trusted) {
            return hop.to_string();
        }
        addr = hop;
    }
    addr.to_string()
}

fn is_trusted(addr: IpAddr, trusted: &[IpNet]) -> bool {
    let unmapped = match addr {
        IpAddr::V6(v6) => v6.to_ipv4_mapped().map_or(IpAddr::V6(v6), IpAddr::V4),
        IpAddr::V4(v4) => IpAddr::V4(v4),
    };
    trusted.iter().any(|net| net.contains(&unmapped))
}

pub fn check_address(
    authority: &Authority,
    headers: &HeaderMap,
    peer: Option<SocketAddr>,
    trusted: &[IpNet],
) -> Option<Failure> {
    if !authority.policy.allowed_cidrs.is_empty()
        && !authority.allows_client_ip(&client_ip(headers, peer, trusted))
    {
        return Some(Failure::new(
            403,
            "ip_not_allowed",
            "This API key does not allow the client address.",
        ));
    }
    None
}

pub fn header_end_user_digest(
    auth: &dyn Authenticator,
    headers: &HeaderMap,
    authority: &Authority,
) -> Result<String, Failure> {
    let values: Vec<&str> = headers
        .get_all("x-olp-end-user")
        .iter()
        .filter_map(|v| v.to_str().ok())
        .collect();
    let header_enabled = authority.policy.end_user_source.as_deref() == Some("header");
    if !header_enabled || values.len() != 1 || !valid_end_user_identifier(values[0]) {
        return Err(Failure::new(
            400,
            "invalid_end_user",
            "Provide an end-user machine token of 1-128 characters in the key's configured source.",
        ));
    }
    auth.end_user_digest(authority.project_id.as_deref(), values[0])
        .ok_or_else(|| {
            Failure::new(
                503,
                "authority_unavailable",
                "End-user identity is unavailable.",
            )
        })
}

pub fn authenticate(
    auth: Option<&dyn Authenticator>,
    headers: &HeaderMap,
    peer: Option<SocketAddr>,
    token: &str,
    scope: &str,
    trusted: &[IpNet],
    now: DateTime<Utc>,
) -> Result<Authority, Failure> {
    let Some(auth) = auth.filter(|_| !token.is_empty()) else {
        return Err(Failure::new(
            401,
            "invalid_api_key",
            "Provide an API key as a Bearer [REDACTED] in the Authorization header.",
        ));
    };
    let authority = match auth.authenticate(token) {
        Ok(Some(authority)) => authority,
        Err(RuntimeError::StaleAuthority) => {
            return Err(Failure::new(
                503,
                "authority_unavailable",
                "Key authority is unavailable; retry shortly.",
            ));
        }
        Err(RuntimeError::PausedKey) => {
            return Err(Failure::new(
                403,
                "api_key_paused",
                "This API key is paused.",
            ));
        }
        Ok(None) | Err(_) => {
            return Err(Failure::new(
                401,
                "invalid_api_key",
                "Incorrect API key provided.",
            ));
        }
    };
    if authority.revoked_at.is_some() {
        return Err(Failure::new(
            401,
            "invalid_api_key",
            "This API key has been revoked.",
        ));
    }
    if authority.paused_at.is_some() {
        return Err(Failure::new(
            403,
            "api_key_paused",
            "This API key is paused.",
        ));
    }
    if authority.expires_at.is_some_and(|exp| exp <= now) {
        return Err(Failure::new(
            401,
            "invalid_api_key",
            "This API key has expired.",
        ));
    }
    if !authority.policy.scopes.iter().any(|s| s == scope) {
        return Err(Failure::new(
            403,
            "permission_denied",
            format!("This API key does not have the {scope} scope."),
        ));
    }
    if let Some(failure) = check_address(&authority, headers, peer, trusted) {
        return Err(failure);
    }
    Ok(authority)
}
