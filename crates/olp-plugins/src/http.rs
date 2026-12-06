use std::future::Future;
use std::pin::Pin;
use std::sync::Arc;

use crate::abi::{
    AbiError, CODE_HTTP_FAILED, CODE_INVALID_REQUEST, CODE_ORIGIN_NOT_APPROVED, HttpRequest,
    HttpResponse,
};

pub const MAX_HTTP_BODY: usize = 512 << 10;

const ALLOWED_METHODS: &[&str] = &["GET", "POST", "PUT", "PATCH", "DELETE"];

const OWNED_HEADERS: &[&str] = &[
    "host",
    "content-length",
    "transfer-encoding",
    "connection",
    "keep-alive",
    "te",
    "trailer",
    "upgrade",
    "proxy-authorization",
    "proxy-connection",
];

pub type HttpFuture<'a> = Pin<Box<dyn Future<Output = Result<HttpResponse, String>> + Send + 'a>>;

pub trait HttpTransport: Send + Sync {
    fn send(&self, request: HttpRequest) -> HttpFuture<'_>;
}

#[derive(Clone)]
pub struct HttpGrant {
    pub origins: Vec<String>,
    pub transport: Arc<dyn HttpTransport>,
}

impl HttpGrant {
    pub fn validate_request(&self, request: &HttpRequest) -> Result<(), AbiError> {
        if !ALLOWED_METHODS.contains(&request.method.as_str()) {
            return Err(AbiError::new(
                CODE_INVALID_REQUEST,
                "Use the GET, POST, PUT, PATCH or DELETE method.",
            ));
        }
        let Some(origin) = parse_request_origin(&request.url) else {
            return Err(AbiError::new(
                CODE_INVALID_REQUEST,
                "Send the request to an absolute http or https URL without credentials or a fragment.",
            ));
        };
        if !self.origins.iter().any(|allowed| allowed == &origin) {
            return Err(AbiError::new(
                CODE_ORIGIN_NOT_APPROVED,
                format!(
                    "The plugin may reach only the origins an owner approved, and {origin} is not one of them."
                ),
            ));
        }
        if request.body.len() > MAX_HTTP_BODY {
            return Err(AbiError::new(
                CODE_INVALID_REQUEST,
                "The request body exceeds 512 KiB.",
            ));
        }
        for (name, values) in &request.header {
            let lowered = name.to_ascii_lowercase();
            if !valid_header_name(name)
                || OWNED_HEADERS.contains(&lowered.as_str())
                || lowered.starts_with("proxy-")
            {
                return Err(AbiError::new(
                    CODE_INVALID_REQUEST,
                    format!("Header {name} is not one a plugin may set."),
                ));
            }
            for value in values {
                if !valid_header_value(value) {
                    return Err(AbiError::new(
                        CODE_INVALID_REQUEST,
                        format!("Header {name} has an invalid value."),
                    ));
                }
            }
        }
        Ok(())
    }

    pub async fn execute(&self, request: HttpRequest) -> Result<HttpResponse, AbiError> {
        self.validate_request(&request)?;
        let response = self.transport.send(request).await.map_err(|err| {
            AbiError::new(
                CODE_HTTP_FAILED,
                format!("OLP could not complete the request: {err}"),
            )
        })?;
        if response.body.len() > MAX_HTTP_BODY {
            return Err(AbiError::new(
                CODE_HTTP_FAILED,
                "The response body exceeds 512 KiB.",
            ));
        }
        Ok(response)
    }
}

pub fn canonical_origin(raw: &str) -> Option<String> {
    let (scheme, rest) = raw.split_once("://")?;
    let scheme_lower = scheme.to_ascii_lowercase();
    if scheme_lower != "http" && scheme_lower != "https" {
        return None;
    }
    let authority = rest.split(['/', '?', '#']).next().unwrap_or("");
    if authority.is_empty() || authority.contains('@') {
        return None;
    }
    let (host, port) = split_host_port(authority)?;
    let host_lower = host.to_ascii_lowercase();
    if host_lower.is_empty()
        || host_lower
            .chars()
            .any(|c| c.is_ascii_control() || c.is_ascii_whitespace())
    {
        return None;
    }
    match port {
        None => Some(format!("{scheme_lower}://{host_lower}")),
        Some(p) => {
            let port_num: u16 = p.parse().ok()?;
            if port_num == 0 || port_num.to_string() != p {
                return None;
            }
            let is_default = (scheme_lower == "https" && port_num == 443)
                || (scheme_lower == "http" && port_num == 80);
            if is_default {
                Some(format!("{scheme_lower}://{host_lower}"))
            } else {
                Some(format!("{scheme_lower}://{host_lower}:{port_num}"))
            }
        }
    }
}

fn parse_request_origin(raw: &str) -> Option<String> {
    if raw.contains('#') {
        return None;
    }
    canonical_origin(raw)
}

fn split_host_port(authority: &str) -> Option<(&str, Option<&str>)> {
    if let Some(rest) = authority.strip_prefix('[') {
        let close = rest.find(']')?;
        let host = &authority[..=close + 1];
        let after = &rest[close + 1..];
        if after.is_empty() {
            return Some((host, None));
        }
        let port = after.strip_prefix(':')?;
        return Some((host, Some(port)));
    }
    if let Some((host, port)) = authority.rsplit_once(':') {
        if host.contains(':') {
            return None;
        }
        return Some((host, Some(port)));
    }
    Some((authority, None))
}

fn valid_header_name(name: &str) -> bool {
    !name.is_empty()
        && name.bytes().all(|b| {
            b.is_ascii_alphanumeric()
                || matches!(
                    b,
                    b'!' | b'#'
                        | b'$'
                        | b'%'
                        | b'&'
                        | b'\''
                        | b'*'
                        | b'+'
                        | b'-'
                        | b'.'
                        | b'^'
                        | b'_'
                        | b'`'
                        | b'|'
                        | b'~'
                )
        })
}

fn valid_header_value(value: &str) -> bool {
    value
        .bytes()
        .all(|b| b == b'\t' || (0x20..=0x7E).contains(&b) || b >= 0x80)
}
