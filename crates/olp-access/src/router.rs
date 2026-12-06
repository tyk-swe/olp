use std::collections::{BTreeMap, BTreeSet};
use std::net::SocketAddr;
use std::sync::Arc;

use axum::Router;
use axum::extract::{ConnectInfo, DefaultBodyLimit, Request};
use axum::handler::Handler;
use axum::middleware::{self, Next};
use axum::response::{IntoResponse, Response};
use axum::routing::{MethodRouter, delete, get, patch, post, put};
use http::{HeaderValue, Method, StatusCode, header};
use olp_domain::problem::Problem;
use thiserror::Error;

use crate::audit::list_audit_handler;
use crate::authz::Principal;
use crate::contract::{ContractError, OPENAPI_DOCUMENT, Requirement, contract_requirements};
use crate::error::{render_problem, service_unavailable_problem};
use crate::http_guard::{
    BrowserPolicy, RequestMeta, RouteOptions, check_browser, management_bearer,
    presented_inference_key,
};
use crate::overview::overview_handler;
use crate::server::AccessServer;

pub const OPENAPI_ROUTE_PATTERN: &str = "GET /api/v1/openapi.json";
pub const OPENAPI_PATH: &str = "/api/v1/openapi.json";

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum RouteVisibility {
    Public,
    Secured,
}

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum CsrfPolicy {
    None,
    SessionRequired,
}

#[derive(Clone)]
pub struct RouteDecl {
    pub method: Method,
    pub path: String,
    pub visibility: RouteVisibility,
    pub csrf: CsrfPolicy,
    pub options: RouteOptions,
}

impl RouteDecl {
    pub fn secured(method: Method, path: impl Into<String>) -> Self {
        let csrf = if method == Method::GET {
            CsrfPolicy::None
        } else {
            CsrfPolicy::SessionRequired
        };
        Self {
            method,
            path: path.into(),
            visibility: RouteVisibility::Secured,
            csrf,
            options: RouteOptions::default(),
        }
    }

    pub fn public(method: Method, path: impl Into<String>) -> Self {
        Self {
            method,
            path: path.into(),
            visibility: RouteVisibility::Public,
            csrf: CsrfPolicy::None,
            options: RouteOptions::default(),
        }
    }

    pub fn declared(
        method: Method,
        path: impl Into<String>,
        visibility: RouteVisibility,
        csrf: CsrfPolicy,
    ) -> Self {
        Self {
            method,
            path: path.into(),
            visibility,
            csrf,
            options: RouteOptions::default(),
        }
    }

    pub fn with_csrf(mut self, csrf: CsrfPolicy) -> Self {
        self.csrf = csrf;
        self
    }

    pub fn with_options(mut self, options: RouteOptions) -> Self {
        self.options = options;
        self
    }
}

#[derive(Debug, Error, Clone, PartialEq, Eq)]
pub enum RouterError {
    #[error(transparent)]
    Contract(#[from] ContractError),
    #[error("management route {0} is not declared in the contract")]
    UndeclaredRoute(String),
    #[error("management route {0} is already registered")]
    DuplicateRoute(String),
    #[error(
        "management route {pattern} is registered with the wrong visibility (contract public={expected_public}, declared public={actual_public})"
    )]
    VisibilityMismatch {
        pattern: String,
        expected_public: bool,
        actual_public: bool,
    },
    #[error(
        "management route {pattern} CSRF policy mismatch (contract requires_csrf={expected}, declared={actual})"
    )]
    CsrfMismatch {
        pattern: String,
        expected: bool,
        actual: bool,
    },
    #[error("management route {0} has an invalid inference-key authenticator")]
    InvalidInferenceKeyAuth(String),
    #[error("unsupported management HTTP method {0}")]
    UnsupportedMethod(String),
    #[error("management router is missing {} contract operations", .0.len())]
    MissingContractRoutes(Vec<String>),
}

pub struct ManagementRouter<S = Arc<AccessServer>> {
    server: Arc<AccessServer>,
    inner: Router<S>,
    requirements: &'static BTreeMap<String, Requirement>,
    registered: BTreeSet<String>,
}

