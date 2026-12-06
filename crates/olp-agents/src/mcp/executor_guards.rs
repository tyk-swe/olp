use std::sync::Arc;

use chrono::Utc;
use olp_domain::authority::Authority;
use olp_domain::guardrail::{Evidence, Phase};
use olp_domain::oif::{self, Limits};
use olp_guardrails::{GuardrailError, Segment, tool_json_surface};
use olp_routing::McpToolsetTool;

use crate::mcp::accounting::{AttemptEvidence, Reservation, ToolCallStatus};
use crate::mcp::executor::{CallRequest, McpExecutor};
use crate::mcp::executor_traits::tool_identity_decisions;
use crate::mcp::guardrails::{
    GuardrailEvaluation, ToolGuardrailState, apply_tool_result, project_tool_result,
};
use crate::mcp::outcome::{Failure, failure_guardrail_blocked, failure_ledger};
use crate::mcp::upstream::{MAX_UPSTREAM_BODY_BYTES, ToolResult};

impl McpExecutor {
    pub(crate) async fn load_credential(
        &self,
        authority: &Authority,
        tool: &McpToolsetTool,
        bearer_assertion: &str,
    ) -> Result<Vec<u8>, Failure> {
        if let Some(oauth) = &tool.oauth
            && let Some(entra) = &oauth.entra_obo
        {
            let assertion = self
                .authority()
                .verify_entra_user(bearer_assertion, authority, &entra.issuer, &oauth.client_id)
                .await
                .map_err(|_| {
                    Failure::refusal(
                        "user_grant_required",
                        "A verified delegated user assertion is required.",
                    )
                })?;
            let Some(grants) = self.grants() else {
                return Err(Failure::refusal(
                    "user_grant_required",
                    "A verified delegated user assertion is required.",
                ));
            };
            return grants
                .resolve_entra(authority, tool, &assertion)
                .await
                .map_err(|_| {
                    Failure::refusal(
                        "user_grant_required",
                        "A verified delegated user grant is required.",
                    )
                });
        }
        let mut original = self.load_original_credential(authority, tool).await?;
        if tool.delegation.is_none() {
            return Ok(original);
        }
        original.fill(0);
        let Some(grants) = self.grants() else {
            return Err(Failure::refusal(
                "delegation_unavailable",
                "Delegated signing is unavailable for this tool.",
            ));
        };
        grants.delegate(authority, tool).await.map_err(|_| {
            Failure::refusal(
                "delegation_unavailable",
                "Delegated signing is unavailable for this tool.",
            )
        })
    }

    async fn load_original_credential(
        &self,
        authority: &Authority,
        tool: &McpToolsetTool,
    ) -> Result<Vec<u8>, Failure> {
        if tool.oauth.is_some() {
            let Some(grants) = self.grants() else {
                return Err(Failure::refusal(
                    "user_grant_required",
                    "Enroll a usable personal grant before calling this tool.",
                ));
            };
            return grants.resolve(authority, tool).await.map_err(|_| {
                Failure::refusal(
                    "user_grant_required",
                    "Enroll a usable personal grant before calling this tool.",
                )
            });
        }
        let Some(cred_id) = tool.credential_id.as_deref() else {
            return Ok(Vec::new());
        };
        let Some(loader) = self.credentials() else {
            return Err(Failure::refusal(
                "credential_unavailable",
                "The registered credential is unavailable, so the call was not dispatched.",
            ));
        };
        let cred = loader.load(cred_id).await.map_err(|_| {
            Failure::refusal(
                "credential_unavailable",
                "The registered credential is unavailable, so the call was not dispatched.",
            )
        })?;
        if cred.is_empty() {
            return Err(Failure::refusal(
                "credential_unavailable",
                "The registered credential is unavailable, so the call was not dispatched.",
            ));
        }
        Ok(cred)
    }

    pub(crate) async fn guard_arguments(
        &self,
        input: &CallRequest,
        reservation: &Reservation,
    ) -> Result<(Vec<u8>, Option<ToolGuardrailState>), Failure> {
        let Some(engine) = input
            .policies
            .as_ref()
            .and_then(|p| p.tool_guardrail_engine(&input.toolset_id, &input.authority.id))
        else {
            return Ok((input.arguments.clone(), None));
        };
        let mut state = ToolGuardrailState::new(engine);
        let (unavail, unavail_err) = state
            .engine
            .unavailable(&[Phase::InputParallel, Phase::OutputStream]);
        state.decisions.extend(unavail.decisions);
        if let Some(err) = unavail_err {
            self.refuse_guarded_call(input, reservation, &state.decisions)
                .await;
            return Err(Failure::from_guardrail(&err));
        }
        let Ok(document) = oif::parse_json(
            &input.arguments,
            Limits {
                max_bytes: MAX_UPSTREAM_BODY_BYTES,
                ..Limits::default()
            },
        ) else {
            self.refuse_guarded_call(input, reservation, &state.decisions)
                .await;
            return Err(failure_guardrail_blocked());
        };
        let surface = tool_json_surface(document, &input.tool.alias, false);
        let result = match self
            .evaluate_tool_phase(
                input,
                reservation,
                &mut state,
                Phase::Input,
                surface.segments(),
            )
            .await
        {
            Ok(r) => r,
            Err(err) => {
                self.refuse_guarded_call(input, reservation, &state.decisions)
                    .await;
                return Err(Failure::from_guardrail(&err));
            }
        };
        if !result.changed {
            return Ok((input.arguments.clone(), Some(state)));
        }
        let Ok(applied) = surface.apply(&result.segments) else {
            self.refuse_guarded_call(input, reservation, &state.decisions)
                .await;
            return Err(failure_guardrail_blocked());
        };
        let transformed = applied.raw().as_bytes().to_vec();
        if transformed.len() > MAX_UPSTREAM_BODY_BYTES
            || input.tool.validate_arguments(&transformed).is_err()
        {
            self.refuse_guarded_call(input, reservation, &state.decisions)
                .await;
            return Err(failure_guardrail_blocked());
        }
        Ok((transformed, Some(state)))
    }

