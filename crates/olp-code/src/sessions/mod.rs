pub mod accounts;
pub mod accounts_store;
pub mod admit;
pub mod allowance;
pub mod allowance_codex;
pub mod allowance_minimax;
pub mod authority;
pub mod binding;
pub mod memory;
pub mod memory_select;
pub mod observe;
pub mod offers;
pub mod paid;
pub mod paid_bind;
pub mod recovery;
pub mod research;
pub mod select;
pub mod threadstatus;
pub mod tokens;

use std::collections::BTreeMap;
use std::fmt::Write as _;

use chrono::{DateTime, Utc};
use olp_connectors::{AuthMode, ConnectorKind};
use olp_domain::authority::Authority;
use olp_domain::code::{GENERATION_TIMEOUT, Refusal, Route, TokenBound};
use olp_domain::problem::Problem;
use olp_routing::{CodeTransport, Provider, Slot, View};
use sqlx::PgPool;
use thiserror::Error;

use crate::adapter::{AllowanceSignal, profile_adapters, profile_allowance_signals};
use crate::contract::{Account, Attempt, Binding, Operation, Pin, adapter_str};
use crate::plans::ZAI_PROFILE;

pub const LIVE_GRANT_CONDITION: &str =
    "g.lapsed_at IS NULL AND (g.expires_at IS NULL OR g.expires_at>now())";

pub const LIVE_KEY_ISSUER_CONDITION: &str = "(k.workload_issuer_id IS NULL OR wi.document->>'enabled'='true') AND u.active AND u.oidc_authorized \
AND (u.access_scope='global' OR EXISTS(SELECT 1 FROM olp.effective_project_members m WHERE m.user_id=u.id AND m.project_id=r.project_id))";

#[allow(
    clippy::cast_precision_loss,
    reason = "generation timeout plus 60s fits exactly in f64"
)]
pub const GENERATION_LEASE_SECONDS: f64 = (GENERATION_TIMEOUT.as_secs() + 60) as f64;

