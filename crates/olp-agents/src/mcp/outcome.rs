use std::collections::HashMap;
use std::sync::Mutex;
use std::time::Duration;

use chrono::{DateTime, Utc};
use olp_domain::authority::Authority;
use olp_guardrails::GuardrailError;

use crate::mcp::accounting::{RetainedCall, ToolCallStatus};
use crate::mcp::sessions::{Certification, verified_end_user};
use crate::mcp::upstream::ToolResult;

pub const RETAINED_RESULT_TTL: Duration = Duration::from_mins(15);
pub const MAX_RETAINED_RESULTS: usize = 512;
pub const MAX_CALL_ID_BYTES: usize = 256;

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct Failure {
    pub code: String,
    pub message: String,
    pub guardrail: Option<GuardrailFailureKind>,
}

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum GuardrailFailureKind {
    Blocked,
    Surface,
}

impl Failure {
    pub fn refusal(code: impl Into<String>, message: impl Into<String>) -> Self {
        Self {
            code: code.into(),
            message: message.into(),
            guardrail: None,
        }
    }

    pub fn from_guardrail(err: &GuardrailError) -> Self {
        match err {
            GuardrailError::Blocked => Self {
                code: "guardrail_blocked".to_owned(),
                message: "The tool call could not satisfy the configured guardrails.".to_owned(),
                guardrail: Some(GuardrailFailureKind::Blocked),
            },
            GuardrailError::SurfaceUnavailable => Self {
                code: "guardrail_surface_unsupported".to_owned(),
                message: "The tool call could not satisfy the configured guardrails.".to_owned(),
                guardrail: Some(GuardrailFailureKind::Surface),
            },
            _ => Self::refusal(
                "guardrail_unavailable",
                "The guardrail could not be evaluated.",
            ),
        }
    }
}

pub fn failure_permission_denied() -> Failure {
    Failure::refusal(
        "permission_denied",
        "This API key may no longer use the toolset.",
    )
}

pub fn failure_ledger() -> Failure {
    Failure::refusal(
        "debit_ledger_unavailable",
        "The durable debit ledger is unavailable, so the call was not dispatched.",
    )
}

pub fn failure_definition_changed() -> Failure {
    Failure::refusal(
        "tool_definition_changed",
        "The upstream tool definitions differ from the pinned published definitions, so the call was not dispatched. Publish a reviewed revision to use the changed definitions.",
    )
}

pub fn failure_guardrail_blocked() -> Failure {
    Failure {
        code: "guardrail_blocked".to_owned(),
        message: "The tool call could not satisfy the configured guardrails.".to_owned(),
        guardrail: Some(GuardrailFailureKind::Blocked),
    }
}

pub fn failure_call_id_required() -> Failure {
    Failure::refusal(
        "call_id_required",
        "Supply a caller call identifier for this tool call.",
    )
}

pub fn failure_call_id_invalid() -> Failure {
    Failure::refusal(
        "invalid_call_id",
        "Supply a caller call identifier of 1-256 bytes without control characters.",
    )
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct Receipt {
    pub attempt_id: String,
    pub dispatch_id: String,
}

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum RepeatKind {
    Conflict,
    InProgress,
    OutcomeUnknown,
    RetainedResult,
    ResultNotRetained,
    GuardrailBlocked,
}

pub const fn repeat_outcome(repeat: &RetainedCall, has_result: bool) -> RepeatKind {
    if repeat.conflict {
        return RepeatKind::Conflict;
    }
    match repeat.status {
        ToolCallStatus::GuardrailBlocked => RepeatKind::GuardrailBlocked,
        ToolCallStatus::InProgress => RepeatKind::InProgress,
        ToolCallStatus::OutcomeUnknown => RepeatKind::OutcomeUnknown,
        _ if has_result => RepeatKind::RetainedResult,
        _ => RepeatKind::ResultNotRetained,
    }
}

pub const fn repeat_failure(kind: RepeatKind) -> (&'static str, &'static str) {
    match kind {
        RepeatKind::Conflict => (
            "call_id_conflict",
            "This call identifier already belongs to a different tool call.",
        ),
        RepeatKind::InProgress => (
            "call_in_progress",
            "This call identifier belongs to a call that is still in progress.",
        ),
        RepeatKind::OutcomeUnknown => (
            "outcome_unknown",
            "The tool call may have run upstream, but its outcome could not be confirmed.",
        ),
        _ => (
            "result_not_retained",
            "This call already ran, but its result is no longer retained.",
        ),
    }
}

pub fn valid_call_id(call_id: &str) -> bool {
    if call_id.is_empty() || call_id.len() > MAX_CALL_ID_BYTES || call_id.trim().is_empty() {
        return false;
    }
    !call_id.bytes().any(|b| b < 0x20 || b == 0x7f)
}

pub fn retained_principal(authority: &Authority) -> String {
    if !authority.delegation_agent_id.is_empty() {
        return format!(
            "{}\0delegation\0{}\0{}",
            authority.id, authority.delegation_agent_id, authority.delegation_pair_digest
        );
    }
    let individual = verified_end_user(authority);
    if !individual.is_empty() {
        return format!("{}\0{individual}", authority.id);
    }
    authority.id.clone()
}

#[derive(Debug, Clone)]
pub enum Outcome {
    Completed {
        receipt: Receipt,
        result: ToolResult,
    },
    Refused {
        failure: Failure,
        retry_after: Duration,
    },
    Blocked {
        receipt: Receipt,
        failure: Failure,
    },
    Uncertain {
        receipt: Receipt,
        message: String,
    },
    Replayed {
        receipt: Receipt,
        result: ToolResult,
    },
    ReplayUnavailable {
        call: RetainedCall,
        reason: RepeatKind,
    },
}

#[derive(Debug, Clone)]
pub struct Execution {
    pub outcome: Outcome,
    pub list_changed: bool,
    pub certification: Option<Certification>,
}

impl Execution {
    pub const fn refused(failure: Failure, retry_after: Duration) -> Self {
        Self {
            outcome: Outcome::Refused {
                failure,
                retry_after,
            },
            list_changed: false,
            certification: None,
        }
    }
}

#[derive(Debug, Clone)]
struct RetainedEntry {
    result: ToolResult,
    expires: DateTime<Utc>,
}

#[derive(Debug, Default)]
pub struct ResultCache {
    entries: Mutex<HashMap<String, RetainedEntry>>,
}

impl ResultCache {
    pub fn new() -> Self {
        Self::default()
    }

    pub fn retain(&self, attempt_id: &str, result: ToolResult, now: DateTime<Utc>) {
        let Ok(mut guard) = self.entries.lock() else {
            return;
        };
        guard.retain(|_, entry| entry.expires > now);
        if !guard.contains_key(attempt_id)
            && guard.len() >= MAX_RETAINED_RESULTS
            && let Some(oldest_id) = guard
                .iter()
                .min_by_key(|(_, entry)| entry.expires)
                .map(|(id, _)| id.clone())
        {
            guard.remove(&oldest_id);
        }
        let ttl = chrono::Duration::from_std(RETAINED_RESULT_TTL)
            .unwrap_or_else(|_| chrono::Duration::minutes(15));
        guard.insert(
            attempt_id.to_owned(),
            RetainedEntry {
                result,
                expires: now + ttl,
            },
        );
    }

    pub fn find(&self, attempt_id: &str, now: DateTime<Utc>) -> Option<ToolResult> {
        let mut guard = self.entries.lock().ok()?;
        let entry = guard.get(attempt_id)?;
        if entry.expires <= now {
            guard.remove(attempt_id);
            return None;
        }
        Some(entry.result.clone())
    }
}