    pub(crate) async fn guard_result(
        &self,
        input: &CallRequest,
        reservation: &Reservation,
        state: Option<&mut ToolGuardrailState>,
        result: &ToolResult,
    ) -> (ToolResult, Vec<Evidence>, Option<GuardrailError>) {
        let Some(state) = state else {
            return (result.clone(), Vec::new(), None);
        };
        let surface = match project_tool_result(&input.tool.alias, result) {
            Ok(s) => s,
            Err(err) => return (result.clone(), state.decisions.clone(), Some(err)),
        };
        if surface.opaque {
            let (unavail, err) = state.engine.unavailable(&[Phase::Output]);
            let mut decisions = state.decisions.clone();
            decisions.extend(unavail.decisions);
            return (result.clone(), decisions, err);
        }
        let restored: Vec<Segment> = surface
            .segments
            .iter()
            .map(|seg| seg.restore(Some(&state.masks)))
            .collect();
        let evaluated = match self
            .evaluate_tool_phase(input, reservation, state, Phase::Output, restored.clone())
            .await
        {
            Ok(ev) => ev,
            Err(err) => return (result.clone(), state.decisions.clone(), Some(err)),
        };
        if !evaluated.changed && surface.segments == restored {
            return (result.clone(), state.decisions.clone(), None);
        }
        let applied = match apply_tool_result(result, &surface, &evaluated.segments) {
            Ok(a) => a,
            Err(err) => return (result.clone(), state.decisions.clone(), Some(err)),
        };
        let encoded_len = serde_json::to_vec(&applied).map_or(0, |v| v.len());
        if encoded_len > MAX_UPSTREAM_BODY_BYTES {
            return (
                result.clone(),
                state.decisions.clone(),
                Some(GuardrailError::Blocked),
            );
        }
        (applied, state.decisions.clone(), None)
    }

    async fn evaluate_tool_phase(
        &self,
        input: &CallRequest,
        reservation: &Reservation,
        state: &mut ToolGuardrailState,
        phase: Phase,
        segments: Vec<Segment>,
    ) -> Result<olp_guardrails::EvaluationResult, GuardrailError> {
        let Some(eval) = self.guardrails() else {
            let (res, err) = state.engine.unavailable(&[phase]);
            state.decisions.extend(res.decisions.clone());
            if let Some(err) = err {
                return Err(err);
            }
            return Ok(res);
        };
        let res = eval
            .evaluate(GuardrailEvaluation {
                authority: input.authority.clone(),
                release: input.release.clone(),
                engine: Arc::clone(&state.engine),
                request_id: reservation.attempt_id.clone(),
                phase,
                segments,
                masks: Arc::clone(&state.masks),
            })
            .await?;
        state.decisions.extend(res.decisions.clone());
        Ok(res)
    }

    async fn refuse_guarded_call(
        &self,
        input: &CallRequest,
        reservation: &Reservation,
        decisions: &[Evidence],
    ) {
        let now = Utc::now();
        let evidence = AttemptEvidence {
            identity_decisions: tool_identity_decisions(&input.tool, None),
            server_id: input.tool.server_id.clone(),
            server_revision_id: input.tool.server_revision_id.clone(),
            status: ToolCallStatus::GuardrailBlocked,
            is_error: false,
            result_digest: String::new(),
            started_at: now,
            completed_at: now,
            guardrail_decisions: decisions.to_vec(),
        };
        if self
            .ledger()
            .refuse_undispatched(reservation, &evidence)
            .await
            .is_err()
        {
            self.release_undispatched(reservation).await;
        }
    }

    pub(crate) async fn refuse_tool_identity(
        &self,
        input: &CallRequest,
        reservation: &Reservation,
        failure: Failure,
    ) -> Failure {
        let now = Utc::now();
        let evidence = AttemptEvidence {
            server_id: input.tool.server_id.clone(),
            server_revision_id: input.tool.server_revision_id.clone(),
            status: ToolCallStatus::GuardrailBlocked,
            is_error: false,
            result_digest: String::new(),
            started_at: now,
            completed_at: now,
            guardrail_decisions: Vec::new(),
            identity_decisions: tool_identity_decisions(&input.tool, Some(&failure)),
        };
        if self
            .ledger()
            .refuse_undispatched(reservation, &evidence)
            .await
            .is_err()
        {
            self.release_undispatched(reservation).await;
            return failure_ledger();
        }
        failure
    }
}