impl<S> ManagementRouter<S>
where
    S: Clone + Send + Sync + 'static,
{
    pub fn new(server: Arc<AccessServer>) -> Result<Self, RouterError> {
        let requirements = contract_requirements()?;
        let mut registered = BTreeSet::new();
        if requirements.contains_key(OPENAPI_ROUTE_PATTERN) {
            registered.insert(OPENAPI_ROUTE_PATTERN.to_owned());
        }
        let inner = Router::new().route(OPENAPI_PATH, get(openapi_document_handler));
        Ok(Self {
            server,
            inner,
            requirements,
            registered,
        })
    }

    pub fn route<H, T>(self, method: Method, path: &str, handler: H) -> Result<Self, RouterError>
    where
        H: Handler<T, S>,
        T: 'static,
    {
        let pattern = format!("{} {path}", method.as_str());
        let csrf = self
            .requirements
            .get(&pattern)
            .is_some_and(|req| req.requires_csrf);
        let decl = RouteDecl::secured(method, path).with_csrf(if csrf {
            CsrfPolicy::SessionRequired
        } else {
            CsrfPolicy::None
        });
        self.route_with(decl, handler)
    }

    pub fn public<H, T>(
        self,
        method: Method,
        path: &str,
        options: RouteOptions,
        handler: H,
    ) -> Result<Self, RouterError>
    where
        H: Handler<T, S>,
        T: 'static,
    {
        let decl = RouteDecl::public(method, path).with_options(options);
        self.route_with(decl, handler)
    }

    pub fn route_with<H, T>(mut self, decl: RouteDecl, handler: H) -> Result<Self, RouterError>
    where
        H: Handler<T, S>,
        T: 'static,
    {
        let pattern = format!("{} {}", decl.method.as_str(), decl.path);
        let requirement = self.validate_decl(&pattern, &decl)?;
        let method_router = build_method_router(&decl.method, handler)?;
        let server = Arc::clone(&self.server);
        let options = decl.options;
        let guarded = method_router
            .layer(DefaultBodyLimit::max(options.max_body))
            .layer(middleware::from_fn(move |req: Request, next: Next| {
                let server = Arc::clone(&server);
                let options = options.clone();
                let requirement = requirement.clone();
                async move { handle_guarded_request(server, options, requirement, req, next).await }
            }));
        self.inner = self.inner.route(&decl.path, guarded);
        self.registered.insert(pattern);
        Ok(self)
    }

    pub fn registered_patterns(&self) -> &BTreeSet<String> {
        &self.registered
    }

    pub fn missing_patterns(&self) -> Vec<String> {
        self.requirements
            .keys()
            .filter(|pattern| !self.registered.contains(*pattern))
            .cloned()
            .collect()
    }

    pub fn validate_complete(&self) -> Result<(), RouterError> {
        let missing = self.missing_patterns();
        if missing.is_empty() {
            Ok(())
        } else {
            Err(RouterError::MissingContractRoutes(missing))
        }
    }

    pub fn into_router(self, state: S) -> Router {
        self.inner
            .route("/api/v1/{*rest}", axum::routing::any(operation_not_found))
            .route("/api/v1/", axum::routing::any(operation_not_found))
            .with_state(state)
    }

    fn validate_decl(&self, pattern: &str, decl: &RouteDecl) -> Result<Requirement, RouterError> {
        let Some(requirement) = self.requirements.get(pattern) else {
            return Err(RouterError::UndeclaredRoute(pattern.to_owned()));
        };
        if self.registered.contains(pattern) {
            return Err(RouterError::DuplicateRoute(pattern.to_owned()));
        }
        let declared_public = decl.visibility == RouteVisibility::Public;
        if requirement.public != declared_public {
            return Err(RouterError::VisibilityMismatch {
                pattern: pattern.to_owned(),
                expected_public: requirement.public,
                actual_public: declared_public,
            });
        }
        let declared_csrf = decl.csrf == CsrfPolicy::SessionRequired;
        if requirement.requires_csrf != declared_csrf {
            return Err(RouterError::CsrfMismatch {
                pattern: pattern.to_owned(),
                expected: requirement.requires_csrf,
                actual: declared_csrf,
            });
        }
        let key_alternative = requirement.allows_inference_key();
        let has_key_auth = decl.options.key_auth.is_some();
        if key_alternative != has_key_auth || (key_alternative && decl.method != Method::GET) {
            return Err(RouterError::InvalidInferenceKeyAuth(pattern.to_owned()));
        }
        Ok(requirement.clone())
    }
}

