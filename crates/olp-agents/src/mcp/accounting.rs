use std::str::FromStr;
use std::time::Duration;

use chrono::{DateTime, Utc};
use olp_domain::authority::Authority;
use olp_domain::guardrail::Evidence;
use olp_limits::LimitsError;
use rust_decimal::Decimal;
use serde::{Deserialize, Serialize};
use thiserror::Error;

use crate::a2a::runs::WorkflowApproval;
use crate::auth::BoxFuture;
pub use crate::mcp::accounting_durable::DurableToolLedger;

pub const ORPHAN_DISPATCH_AGE: Duration = Duration::from_mins(2);

#[derive(Debug, Error)]
pub enum AccountingError {
    #[error("tool call has no price for an enforced budget ceiling")]
    UnpricedToolCall,
    #[error("budget exceeded")]
    BudgetExceeded { retry_after: Duration },
    #[error("authority or ledger precondition failed")]
    Authority,
    #[error("ledger state conflict")]
    Conflict,
    #[error("approval unavailable")]
    Approval,
    #[error("database error: {0}")]
    Database(#[from] sqlx::Error),
    #[error("limits error: {0}")]
    Limits(#[from] LimitsError),
}

#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum PricingState {
    Priced,
    Free,
    Unpriced,
}

impl PricingState {
    pub const fn as_str(self) -> &'static str {
        match self {
            Self::Priced => "priced",
            Self::Free => "free",
            Self::Unpriced => "unpriced",
        }
    }
}

pub fn pricing_state_for(price: Option<&str>) -> PricingState {
    let Some(raw) = price else {
        return PricingState::Unpriced;
    };
    if Decimal::from_str(raw).is_ok_and(|d| d.is_zero()) {
        PricingState::Free
    } else {
        PricingState::Priced
    }
}

#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum ToolCallStatus {
    InProgress,
    Dispatched,
    Succeeded,
    UpstreamError,
    OutcomeUnknown,
    Settled,
    NotAccepted,
    RefusedUnpriced,
    GuardrailBlocked,
}

impl ToolCallStatus {
    pub const fn as_str(self) -> &'static str {
        match self {
            Self::InProgress => "in_progress",
            Self::Dispatched => "dispatched",
            Self::Succeeded => "succeeded",
            Self::UpstreamError => "upstream_error",
            Self::OutcomeUnknown => "outcome_unknown",
            Self::Settled => "settled",
            Self::NotAccepted => "not_accepted",
            Self::RefusedUnpriced => "refused_unpriced",
            Self::GuardrailBlocked => "guardrail_blocked",
        }
    }

    pub fn parse(raw: &str) -> Option<Self> {
        match raw {
            "in_progress" => Some(Self::InProgress),
            "dispatched" => Some(Self::Dispatched),
            "succeeded" => Some(Self::Succeeded),
            "upstream_error" => Some(Self::UpstreamError),
            "outcome_unknown" => Some(Self::OutcomeUnknown),
            "settled" => Some(Self::Settled),
            "not_accepted" => Some(Self::NotAccepted),
            "refused_unpriced" => Some(Self::RefusedUnpriced),
            "guardrail_blocked" => Some(Self::GuardrailBlocked),
            _ => None,
        }
    }
}

#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum IdentityHook {
    #[serde(rename = "mcp_security")]
    RegisteredServer,
    #[serde(rename = "mcp_end_user_permission")]
    UserPermission,
    #[serde(rename = "mcp_jwt_signer")]
    DelegatedSigning,
    #[serde(rename = "agent_365")]
    EntraObo,
}

#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum IdentityOutcome {
    Passed,
    Denied,
    NotConfigured,
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct IdentityDecision {
    pub hook: IdentityHook,
    pub outcome: IdentityOutcome,
}

#[derive(Debug, Clone)]
pub struct ReserveInput {
    pub authority: Authority,
    pub approval: Option<WorkflowApproval>,
    pub run_id: String,
    pub ordinal: i32,
    pub toolset_id: String,
    pub toolset_revision_id: String,
    pub release_id: String,
    pub tool_alias: String,
    pub input_digest: String,
    pub call_digest: String,
    pub unit_price: Option<String>,
    pub server_id: String,
    pub server_revision_id: String,
}

#[derive(Debug, Clone)]
pub struct Reservation {
    pub approval: Option<WorkflowApproval>,
    pub authority: Authority,
    pub dispatch_id: String,
    pub claim_id: String,
    pub run_id: String,
    pub step_id: String,
    pub attempt_id: String,
    pub api_key_id: String,
    pub project_id: String,
    pub toolset_id: String,
    pub toolset_revision_id: String,
    pub tool_alias: String,
    pub input_digest: String,
    pub call_digest: String,
    pub agent_principal_id: String,
    pub member_principal_id: String,
    pub delegation_pair_digest: String,
    pub unit_price: Option<String>,
    pub currency: String,
}

impl Reservation {
    pub fn amount(&self) -> &str {
        self.unit_price.as_deref().unwrap_or("0")
    }
}

#[derive(Debug, Clone)]
pub struct AttemptEvidence {
    pub identity_decisions: Vec<IdentityDecision>,
    pub server_id: String,
    pub server_revision_id: String,
    pub status: ToolCallStatus,
    pub is_error: bool,
    pub result_digest: String,
    pub started_at: DateTime<Utc>,
    pub completed_at: DateTime<Utc>,
    pub guardrail_decisions: Vec<Evidence>,
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct RetainedCall {
    pub attempt_id: String,
    pub dispatch_id: String,
    pub status: ToolCallStatus,
    pub conflict: bool,
}

#[derive(Debug, Clone)]
pub enum ReserveResult {
    Reserved(Box<Reservation>),
    Repeat(RetainedCall),
}

pub trait ToolLedger: Send + Sync {
    fn reserve(&self, input: ReserveInput)
    -> BoxFuture<'_, Result<ReserveResult, AccountingError>>;

    fn mark_dispatched<'a>(
        &'a self,
        reservation: &'a Reservation,
        evidence: &'a AttemptEvidence,
    ) -> BoxFuture<'a, Result<(), AccountingError>>;

    fn release_undispatched<'a>(
        &'a self,
        reservation: &'a Reservation,
    ) -> BoxFuture<'a, Result<(), AccountingError>>;

    fn refuse_undispatched<'a>(
        &'a self,
        reservation: &'a Reservation,
        evidence: &'a AttemptEvidence,
    ) -> BoxFuture<'a, Result<(), AccountingError>>;

    fn mark_unknown<'a>(
        &'a self,
        reservation: &'a Reservation,
        evidence: &'a AttemptEvidence,
    ) -> BoxFuture<'a, Result<(), AccountingError>>;

    fn settle<'a>(
        &'a self,
        reservation: &'a Reservation,
        evidence: &'a AttemptEvidence,
    ) -> BoxFuture<'a, Result<(), AccountingError>>;
}

pub fn valid_evidence_digest(digest: &str) -> bool {
    digest.len() == 64
        && hex::decode(digest).is_ok_and(|d| d.len() == 32 && hex::encode(d) == digest)
}
