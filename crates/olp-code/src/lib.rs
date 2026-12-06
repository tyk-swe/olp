pub mod adapter;
pub mod aliases;
pub mod auth;
pub mod client;
pub mod cloak;
pub mod contract;
pub mod cooldowns;
pub mod crypto;
pub mod cycle;
pub mod decisions;
pub mod headers;
pub mod plans;
pub mod sessions;
pub mod threadstatus;
pub mod wire;

pub use olp_domain::code::{
    Adapter, Allowance, AllowanceEvidence, AllowanceUnit, AllowanceWindow, Credits,
    GENERATION_TIMEOUT, HealthObservation, Identity, PaidTarget, Protocol, Refusal, ResearchTools,
    Route, TokenBound, Usage, normalize_limit_id, research_endpoint, validate_allowance_charge,
    validate_models,
};

pub use aliases::RouteExt;
pub use contract::{
    Account, Attempt, Authorization, Binding, ClientConfiguration, CodeError, ConfigurationFile,
    Dispatch, GrantCredential, Model, ModelCapability, Observation, Operation, Outcome, Pin,
    Request, ResearchSessionBinding, adapter_rank, adapter_str, empty_allowance, parse_adapter,
};
pub use cooldowns::{
    CooldownClass, blocking_deadline, earliest_recovery, exhausted_resets, latest_deadline,
    merge_allowance, normalize_allowance, retry_after_duration,
};
pub use cycle::{next_monthly_reset, parse_cycle_anchor};
pub use decisions::{
    Candidate, Decision, DecisionReason, SkipClass, SkippedAccount, choose_candidate,
    skipped_accounts,
};
pub use headers::{Headers, canonical_header_key, is_valid_header_value};
pub use threadstatus::{
    ThreadAccountEvidence, ThreadAvailability, ThreadStatus, assess_thread_status,
};
