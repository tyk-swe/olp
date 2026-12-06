use std::collections::BTreeMap;
use std::sync::Arc;

use axum::Router;
use axum::http::{HeaderMap, StatusCode};
use axum::response::{IntoResponse, Response};
use axum::routing::{get, post};
use chrono::Utc;
use ipnet::IpNet;
use olp_domain::authority::Authority;
use olp_domain::ids;
use olp_routing::{McpToolsetTool, View};
use olp_runtime::Release;
use serde::Serialize;

use crate::auth::{
    AuthError, BoxFuture, ConsumerAuth, GrantHandoff, PersonalGrantBinding, authenticate_request,
    header_end_user_digest,
};
use crate::mcp::executor::McpExecutor;
use crate::mcp::rest::{
    call_tool_handler, list_tools_handler, simulate_tool_handler, start_grant_enrollment_handler,
};
pub(crate) use crate::mcp::server_errors::{
    ExecutionSelection, call_id_failure, err_authority_unavailable, err_ledger,
    err_tool_definition_changed, err_tool_not_found, err_toolset_not_found, normalized_arguments,
    tool_lookup_failure,
};
pub use crate::mcp::server_errors::{ResolvedToolset, ToolLookup};
use crate::mcp::sessions::{Certification, SessionStore};
use crate::mcp::streamable::{
    serve_streamable_delete, serve_streamable_get, serve_streamable_http,
};
use crate::mcp::upstream::MAX_UPSTREAM_BODY_BYTES;

pub const MAX_CALL_BODY_BYTES: usize = MAX_UPSTREAM_BODY_BYTES;

pub trait McpRuntime: ConsumerAuth {
    fn release(&self) -> Option<Arc<Release>>;

    fn authorize_agent_resource(
        &self,
        authority: &Authority,
        scope: &str,
        id: &str,
        revision: &str,
        project: &str,
    ) -> Result<(), AuthError>;

    fn authorize_mcp_tool(
        &self,
        authority: &Authority,
        id: &str,
        revision: &str,
        project: &str,
        server: &str,
        server_revision: &str,
    ) -> Result<(), AuthError>;
}

pub trait McpGrantEnrollment: Send + Sync {
    fn start(
        &self,
        binding: PersonalGrantBinding,
    ) -> BoxFuture<'_, Result<GrantHandoff, AuthError>>;
}

pub struct McpServerOptions {
    pub runtime: Arc<dyn McpRuntime>,
    pub executor: Option<Arc<McpExecutor>>,
    pub grants: Option<Arc<dyn McpGrantEnrollment>>,
    pub sessions: Option<Arc<dyn SessionStore>>,
    pub trusted_proxies: Vec<IpNet>,
}

pub struct McpServer {
    pub(crate) runtime: Arc<dyn McpRuntime>,
    pub(crate) executor: Option<Arc<McpExecutor>>,
    pub(crate) grants: Option<Arc<dyn McpGrantEnrollment>>,
    pub(crate) sessions: Option<Arc<dyn SessionStore>>,
    pub(crate) trusted_proxies: Vec<IpNet>,
}

impl McpServer {
    pub fn new(options: McpServerOptions) -> Arc<Self> {
        Arc::new(Self {
            runtime: options.runtime,
            executor: options.executor,
            grants: options.grants,
            sessions: options.sessions,
            trusted_proxies: options.trusted_proxies,
        })
    }

    pub fn router(self: Arc<Self>) -> Router {
        Router::new()
            .route(
                "/v1/mcp/servers/{server_id}/grant-enrollments",
                post(start_grant_enrollment_handler),
            )
            .route("/v1/mcp/tools", get(list_tools_handler))
            .route("/v1/mcp/tools/simulate", post(simulate_tool_handler))
            .route("/v1/mcp/tools/call", post(call_tool_handler))
            .route(
                "/mcp",
                post(serve_streamable_http)
                    .get(serve_streamable_get)
                    .delete(serve_streamable_delete),
            )
            .route(
                "/mcp/",
                post(serve_streamable_http)
                    .get(serve_streamable_get)
                    .delete(serve_streamable_delete),
            )
            .with_state(self)
    }

    pub(crate) async fn authenticate(
        &self,
        headers: &HeaderMap,
        reauth_delegation: bool,
    ) -> Result<Authority, ApiError> {
        let mut authority = authenticate_request(
            self.runtime.as_ref(),
            headers,
            None,
            "tools",
            &self.trusted_proxies,
            reauth_delegation,
            Utc::now(),
        )
        .await
        .map_err(|f| {
            let kind = match f.status {
                StatusCode::UNAUTHORIZED => "authentication_error",
                StatusCode::FORBIDDEN => "permission_error",
                _ => "api_error",
            };
            ApiError::new(f.status, f.code, kind, f.message)
        })?;
        if authority.project_id.is_none() {
            return Err(ApiError::new(
                StatusCode::FORBIDDEN,
                "permission_denied",
                "permission_error",
                "This API key does not have the tools scope for a project.",
            ));
        }
        self.identify_end_user(headers, &mut authority)?;
        Ok(authority)
    }

