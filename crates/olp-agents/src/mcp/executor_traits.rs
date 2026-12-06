use std::sync::Arc;
use std::time::Duration;

use olp_domain::authority::Authority;
use olp_limits::{
    Lease, Limiter, LimitsError, RateLimits, Request as AdmissionRequest, budget_group_lookup,
};
use olp_routing::{McpToolsetTool, effective_tool_limits};
use sha2::{Digest, Sha256};

use crate::auth::{AuthError, BoxFuture, UserAssertion};
use crate::mcp::accounting::{IdentityDecision, IdentityHook, IdentityOutcome, Reservation};
use crate::mcp::outcome::{Failure, Receipt};
use crate::mcp::sessions::Certification;
use crate::mcp::upstream::{Upstream, certify_catalog};

pub const DEFAULT_CALL_TIMEOUT: Duration = Duration::from_secs(30);
pub const INITIALIZE_CERTIFY_TIMEOUT: Duration = Duration::from_secs(10);
const TOOL_RATE_LEASE_TTL: Duration = Duration::from_secs(150);

pub trait RateLease: Send + Sync {
    fn settle(&self) -> BoxFuture<'_, Result<(), LimitsError>>;
    fn refund(&self) -> BoxFuture<'_, Result<(), LimitsError>>;
}

impl RateLease for Lease {
    fn settle(&self) -> BoxFuture<'_, Result<(), LimitsError>> {
        Box::pin(async move { Lease::settle(self, None).await })
    }

    fn refund(&self) -> BoxFuture<'_, Result<(), LimitsError>> {
        Box::pin(async move { Lease::refund(self).await })
    }
}

pub trait McpRateLimiter: Send + Sync {
    fn reserve<'a>(
        &'a self,
        request: &'a AdmissionRequest,
    ) -> BoxFuture<'a, Result<Option<Box<dyn RateLease>>, LimitsError>>;
}

impl McpRateLimiter for Arc<Limiter> {
    fn reserve<'a>(
        &'a self,
        request: &'a AdmissionRequest,
    ) -> BoxFuture<'a, Result<Option<Box<dyn RateLease>>, LimitsError>> {
        Box::pin(async move {
            let lease = Limiter::reserve(self, request).await?;
            Ok(Some(Box::new(lease) as Box<dyn RateLease>))
        })
    }
}

pub trait ToolAuthority: Send + Sync {
    fn authorize_mcp_tool(
        &self,
        authority: &Authority,
        toolset_id: &str,
        revision_id: &str,
        project_id: &str,
        server_id: &str,
        server_revision_id: &str,
    ) -> Result<(), AuthError>;

    fn admit_task_capability_attempt<'a>(
        &'a self,
        authority: &'a Authority,
        scope: &'a str,
        toolset_id: &'a str,
        revision_id: &'a str,
        project_id: Option<&'a str>,
        dispatch_id: &'a str,
    ) -> BoxFuture<'a, Result<(), AuthError>>;

    fn verify_entra_user<'a>(
        &'a self,
        assertion: &'a str,
        authority: &'a Authority,
        issuer: &'a str,
        client_id: &'a str,
    ) -> BoxFuture<'a, Result<UserAssertion, AuthError>>;
}

pub trait McpGrantResolver: Send + Sync {
    fn resolve<'a>(
        &'a self,
        authority: &'a Authority,
        tool: &'a McpToolsetTool,
    ) -> BoxFuture<'a, Result<Vec<u8>, AuthError>>;

    fn resolve_entra<'a>(
        &'a self,
        authority: &'a Authority,
        tool: &'a McpToolsetTool,
        assertion: &'a UserAssertion,
    ) -> BoxFuture<'a, Result<Vec<u8>, AuthError>>;

    fn delegate<'a>(
        &'a self,
        authority: &'a Authority,
        tool: &'a McpToolsetTool,
    ) -> BoxFuture<'a, Result<Vec<u8>, AuthError>>;

    fn check_grant<'a>(
        &'a self,
        authority: &'a Authority,
        tool: &'a McpToolsetTool,
    ) -> BoxFuture<'a, Result<(), AuthError>>;
}

pub trait CredentialLoader: Send + Sync {
    fn load<'a>(&'a self, credential_id: &'a str) -> BoxFuture<'a, Result<Vec<u8>, AuthError>>;
}