impl ManagementRouter<Arc<AccessServer>> {
    pub fn mount_builtins(self) -> Result<Self, RouterError> {
        self.route(Method::GET, "/api/v1/audit", list_audit_handler)?
            .route(Method::GET, "/api/v1/overview", overview_handler)
    }

    pub fn into_access_router(self) -> Router {
        let state = Arc::clone(&self.server);
        self.into_router(state)
    }
}

fn build_method_router<H, T, S>(method: &Method, handler: H) -> Result<MethodRouter<S>, RouterError>
where
    H: Handler<T, S>,
    T: 'static,
    S: Clone + Send + Sync + 'static,
{
    match *method {
        Method::GET => Ok(get(handler)),
        Method::POST => Ok(post(handler)),
        Method::PUT => Ok(put(handler)),
        Method::DELETE => Ok(delete(handler)),
        Method::PATCH => Ok(patch(handler)),
        _ => Err(RouterError::UnsupportedMethod(method.as_str().to_owned())),
    }
}

async fn handle_guarded_request(
    server: Arc<AccessServer>,
    options: RouteOptions,
    requirement: Requirement,
    mut req: Request,
    next: Next,
) -> Response {
    let response = run_guarded_pipeline(&server, &options, &requirement, &mut req, next).await;
    with_no_store(response)
}

async fn run_guarded_pipeline(
    server: &AccessServer,
    options: &RouteOptions,
    requirement: &Requirement,
    req: &mut Request,
    next: Next,
) -> Response {
    let peer = req
        .extensions()
        .get::<ConnectInfo<SocketAddr>>()
        .map(|ci| ci.0);
    let client_ip = server.resolve_client_ip(req.headers(), peer);
    if management_bearer(req.headers()).is_none()
        && options.browser != BrowserPolicy::AnyOrigin
        && let Err(problem) = check_browser(
            req.method(),
            req.headers(),
            server.origin(),
            options.browser,
        )
    {
        return render_problem(&problem);
    }
    if !requirement.public {
        match authenticate_and_admit(server, options, requirement, req.method(), req.headers())
            .await
        {
            Ok(principal) => {
                req.extensions_mut().insert(principal);
            }
            Err(response) => return response,
        }
    }
    let meta = RequestMeta {
        method: req.method().clone(),
        path: req.uri().path().to_owned(),
        headers: req.headers().clone(),
        client_ip,
        requirement: (!requirement.public).then(|| requirement.clone()),
    };
    req.extensions_mut().insert(meta);
    let request = std::mem::replace(req, Request::new(axum::body::Body::empty()));
    match tokio::time::timeout(options.timeout, next.run(request)).await {
        Ok(response) => response,
        Err(_) => render_problem(&service_unavailable_problem()),
    }
}

async fn authenticate_and_admit(
    server: &AccessServer,
    options: &RouteOptions,
    requirement: &Requirement,
    method: &Method,
    headers: &http::HeaderMap,
) -> Result<Principal, Response> {
    if let Some(key_auth) = &options.key_auth
        && presented_inference_key(headers)
    {
        let authority = key_auth(headers)
            .await
            .map_err(IntoResponse::into_response)?;
        let principal = Principal::from_key(authority);
        requirement
            .admits(&principal)
            .map_err(|p| render_problem(&p))?;
        return Ok(principal);
    }
    let principal = server
        .authenticate_pool(method, headers)
        .await
        .map_err(IntoResponse::into_response)?;
    requirement
        .admits(&principal)
        .map_err(|p| render_problem(&p))?;
    Ok(principal)
}

fn with_no_store(mut response: Response) -> Response {
    response
        .headers_mut()
        .insert(header::CACHE_CONTROL, HeaderValue::from_static("no-store"));
    response
}

async fn openapi_document_handler() -> Response {
    let mut response = (StatusCode::OK, OPENAPI_DOCUMENT).into_response();
    let headers = response.headers_mut();
    headers.insert(
        header::CONTENT_TYPE,
        HeaderValue::from_static("application/json"),
    );
    headers.insert(header::CACHE_CONTROL, HeaderValue::from_static("no-cache"));
    response
}

async fn operation_not_found() -> Response {
    let problem = Problem::fail(
        404,
        "operation_not_found",
        "The requested management operation does not exist.",
    );
    with_no_store(render_problem(&problem))
}
