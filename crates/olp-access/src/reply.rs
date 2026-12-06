use std::collections::HashMap;
use std::fmt::Write as _;
use std::time::Duration;

use axum::response::{IntoResponse, Response};
use http::{HeaderMap, HeaderName, HeaderValue, StatusCode, header};
use olp_domain::problem::Problem;
use serde::{Deserialize, Serialize};
use serde_json::value::RawValue;

pub const SESSION_COOKIE: &str = "__Host-olp_session";
pub const CSRF_COOKIE: &str = "__Host-olp_csrf";
pub const RECENT_COOKIE: &str = "__Host-olp_recent_auth";
pub const CSRF_HEADER: &str = "x-csrf-token";
pub const PARENT_ETAG_HEADER: &str = "olp-parent-etag";
pub const PREVIOUS_PARENT_ETAG_HEADER: &str = "olp-previous-parent-etag";
pub const SESSION_TTL: Duration = Duration::from_hours(24);

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct SetCookie {
    pub name: String,
    pub value: String,
    pub max_age: i64,
    pub http_only: bool,
    pub path: String,
    pub secure: bool,
    pub same_site: &'static str,
}

impl SetCookie {
    pub fn to_header_string(&self) -> String {
        let mut out = format!("{}={}; Path={}", self.name, self.value, self.path);
        if self.max_age < 0 {
            out.push_str("; Max-Age=0");
        } else if self.max_age > 0 {
            let _ = write!(out, "; Max-Age={}", self.max_age);
        }
        if self.http_only {
            out.push_str("; HttpOnly");
        }
        if self.secure {
            out.push_str("; Secure");
        }
        if !self.same_site.is_empty() {
            out.push_str("; SameSite=");
            out.push_str(self.same_site);
        }
        out
    }
}

pub fn new_cookie(
    name: impl Into<String>,
    value: impl Into<String>,
    ttl: Duration,
    http_only: bool,
) -> SetCookie {
    let max_age = i64::try_from(ttl.as_secs()).unwrap_or(i64::MAX);
    SetCookie {
        name: name.into(),
        value: value.into(),
        max_age,
        http_only,
        path: "/".to_owned(),
        secure: true,
        same_site: "Lax",
    }
}

pub fn clear_cookie(name: impl Into<String>) -> SetCookie {
    let mut cookie = new_cookie(name, "", Duration::ZERO, true);
    cookie.max_age = -1;
    cookie
}

pub fn parse_cookies(headers: &HeaderMap) -> Vec<(&str, &str)> {
    let mut cookies = Vec::new();
    for header_val in headers.get_all(header::COOKIE) {
        let Ok(raw) = header_val.to_str() else {
            continue;
        };
        for part in raw.split(';') {
            let trimmed = part.trim();
            if let Some((name, value)) = trimmed.split_once('=') {
                let name = name.trim();
                let value = value.trim().trim_matches('"');
                if !name.is_empty() {
                    cookies.push((name, value));
                }
            }
        }
    }
    cookies
}

pub fn cookie_value(headers: &HeaderMap, name: &str) -> String {
    parse_cookies(headers)
        .into_iter()
        .find_map(|(k, v)| (k == name).then(|| v.to_owned()))
        .unwrap_or_default()
}