#[derive(Debug, Error)]
pub enum SessionError {
    #[error("{0}")]
    Refusal(#[from] Refusal),
    #[error("{0}")]
    Problem(#[from] Problem),
    #[error("database error: {0}")]
    Database(#[from] sqlx::Error),
    #[error("serialization error: {0}")]
    Json(#[from] serde_json::Error),
    #[error("{0}")]
    Other(String),
}

impl SessionError {
    pub fn refusal(&self) -> Option<&Refusal> {
        match self {
            Self::Refusal(refusal) => Some(refusal),
            _ => None,
        }
    }

    pub fn is_not_found(&self) -> bool {
        matches!(self, Self::Database(sqlx::Error::RowNotFound))
    }
}

#[derive(Debug, Clone)]
pub struct Store {
    pub(crate) pool: PgPool,
}

impl Store {
    pub const fn new(pool: PgPool) -> Self {
        Self { pool }
    }

    pub const fn pool(&self) -> &PgPool {
        &self.pool
    }
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct Recovery {
    pub from: String,
    pub envelope: String,
    pub account_id: String,
    pub credential_id: String,
    pub grant_generation: i64,
    pub rejected_until: DateTime<Utc>,
    pub number: i32,
}

#[derive(Debug, Clone)]
pub struct Admission {
    pub initial_recovery: bool,
    pub recovery: Option<Recovery>,
    pub attribution: BTreeMap<String, String>,
    pub route: Route,
    pub api_key_id: String,
    pub end_user_digest: String,
    pub operation: Operation,
    pub model_providers: Option<BTreeMap<String, Vec<String>>>,
    pub model_source: Option<View>,
    pub model_path: String,
    pub model_transport: CodeTransport,
    pub providers: Vec<String>,
    pub bound: Option<TokenBound>,
    pub previous_response: String,
}

impl Admission {
    pub fn with_operation(&self, operation: Operation) -> Self {
        let providers = if let Some(map) = &self.model_providers {
            map.get(&operation.model).cloned().unwrap_or_default()
        } else if let Some(source) = &self.model_source {
            if operation.model != self.operation.model || self.providers.is_empty() {
                source.code_model_providers(
                    &self.route,
                    &self.model_path,
                    &operation.model,
                    self.model_transport,
                )
            } else {
                self.providers.clone()
            }
        } else {
            self.providers.clone()
        };
        Self {
            initial_recovery: self.initial_recovery,
            recovery: self.recovery.clone(),
            attribution: self.attribution.clone(),
            route: self.route.clone(),
            api_key_id: self.api_key_id.clone(),
            end_user_digest: self.end_user_digest.clone(),
            operation,
            model_providers: self.model_providers.clone(),
            model_source: self.model_source.clone(),
            model_path: self.model_path.clone(),
            model_transport: self.model_transport,
            providers,
            bound: self.bound.clone(),
            previous_response: self.previous_response.clone(),
        }
    }
}

#[derive(Debug, Clone)]
pub struct Permit {
    pub initial_recovery: bool,
    pub authority: Authority,
    pub binding: Binding,
    pub pin: Pin,
    pub account: Account,
    pub attempt: Attempt,
}

#[derive(Debug, Clone)]
pub struct PaidAdmission {
    pub fallback: bool,
    pub admission: Admission,
    pub authority: Authority,
    pub provider: Provider,
    pub slot: Slot,
}

#[derive(Debug, Clone)]
pub struct PaidPermit {
    pub authority: Authority,
    pub attempt: Attempt,
    pub binding_id: String,
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct BindingScope {
    pub project_id: String,
    pub root_id: String,
    pub paid: bool,
}

impl BindingScope {
    pub const fn table(&self) -> &'static str {
        if self.paid {
            "olp.code_paid_bindings"
        } else {
            "olp.code_bindings"
        }
    }
}

pub fn sql_adapter(config: &str) -> String {
    let mut out = format!(
        "CASE WHEN {config}->>'kind'='{}' AND {config}->>'auth_mode'='{}' THEN CASE {config}->>'profile_id'",
        ConnectorKind::Plugin.as_str(),
        AuthMode::Grant.as_str(),
    );
    for mapping in profile_adapters() {
        let _ = write!(
            out,
            " WHEN '{}' THEN '{}'",
            mapping.profile_id,
            adapter_str(mapping.adapter)
        );
    }
    out.push_str(" END END");
    out
}

pub fn sql_adapters(connections: &str) -> String {
    let mut order = Vec::new();
    for mapping in profile_adapters() {
        let quoted = format!("'{}'", adapter_str(mapping.adapter));
        if !order.contains(&quoted) {
            order.push(quoted);
        }
    }
    format!(
        "(SELECT coalesce(jsonb_agg(adapter ORDER BY array_position(ARRAY[{}],adapter)),'[]'::jsonb) FROM (SELECT DISTINCT {} adapter FROM jsonb_each({connections}) c) adapters WHERE adapter IS NOT NULL)",
        order.join(","),
        sql_adapter("c.value"),
    )
}

pub fn sql_allowance_signal(config: &str) -> String {
    let mut out = format!(
        "CASE WHEN {config}->>'kind'='{}' AND {config}->>'auth_mode'='{}' THEN CASE {config}->>'profile_id'",
        ConnectorKind::Plugin.as_str(),
        AuthMode::Grant.as_str(),
    );
    for mapping in profile_allowance_signals() {
        let _ = write!(
            out,
            " WHEN '{}' THEN '{}'",
            mapping.profile_id,
            mapping.info.signal.as_str()
        );
    }
    let _ = write!(
        out,
        " ELSE '{}' END ELSE '{}' END",
        AllowanceSignal::None.as_str(),
        AllowanceSignal::None.as_str()
    );
    out
}

pub fn sql_allowance_signal_reason(config: &str) -> String {
    let clauses: Vec<String> = profile_allowance_signals()
        .into_iter()
        .filter(|mapping| !mapping.info.reason.is_empty())
        .map(|mapping| {
            format!(
                "WHEN '{}' THEN '{}'",
                mapping.profile_id, mapping.info.reason
            )
        })
        .collect();
    if clauses.is_empty() {
        return "NULL::text".to_owned();
    }
    format!(
        "CASE WHEN {config}->>'kind'='{}' AND {config}->>'auth_mode'='{}' THEN CASE {config}->>'profile_id' {} END END",
        ConnectorKind::Plugin.as_str(),
        AuthMode::Grant.as_str(),
        clauses.join(" "),
    )
}

pub const BINDING_ROWS_SQL: &str = "(SELECT b.id,b.project_id,b.route_id,b.api_key_id,b.conversation,b.parent_id,b.root_id,b.account_id,b.principal,b.created_at,COALESCE(b.retired_at,root.retired_at) retired_at,NULL::uuid paid_provider_id,NULL::uuid paid_slot_id \
FROM olp.code_bindings b JOIN olp.code_bindings root ON root.id=b.root_id \
UNION ALL \
SELECT b.id,b.project_id,b.route_id,b.api_key_id,b.conversation,b.parent_id,b.root_id,NULL::uuid,NULL::text,b.created_at,COALESCE(b.retired_at,root.retired_at),b.provider_id,b.slot_id \
FROM olp.code_paid_bindings b JOIN olp.code_paid_bindings root ON root.id=b.root_id)";

pub const BINDING_LIST_QUERY: &str = "SELECT to_jsonb(x)||jsonb_build_object('pins',CASE WHEN x.paid_provider_id IS NULL THEN (SELECT coalesce(jsonb_agg(jsonb_build_object('model',p.model,'target_model',p.target_model,'account_id',p.account_id,'principal',p.principal,'created_at',p.created_at) ORDER BY p.seq),'[]'::jsonb) FROM olp.code_pins p WHERE p.root_id=x.root_id) ELSE (SELECT coalesce(jsonb_agg(jsonb_build_object('model',p.model,'target_model',p.selected_model,'account_id',NULL,'principal',NULL,'paid_provider_id',p.provider_id,'paid_slot_id',p.slot_id,'created_at',p.created_at) ORDER BY p.created_at,p.id),'[]'::jsonb) FROM olp.code_paid_bindings p WHERE p.root_id=x.root_id) END) FROM (SELECT b.id,b.project_id,b.route_id,b.api_key_id,b.conversation,b.parent_id,b.root_id,b.account_id,b.principal,b.created_at,COALESCE(b.retired_at,root.retired_at) retired_at,NULL::uuid paid_provider_id,NULL::uuid paid_slot_id FROM olp.code_bindings b JOIN olp.code_bindings root ON root.id=b.root_id UNION ALL SELECT b.id,b.project_id,b.route_id,b.api_key_id,b.conversation,b.parent_id,b.root_id,NULL::uuid,NULL::text,b.created_at,COALESCE(b.retired_at,root.retired_at),b.provider_id,b.slot_id FROM olp.code_paid_bindings b JOIN olp.code_paid_bindings root ON root.id=b.root_id) x";

pub fn binding_account_match_sql(param_index: usize) -> String {
    format!(
        "(x.account_id=${param_index}::uuid OR EXISTS(SELECT 1 FROM olp.code_pins p WHERE p.root_id=x.root_id AND p.account_id=${param_index}::uuid))"
    )
}

pub fn account_list_query() -> String {
    let remaining_pins = format!(
        "SELECT count(*) FROM olp.code_pins pin \
        JOIN olp.code_bindings b ON b.id=pin.root_id \
        JOIN olp.api_keys k ON k.id=b.api_key_id \
        JOIN olp.users u ON u.id=k.created_by \
        LEFT JOIN olp.workload_issuers wi ON wi.id=k.workload_issuer_id \
        JOIN olp.code_routes r ON r.id=b.route_id AND r.project_id=k.project_id \
        JOIN olp.projects project ON project.id=r.project_id \
        JOIN olp.code_route_revisions v ON v.id=r.latest_revision_id \
        JOIN olp.code_pool_accounts pa ON pa.pool_id=(v.document->>'pool_id')::uuid AND pa.account_id=pin.account_id \
        JOIN olp.code_pool_keys pk ON pk.pool_id=pa.pool_id AND pk.api_key_id=k.id \
        WHERE pin.account_id=x.id AND pin.principal=x.principal AND b.retired_at IS NULL \
        AND k.revoked_at IS NULL AND (k.expires_at IS NULL OR k.expires_at>now()) \
        AND {LIVE_KEY_ISSUER_CONDITION} \
        AND k.policy->'scopes' ? 'inference' \
        AND ((coalesce(nullif(k.policy->'allowed_routes','null'::jsonb),'[]'::jsonb)='[]'::jsonb \
            AND coalesce(nullif(k.policy->'allowed_route_groups','null'::jsonb),'[]'::jsonb)='[]'::jsonb) \
            OR k.policy->'allowed_routes' ? r.slug \
            OR EXISTS(SELECT 1 FROM jsonb_array_elements_text(nullif(k.policy->'allowed_route_groups','null'::jsonb)) g(name) \
                WHERE project.route_groups->g.name ? r.slug)) \
        AND v.document->>'enabled'='true' AND v.connections ? x.provider_id::text \
        AND (v.document->'models' ? pin.model OR (v.document->>'model_rewriting'='true' \
            AND v.document->'models' ? (v.document->'aliases'->>pin.model))) \
        AND v.document->'models' ? pin.target_model \
        AND x.models ? pin.target_model"
    );
    format!(
        "SELECT jsonb_build_object('id',x.id,'project_id',x.project_id,'provider_id',x.provider_id,'credential_id',x.credential_id,'principal',x.principal,'name',x.name,'enabled',x.enabled,'models',x.models,'extra_usage_enabled',x.extra_usage_enabled,'etag',x.etag,'health',x.health,'health_observed_at',x.health_observed_at,'unavailable_until',x.unavailable_until,'cycle_anchor',x.cycle_anchor,\
        'draining',x.draining,\
        'remaining_pins',CASE WHEN x.enabled AND p.state<>'disabled' AND c.revoked_at IS NULL AND {LIVE_GRANT_CONDITION} THEN ({remaining_pins}) ELSE 0 END,\
        'last_activity_at',(SELECT d.created_at FROM olp.code_decisions d WHERE d.chosen_account_id=x.id ORDER BY d.created_at DESC LIMIT 1),\
        'max_concurrency',x.max_concurrency,\
        'cooldowns',coalesce((SELECT jsonb_agg(jsonb_build_object('class',cd.class,'model',cd.model,'retry_at',cd.retry_at) ORDER BY cd.retry_at,cd.class,cd.model) FROM olp.code_account_cooldowns cd WHERE cd.account_id=x.id AND cd.retry_at>now()),'[]'::jsonb),\
        'adapter',{},\
        'allowance_signal',{},\
        'allowance_signal_reason',{},\
        'research_services',CASE WHEN c.profile_id='{ZAI_PROFILE}' AND p.configuration->>'profile_id'=c.profile_id THEN '[\"search\",\"reader\",\"zread\"]'::jsonb ELSE '[]'::jsonb END,\
        'research_eligible',coalesce(x.enabled AND p.state<>'disabled' AND p.project_id=x.project_id \
            AND c.provider_id=x.provider_id AND c.principal=x.principal AND c.profile_id='{ZAI_PROFILE}' \
            AND c.revoked_at IS NULL AND g.lapsed_at IS NULL AND g.expires_at IS NULL AND g.refresh_token_id IS NULL \
            AND p.configuration->>'kind'='plugin' AND p.configuration->>'auth_mode'='grant' AND p.configuration->>'profile_id'=c.profile_id,false),\
        'allowance',x.allowance,'allowance_read_requested_at',x.allowance_read_requested_at,'allowance_read_at',x.allowance_read_at,'eligible',coalesce(x.enabled AND NOT x.draining AND p.state<>'disabled' AND olp.code_account_available(x) AND c.revoked_at IS NULL AND {LIVE_GRANT_CONDITION} \
            AND EXISTS(SELECT 1 FROM jsonb_array_elements_text(x.models) m(model) WHERE NOT EXISTS(SELECT 1 FROM olp.code_account_cooldowns cd WHERE cd.account_id=x.id AND cd.retry_at>now() AND (cd.model IS NULL OR cd.model=m.model))),false),\
        'grant_state',CASE WHEN c.revoked_at IS NOT NULL THEN 'revoked' WHEN g.lapsed_at IS NOT NULL THEN 'lapsed' WHEN g.expires_at<=now() THEN 'expired' ELSE 'current' END) \
        FROM olp.code_accounts x JOIN olp.providers p ON p.id=x.provider_id JOIN olp.provider_credentials c ON c.id=x.credential_id JOIN olp.provider_grants g ON g.credential_id=c.id",
        sql_adapter("p.configuration"),
        sql_allowance_signal("p.configuration"),
        sql_allowance_signal_reason("p.configuration"),
    )
}