pub async fn certify_transport(
    peer: &dyn Upstream,
    credential: &[u8],
    pinned_digest: &str,
) -> Certification {
    match certify_catalog(peer, credential).await {
        Ok(catalog) if catalog.digest == pinned_digest => Certification::Certified,
        Ok(_) => Certification::Drifted,
        Err(_) => Certification::Invalid,
    }
}

pub fn tool_per_key_lookup(authority: &Authority, server_id: &str) -> String {
    let payload = format!("{}\0{server_id}", authority.limits_lookup());
    let sum = Sha256::digest(payload.as_bytes());
    format!("tk_{}", hex::encode(&sum[..16]))
}

pub fn tool_per_server_lookup(server_id: &str) -> String {
    format!("ts_{}", server_id.replace('-', ""))
}

pub fn tool_rate_requests(
    authority: &Authority,
    tool: &McpToolsetTool,
    run_id: &str,
) -> Vec<AdmissionRequest> {
    let effective = effective_tool_limits(
        tool.calls_per_minute,
        tool.max_concurrency,
        tool.per_key_calls_per_minute,
        tool.per_key_max_concurrency,
    );
    let make_req = |lookup: String, rpm: Option<i64>, conc: Option<i64>| AdmissionRequest {
        lookup,
        lease_ttl: TOOL_RATE_LEASE_TTL,
        rate: RateLimits {
            requests_per_minute: rpm,
            max_concurrency: conc,
            ..RateLimits::default()
        },
        cost: None,
        membership: None,
    };
    let mut reqs = vec![
        make_req(
            tool_per_key_lookup(authority, &tool.server_id),
            Some(effective.per_key_calls_per_minute),
            Some(effective.per_key_max_concurrency),
        ),
        make_req(
            tool_per_server_lookup(&tool.server_id),
            Some(effective.calls_per_minute),
            Some(effective.max_concurrency),
        ),
    ];
    if !run_id.is_empty() {
        return reqs;
    }
    reqs.push(make_req(
        authority.limits_lookup().to_owned(),
        authority.policy.requests_per_minute,
        authority.policy.max_concurrency,
    ));
    if let Some(group_id) = &authority.budget_group_id {
        reqs.push(make_req(
            budget_group_lookup(group_id),
            authority.budget_group_rpm,
            authority.budget_group_concurrency,
        ));
    }
    if let Some(agent) = &authority.delegation_agent_limits {
        reqs.push(make_req(
            agent.lookup_id.clone(),
            agent.limits.requests_per_minute,
            agent.limits.max_concurrency,
        ));
    }
    reqs
}

pub(crate) async fn finish_leases(leases: &[Box<dyn RateLease>], dispatched: bool) {
    for lease in leases {
        let first = if dispatched {
            lease.settle().await
        } else {
            lease.refund().await
        };
        if first.is_err() {
            let _ = if dispatched {
                lease.settle().await
            } else {
                lease.refund().await
            };
        }
    }
}

pub fn tool_identity_decisions(
    tool: &McpToolsetTool,
    failure: Option<&Failure>,
) -> Vec<IdentityDecision> {
    let hook = |configured: bool, denied: bool| {
        if !configured {
            IdentityOutcome::NotConfigured
        } else if denied {
            IdentityOutcome::Denied
        } else {
            IdentityOutcome::Passed
        }
    };
    let mut decisions = vec![
        IdentityDecision {
            hook: IdentityHook::RegisteredServer,
            outcome: hook(
                true,
                failure.is_some_and(|f| {
                    f.code == "permission_denied" || f.code == "authority_unavailable"
                }),
            ),
        },
        IdentityDecision {
            hook: IdentityHook::UserPermission,
            outcome: hook(
                tool.oauth.is_some(),
                failure.is_some_and(|f| f.code == "user_grant_required"),
            ),
        },
        IdentityDecision {
            hook: IdentityHook::DelegatedSigning,
            outcome: hook(tool.delegation.is_some(), failure.is_some()),
        },
    ];
    if tool.oauth.as_ref().is_some_and(|o| o.entra_obo.is_some()) {
        decisions.push(IdentityDecision {
            hook: IdentityHook::EntraObo,
            outcome: hook(true, failure.is_some()),
        });
    }
    decisions
}

pub(crate) fn receipt_of(reservation: &Reservation) -> Receipt {
    Receipt {
        attempt_id: reservation.attempt_id.clone(),
        dispatch_id: reservation.dispatch_id.clone(),
    }
}

pub fn digest_bytes(raw: &[u8]) -> String {
    hex::encode(Sha256::digest(raw))
}
