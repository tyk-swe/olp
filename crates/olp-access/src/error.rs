use std::collections::BTreeMap;
use std::fmt;
use std::ops::Deref;

use axum::response::{IntoResponse, Response};
use http::{HeaderValue, StatusCode, header};
use olp_domain::problem::Problem;
use olp_platform::database::is_unique_violation;
use olp_platform::secrets::SecretError;
use serde::Serialize;

pub const PROBLEM_JSON_MEDIA_TYPE: &str = "application/problem+json";

pub trait RoutingRefusal {
    fn routing_refusal(&self) -> (&str, &str);
}

pub trait RoutingValidation {
    fn routing_validation(&self) -> (&str, &str);
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct ProblemResponse(pub Problem);

impl ProblemResponse {
    pub const fn new(problem: Problem) -> Self {
        Self(problem)
    }

    pub fn into_inner(self) -> Problem {
        self.0
    }

    pub fn from_routing_refusal(err: &dyn RoutingRefusal) -> Self {
        let (code, message) = err.routing_refusal();
        Self(Problem::fail(422, code.to_owned(), message.to_owned()))
    }

    pub fn from_routing_validation(err: &dyn RoutingValidation) -> Self {
        let (field, message) = err.routing_validation();
        Self(Problem::invalid(field.to_owned(), message.to_owned()))
    }
}

impl Deref for ProblemResponse {
    type Target = Problem;

    fn deref(&self) -> &Self::Target {
        &self.0
    }
}

impl From<Problem> for ProblemResponse {
    fn from(problem: Problem) -> Self {
        Self(problem)
    }
}

impl From<sqlx::Error> for ProblemResponse {
    fn from(err: sqlx::Error) -> Self {
        let (problem, known) = problem_for_sqlx(&err);
        if !known {
            log_sqlx_failure("management request failed", &err);
        }
        Self(problem)
    }
}

impl IntoResponse for ProblemResponse {
    fn into_response(self) -> Response {
        render_problem(&self.0)
    }
}

#[derive(Debug)]
pub enum AccessError {
    Problem(Problem),
    Database(sqlx::Error),
    Secret(SecretError),
    Unexpected(&'static str),
}

impl fmt::Display for AccessError {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        match self {
            Self::Problem(problem) => f.write_str(&problem.code),
            Self::Database(_) => f.write_str("database_error"),
            Self::Secret(_) => f.write_str("secret_error"),
            Self::Unexpected(kind) => f.write_str(kind),
        }
    }
}

impl std::error::Error for AccessError {}

impl From<Problem> for AccessError {
    fn from(problem: Problem) -> Self {
        Self::Problem(problem)
    }
}

impl From<ProblemResponse> for AccessError {
    fn from(response: ProblemResponse) -> Self {
        Self::Problem(response.0)
    }
}

impl From<sqlx::Error> for AccessError {
    fn from(err: sqlx::Error) -> Self {
        Self::Database(err)
    }
}

impl From<SecretError> for AccessError {
    fn from(err: SecretError) -> Self {
        Self::Secret(err)
    }
}

impl AccessError {
    pub fn problem_and_known(&self) -> (Problem, bool) {
        match self {
            Self::Problem(problem) => (problem.clone(), true),
            Self::Database(err) => problem_for_sqlx(err),
            Self::Secret(_) | Self::Unexpected(_) => (service_unavailable_problem(), false),
        }
    }

    pub fn into_problem(self) -> Problem {
        let (problem, known) = self.problem_and_known();
        if !known {
            self.log_failure("management request failed");
        }
        problem
    }

