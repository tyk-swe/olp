use std::collections::BTreeMap;

use chrono::Utc;
use olp_domain::attribution::{self, Policy as AttributionPolicy};
use olp_domain::authority::{Authority, EndUserPolicy, KeyPolicy, LimitTemplates, RouteGroups};
use olp_domain::code::{Refusal, Route};
use olp_domain::problem;
use olp_runtime::{bind_limit_templates, bind_route_groups};
use sqlx::{AssertSqlSafe, Postgres, Row, Transaction};

use crate::aliases::RouteExt;
use crate::contract::Operation;
use crate::sessions::{Admission, LIVE_KEY_ISSUER_CONDITION, SessionError};

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum AuthorityOperation {
    Inference,
    Research,
    Models,
    PaidInference,
    ThreadStatus,
}

pub fn validate_code_admission(input: &Admission) -> Result<(), SessionError> {
    if attribution::validate(&input.attribution).is_err() {
        return Err(Refusal::new(400, "code_invalid_attribution").into());
    }
    if !input.end_user_digest.is_empty()
        && !attribution::valid_end_user_digest(&input.end_user_digest)
    {
        return Err(Refusal::new(400, "code_end_user_invalid").into());
    }
    input.operation.identity.validate()?;
    if problem::validate_text("operation", &input.operation.name, 100).is_err() {
        return Err(Refusal::new(400, "code_operation_invalid").into());
    }
    if problem::validate_text("model", &input.operation.model, 200).is_err() {
        return Err(Refusal::new(400, "code_model_invalid").into());
    }
    Ok(())
}

pub fn authority_allows_attribution(
    authority: &Authority,
    labels: &BTreeMap<String, String>,
) -> bool {
    let policies = [
        authority.project_attribution_policy.clone(),
        AttributionPolicy {
            required_attribution_keys: authority.policy.required_attribution_keys.clone(),
            attribution_defaults: authority.policy.attribution_defaults.clone(),
        },
    ];
    attribution::resolve(labels, &policies).is_ok()
}

pub async fn code_authority_document(
    tx: &mut Transaction<'_, Postgres>,
    input: &Admission,
    authority: &mut Authority,
    operation: AuthorityOperation,
) -> Result<Route, SessionError> {
    let query = format!(
        "SELECT k.id::text,k.lookup_id,k.created_by::text,k.project_id::text,k.policy,k.expires_at,k.revoked_at,v.document,\
        COALESCE(p.attribution_policy,'{{}}'::jsonb),COALESCE(p.route_groups,'{{}}'::jsonb),COALESCE(k.limit_lookup_id,k.lookup_id),\
        COALESCE(p.limit_templates,'{{}}'::jsonb),p.end_user_policy,k.budget_group_id::text,g.limit_template,g.requests_per_minute,\
        g.tokens_per_minute,g.max_concurrency,g.daily_cost_limit::text,g.monthly_cost_limit::text,g.weekly_cost_limit::text,\
        COALESCE(g.cost_basis,'cost'),k.workload_issuer_id::text,COALESCE(k.workload_digest,''),COALESCE(k.workload_mapping,''),\
        COALESCE(wi.etag::text,'') \
        FROM olp.api_keys k LEFT JOIN olp.workload_issuers wi ON wi.id=k.workload_issuer_id \
        LEFT JOIN olp.budget_groups g ON g.id=k.budget_group_id LEFT JOIN olp.projects p ON p.id=k.project_id \
        JOIN olp.users u ON u.id=k.created_by JOIN olp.code_routes r ON r.id=$2::uuid \
        JOIN olp.code_route_revisions v ON v.id=r.latest_revision_id \
        WHERE k.id=$1::uuid AND {LIVE_KEY_ISSUER_CONDITION}"
    );
    let maybe_row = sqlx::query(AssertSqlSafe(query))
        .bind(&input.api_key_id)
        .bind(&input.route.id)
        .fetch_optional(&mut **tx)
        .await?;
    let Some(row) = maybe_row else {
        return Err(Refusal::new(403, "code_permission_denied").into());
    };
    let current = populate_authority_and_route(&row, authority)?;
    check_authority_policy(tx, input, authority, &current, operation).await?;
    Ok(current)
}

