use std::sync::Arc;
use std::time::Duration;

use chrono::Utc;
use olp_limits::LimitsError;
use olp_platform::secrets::{AuthKey, DigestPurpose};
use olp_routing::McpToolsetTool;
use olp_runtime::Release;

use crate::a2a::runs::WorkflowApproval;
use crate::auth::AuthError;
use crate::mcp::accounting::{
    AccountingError, Reservation, ReserveInput, ReserveResult, RetainedCall, ToolCallStatus,
    ToolLedger,
};
pub use crate::mcp::executor_traits::{
    CredentialLoader, DEFAULT_CALL_TIMEOUT, INITIALIZE_CERTIFY_TIMEOUT, McpGrantResolver,
    McpRateLimiter, RateLease, ToolAuthority, certify_transport, digest_bytes,
    tool_identity_decisions, tool_per_key_lookup, tool_per_server_lookup, tool_rate_requests,
};
use crate::mcp::executor_traits::{finish_leases, receipt_of};
use crate::mcp::guardrails::{ToolGuardrailEvaluator, ToolPolicies};
use crate::mcp::outcome::{
    Execution, Failure, Outcome, Receipt, ResultCache, failure_call_id_invalid,
    failure_call_id_required, failure_ledger, failure_permission_denied, repeat_outcome,
    retained_principal, valid_call_id,
};
use crate::mcp::sessions::Certification;
use crate::mcp::upstream::{TransportOptions, UpstreamDialer};

pub struct McpExecutorOptions {
    pub authority: Arc<dyn ToolAuthority>,
    pub grants: Option<Arc<dyn McpGrantResolver>>,
    pub dialer: Arc<dyn UpstreamDialer>,
    pub ledger: Arc<dyn ToolLedger>,
    pub limiter: Option<Arc<dyn McpRateLimiter>>,
    pub auth_key: Arc<AuthKey>,
    pub credentials: Option<Arc<dyn CredentialLoader>>,
    pub guardrails: Option<Arc<dyn ToolGuardrailEvaluator>>,
}

pub struct McpExecutor {
    authority: Arc<dyn ToolAuthority>,
    grants: Option<Arc<dyn McpGrantResolver>>,
    dialer: Arc<dyn UpstreamDialer>,
    ledger: Arc<dyn ToolLedger>,
    limiter: Option<Arc<dyn McpRateLimiter>>,
    auth_key: Arc<AuthKey>,
    credentials: Option<Arc<dyn CredentialLoader>>,
    guardrails: Option<Arc<dyn ToolGuardrailEvaluator>>,
    results: ResultCache,
}

pub struct CallRequest {
    pub authority: olp_domain::authority::Authority,
    pub approval: Option<WorkflowApproval>,
    pub run_id: String,
    pub ordinal: i32,
    pub toolset_id: String,
    pub toolset_revision_id: String,
    pub tool: McpToolsetTool,
    pub arguments: Vec<u8>,
    pub release_id: String,
    pub call_id: String,
    pub release: Option<Arc<Release>>,
    pub policies: Option<Arc<dyn ToolPolicies>>,
    pub bearer_assertion: String,
}

impl McpExecutor {
    pub fn new(options: McpExecutorOptions) -> Self {
        Self {
            authority: options.authority,
            grants: options.grants,
            dialer: options.dialer,
            ledger: options.ledger,
            limiter: options.limiter,
            auth_key: options.auth_key,
            credentials: options.credentials,
            guardrails: options.guardrails,
            results: ResultCache::new(),
        }
    }

    pub(crate) fn authority(&self) -> &dyn ToolAuthority {
        self.authority.as_ref()
    }

    pub(crate) fn grants(&self) -> Option<&dyn McpGrantResolver> {
        self.grants.as_deref()
    }

    pub(crate) fn dialer(&self) -> &dyn UpstreamDialer {
        self.dialer.as_ref()
    }

    pub(crate) fn credentials(&self) -> Option<&dyn CredentialLoader> {
        self.credentials.as_deref()
    }

    pub(crate) fn guardrails(&self) -> Option<&dyn ToolGuardrailEvaluator> {
        self.guardrails.as_deref()
    }

    pub(crate) fn ledger(&self) -> &dyn ToolLedger {
        self.ledger.as_ref()
    }

    pub(crate) fn results(&self) -> &ResultCache {
        &self.results
    }