    pub fn log_failure(&self, message: &str) {
        match self {
            Self::Database(err) => log_sqlx_failure(message, err),
            Self::Secret(_) => {
                tracing::error!(
                    error_type = "olp_platform::secrets::SecretError",
                    "{message}"
                );
            }
            Self::Unexpected(error_type) => {
                tracing::error!(error_type, "{message}");
            }
            Self::Problem(_) => {}
        }
    }
}

impl IntoResponse for AccessError {
    fn into_response(self) -> Response {
        let problem = self.into_problem();
        render_problem(&problem)
    }
}

pub fn problem_for_sqlx(err: &sqlx::Error) -> (Problem, bool) {
    if matches!(err, sqlx::Error::RowNotFound) {
        return (Problem::not_found(), true);
    }
    if is_unique_violation(err, &[]) {
        return (
            Problem::fail(409, "already_exists", "This record already exists."),
            true,
        );
    }
    (service_unavailable_problem(), false)
}

pub fn log_sqlx_failure(message: &str, err: &sqlx::Error) {
    let error_type = sqlx_error_type(err);
    if let sqlx::Error::Database(db_err) = err
        && let Some(sqlstate) = db_err.code()
    {
        tracing::error!(error_type, sqlstate = %sqlstate, "{message}");
        return;
    }
    tracing::error!(error_type, "{message}");
}

fn sqlx_error_type(err: &sqlx::Error) -> &'static str {
    match err {
        sqlx::Error::Configuration(_) => "sqlx::Error::Configuration",
        sqlx::Error::InvalidArgument(_) => "sqlx::Error::InvalidArgument",
        sqlx::Error::Database(_) => "sqlx::Error::Database",
        sqlx::Error::Io(_) => "sqlx::Error::Io",
        sqlx::Error::Tls(_) => "sqlx::Error::Tls",
        sqlx::Error::Protocol(_) => "sqlx::Error::Protocol",
        sqlx::Error::RowNotFound => "sqlx::Error::RowNotFound",
        sqlx::Error::TypeNotFound { .. } => "sqlx::Error::TypeNotFound",
        sqlx::Error::ColumnIndexOutOfBounds { .. } => "sqlx::Error::ColumnIndexOutOfBounds",
        sqlx::Error::ColumnNotFound(_) => "sqlx::Error::ColumnNotFound",
        sqlx::Error::ColumnDecode { .. } => "sqlx::Error::ColumnDecode",
        sqlx::Error::Decode(_) => "sqlx::Error::Decode",
        sqlx::Error::Encode(_) => "sqlx::Error::Encode",
        sqlx::Error::AnyDriverError(_) => "sqlx::Error::AnyDriverError",
        sqlx::Error::PoolTimedOut => "sqlx::Error::PoolTimedOut",
        sqlx::Error::PoolClosed => "sqlx::Error::PoolClosed",
        sqlx::Error::WorkerCrashed => "sqlx::Error::WorkerCrashed",
        sqlx::Error::Migrate(_) => "sqlx::Error::Migrate",
        _ => "sqlx::Error",
    }
}

pub fn service_unavailable_problem() -> Problem {
    Problem::fail(
        503,
        "service_unavailable",
        "The operation could not be completed. Retry shortly.",
    )
}

#[derive(Serialize)]
struct ProblemFieldError<'a> {
    code: &'a str,
    message: &'a str,
}

#[derive(Serialize)]
struct ProblemWireBody<'a> {
    #[serde(rename = "type")]
    problem_type: String,
    title: &'a str,
    status: u16,
    detail: &'a str,
    #[serde(skip_serializing_if = "Option::is_none")]
    errors: Option<BTreeMap<&'a str, Vec<ProblemFieldError<'a>>>>,
}

pub fn render_problem(problem: &Problem) -> Response {
    let status = StatusCode::from_u16(problem.status).unwrap_or(StatusCode::INTERNAL_SERVER_ERROR);
    let title = status.canonical_reason().unwrap_or("");
    let errors = problem.field.as_deref().filter(|f| !f.is_empty()).map(|f| {
        BTreeMap::from([(
            f,
            vec![ProblemFieldError {
                code: &problem.code,
                message: &problem.detail,
            }],
        )])
    });
    let payload = ProblemWireBody {
        problem_type: format!("https://openllmproxy.dev/problems/{}", problem.code),
        title,
        status: problem.status,
        detail: &problem.detail,
        errors,
    };
    let mut bytes = serde_json::to_vec(&payload).unwrap_or_else(|_| b"{}".to_vec());
    bytes.push(b'\n');

    let mut response = (status, bytes).into_response();
    response.headers_mut().insert(
        header::CONTENT_TYPE,
        HeaderValue::from_static(PROBLEM_JSON_MEDIA_TYPE),
    );
    if problem.status == 429 {
        response
            .headers_mut()
            .insert(header::RETRY_AFTER, HeaderValue::from_static("60"));
    }
    response
}
