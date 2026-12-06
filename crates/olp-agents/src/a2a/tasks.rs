use std::time::Duration;

use chrono::{DateTime, Utc};
use olp_domain::agent::{
    Definition as AgentDefinition, Draft as AgentDraft, Revision as AgentRevision,
};
use olp_domain::authority::Authority;
use olp_limits::{RateLimits, Request as AdmissionRequest, budget_group_lookup};
use serde::{Deserialize, Serialize};
use thiserror::Error;

pub use crate::a2a::tasks_pg::PgTaskStore;
pub use crate::a2a::tasks_sql::count_callback_tx;
use crate::auth::BoxFuture;

pub const DEFAULT_MAX_TASK_CONTINUATIONS: i32 = 32;
pub const DEFAULT_TASK_DEADLINE_SECONDS: i32 = 600;
pub const MAX_ACTIVE_TASKS_PER_KEY: i64 = 4;

#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum TaskStateRecord {
    Active,
    #[serde(rename = "outcome_unknown")]
    Unknown,
    Completed,
    Canceled,
    Failed,
}

impl TaskStateRecord {
    pub const fn as_str(self) -> &'static str {
        match self {
            Self::Active => "active",
            Self::Unknown => "outcome_unknown",
            Self::Completed => "completed",
            Self::Canceled => "canceled",
            Self::Failed => "failed",
        }
    }

    pub const fn is_terminal(self) -> bool {
        matches!(self, Self::Completed | Self::Canceled | Self::Failed)
    }

    pub fn from_protocol_state(state: &crate::a2a::protocol::TaskState) -> Self {
        use crate::a2a::protocol::TaskState;
        match state {
            TaskState::Completed => Self::Completed,
            TaskState::Canceled => Self::Canceled,
            TaskState::Failed | TaskState::Rejected => Self::Failed,
            TaskState::Submitted
            | TaskState::Working
            | TaskState::InputRequired
            | TaskState::AuthRequired => Self::Active,
            TaskState::Unspecified => Self::Unknown,
        }
    }
}

#[derive(Debug, Error)]
pub enum TaskError {
    #[error("agent send rate exceeded")]
    RateLimit,
    #[error("agent task limit reached")]
    TaskLimit,
    #[error("agent task not found")]
    NotFound,
    #[error("authority or ledger unavailable")]
    Authority,
    #[error("task state conflict")]
    Conflict,
    #[error("database error: {0}")]
    Database(#[from] sqlx::Error),
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct TaskRecord {
    pub id: String,
    pub upstream_id: String,
    pub context_id: String,
    pub revision_id: String,
    pub binding: String,
}

#[derive(Debug, Clone)]
pub struct RemoteTask {
    pub id: String,
    pub key_id: String,
    pub project_id: String,
    pub publication_id: String,
    pub revision_id: String,
    pub upstream_id: String,
    pub deadline: DateTime<Utc>,
    pub workload_revision: String,
    pub caller_expires_at: Option<DateTime<Utc>>,
    pub definition: AgentDraft,
    pub binding: String,
    pub delegation: String,
}

#[derive(Debug, Clone)]
pub struct SendIntent {
    pub authority: Authority,
    pub revision: AgentRevision,
    pub release_id: String,
    pub task_id: String,
    pub binding: String,
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct SendOutcome {
    pub upstream_id: String,
    pub context_id: String,
    pub state: TaskStateRecord,
}

pub trait TaskDispatch: Send + Sync {
    fn capability(&self) -> &str;
    fn mark_dispatched(&self) -> BoxFuture<'_, Result<(), TaskError>>;
    fn settle(&self, outcome: SendOutcome) -> BoxFuture<'_, Result<String, TaskError>>;
    fn abort(&self) -> BoxFuture<'_, ()>;
    fn unknown(&self) -> BoxFuture<'_, ()>;
    fn finish(&self) -> BoxFuture<'_, ()>;
}

pub trait TaskStates: Send + Sync {
    fn record_state<'a>(
        &'a self,
        task_id: &'a str,
        state: TaskStateRecord,
    ) -> BoxFuture<'a, Result<(), TaskError>>;
}

pub trait TaskStore: TaskStates {
    fn find<'a>(
        &'a self,
        authority: &'a Authority,
        publication_id: &'a str,
        raw_id: &'a str,
    ) -> BoxFuture<'a, Result<TaskRecord, TaskError>>;

    fn prepare(
        &self,
        intent: SendIntent,
    ) -> BoxFuture<'_, Result<Box<dyn TaskDispatch>, TaskError>>;
}

pub trait MonitorTasks: Send + Sync {
    fn horizon(&self) -> BoxFuture<'_, Result<String, TaskError>>;
    fn page<'a>(
        &'a self,
        cursor: &'a str,
        horizon: &'a str,
    ) -> BoxFuture<'a, Result<Vec<RemoteTask>, TaskError>>;
    fn claim<'a>(&'a self, task_id: &'a str) -> BoxFuture<'a, Result<bool, TaskError>>;
}

pub fn max_task_continuations(definition: &AgentDefinition) -> i32 {
    definition
        .max_task_continuations
        .unwrap_or(DEFAULT_MAX_TASK_CONTINUATIONS)
}

pub fn task_deadline_seconds(definition: &AgentDefinition) -> i32 {
    definition
        .task_deadline_seconds
        .unwrap_or(DEFAULT_TASK_DEADLINE_SECONDS)
}

pub fn agent_rate_requests(authority: &Authority) -> Vec<AdmissionRequest> {
    let make = |lookup: String, rpm: Option<i64>, conc: Option<i64>| AdmissionRequest {
        lookup,
        lease_ttl: Duration::from_mins(61),
        rate: RateLimits {
            requests_per_minute: rpm,
            max_concurrency: conc,
            ..RateLimits::default()
        },
        cost: None,
        membership: None,
    };
    let mut raw = vec![
        make(
            format!("a2a_{}", authority.id.replace('-', "")),
            Some(60),
            None,
        ),
        make(
            authority.limits_lookup().to_owned(),
            authority.policy.requests_per_minute,
            authority.policy.max_concurrency,
        ),
    ];
    if let Some(agent) = &authority.delegation_agent_limits {
        raw.push(make(
            agent.lookup_id.clone(),
            agent.limits.requests_per_minute,
            agent.limits.max_concurrency,
        ));
    }
    if let Some(group_id) = &authority.budget_group_id {
        raw.push(make(
            budget_group_lookup(group_id),
            authority.budget_group_rpm,
            authority.budget_group_concurrency,
        ));
    }
    let mut merged: Vec<AdmissionRequest> = Vec::with_capacity(raw.len());
    for req in raw {
        if !req.rate.applies() {
            continue;
        }
        if let Some(existing) = merged.iter_mut().find(|m| m.lookup == req.lookup) {
            existing.rate.requests_per_minute = lower_opt(
                existing.rate.requests_per_minute,
                req.rate.requests_per_minute,
            );
            existing.rate.max_concurrency =
                lower_opt(existing.rate.max_concurrency, req.rate.max_concurrency);
        } else {
            merged.push(req);
        }
    }
    merged
}

fn lower_opt(a: Option<i64>, b: Option<i64>) -> Option<i64> {
    match (a, b) {
        (Some(x), Some(y)) => Some(x.min(y)),
        (Some(x), None) => Some(x),
        (None, Some(y)) => Some(y),
        (None, None) => None,
    }
}
