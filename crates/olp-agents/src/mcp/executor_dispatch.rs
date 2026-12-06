use chrono::{DateTime, Utc};

use crate::auth::AuthError;
use crate::mcp::accounting::{AttemptEvidence, Reservation, ToolCallStatus};
use crate::mcp::executor::{CallRequest, DEFAULT_CALL_TIMEOUT, McpExecutor};
use crate::mcp::executor_traits::{
    certify_transport, digest_bytes, receipt_of, tool_identity_decisions,
};
use crate::mcp::guardrails::ToolGuardrailState;
use crate::mcp::outcome::{
    Execution, Failure, Outcome, failure_definition_changed, failure_ledger,
    failure_permission_denied,
};
use crate::mcp::sessions::Certification;
use crate::mcp::upstream::{ToolResult, TransportOptions};

pub(crate) struct DispatchResult {
    pub result: Result<ToolResult, ()>,
    pub started: DateTime<Utc>,
    pub completed: DateTime<Utc>,
    pub list_changed: bool,
    pub certification: Certification,
}

impl McpExecutor {
    pub(crate) async fn dispatch_tool_call(
        &self,
        input: &CallRequest,
        credential: &[u8],
        reservation: &Reservation,
        arguments: &[u8],
    ) -> Result<DispatchResult, (Failure, Certification)> {
        let opts = TransportOptions {
            stdio: input.tool.stdio.clone(),
            executables: None,
            client_name: "openllmproxy-tools".to_owned(),
            timeout: DEFAULT_CALL_TIMEOUT,
            transport: input.tool.transport.clone(),
        };
        let Ok(peer) = self
            .dialer()
            .dial(&input.tool.endpoint, credential, opts)
            .await
        else {
            self.release_undispatched(reservation).await;
            return Err((
                Failure::refusal(
                    "upstream_unavailable",
                    "The upstream MCP server could not be reached, so the tool was not called.",
                ),
                Certification::Invalid,
            ));
        };
        match certify_transport(peer.as_ref(), credential, &input.tool.catalog_digest).await {
            Certification::Invalid => {
                peer.close().await;
                self.release_undispatched(reservation).await;
                return Err((
                    Failure::refusal(
                        "upstream_unavailable",
                        "The upstream MCP server catalog could not be verified, so the tool was not called.",
                    ),
                    Certification::Invalid,
                ));
            }
            Certification::Drifted => {
                peer.close().await;
                self.release_undispatched(reservation).await;
                return Err((failure_definition_changed(), Certification::Drifted));
            }
            Certification::Certified => {}
        }
        if let Some(failure) = self.recheck_pre_dispatch_identity(input, reservation).await {
            peer.close().await;
            return Err((failure, Certification::Certified));
        }
        let started = Utc::now();
        let evidence = AttemptEvidence {
            server_id: input.tool.server_id.clone(),
            server_revision_id: input.tool.server_revision_id.clone(),
            status: ToolCallStatus::Dispatched,
            is_error: false,
            result_digest: String::new(),
            started_at: started,
            completed_at: started,
            guardrail_decisions: Vec::new(),
            identity_decisions: tool_identity_decisions(&input.tool, None),
        };
        if self
            .ledger()
            .mark_dispatched(reservation, &evidence)
            .await
            .is_err()
        {
            peer.close().await;
            self.release_undispatched(reservation).await;
            return Err((failure_ledger(), Certification::Certified));
        }
        let call_res = peer
            .call_tool(&input.tool.name, arguments)
            .await
            .map_err(|_| ());
        let list_changed = peer.list_changed();
        peer.close().await;
        Ok(DispatchResult {
            result: call_res,
            started,
            completed: Utc::now(),
            list_changed,
            certification: Certification::Certified,
        })
    }