    pub fn current_tool_authority(
        &self,
        authority: &olp_domain::authority::Authority,
        toolset_id: &str,
        revision_id: &str,
        tool: &McpToolsetTool,
    ) -> Option<Failure> {
        let project_id = authority.project_id.as_deref()?;
        match self.authority.authorize_mcp_tool(
            authority,
            toolset_id,
            revision_id,
            project_id,
            &tool.server_id,
            &tool.server_revision_id,
        ) {
            Ok(()) => None,
            Err(AuthError::StaleAuthority) => Some(Failure::refusal(
                "authority_unavailable",
                "Key authority is unavailable; retry shortly.",
            )),
            Err(_) => Some(failure_permission_denied()),
        }
    }

    pub async fn certify_server(
        &self,
        authority: &olp_domain::authority::Authority,
        tool: &McpToolsetTool,
        bearer_assertion: &str,
    ) -> Certification {
        let Ok(mut credential) = self
            .load_credential(authority, tool, bearer_assertion)
            .await
        else {
            return Certification::Invalid;
        };
        let opts = TransportOptions {
            stdio: tool.stdio.clone(),
            executables: None,
            client_name: "openllmproxy-certifier".to_owned(),
            timeout: INITIALIZE_CERTIFY_TIMEOUT,
            transport: tool.transport.clone(),
        };
        let Ok(peer) = self.dialer.dial(&tool.endpoint, &credential, opts).await else {
            credential.fill(0);
            return Certification::Invalid;
        };
        let state = certify_transport(peer.as_ref(), &credential, &tool.catalog_digest).await;
        peer.close().await;
        credential.fill(0);
        state
    }

    pub async fn execute(&self, input: CallRequest) -> Execution {
        if input.call_id.is_empty() {
            return Execution::refused(failure_call_id_required(), Duration::ZERO);
        }
        if !valid_call_id(&input.call_id) {
            return Execution::refused(failure_call_id_invalid(), Duration::ZERO);
        }
        if input.authority.project_id.is_none() {
            return Execution::refused(failure_ledger(), Duration::ZERO);
        }
        let leases = match self.reserve_tool_rate(&input).await {
            Ok(leases) => leases,
            Err((failure, retry_after)) => return Execution::refused(failure, retry_after),
        };
        let (execution, dispatched) =
            match tokio::time::timeout(DEFAULT_CALL_TIMEOUT, self.execute_reserved(&input)).await {
                Ok(pair) => pair,
                Err(_) => (
                    Execution::refused(
                        Failure::refusal(
                            "upstream_unavailable",
                            "The upstream MCP server timed out before completing.",
                        ),
                        Duration::ZERO,
                    ),
                    false,
                ),
            };
        finish_leases(&leases, dispatched).await;
        execution
    }

    async fn execute_reserved(&self, input: &CallRequest) -> (Execution, bool) {
        let reservation = match self.reserve_tool_call(input).await {
            Ok(res) => res,
            Err(exec) => return (exec, false),
        };
        let mut credential = match self
            .load_credential(&input.authority, &input.tool, &input.bearer_assertion)
            .await
        {
            Ok(cred) => cred,
            Err(failure) => {
                let refused = self
                    .refuse_tool_identity(input, &reservation, failure)
                    .await;
                return (Execution::refused(refused, Duration::ZERO), false);
            }
        };
        let (arguments, mut state) = match self.guard_arguments(input, &reservation).await {
            Ok(pair) => pair,
            Err(failure) => {
                credential.fill(0);
                return (
                    Execution {
                        outcome: Outcome::Blocked {
                            receipt: receipt_of(&reservation),
                            failure,
                        },
                        list_changed: false,
                        certification: None,
                    },
                    false,
                );
            }
        };
        let dispatched = match self
            .dispatch_tool_call(input, &credential, &reservation, &arguments)
            .await
        {
            Ok(d) => d,
            Err((failure, cert)) => {
                credential.fill(0);
                return (
                    Execution {
                        outcome: Outcome::Refused {
                            failure,
                            retry_after: Duration::ZERO,
                        },
                        list_changed: false,
                        certification: Some(cert),
                    },
                    false,
                );
            }
        };
        credential.fill(0);
        let Ok(tool_result) = dispatched.result.as_ref() else {
            return (
                self.record_uncertain(input, &reservation, &dispatched, state.as_ref())
                    .await,
                true,
            );
        };
        let settled = self
            .settle_tool_call(
                input,
                &reservation,
                tool_result.clone(),
                &dispatched,
                state.as_mut(),
            )
            .await;
        (settled, true)
    }