    fn identify_end_user(
        &self,
        headers: &HeaderMap,
        authority: &mut Authority,
    ) -> Result<(), ApiError> {
        if authority.task_capability.is_some()
            || (authority.workload_issuer_id.is_some() && !authority.end_user_digest.is_empty())
        {
            return Ok(());
        }
        if authority.policy.end_user_source.is_none() {
            if authority.project_end_user_policy.is_some()
                || authority.policy.end_user_policy.is_some()
            {
                return Err(ApiError::new(
                    StatusCode::BAD_REQUEST,
                    "end_user_source_required",
                    "invalid_request_error",
                    "This key must configure an end-user identifier source before using an end-user policy.",
                ));
            }
            return Ok(());
        }
        let digest =
            header_end_user_digest(self.runtime.as_ref(), headers, authority).map_err(|f| {
                let kind = if f.status == StatusCode::BAD_REQUEST {
                    "invalid_request_error"
                } else {
                    "api_error"
                };
                ApiError::new(f.status, f.code, kind, f.message)
            })?;
        authority.end_user_digest = digest;
        Ok(())
    }

    pub(crate) fn snapshot(&self) -> Result<(Arc<Release>, View), ApiError> {
        let Some(release) = self.runtime.release() else {
            return Err(err_authority_unavailable());
        };
        Ok((Arc::clone(&release), release.snapshot()))
    }

    pub(crate) fn drift_scoped(&self, authority: &Authority, resolved: &ResolvedToolset) -> bool {
        let Some(project_id) = authority.project_id.as_deref() else {
            return false;
        };
        !resolved.drifted.is_empty()
            && resolved.missing.is_empty()
            && self
                .runtime
                .authorize_mcp_tool(
                    authority,
                    &resolved.id,
                    &resolved.revision_id,
                    project_id,
                    "",
                    "",
                )
                .is_ok()
    }

    pub(crate) fn resolve_toolset(
        &self,
        authority: &Authority,
        snapshot: &View,
        toolset_id: &str,
    ) -> Result<ResolvedToolset, ApiError> {
        let Some(project_id) = authority.project_id.as_deref() else {
            return Err(err_toolset_not_found());
        };
        if !ids::valid(toolset_id) {
            return Err(err_toolset_not_found());
        }
        let Some(revision_id) = current_toolset_revision(snapshot, toolset_id, project_id) else {
            return Err(err_toolset_not_found());
        };
        if let Err(err) = self.runtime.authorize_agent_resource(
            authority,
            "tools",
            toolset_id,
            &revision_id,
            project_id,
        ) {
            if err == AuthError::StaleAuthority {
                return Err(ApiError::new(
                    StatusCode::SERVICE_UNAVAILABLE,
                    "authority_unavailable",
                    "api_error",
                    "Key authority is unavailable; retry shortly.",
                ));
            }
            let Some(resolution) = snapshot.mcp_toolset(&revision_id) else {
                return Err(err_toolset_not_found());
            };
            let resolved = ResolvedToolset::from_resolution(toolset_id, &revision_id, resolution);
            if !self.drift_scoped(authority, &resolved) {
                return Err(err_toolset_not_found());
            }
            if resolved.tools.is_empty() {
                return Err(err_tool_definition_changed());
            }
            return Ok(resolved);
        }
        let Some(resolution) = snapshot.mcp_toolset(&revision_id) else {
            return Err(err_toolset_not_found());
        };
        Ok(ResolvedToolset::from_resolution(
            toolset_id,
            &revision_id,
            resolution,
        ))
    }

    pub(crate) async fn certify_toolset_servers(
        &self,
        authority: &Authority,
        resolved: &ResolvedToolset,
        bearer_assertion: &str,
    ) -> BTreeMap<String, Certification> {
        let mut reps: BTreeMap<String, McpToolsetTool> = BTreeMap::new();
        for tool in &resolved.tools {
            reps.entry(tool.server_id.clone())
                .or_insert_with(|| tool.clone());
        }
        let mut out = BTreeMap::new();
        let Some(executor) = self.executor.as_ref() else {
            for id in reps.keys() {
                out.insert(id.clone(), Certification::Invalid);
            }
            return out;
        };
        for (server_id, tool) in reps {
            let state = executor
                .certify_server(authority, &tool, bearer_assertion)
                .await;
            out.insert(server_id, state);
        }
        out
    }
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct ApiError {
    pub status: StatusCode,
    pub code: String,
    pub kind: String,
    pub message: String,
}

impl ApiError {
    pub fn new(
        status: StatusCode,
        code: impl Into<String>,
        kind: impl Into<String>,
        message: impl Into<String>,
    ) -> Self {
        Self {
            status,
            code: code.into(),
            kind: kind.into(),
            message: message.into(),
        }
    }

    pub fn into_response(self) -> Response {
        #[derive(Serialize)]
        struct Body<'a> {
            error: Inner<'a>,
        }
        #[derive(Serialize)]
        struct Inner<'a> {
            message: &'a str,
            #[serde(rename = "type")]
            kind: &'a str,
            code: &'a str,
        }
        json_response(
            self.status,
            &Body {
                error: Inner {
                    message: &self.message,
                    kind: &self.kind,
                    code: &self.code,
                },
            },
        )
    }
}

pub(crate) fn json_response<T: Serialize>(status: StatusCode, body: &T) -> Response {
    let encoded = serde_json::to_vec(body).unwrap_or_else(|_| b"{}".to_vec());
    (
        status,
        [(http::header::CONTENT_TYPE, "application/json")],
        encoded,
    )
        .into_response()
}

pub fn release_id_for(release: &Release, snapshot: &View) -> String {
    if ids::valid(&release.id) {
        release.id.clone()
    } else {
        snapshot.generation().id.clone()
    }
}

pub fn current_toolset_revision(
    snapshot: &View,
    toolset_id: &str,
    project: &str,
) -> Option<String> {
    snapshot.agent_publications().iter().find_map(|rev| {
        (rev.publication_id == toolset_id
            && rev.kind == "toolset"
            && rev.project_id == project
            && rev.current)
            .then(|| rev.id.clone())
    })
}
