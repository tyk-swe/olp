use std::collections::HashMap;
use std::ops::Deref;

use axum::body::to_bytes;
use axum::extract::{FromRequest, FromRequestParts, Path, Request};
use base64::Engine;
use base64::engine::general_purpose::URL_SAFE_NO_PAD;
use http::HeaderMap;
use http::header;
use http::request::Parts;
use olp_domain::ids::Id;
use olp_domain::problem::Problem;
use olp_platform::database::Pagination;
use olp_platform::httpwire::{JsonLimits, decode_unique_json, require_json_content_type};
use serde::de::DeserializeOwned;
use serde::{Deserialize, Serialize};
use uuid::Uuid;

use crate::authz::Principal;
use crate::error::ProblemResponse;

pub const DEFAULT_JSON_MAX_BYTES: usize = 65_536;
pub const DEFAULT_PAGE_LIMIT: usize = 50;
pub const MAX_PAGE_LIMIT: usize = 200;
pub const FIRST_UUID_CURSOR: &str = "ffffffff-ffff-ffff-ffff-ffffffffffff";

#[derive(Debug, Clone)]
pub struct AuthPrincipal(pub Principal);

impl Deref for AuthPrincipal {
    type Target = Principal;

    fn deref(&self) -> &Self::Target {
        &self.0
    }
}

impl AuthPrincipal {
    pub fn into_inner(self) -> Principal {
        self.0
    }
}

impl<S: Send + Sync> FromRequestParts<S> for AuthPrincipal {
    type Rejection = ProblemResponse;

    fn from_request_parts(
        parts: &mut Parts,
        _state: &S,
    ) -> impl std::future::Future<Output = Result<Self, Self::Rejection>> + Send {
        std::future::ready(
            parts
                .extensions
                .get::<Principal>()
                .cloned()
                .map(Self)
                .ok_or_else(|| {
                    ProblemResponse::new(Problem::fail(
                        401,
                        "authentication_required",
                        "Sign in to continue.",
                    ))
                }),
        )
    }
}

#[derive(Debug, Clone, Copy, PartialEq, Eq, Hash)]
pub struct PathId<Tag = ()>(pub Id<Tag>);

impl<Tag> Deref for PathId<Tag> {
    type Target = Id<Tag>;

    fn deref(&self) -> &Self::Target {
        &self.0
    }
}

impl<Tag> PathId<Tag> {
    pub const fn into_inner(self) -> Id<Tag> {
        self.0
    }

    pub const fn as_uuid(self) -> Uuid {
        self.0.as_uuid()
    }
}

pub fn parse_uuid_param(raw: &str) -> Result<Uuid, Problem> {
    Uuid::parse_str(raw).map_err(|_| Problem::fail(400, "invalid_identifier", "Use a valid UUID."))
}

pub fn parse_id_param<Tag>(raw: &str) -> Result<Id<Tag>, Problem> {
    parse_uuid_param(raw).map(Id::from_uuid)
}

impl<S: Send + Sync, Tag: Send + Sync> FromRequestParts<S> for PathId<Tag> {
    type Rejection = ProblemResponse;

    async fn from_request_parts(parts: &mut Parts, state: &S) -> Result<Self, Self::Rejection> {
        let raw = Path::<String>::from_request_parts(parts, state)
            .await
            .map_err(|_| {
                ProblemResponse::new(Problem::fail(
                    400,
                    "invalid_identifier",
                    "Use a valid UUID.",
                ))
            })?;
        parse_id_param::<Tag>(&raw.0)
            .map(Self)
            .map_err(ProblemResponse::new)
    }
}

#[derive(Debug, Clone)]
pub struct PathParams(pub HashMap<String, String>);

impl PathParams {
    pub fn get(&self, name: &str) -> Option<&str> {
        self.0.get(name).map(String::as_str)
    }

    pub fn uuid(&self, name: &str) -> Result<Uuid, Problem> {
        let raw = self.get(name).unwrap_or_default();
        parse_uuid_param(raw)
    }

    pub fn id<Tag>(&self, name: &str) -> Result<Id<Tag>, Problem> {
        self.uuid(name).map(Id::from_uuid)
    }
}

impl<S: Send + Sync> FromRequestParts<S> for PathParams {
    type Rejection = ProblemResponse;

