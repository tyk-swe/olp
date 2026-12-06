use std::future::Future;
use std::net::SocketAddr;
use std::pin::Pin;
use std::sync::Arc;
use std::time::Duration;

use axum::extract::FromRequestParts;
use http::request::Parts;
use http::{HeaderMap, Method, header};
use olp_domain::authority::Authority;
use olp_domain::problem::Problem;

use crate::contract::Requirement;
use crate::error::{AccessError, ProblemResponse};
use crate::reply::check_cookies;

pub const DEFAULT_MAX_BODY_BYTES: usize = 65_536;
pub const DEFAULT_REQUEST_TIMEOUT: Duration = Duration::from_secs(15);

#[derive(Debug, Default, Clone, Copy, PartialEq, Eq)]
pub enum BrowserPolicy {
    #[default]
    SameOrigin,
    CrossSiteNavigation,
    AnyOrigin,
}

pub type InferenceKeyFuture = Pin<Box<dyn Future<Output = Result<Authority, AccessError>> + Send>>;
pub type InferenceKeyAuthenticator = Arc<dyn Fn(&HeaderMap) -> InferenceKeyFuture + Send + Sync>;
pub type ClientIpResolver = Arc<dyn Fn(&HeaderMap, Option<SocketAddr>) -> String + Send + Sync>;

#[derive(Clone)]
pub struct RouteOptions {
    pub max_body: usize,
    pub timeout: Duration,
    pub browser: BrowserPolicy,
    pub key_auth: Option<InferenceKeyAuthenticator>,
}

impl Default for RouteOptions {
    fn default() -> Self {
        Self {
            max_body: DEFAULT_MAX_BODY_BYTES,
            timeout: DEFAULT_REQUEST_TIMEOUT,
            browser: BrowserPolicy::SameOrigin,
            key_auth: None,
        }
    }
}

impl RouteOptions {
    pub const fn with_max_body(mut self, max_body: usize) -> Self {
        self.max_body = max_body;
        self
    }

    pub const fn with_timeout(mut self, timeout: Duration) -> Self {
        self.timeout = timeout;
        self
    }

    pub const fn with_browser(mut self, browser: BrowserPolicy) -> Self {
        self.browser = browser;
        self
    }

    pub fn with_key_auth(mut self, key_auth: InferenceKeyAuthenticator) -> Self {
        self.key_auth = Some(key_auth);
        self
    }
}

#[derive(Debug, Clone)]
pub struct RequestMeta {
    pub method: Method,
    pub path: String,
    pub headers: HeaderMap,
    pub client_ip: String,
    pub requirement: Option<Requirement>,
}

impl RequestMeta {
    pub fn user_agent_family(&self) -> &'static str {
        let agent = self
            .headers
            .get(header::USER_AGENT)
            .and_then(|v| v.to_str().ok())
            .unwrap_or_default();
        for known in ["Firefox", "Chrome", "Safari", "curl"] {
            if agent.contains(known) {
                return known;
            }
        }
        "other"
    }
}

impl<S: Send + Sync> FromRequestParts<S> for RequestMeta {
    type Rejection = ProblemResponse;

    fn from_request_parts(
        parts: &mut Parts,
        _state: &S,
    ) -> impl Future<Output = Result<Self, Self::Rejection>> + Send {
        let meta = parts
            .extensions
            .get::<Self>()
            .cloned()
            .unwrap_or_else(|| Self {
                method: parts.method.clone(),
                path: parts.uri.path().to_owned(),
                headers: parts.headers.clone(),
                client_ip: String::new(),
                requirement: None,
            });
        std::future::ready(Ok(meta))
    }
}

pub fn management_bearer(headers: &HeaderMap) -> Option<&str> {
    let header_value = headers.get(header::AUTHORIZATION)?.to_str().ok()?;
    let token = header_value.strip_prefix("Bearer ")?;
    token.starts_with("olpm_").then_some(token)
}

pub fn presented_inference_key(headers: &HeaderMap) -> bool {
    let Some(header_value) = headers
        .get(header::AUTHORIZATION)
        .and_then(|v| v.to_str().ok())
    else {
        return false;
    };
    let Some((scheme, rest)) = header_value.split_once(' ') else {
        return false;
    };
    if !scheme.eq_ignore_ascii_case("Bearer") {
        return false;
    }
    let token = rest.trim();
    if token.starts_with("olp_") {
        return true;
    }
    let mut parts = token.split('.');
    match (parts.next(), parts.next(), parts.next(), parts.next()) {
        (Some(a), Some(b), Some(c), None) => !a.is_empty() && !b.is_empty() && !c.is_empty(),
        _ => false,
    }
}

pub fn check_browser(
    method: &Method,
    headers: &HeaderMap,
    origin: &str,
    policy: BrowserPolicy,
) -> Result<(), Problem> {
    check_cookies(headers)?;
    if *method != Method::GET && *method != Method::HEAD {
        let request_origin = headers
            .get(header::ORIGIN)
            .and_then(|v| v.to_str().ok())
            .unwrap_or_default();
        if request_origin != origin {
            return Err(Problem::fail(
                403,
                "origin_denied",
                "Use the configured console origin.",
            ));
        }
    }
    let fetch_site = headers
        .get("sec-fetch-site")
        .and_then(|v| v.to_str().ok())
        .unwrap_or_default();
    if fetch_site == "cross-site" && policy != BrowserPolicy::CrossSiteNavigation {
        return Err(Problem::fail(
            403,
            "origin_denied",
            "Cross-site access is not allowed.",
        ));
    }
    Ok(())
}
