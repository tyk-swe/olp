use std::net::{IpAddr, SocketAddr};
use std::sync::Arc;

use axum::Router;
use axum::body::Body;
use axum::extract::{ConnectInfo, Path, State};
use axum::http::{Extensions, HeaderMap, HeaderValue, StatusCode, header};
use axum::response::{IntoResponse, Response};
use axum::routing::{get, post};
use chrono::Utc;
use ipnet::IpNet;
use olp_domain::agent::{Definition as AgentDefinition, Revision as AgentRevision};
use olp_domain::authority::Authority;
use olp_runtime::Release;
use serde::Serialize;

use crate::auth::{
    BoxFuture, ConsumerAuth, GrantHandoff, authenticate_request, header_end_user_digest,
};

use super::executor::{AgentExecutor, CallRevalidator};
use super::peers::Peers;
use super::protocol::supported_protocol;
use super::server_rpc::handle_rpc;

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum A2aAuthzError {
    StaleAuthority,
    Denied,
}

pub trait A2aRuntime: ConsumerAuth {
    fn release(&self) -> Option<Arc<Release>>;

    fn authorize_agent_resource(
        &self,
        authority: &Authority,
        scope: &str,
        publication_id: &str,
        revision_id: &str,
        project_id: &str,
    ) -> Result<(), A2aAuthzError>;
}

pub trait A2aEnrollment: Send + Sync {
    fn start_agent<'a>(
        &'a self,
        authority: &'a Authority,
        publication_id: &'a str,
        definition: &'a AgentDefinition,
    ) -> BoxFuture<'a, Result<GrantHandoff, String>>;
}

pub struct A2aServerOptions {
    pub runtime: Option<Arc<dyn A2aRuntime>>,
    pub executor: Arc<AgentExecutor>,
    pub peers: Arc<dyn Peers>,
    pub grants: Option<Arc<dyn A2aEnrollment>>,
    pub trusted_proxies: Vec<IpNet>,
    pub public_origin: String,
}

pub struct A2aServer {
    pub(crate) runtime: Option<Arc<dyn A2aRuntime>>,
    pub(crate) executor: Arc<AgentExecutor>,
    pub(crate) peers: Arc<dyn Peers>,
    pub(crate) grants: Option<Arc<dyn A2aEnrollment>>,
    pub(crate) trusted_proxies: Vec<IpNet>,
    pub(crate) public_origin: String,
}

impl A2aServer {
    pub fn new(options: A2aServerOptions) -> Self {
        Self {
            runtime: options.runtime,
            executor: options.executor,
            peers: options.peers,
            grants: options.grants,
            trusted_proxies: options.trusted_proxies,
            public_origin: options.public_origin,
        }
    }

    pub fn router(self: Arc<Self>) -> Router {
        Router::new()
            .route(
                "/a2a/{agent}/.well-known/agent-card.json",
                get(handle_get_card),
            )
            .route(
                "/a2a/{agent}/grant-enrollments",
                post(handle_grant_enrollment),
            )
            .route("/a2a/{agent}", post(handle_rpc))
            .with_state(self)
    }

    pub(crate) async fn resolve(
        &self,
        agent_id: &str,
        headers: &HeaderMap,
        remote_ip: Option<IpAddr>,
    ) -> Result<(Authority, AgentRevision, Arc<Release>), StatusCode> {
        let Some(runtime) = self.runtime.as_ref() else {
            return Err(StatusCode::SERVICE_UNAVAILABLE);
        };
        let mut authority = authenticate_request(
            &**runtime,
            headers,
            remote_ip,
            "agents",
            &self.trusted_proxies,
            false,
            Utc::now(),
        )
        .await
        .map_err(|failure| failure.status)?;
        if authority.end_user_digest.is_empty() {
            if authority.policy.end_user_source.is_none() {
                if authority.project_end_user_policy.is_some()
                    || authority.policy.end_user_policy.is_some()
                {
                    return Err(StatusCode::BAD_REQUEST);
                }
            } else {
                let digest = header_end_user_digest(&**runtime, headers, &authority)
                    .map_err(|failure| failure.status)?;
                authority.end_user_digest = digest;
            }
        }
        if !authority.allows_end_user(&authority.end_user_digest) {
            return Err(StatusCode::FORBIDDEN);
        }
        let Some(project_id) = authority.project_id.as_deref() else {
            return Err(StatusCode::NOT_FOUND);
        };
        let Some(current) = runtime.release() else {
            return Err(StatusCode::SERVICE_UNAVAILABLE);
        };
        for revision in current.routing().agent_publications() {
            let matches = revision.publication_id == agent_id
                && revision.kind == "agent"
                && revision.project_id == project_id
                && revision.current
                && revision
                    .definition
                    .agent
                    .as_ref()
                    .is_some_and(|def| supported_protocol(&def.protocol));
            if !matches {
                continue;
            }
            match runtime.authorize_agent_resource(
                &authority,
                "agents",
                &revision.publication_id,
                &revision.id,
                &revision.project_id,
            ) {
                Ok(()) => return Ok((authority, revision.clone(), current)),
                Err(A2aAuthzError::StaleAuthority) => {
                    return Err(StatusCode::SERVICE_UNAVAILABLE);
                }
                Err(A2aAuthzError::Denied) => return Err(StatusCode::NOT_FOUND),
            }
        }
        Err(StatusCode::NOT_FOUND)
    }
}

pub(crate) struct StreamRevalidator {
    pub(crate) runtime: Arc<dyn A2aRuntime>,
    pub(crate) headers: HeaderMap,
    pub(crate) remote_ip: Option<IpAddr>,
    pub(crate) trusted_proxies: Vec<IpNet>,
    pub(crate) authority: Authority,
}