    async fn from_request_parts(parts: &mut Parts, state: &S) -> Result<Self, Self::Rejection> {
        Path::<HashMap<String, String>>::from_request_parts(parts, state)
            .await
            .map(|Path(map)| Self(map))
            .map_err(|_| {
                ProblemResponse::new(Problem::fail(
                    400,
                    "invalid_identifier",
                    "Use a valid UUID.",
                ))
            })
    }
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct IfMatch(pub String);

impl IfMatch {
    pub fn verify(&self, etag: &str) -> Result<(), Problem> {
        if self.0 != format!("\"{etag}\"") {
            return Err(Problem::fail(
                412,
                "etag_mismatch",
                "This record changed. Reload it before saving.",
            ));
        }
        Ok(())
    }

    pub fn as_str(&self) -> &str {
        &self.0
    }
}

pub fn check_if_match(headers: &HeaderMap, etag: &str) -> Result<(), Problem> {
    let raw = header_str(headers, header::IF_MATCH);
    if raw.is_empty() {
        return Err(Problem::fail(
            428,
            "precondition_required",
            "Reload the record and send its ETag in If-Match.",
        ));
    }
    IfMatch(raw.to_owned()).verify(etag)
}

impl<S: Send + Sync> FromRequestParts<S> for IfMatch {
    type Rejection = ProblemResponse;

    fn from_request_parts(
        parts: &mut Parts,
        _state: &S,
    ) -> impl std::future::Future<Output = Result<Self, Self::Rejection>> + Send {
        let raw = header_str(&parts.headers, header::IF_MATCH);
        let result = if raw.is_empty() {
            Err(ProblemResponse::new(Problem::fail(
                428,
                "precondition_required",
                "Reload the record and send its ETag in If-Match.",
            )))
        } else {
            Ok(Self(raw.to_owned()))
        };
        std::future::ready(result)
    }
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct IdempotencyKey(pub String);

impl IdempotencyKey {
    pub fn as_str(&self) -> &str {
        &self.0
    }
}

pub fn extract_idempotency_key(headers: &HeaderMap) -> Result<String, Problem> {
    let raw = headers
        .get("idempotency-key")
        .and_then(|v| v.to_str().ok())
        .unwrap_or_default();
    if raw.is_empty() || raw.len() > 200 {
        return Err(Problem::fail(
            400,
            "idempotency_key_required",
            "Send an Idempotency-Key of 1\u{2013}200 characters.",
        ));
    }
    Ok(raw.to_owned())
}

impl<S: Send + Sync> FromRequestParts<S> for IdempotencyKey {
    type Rejection = ProblemResponse;

    fn from_request_parts(
        parts: &mut Parts,
        _state: &S,
    ) -> impl std::future::Future<Output = Result<Self, Self::Rejection>> + Send {
        std::future::ready(
            extract_idempotency_key(&parts.headers)
                .map(Self)
                .map_err(ProblemResponse::new),
        )
    }
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct PageCursor {
    pub limit: usize,
    pub before: String,
}

impl PageCursor {
    pub fn parse(query: Option<&str>) -> Result<Self, Problem> {
        Self::parse_by(query, FIRST_UUID_CURSOR, |raw| {
            Uuid::parse_str(raw)
                .map(|id| id.to_string())
                .map_err(|_| ())
        })
    }

    pub fn parse_by<F>(query: Option<&str>, first: &str, parse_cursor: F) -> Result<Self, Problem>
    where
        F: Fn(&str) -> Result<String, ()>,
    {
        let limit = match query_param(query, "limit") {
            Some(raw) if !raw.is_empty() => {
                let parsed = raw.parse::<usize>().map_err(|_| invalid_limit())?;
                if !(1..=MAX_PAGE_LIMIT).contains(&parsed) {
                    return Err(invalid_limit());
                }
                parsed
            }
            _ => DEFAULT_PAGE_LIMIT,
        };
        let before = match query_param(query, "cursor") {
            Some(raw) if !raw.is_empty() => {
                let decoded = URL_SAFE_NO_PAD
                    .decode(raw.as_bytes())
                    .map_err(|_| invalid_cursor())?;
                let text = String::from_utf8(decoded).map_err(|_| invalid_cursor())?;
                parse_cursor(&text).map_err(|()| invalid_cursor())?
            }
            _ => first.to_owned(),
        };
        Ok(Self { limit, before })
    }

    pub fn to_pagination(&self) -> Pagination {
        let limit = i64::try_from(self.limit).unwrap_or(i64::MAX);
        Pagination {
            limit,
            before: Some(self.before.clone()),
        }
    }