pub fn check_cookies(headers: &HeaderMap) -> Result<(), Problem> {
    let mut seen: HashMap<&str, &str> = HashMap::new();
    for (name, value) in parse_cookies(headers) {
        if !name.starts_with("__Host-olp_") {
            continue;
        }
        if let Some(&existing) = seen.get(name)
            && existing != value
        {
            return Err(Problem::fail(
                400,
                "conflicting_cookie_values",
                "Conflicting authentication cookies were supplied.",
            ));
        }
        seen.insert(name, value);
    }
    Ok(())
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct ParentMutation {
    pub previous: String,
    pub current: String,
}

#[derive(Debug, Clone)]
pub struct Reply<T = serde_json::Value> {
    pub status: StatusCode,
    pub body: Option<T>,
    pub etag: Option<String>,
    pub location: Option<String>,
    pub parent_mutation: Option<ParentMutation>,
    pub csrf: Option<String>,
    pub cookies: Vec<SetCookie>,
    pub disable_html_escaping: bool,
}

impl<T> Reply<T> {
    pub const fn ok(body: T) -> Self {
        Self {
            status: StatusCode::OK,
            body: Some(body),
            etag: None,
            location: None,
            parent_mutation: None,
            csrf: None,
            cookies: Vec::new(),
            disable_html_escaping: false,
        }
    }

    pub const fn created(body: T) -> Self {
        Self {
            status: StatusCode::CREATED,
            body: Some(body),
            etag: None,
            location: None,
            parent_mutation: None,
            csrf: None,
            cookies: Vec::new(),
            disable_html_escaping: false,
        }
    }

    pub fn detail(body: T, etag: impl Into<String>) -> Self {
        Self::ok(body).with_etag(etag)
    }

    pub const fn with_status(mut self, status: StatusCode) -> Self {
        self.status = status;
        self
    }

    pub fn with_etag(mut self, etag: impl Into<String>) -> Self {
        self.etag = Some(etag.into());
        self
    }

    pub fn with_location(mut self, location: impl Into<String>) -> Self {
        self.location = Some(location.into());
        self
    }

    pub fn with_parent_mutation(
        mut self,
        previous: impl Into<String>,
        current: impl Into<String>,
    ) -> Self {
        self.parent_mutation = Some(ParentMutation {
            previous: previous.into(),
            current: current.into(),
        });
        self
    }

    pub fn with_csrf(mut self, csrf: impl Into<String>) -> Self {
        self.csrf = Some(csrf.into());
        self
    }

    pub fn with_cookie(mut self, cookie: SetCookie) -> Self {
        self.cookies.push(cookie);
        self
    }

    pub fn with_cookies(mut self, cookies: impl IntoIterator<Item = SetCookie>) -> Self {
        self.cookies.extend(cookies);
        self
    }

    pub const fn with_html_escaping_disabled(mut self) -> Self {
        self.disable_html_escaping = true;
        self
    }
}

impl Reply<()> {
    pub const fn no_content() -> Self {
        Self::empty(StatusCode::NO_CONTENT)
    }

    pub const fn empty(status: StatusCode) -> Self {
        Self {
            status,
            body: None,
            etag: None,
            location: None,
            parent_mutation: None,
            csrf: None,
            cookies: Vec::new(),
            disable_html_escaping: false,
        }
    }
}

impl<T: Serialize> Reply<T> {
    pub fn into_raw(self) -> Result<RawReply, serde_json::Error> {
        let body = match self.body {
            Some(ref value) => {
                let json = serde_json::to_string(value)?;
                Some(RawValue::from_string(json)?)
            }
            None => None,
        };
        Ok(RawReply {
            status: self.status.as_u16(),
            body,
            etag: self.etag.filter(|s| !s.is_empty()),
            location: self.location.filter(|s| !s.is_empty()),
            parent_mutation: self.parent_mutation,
            csrf: self.csrf.filter(|s| !s.is_empty()),
            cookies: self.cookies,
            disable_html_escaping: self.disable_html_escaping,
        })
    }
}

impl<T: Serialize> IntoResponse for Reply<T> {
    fn into_response(self) -> Response {
        match self.into_raw() {
            Ok(raw) => raw.into_response(),
            Err(_) => crate::error::render_problem(&crate::error::service_unavailable_problem()),
        }
    }
}

#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct RawReply {
    pub status: u16,
    #[serde(default)]
    pub body: Option<Box<RawValue>>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub etag: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub location: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub parent_mutation: Option<ParentMutation>,
    #[serde(skip)]
    pub csrf: Option<String>,
    #[serde(skip)]
    pub cookies: Vec<SetCookie>,
    #[serde(skip)]
    pub disable_html_escaping: bool,
}

impl RawReply {
    pub fn from_replayed_json(data: &[u8]) -> Result<Self, serde_json::Error> {
        let mut reply: Self = serde_json::from_slice(data)?;
        if reply.body.as_deref().map(RawValue::get) == Some("null") {
            reply.body = None;
        }
        Ok(reply)
    }

    pub fn to_replay_bytes(&self) -> Result<Vec<u8>, serde_json::Error> {
        serde_json::to_vec(self)
    }
}

impl IntoResponse for RawReply {
    fn into_response(self) -> Response {
        let status = if self.status == 0 {
            StatusCode::OK
        } else {
            StatusCode::from_u16(self.status).unwrap_or(StatusCode::OK)
        };
        let mut headers = HeaderMap::new();
        if let Some(etag) = self.etag.filter(|s| !s.is_empty())
            && let Ok(val) = HeaderValue::from_str(&format!("\"{etag}\""))
        {
            headers.insert(header::ETAG, val);
        }
        if let Some(parent) = self.parent_mutation {
            if let Ok(prev) = HeaderValue::from_str(&format!("\"{}\"", parent.previous)) {
                headers.insert(HeaderName::from_static(PREVIOUS_PARENT_ETAG_HEADER), prev);
            }
            if let Ok(curr) = HeaderValue::from_str(&format!("\"{}\"", parent.current)) {
                headers.insert(HeaderName::from_static(PARENT_ETAG_HEADER), curr);
            }
        }
        if let Some(location) = self.location.filter(|s| !s.is_empty())
            && let Ok(val) = HeaderValue::from_str(&location)
        {
            headers.insert(header::LOCATION, val);
        }
        if let Some(csrf) = self.csrf.filter(|s| !s.is_empty())
            && let Ok(val) = HeaderValue::from_str(&csrf)
        {
            headers.insert(HeaderName::from_static(CSRF_HEADER), val);
        }
        for cookie in self.cookies {
            if let Ok(val) = HeaderValue::from_str(&cookie.to_header_string()) {
                headers.append(header::SET_COOKIE, val);
            }
        }
        if let Some(body) = self.body {
            headers.insert(
                header::CONTENT_TYPE,
                HeaderValue::from_static("application/json"),
            );
            let mut bytes = body.get().as_bytes().to_vec();
            bytes.push(b'\n');
            return (status, headers, bytes).into_response();
        }
        (status, headers).into_response()
    }
}