    async fn reserve_tool_rate(
        &self,
        input: &CallRequest,
    ) -> Result<Vec<Box<dyn RateLease>>, (Failure, Duration)> {
        let Some(limiter) = self.limiter.as_ref() else {
            return Err((
                Failure::refusal(
                    "limits_unavailable",
                    "Tool call limits are unavailable, so the call was not dispatched.",
                ),
                Duration::ZERO,
            ));
        };
        let requests = tool_rate_requests(&input.authority, &input.tool, &input.run_id);
        let mut leases = Vec::with_capacity(requests.len());
        for req in &requests {
            if !req.rate.applies() {
                continue;
            }
            match limiter.reserve(req).await {
                Ok(Some(lease)) => leases.push(lease),
                Ok(None) => {}
                Err(LimitsError::Exceeded(exc)) => {
                    finish_leases(&leases, false).await;
                    return Err((
                        Failure::refusal(
                            "tool_rate_limited",
                            "The call exceeds a tool rate or concurrency limit, so it was not dispatched.",
                        ),
                        exc.retry_after,
                    ));
                }
                Err(_) => {
                    finish_leases(&leases, false).await;
                    return Err((
                        Failure::refusal(
                            "limits_unavailable",
                            "Tool call limits are unavailable, so the call was not dispatched.",
                        ),
                        Duration::ZERO,
                    ));
                }
            }
        }
        Ok(leases)
    }

    async fn reserve_tool_call(&self, input: &CallRequest) -> Result<Reservation, Execution> {
        let args_str = std::str::from_utf8(&input.arguments).unwrap_or_default();
        let input_digest = hex::encode(self.auth_key.digest(DigestPurpose::ToolInput, args_str));
        let call_digest = self.call_digest(&input.authority, &input.call_id);
        let reserve_in = ReserveInput {
            authority: input.authority.clone(),
            approval: input.approval.clone(),
            run_id: input.run_id.clone(),
            ordinal: input.ordinal,
            toolset_id: input.toolset_id.clone(),
            toolset_revision_id: input.toolset_revision_id.clone(),
            release_id: input.release_id.clone(),
            tool_alias: input.tool.alias.clone(),
            input_digest,
            call_digest,
            unit_price: input.tool.unit_price.clone(),
            server_id: input.tool.server_id.clone(),
            server_revision_id: input.tool.server_revision_id.clone(),
        };
        match self.ledger.reserve(reserve_in).await {
            Ok(ReserveResult::Repeat(prior)) => Err(self.handle_repeat(prior)),
            Ok(ReserveResult::Reserved(reservation)) => {
                if let Some(failure) = self.current_tool_authority(
                    &input.authority,
                    &input.toolset_id,
                    &input.toolset_revision_id,
                    &input.tool,
                ) {
                    self.release_undispatched(&reservation).await;
                    return Err(Execution::refused(failure, Duration::ZERO));
                }
                Ok(*reservation)
            }
            Err(AccountingError::UnpricedToolCall) => Err(Execution::refused(
                Failure::refusal(
                    "tool_unpriced",
                    "The tool has no price and an enforced budget needs a finite bound, so the call was not dispatched.",
                ),
                Duration::ZERO,
            )),
            Err(AccountingError::BudgetExceeded { retry_after }) => Err(Execution::refused(
                Failure::refusal(
                    "budget_exceeded",
                    "The call exceeds an enforced budget, so the call was not dispatched.",
                ),
                retry_after,
            )),
            Err(_) => Err(Execution::refused(failure_ledger(), Duration::ZERO)),
        }
    }

    fn handle_repeat(&self, prior: RetainedCall) -> Execution {
        if !prior.conflict
            && matches!(
                prior.status,
                ToolCallStatus::Succeeded | ToolCallStatus::UpstreamError
            )
            && let Some(result) = self.results.find(&prior.attempt_id, Utc::now())
        {
            return Execution {
                outcome: Outcome::Replayed {
                    receipt: Receipt {
                        attempt_id: prior.attempt_id,
                        dispatch_id: prior.dispatch_id,
                    },
                    result,
                },
                list_changed: false,
                certification: None,
            };
        }
        let reason = repeat_outcome(&prior, false);
        Execution {
            outcome: Outcome::ReplayUnavailable {
                call: prior,
                reason,
            },
            list_changed: false,
            certification: None,
        }
    }

    pub(crate) async fn release_undispatched(&self, reservation: &Reservation) {
        let _ = tokio::time::timeout(
            Duration::from_secs(5),
            self.ledger.release_undispatched(reservation),
        )
        .await;
    }

    fn call_digest(&self, authority: &olp_domain::authority::Authority, call_id: &str) -> String {
        if !valid_call_id(call_id) {
            return String::new();
        }
        let payload = format!("{}\0{call_id}", retained_principal(authority));
        hex::encode(self.auth_key.digest(DigestPurpose::ToolCall, &payload))
    }
}