impl CallRevalidator for StreamRevalidator {
    fn is_authorized<'a>(&'a self, revision: &'a AgentRevision) -> BoxFuture<'a, bool> {
        Box::pin(async move {
            let Ok(current) = authenticate_request(
                &*self.runtime,
                &self.headers,
                self.remote_ip,
                "agents",
                &self.trusted_proxies,
                true,
                Utc::now(),
            )
            .await
            else {
                return false;
            };
            current.id == self.authority.id
                && current.delegation_agent_id == self.authority.delegation_agent_id
                && current.delegation_pair_digest == self.authority.delegation_pair_digest
                && current.delegation_token_digest == self.authority.delegation_token_digest
                && self
                    .runtime
                    .authorize_agent_resource(
                        &current,
                        "agents",
                        &revision.publication_id,
                        &revision.id,
                        &revision.project_id,
                    )
                    .is_ok()
        })
    }
}

pub(crate) fn remote_ip_from(extensions: &Extensions) -> Option<IpAddr> {
    extensions
        .get::<ConnectInfo<SocketAddr>>()
        .map(|info| info.0.ip())
}

async fn handle_get_card(
    State(server): State<Arc<A2aServer>>,
    Path(agent_id): Path<String>,
    headers: HeaderMap,
    extensions: Extensions,
) -> Response {
    let (_, revision, _) = match server
        .resolve(&agent_id, &headers, remote_ip_from(&extensions))
        .await
    {
        Ok(res) => res,
        Err(status) => return status_error(status),
    };
    let Some(agent_def) = revision.definition.agent.as_ref() else {
        return json_error(
            StatusCode::BAD_GATEWAY,
            "agent_card_unavailable",
            "Agent card unavailable",
        );
    };
    let Ok(original) = server.peers.card(agent_def).await else {
        return json_error(
            StatusCode::BAD_GATEWAY,
            "agent_card_unavailable",
            "Agent card unavailable",
        );
    };
    let card = original.public_card(&server.public_origin, &revision.publication_id);
    let Ok(body) = serde_json::to_vec(&card) else {
        return status_error(StatusCode::INTERNAL_SERVER_ERROR);
    };
    Response::builder()
        .status(StatusCode::OK)
        .header(header::CONTENT_TYPE, "application/a2a+json")
        .header(header::CACHE_CONTROL, "no-store")
        .body(Body::from(body))
        .unwrap_or_else(|_| StatusCode::INTERNAL_SERVER_ERROR.into_response())
}

async fn handle_grant_enrollment(
    State(server): State<Arc<A2aServer>>,
    Path(agent_id): Path<String>,
    headers: HeaderMap,
    extensions: Extensions,
) -> Response {
    let (authority, revision, _) = match server
        .resolve(&agent_id, &headers, remote_ip_from(&extensions))
        .await
    {
        Ok(res) => res,
        Err(status) => return status_error(status),
    };
    if authority.workload_issuer_id.is_none() || authority.end_user_digest.is_empty() {
        return json_error(
            StatusCode::FORBIDDEN,
            "verified_individual_required",
            "A verified workload identity with an end user is required",
        );
    }
    let Some(grants) = server.grants.as_ref() else {
        return json_error(
            StatusCode::SERVICE_UNAVAILABLE,
            "grant_store_unavailable",
            "Grant enrollment unavailable",
        );
    };
    let Some(agent_def) = revision.definition.agent.as_ref() else {
        return json_error(
            StatusCode::BAD_REQUEST,
            "oauth_not_configured",
            "Agent OAuth is not configured",
        );
    };
    let Some(oauth) = agent_def.oauth.as_ref() else {
        return json_error(
            StatusCode::BAD_REQUEST,
            "oauth_not_configured",
            "Agent OAuth is not configured",
        );
    };
    if oauth.entra_obo.is_some() {
        return json_error(
            StatusCode::BAD_REQUEST,
            "entra_obo_uses_assertion",
            "Entra authorization uses a verified workload assertion",
        );
    }
    let Ok(handoff) = grants
        .start_agent(&authority, &revision.publication_id, agent_def)
        .await
    else {
        return json_error(
            StatusCode::CONFLICT,
            "grant_binding_changed",
            "Agent changed; start enrollment again",
        );
    };
    let Ok(body) = serde_json::to_vec(&handoff) else {
        return status_error(StatusCode::INTERNAL_SERVER_ERROR);
    };
    Response::builder()
        .status(StatusCode::CREATED)
        .header(header::CONTENT_TYPE, "application/json")
        .header(header::CACHE_CONTROL, "no-store")
        .body(Body::from(body))
        .unwrap_or_else(|_| StatusCode::INTERNAL_SERVER_ERROR.into_response())
}

pub(crate) fn status_error(status: StatusCode) -> Response {
    let reason = status.canonical_reason().unwrap_or("Error");
    let code = reason.to_ascii_lowercase().replace(' ', "_");
    json_error(status, &code, reason)
}

pub(crate) fn json_error(status: StatusCode, code: &str, message: &str) -> Response {
    #[derive(Serialize)]
    struct Envelope<'a> {
        error: Inner<'a>,
    }
    #[derive(Serialize)]
    struct Inner<'a> {
        code: &'a str,
        message: &'a str,
    }
    let body = serde_json::to_vec(&Envelope {
        error: Inner { code, message },
    })
    .unwrap_or_default();
    let mut res = Response::new(Body::from(body));
    *res.status_mut() = status;
    res.headers_mut().insert(
        header::CONTENT_TYPE,
        HeaderValue::from_static("application/json"),
    );
    res.headers_mut()
        .insert(header::CACHE_CONTROL, HeaderValue::from_static("no-store"));
    res
}