fn populate_authority_and_route(
    row: &sqlx::postgres::PgRow,
    authority: &mut Authority,
) -> Result<Route, SessionError> {
    authority.id = row.try_get(0)?;
    authority.lookup_id = row.try_get(1)?;
    authority.issuer = row.try_get(2)?;
    authority.project_id = row.try_get(3)?;
    let policy_json: serde_json::Value = row.try_get(4)?;
    authority.policy = serde_json::from_value::<KeyPolicy>(policy_json)?;
    authority.expires_at = row.try_get(5)?;
    authority.revoked_at = row.try_get(6)?;
    let document_json: serde_json::Value = row.try_get(7)?;
    let current = serde_json::from_value::<Route>(document_json)?;
    let attr_json: serde_json::Value = row.try_get(8)?;
    authority.project_attribution_policy = serde_json::from_value(attr_json)?;
    let groups_json: serde_json::Value = row.try_get(9)?;
    let groups = serde_json::from_value::<RouteGroups>(groups_json)?;
    authority.limit_lookup_id = row.try_get(10)?;
    let templates_json: serde_json::Value = row.try_get(11)?;
    let templates = serde_json::from_value::<LimitTemplates>(templates_json)?;
    let end_user_json: Option<serde_json::Value> = row.try_get(12)?;
    authority.project_end_user_policy = end_user_json
        .map(serde_json::from_value::<EndUserPolicy>)
        .transpose()?;
    authority.budget_group_id = row.try_get(13)?;
    authority.budget_group_template = row.try_get(14)?;
    authority.budget_group_rpm = row.try_get(15)?;
    authority.budget_group_tpm = row.try_get(16)?;
    authority.budget_group_concurrency = row.try_get(17)?;
    authority.budget_group_daily_cost_limit = row.try_get(18)?;
    authority.budget_group_monthly_cost_limit = row.try_get(19)?;
    authority.budget_group_weekly_cost_limit = row.try_get(20)?;
    authority.budget_group_cost_basis = row.try_get(21)?;
    authority.workload_issuer_id = row.try_get(22)?;
    authority.workload_digest = row.try_get(23)?;
    authority.workload_mapping = row.try_get(24)?;
    authority.workload_revision = row.try_get(25)?;
    bind_limit_templates(authority, &templates)
        .map_err(|err| SessionError::Other(err.to_string()))?;
    bind_route_groups(authority, &groups).map_err(|err| SessionError::Other(err.to_string()))?;
    Ok(current)
}

async fn check_authority_policy(
    tx: &mut Transaction<'_, Postgres>,
    input: &Admission,
    authority: &Authority,
    current: &Route,
    operation: AuthorityOperation,
) -> Result<(), SessionError> {
    if !input.route.enabled
        || !current.enabled
        || current.id != input.route.id
        || current.slug != input.route.slug
        || current.project_id != input.route.project_id
        || current.pool_id != input.route.pool_id
        || !authority.allows(
            "inference",
            &input.route.slug,
            Some(&input.route.project_id),
            Utc::now(),
        )
    {
        return Err(Refusal::new(403, "code_permission_denied").into());
    }
    if matches!(
        operation,
        AuthorityOperation::Inference | AuthorityOperation::PaidInference
    ) {
        let probe = Operation {
            model: input.operation.public_model().to_owned(),
            ..Operation::default()
        };
        current.resolve_model(&probe)?;
        if !input.route.models.contains(&input.operation.model)
            || !current.models.contains(&input.operation.model)
        {
            return Err(Refusal::new(403, "code_model_denied").into());
        }
    }
    if let Some(recovery) = &input.recovery
        && (current.revision_id != input.route.revision_id
            || i64::from(current.initial_recovery_attempts) < i64::from(recovery.number))
    {
        return Err(Refusal::new(409, "code_recovery_policy_changed").into());
    }
    if operation == AuthorityOperation::Models && current.revision_id != input.route.revision_id {
        return Err(Refusal::new(409, "code_route_revision_changed").into());
    }
    if operation == AuthorityOperation::Research
        && (current.revision_id != input.route.revision_id
            || current.tools.as_ref() != input.route.tools.as_ref())
    {
        return Err(Refusal::new(409, "code_research_revision_changed").into());
    }
    let (assigned, paid): (bool, bool) = sqlx::query_as(
        "SELECT EXISTS(SELECT 1 FROM olp.code_pool_keys pk JOIN olp.code_pools p ON p.id=pk.pool_id JOIN olp.api_keys k ON k.id=pk.api_key_id \
        WHERE p.id=$1::uuid AND pk.api_key_id=$2::uuid AND p.project_id=$3::uuid AND (p.kind='shared' OR p.owner_user_id=k.created_by)), \
        $6::bool AND EXISTS(SELECT 1 FROM olp.code_paid_bindings b WHERE b.route_id=$7::uuid AND b.api_key_id=$2::uuid AND b.conversation=$4 AND b.model=$5)",
    )
    .bind(&input.route.pool_id)
    .bind(&input.api_key_id)
    .bind(&input.route.project_id)
    .bind(&input.operation.identity.conversation)
    .bind(input.operation.public_model())
    .bind(operation == AuthorityOperation::Inference)
    .bind(&input.route.id)
    .fetch_one(&mut **tx)
    .await?;
    if !assigned {
        return Err(Refusal::new(403, "code_pool_denied").into());
    }
    if paid {
        return Err(Refusal::new(409, "code_paid_target_conflict").into());
    }
    Ok(())
}