    async fn recheck_pre_dispatch_identity(
        &self,
        input: &CallRequest,
        reservation: &Reservation,
    ) -> Option<Failure> {
        if let Some(failure) = self.current_tool_authority(
            &input.authority,
            &input.toolset_id,
            &input.toolset_revision_id,
            &input.tool,
        ) {
            return Some(self.refuse_tool_identity(input, reservation, failure).await);
        }
        if input.tool.oauth.is_some() {
            let ok = match self.grants() {
                Some(grants) => grants
                    .check_grant(&input.authority, &input.tool)
                    .await
                    .is_ok(),
                None => false,
            };
            if !ok {
                return Some(
                    self.refuse_tool_identity(
                        input,
                        reservation,
                        Failure::refusal(
                            "user_grant_required",
                            "Enroll a usable personal grant before calling this tool.",
                        ),
                    )
                    .await,
                );
            }
        }
        if input.authority.task_capability.is_some()
            && let Err(err) = self
                .authority()
                .admit_task_capability_attempt(
                    &input.authority,
                    "tools",
                    &input.toolset_id,
                    &input.toolset_revision_id,
                    input.authority.project_id.as_deref(),
                    &reservation.dispatch_id,
                )
                .await
        {
            let failure = if err == AuthError::TaskAttemptLimit {
                Failure::refusal(
                    "task_limit_exceeded",
                    "The task attempt limit was exceeded.",
                )
            } else {
                failure_permission_denied()
            };
            return Some(self.refuse_tool_identity(input, reservation, failure).await);
        }
        None
    }

    pub(crate) async fn record_uncertain(
        &self,
        input: &CallRequest,
        reservation: &Reservation,
        dispatched: &DispatchResult,
        state: Option<&ToolGuardrailState>,
    ) -> Execution {
        let evidence = AttemptEvidence {
            server_id: input.tool.server_id.clone(),
            server_revision_id: input.tool.server_revision_id.clone(),
            status: ToolCallStatus::OutcomeUnknown,
            is_error: false,
            result_digest: digest_bytes(
                format!("outcome_unknown:{}", reservation.dispatch_id).as_bytes(),
            ),
            started_at: dispatched.started,
            completed_at: dispatched.completed,
            guardrail_decisions: state.map(|s| s.decisions.clone()).unwrap_or_default(),
            identity_decisions: Vec::new(),
        };
        let _ = self.ledger().mark_unknown(reservation, &evidence).await;
        Execution {
            outcome: Outcome::Uncertain {
                receipt: receipt_of(reservation),
                message:
                    "The tool call may have run upstream, but its outcome could not be confirmed."
                        .to_owned(),
            },
            list_changed: dispatched.list_changed,
            certification: Some(dispatched.certification),
        }
    }

    pub(crate) async fn settle_tool_call(
        &self,
        input: &CallRequest,
        reservation: &Reservation,
        raw_result: ToolResult,
        dispatched: &DispatchResult,
        state: Option<&mut ToolGuardrailState>,
    ) -> Execution {
        let (guarded, decisions, refusal) = self
            .guard_result(input, reservation, state, &raw_result)
            .await;
        let (final_result, status) = if refusal.is_some() {
            (raw_result, ToolCallStatus::GuardrailBlocked)
        } else {
            let st = if guarded.is_error {
                ToolCallStatus::UpstreamError
            } else {
                ToolCallStatus::Succeeded
            };
            (guarded, st)
        };
        let encoded = serde_json::to_vec(&final_result).unwrap_or_default();
        let result_digest = digest_bytes(&encoded);
        let build_evidence = |st: ToolCallStatus| AttemptEvidence {
            server_id: input.tool.server_id.clone(),
            server_revision_id: input.tool.server_revision_id.clone(),
            status: st,
            is_error: final_result.is_error,
            result_digest: result_digest.clone(),
            started_at: dispatched.started,
            completed_at: dispatched.completed,
            guardrail_decisions: decisions.clone(),
            identity_decisions: tool_identity_decisions(&input.tool, None),
        };
        if self
            .ledger()
            .settle(reservation, &build_evidence(status))
            .await
            .is_err()
        {
            let _ = self
                .ledger()
                .mark_unknown(reservation, &build_evidence(ToolCallStatus::OutcomeUnknown))
                .await;
            return Execution {
                outcome: Outcome::Uncertain {
                    receipt: receipt_of(reservation),
                    message: "The tool call ran upstream, but its accounting could not be settled."
                        .to_owned(),
                },
                list_changed: dispatched.list_changed,
                certification: Some(dispatched.certification),
            };
        }
        if let Some(err) = refusal {
            return Execution {
                outcome: Outcome::Blocked {
                    receipt: receipt_of(reservation),
                    failure: Failure::from_guardrail(&err),
                },
                list_changed: dispatched.list_changed,
                certification: Some(dispatched.certification),
            };
        }
        self.results()
            .retain(&reservation.attempt_id, final_result.clone(), Utc::now());
        Execution {
            outcome: Outcome::Completed {
                receipt: receipt_of(reservation),
                result: final_result,
            },
            list_changed: dispatched.list_changed,
            certification: Some(dispatched.certification),
        }
    }
}
