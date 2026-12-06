use axum::body::{Body, to_bytes};
use axum::response::{IntoResponse, Response};
use http::{HeaderMap, HeaderValue, StatusCode, header};
use olp_access::AccessError;
use olp_platform::database::is_unique_violation;
use serde::Serialize;

use crate::scim::document::{
    Document, ERROR_SCHEMA, MAX_BODY, SCIM_MEDIA_TYPE, SCIM_PROBLEM_CODE_PREFIX, ScimError,
    decode_document, format_weak_etag,
};

#[derive(Debug, Serialize)]
pub struct ScimErrorResponse<'a> {
    pub schemas: [&'static str; 1],
    pub status: String,
    pub detail: &'a str,
    #[serde(rename = "scimType", skip_serializing_if = "str::is_empty")]
    pub scim_type: &'a str,
}

#[derive(Debug, Clone)]
pub struct ScimReply<T = serde_json::Value> {
    pub status: StatusCode,
    pub body: Option<T>,
    pub etag: Option<String>,
    pub location: Option<String>,
}

impl<T> ScimReply<T> {
    pub const fn ok(body: T) -> Self {
        Self {
            status: StatusCode::OK,
            body: Some(body),
            etag: None,
            location: None,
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
}

impl ScimReply<()> {
    pub const fn no_content() -> Self {
        Self {
            status: StatusCode::NO_CONTENT,
            body: None,
            etag: None,
            location: None,
        }
    }
}

#[derive(Debug)]
pub enum ScimTransportError {
    Scim(ScimError),
    Access(AccessError),
}

impl From<ScimError> for ScimTransportError {
    fn from(err: ScimError) -> Self {
        Self::Scim(err)
    }
}

impl From<AccessError> for ScimTransportError {
    fn from(err: AccessError) -> Self {
        Self::Access(err)
    }
}

impl From<sqlx::Error> for ScimTransportError {
    fn from(err: sqlx::Error) -> Self {
        Self::Access(AccessError::Database(err))
    }
}

pub fn scim_failure_for(err: &ScimTransportError) -> (ScimError, bool) {
    match err {
        ScimTransportError::Scim(e) => (e.clone(), true),
        ScimTransportError::Access(access_err) => scim_failure_for_access(access_err),
    }
}

pub fn scim_failure_for_access(err: &AccessError) -> (ScimError, bool) {
    match err {
        AccessError::Problem(problem) => {
            if let Some(scim_type) = problem.code.strip_prefix(SCIM_PROBLEM_CODE_PREFIX) {
                return (
                    ScimError::fail(problem.status, scim_type, problem.detail.clone()),
                    true,
                );
            }
            match problem.status {
                422 => (ScimError::invalid(problem.detail.clone()), true),
                412 => (
                    ScimError::fail(412, "invalidVers", problem.detail.clone()),
                    true,
                ),
                status => (ScimError::fail(status, "", problem.detail.clone()), true),
            }
        }
        AccessError::Database(sqlx::Error::RowNotFound) => (
            ScimError::fail(404, "", "The resource was not found."),
            true,
        ),
        AccessError::Database(db_err) if is_unique_violation(db_err, &[]) => (
            ScimError::fail(
                409,
                "uniqueness",
                "An identity or group already uses this value.",
            ),
            true,
        ),
        AccessError::Database(_) | AccessError::Secret(_) | AccessError::Unexpected(_) => (
            ScimError::fail(503, "", "The SCIM operation is temporarily unavailable."),
            false,
        ),
    }
}

pub fn render_scim_error(err: &ScimError) -> Response {
    let status = StatusCode::from_u16(err.status).unwrap_or(StatusCode::INTERNAL_SERVER_ERROR);
    let payload = ScimErrorResponse {
        schemas: [ERROR_SCHEMA],
        status: err.status.to_string(),
        detail: &err.detail,
        scim_type: &err.scim_type,
    };
    let mut bytes = serde_json::to_vec(&payload).unwrap_or_else(|_| b"{}".to_vec());
    bytes.push(b'\n');
    let mut response = (status, bytes).into_response();
    let headers = response.headers_mut();
    if err.status == 401 {
        headers.insert(
            header::WWW_AUTHENTICATE,
            HeaderValue::from_static("Bearer realm=\"SCIM\""),
        );
    }
    headers.insert(
        header::CONTENT_TYPE,
        HeaderValue::from_static(SCIM_MEDIA_TYPE),
    );
    headers.insert(header::CACHE_CONTROL, HeaderValue::from_static("no-store"));
    response
}

pub fn render_scim_transport_error(err: &ScimTransportError) -> Response {
    let (scim_err, known) = scim_failure_for(err);
    if !known && let ScimTransportError::Access(access_err) = err {
        access_err.log_failure("SCIM request failed");
    }
    render_scim_error(&scim_err)
}

pub fn render_scim_reply<T: Serialize>(reply: ScimReply<T>) -> Response {
    let mut headers = HeaderMap::new();
    headers.insert(
        header::CONTENT_TYPE,
        HeaderValue::from_static(SCIM_MEDIA_TYPE),
    );
    headers.insert(header::CACHE_CONTROL, HeaderValue::from_static("no-store"));
    if let Some(etag) = reply.etag.filter(|s| !s.is_empty())
        && let Ok(val) = HeaderValue::from_str(&format_weak_etag(&etag))
    {
        headers.insert(header::ETAG, val);
    }
    if let Some(location) = reply.location.filter(|s| !s.is_empty())
        && let Ok(val) = HeaderValue::from_str(&location)
    {
        headers.insert(header::LOCATION, val);
    }
    if let Some(body) = reply.body {
        let Ok(mut bytes) = serde_json::to_vec(&body) else {
            return render_scim_error(&ScimError::fail(
                503,
                "",
                "The SCIM operation is temporarily unavailable.",
            ));
        };
        bytes.push(b'\n');
        return (reply.status, headers, bytes).into_response();
    }
    (reply.status, headers).into_response()
}

pub fn into_scim_response<T: Serialize>(
    result: Result<ScimReply<T>, ScimTransportError>,
) -> Response {
    match result {
        Ok(reply) => render_scim_reply(reply),
        Err(err) => render_scim_transport_error(&err),
    }
}

pub fn check_scim_content_type(headers: &HeaderMap) -> Result<(), ScimError> {
    let raw = headers
        .get(header::CONTENT_TYPE)
        .and_then(|v| v.to_str().ok())
        .unwrap_or_default();
    let media_type = parse_media_type(raw);
    if !media_type.eq_ignore_ascii_case(SCIM_MEDIA_TYPE)
        && !media_type.eq_ignore_ascii_case("application/json")
    {
        return Err(ScimError::fail(
            415,
            "",
            "Send application/scim+json or application/json.",
        ));
    }
    Ok(())
}

fn parse_media_type(raw: &str) -> &str {
    let mut parts = raw.split(';');
    let media = parts.next().map(str::trim).unwrap_or_default();
    for param in parts {
        let trimmed = param.trim();
        if trimmed.is_empty() {
            continue;
        }
        let Some((name, val)) = trimmed.split_once('=') else {
            return "";
        };
        if name.trim().is_empty() || val.trim().is_empty() {
            return "";
        }
    }
    media
}

pub async fn read_scim_document(headers: &HeaderMap, body: Body) -> Result<Document, ScimError> {
    check_scim_content_type(headers)?;
    let bytes = to_bytes(body, MAX_BODY)
        .await
        .map_err(|_| ScimError::fail(413, "tooLarge", "SCIM documents are limited to 128 KiB."))?;
    decode_document(&bytes)
}