    pub fn query_limit_plus_one(&self) -> i64 {
        i64::try_from(self.limit.saturating_add(1)).unwrap_or(i64::MAX)
    }
}

fn invalid_limit() -> Problem {
    Problem::invalid("limit", "Use a page size from 1 to 200.")
}

fn invalid_cursor() -> Problem {
    Problem::invalid("cursor", "Invalid pagination cursor.")
}

impl<S: Send + Sync> FromRequestParts<S> for PageCursor {
    type Rejection = ProblemResponse;

    fn from_request_parts(
        parts: &mut Parts,
        _state: &S,
    ) -> impl std::future::Future<Output = Result<Self, Self::Rejection>> + Send {
        std::future::ready(Self::parse(parts.uri.query()).map_err(ProblemResponse::new))
    }
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct CursorPage<T> {
    pub items: Vec<T>,
    pub next_cursor: Option<String>,
}

impl<T> CursorPage<T> {
    pub fn from_rows(mut rows: Vec<T>, limit: usize, key: impl Fn(&T) -> String) -> Self {
        if limit > 0 && rows.len() > limit {
            let cursor = URL_SAFE_NO_PAD.encode(key(&rows[limit - 1]).as_bytes());
            rows.truncate(limit);
            return Self {
                items: rows,
                next_cursor: Some(cursor),
            };
        }
        Self {
            items: rows,
            next_cursor: None,
        }
    }
}

#[derive(Debug, Clone)]
pub struct StrictJson<T, const MAX: usize = DEFAULT_JSON_MAX_BYTES>(pub T);

impl<T, const MAX: usize> Deref for StrictJson<T, MAX> {
    type Target = T;

    fn deref(&self) -> &Self::Target {
        &self.0
    }
}

impl<T, const MAX: usize> StrictJson<T, MAX> {
    pub fn into_inner(self) -> T {
        self.0
    }
}

impl<S, T, const MAX: usize> FromRequest<S> for StrictJson<T, MAX>
where
    S: Send + Sync,
    T: DeserializeOwned,
{
    type Rejection = ProblemResponse;

    async fn from_request(req: Request, _state: &S) -> Result<Self, Self::Rejection> {
        let content_type = header_str(req.headers(), header::CONTENT_TYPE);
        require_json_content_type(content_type).map_err(ProblemResponse::new)?;
        let bytes = to_bytes(req.into_body(), MAX).await.map_err(|_| {
            ProblemResponse::new(Problem::fail(
                400,
                "invalid_json",
                "The request body exceeds this operation's bounded JSON contract.",
            ))
        })?;
        decode_unique_json::<T>(&bytes, JsonLimits::with_max_bytes(MAX))
            .map(Self)
            .map_err(ProblemResponse::new)
    }
}

pub fn query_param(query: Option<&str>, target: &str) -> Option<String> {
    let query = query?;
    for pair in query.split('&') {
        if pair.is_empty() {
            continue;
        }
        let (raw_key, raw_val) = pair.split_once('=').unwrap_or((pair, ""));
        if percent_decode_query(raw_key).as_deref() == Some(target) {
            return percent_decode_query(raw_val);
        }
    }
    None
}

fn percent_decode_query(input: &str) -> Option<String> {
    let bytes = input.as_bytes();
    let mut out = Vec::with_capacity(bytes.len());
    let mut i = 0;
    while i < bytes.len() {
        match bytes[i] {
            b'+' => {
                out.push(b' ');
                i += 1;
            }
            b'%' => {
                if i + 2 >= bytes.len() {
                    return None;
                }
                let hi = hex_nibble(bytes[i + 1])?;
                let lo = hex_nibble(bytes[i + 2])?;
                out.push((hi << 4) | lo);
                i += 3;
            }
            b => {
                out.push(b);
                i += 1;
            }
        }
    }
    String::from_utf8(out).ok()
}

const fn hex_nibble(b: u8) -> Option<u8> {
    match b {
        b'0'..=b'9' => Some(b - b'0'),
        b'a'..=b'f' => Some(b - b'a' + 10),
        b'A'..=b'F' => Some(b - b'A' + 10),
        _ => None,
    }
}

fn header_str(headers: &HeaderMap, name: header::HeaderName) -> &str {
    headers
        .get(name)
        .and_then(|v| v.to_str().ok())
        .unwrap_or_default()
}
