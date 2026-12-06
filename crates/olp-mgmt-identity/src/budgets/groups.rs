use std::sync::Arc;

use olp_access::{
    AccessError, AuditEvent, AuthPrincipal, CursorPage, PageCursor, ProjectAccess, RawReply, Reply,
    RequestMeta, advance_authority, check_if_match,
};
use olp_domain::authority::{AdmissionLimits, validate_template_name};
use olp_domain::ids;
use olp_domain::problem::{Problem, validate_text};
use olp_limits::ledger::group_budget_sql;
use serde::{Deserialize, Serialize};
use serde_json::{Map, Value};
use sqlx::AssertSqlSafe;
use uuid::Uuid;

use crate::projects::check_limit_templates;
use crate::state::IdentityState;

const BUDGET_GROUP_FIELDS: &str = "\
'limit_template',g.limit_template,\
'requests_per_minute',g.requests_per_minute,\
'tokens_per_minute',g.tokens_per_minute,\
'max_concurrency',g.max_concurrency,\
'effective_limits',g.effective_limits,\
'id',g.id,\
'name',g.name,\
'project_id',g.project_id,\
'project_name',pr.name,\
'daily_cost_limit',g.daily_cost_limit::text,\
'monthly_cost_limit',g.monthly_cost_limit::text,\
'weekly_cost_limit',g.weekly_cost_limit::text,\
'cost_basis',g.cost_basis,\
'created_by',g.created_by,\
'created_by_email',u.email,\
'etag',g.etag,\
'created_at',g.created_at,\
'updated_at',g.updated_at";

const BUDGET_GROUP_FROM: &str = "\
 FROM olp.budget_groups_with_limits g \
 JOIN olp.users u ON u.id = g.created_by \
 LEFT JOIN olp.projects pr ON pr.id = g.project_id";

const ALLOWED_PATCH_FIELDS: &[&str] = &[
    "name",
    "daily_cost_limit",
    "monthly_cost_limit",
    "weekly_cost_limit",
    "cost_basis",
    "limit_template",
    "requests_per_minute",
    "tokens_per_minute",
    "max_concurrency",
];

#[derive(Debug, Default, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct BudgetGroupInput {
    pub limit_template: Option<String>,
    pub requests_per_minute: Option<i64>,
    pub tokens_per_minute: Option<i64>,
    pub max_concurrency: Option<i64>,
    #[serde(default)]
    pub name: String,
    pub project_id: Option<String>,
    pub daily_cost_limit: Option<String>,
    pub monthly_cost_limit: Option<String>,
    pub weekly_cost_limit: Option<String>,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub cost_basis: String,
}

#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct CreateBudgetGroupResponse {
    pub id: String,
    pub etag: String,
}

#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct BudgetGroupMutationResponse {
    pub etag: String,
}

struct BudgetGroupState {
    project_id: Option<String>,
    fields: Value,
}

pub fn validate_and_normalize_budget_group(
    input: &BudgetGroupInput,
) -> Result<BudgetGroupInput, Problem> {
    validate_text("name", &input.name, 100)?;
    let name = input.name.trim().to_owned();
    validate_template_name(input.limit_template.as_deref())?;
    let normalized = AdmissionLimits {
        requests_per_minute: input.requests_per_minute,
        tokens_per_minute: input.tokens_per_minute,
        max_concurrency: input.max_concurrency,
        daily_cost_limit: input.daily_cost_limit.clone(),
        monthly_cost_limit: input.monthly_cost_limit.clone(),
        weekly_cost_limit: input.weekly_cost_limit.clone(),
        cost_basis: input.cost_basis.clone(),
    }
    .normalized()?;
    let cost_basis = if input.cost_basis.is_empty() {
        "cost".to_owned()
    } else {
        input.cost_basis.clone()
    };
    if input.limit_template.is_none()
        && normalized.requests_per_minute.is_none()
        && normalized.tokens_per_minute.is_none()
        && normalized.max_concurrency.is_none()
        && normalized.daily_cost_limit.is_none()
        && normalized.monthly_cost_limit.is_none()
        && normalized.weekly_cost_limit.is_none()
    {
        return Err(Problem::invalid(
            "daily_cost_limit",
            "Set at least one limit or reference a template.",
        ));
    }
    Ok(BudgetGroupInput {
        limit_template: input.limit_template.clone(),
        requests_per_minute: normalized.requests_per_minute,
        tokens_per_minute: normalized.tokens_per_minute,
        max_concurrency: normalized.max_concurrency,
        name,
        project_id: input.project_id.clone(),
        daily_cost_limit: normalized.daily_cost_limit,
        monthly_cost_limit: normalized.monthly_cost_limit,
        weekly_cost_limit: normalized.weekly_cost_limit,
        cost_basis,
    })
}

pub fn validate_budget_group_patch(patch: &Map<String, Value>) -> Result<(), Problem> {
    for (field, value) in patch {
        if !ALLOWED_PATCH_FIELDS.contains(&field.as_str()) {
            return Err(Problem::invalid(
                field.clone(),
                "Unknown budget group field.",
            ));
        }
        if value.is_null() && field == "name" {
            return Err(Problem::invalid(
                field.clone(),
                "This field cannot be null.",
            ));
        }
    }
    Ok(())
}

pub fn apply_budget_group_patch(
    current: Value,
    patch: &Map<String, Value>,
) -> Result<BudgetGroupInput, Problem> {
    let Value::Object(mut merged) = current else {
        return Err(Problem::invalid(
            "budget_group",
            "Invalid budget group value.",
        ));
    };
    for (key, value) in patch {
        if key == "cost_basis" && value.is_null() {
            merged.insert(key.clone(), Value::String(String::new()));
        } else {
            merged.insert(key.clone(), value.clone());
        }
    }
    let parsed: BudgetGroupInput = serde_json::from_value(Value::Object(merged))
        .map_err(|_| Problem::invalid("budget_group", "Invalid budget group value."))?;
    validate_and_normalize_budget_group(&parsed)
}

fn group_json_expr(limits_enforced: bool) -> String {
    let enforcement = if limits_enforced { "true" } else { "false" };
    format!(
        "jsonb_build_object({BUDGET_GROUP_FIELDS},'budget',olp.budget_allowances(g.id,g.effective_limits,{}||jsonb_build_object('enforcement_active',{enforcement})))",
        group_budget_sql("g")
    )
}

pub(crate) fn parse_uuid_list(values: &[String]) -> Vec<Uuid> {
    values
        .iter()
        .filter_map(|raw| Uuid::parse_str(raw).ok())
        .collect()
}

pub(crate) fn json_rows_to_page(
    rows: Vec<Value>,
    limit: usize,
) -> Result<CursorPage<Map<String, Value>>, AccessError> {
    let mut items = Vec::with_capacity(rows.len());
    for row in rows {
        let Value::Object(map) = row else {
            return Err(AccessError::Unexpected("json_row_not_object"));
        };
        items.push(map);
    }
    Ok(CursorPage::from_rows(items, limit, |item| {
        item.get("id")
            .and_then(Value::as_str)
            .unwrap_or_default()
            .to_owned()
    }))
}

pub async fn list_budget_groups(
    state: Arc<IdentityState>,
    AuthPrincipal(principal): AuthPrincipal,
    cursor: PageCursor,
) -> Result<Reply<CursorPage<Map<String, Value>>>, AccessError> {
    let before = Uuid::parse_str(&cursor.before)
        .map_err(|_| Problem::invalid("cursor", "Invalid pagination cursor."))?;
    let project_ids = parse_uuid_list(&principal.project_ids());
    let sql = format!(
        "SELECT {}{BUDGET_GROUP_FROM} \
         WHERE g.id < $1 AND ($2 OR g.project_id = ANY($3::uuid[])) \
         ORDER BY g.id DESC LIMIT $4",
        group_json_expr(state.access().limits_enforced())
    );
    let rows: Vec<Value> = sqlx::query_scalar(AssertSqlSafe(sql))
        .bind(before)
        .bind(principal.all_projects)
        .bind(&project_ids)
        .bind(cursor.query_limit_plus_one())
        .fetch_all(state.access().pool())
        .await?;
    Ok(Reply::ok(json_rows_to_page(rows, cursor.limit)?))
}

pub async fn get_budget_group(
    state: Arc<IdentityState>,
    AuthPrincipal(principal): AuthPrincipal,
    id: Uuid,
) -> Result<Reply<Value>, AccessError> {
    let sql = format!(
        "SELECT {}, g.etag::text, g.project_id::text{BUDGET_GROUP_FROM} WHERE g.id = $1",
        group_json_expr(state.access().limits_enforced())
    );
    let (data, etag, project_id): (Value, String, Option<String>) =
        sqlx::query_as(AssertSqlSafe(sql))
            .bind(id)
            .fetch_one(state.access().pool())
            .await?;
    principal.require_project(project_id.as_deref(), ProjectAccess::View)?;
    Ok(Reply::detail(data, etag))
}

pub async fn create_budget_group(
    state: Arc<IdentityState>,
    meta: RequestMeta,
    input: BudgetGroupInput,
) -> Result<RawReply, AccessError> {
    let project_id = ids::parse_project(input.project_id.as_deref())?;
    let normalized = validate_and_normalize_budget_group(&BudgetGroupInput {
        project_id: project_id.clone(),
        ..input
    })?;
    let state_lock = Arc::clone(&state);
    let project_lock = project_id.clone();
    let payload = normalized.clone();
    state
        .access()
        .mutate(
            &meta,
            &normalized,
            move |tx, principal| {
                Box::pin(async move {
                    state_lock
                        .access()
                        .require_project(&mut **tx, principal, project_lock.as_deref())
                        .await
                })
            },
            move |tx, principal, ()| {
                Box::pin(async move {
                    check_limit_templates(
                        &mut **tx,
                        payload.project_id.as_deref(),
                        &[payload.limit_template.as_deref()],
                    )
                    .await?;
                    let id = Uuid::now_v7();
                    let etag = Uuid::now_v7();
                    let project_uuid = payload
                        .project_id
                        .as_deref()
                        .map(Uuid::parse_str)
                        .transpose()
                        .map_err(|_| Problem::invalid("project_id", "Use a valid UUID."))?;
                    let user_uuid = Uuid::parse_str(principal.user_id())
                        .map_err(|_| AccessError::Unexpected("invalid_principal_user_id"))?;
                    sqlx::query(
                        "INSERT INTO olp.budget_groups(\
                            id, name, project_id, daily_cost_limit, monthly_cost_limit, etag, \
                            created_by, limit_template, requests_per_minute, tokens_per_minute, \
                            max_concurrency, weekly_cost_limit, cost_basis\
                        ) VALUES(\
                            $1, $2, $3, $4::text::numeric, $5::text::numeric, $6, \
                            $7, $8, $9, $10, $11, $12::text::numeric, $13\
                        )",
                    )
                    .bind(id)
                    .bind(&payload.name)
                    .bind(project_uuid)
                    .bind(payload.daily_cost_limit.as_deref())
                    .bind(payload.monthly_cost_limit.as_deref())
                    .bind(etag)
                    .bind(user_uuid)
                    .bind(payload.limit_template.as_deref())
                    .bind(payload.requests_per_minute)
                    .bind(payload.tokens_per_minute)
                    .bind(payload.max_concurrency)
                    .bind(payload.weekly_cost_limit.as_deref())
                    .bind(&payload.cost_basis)
                    .execute(&mut **tx)
                    .await?;
                    let id_str = id.to_string();
                    let etag_str = etag.to_string();
                    let reply = Reply::created(CreateBudgetGroupResponse {
                        id: id_str.clone(),
                        etag: etag_str.clone(),
                    })
                    .with_etag(etag_str)
                    .with_location(format!("/api/v1/budget-groups/{id_str}"));
                    Ok((
                        reply,
                        AuditEvent::success("budget_group.create", "budget_group", id_str),
                    ))
                })
            },
        )
        .await
}

pub async fn update_budget_group(
    state: Arc<IdentityState>,
    meta: RequestMeta,
    id: Uuid,
    raw_patch: Value,
) -> Result<RawReply, AccessError> {
    let Value::Object(patch) = raw_patch else {
        return Err(Problem::invalid("budget_group", "Send a budget group object.").into());
    };
    validate_budget_group_patch(&patch)?;
    let meta_lock = meta.clone();
    state
        .access()
        .transact(
            &meta,
            move |tx, principal| {
                Box::pin(async move {
                    let (etag, project_id, fields): (String, Option<String>, Value) =
                        sqlx::query_as(
                            "SELECT etag::text, project_id::text, \
                             jsonb_build_object(\
                                'limit_template', limit_template, \
                                'requests_per_minute', requests_per_minute, \
                                'tokens_per_minute', tokens_per_minute, \
                                'max_concurrency', max_concurrency, \
                                'name', name, \
                                'daily_cost_limit', daily_cost_limit::text, \
                                'monthly_cost_limit', monthly_cost_limit::text, \
                                'weekly_cost_limit', weekly_cost_limit::text, \
                                'cost_basis', cost_basis\
                             ) \
                             FROM olp.budget_groups WHERE id = $1 AND retired_at IS NULL FOR UPDATE",
                        )
                        .bind(id)
                        .fetch_one(&mut **tx)
                        .await?;
                    principal.require_project(project_id.as_deref(), ProjectAccess::Change)?;
                    check_if_match(&meta_lock.headers, &etag)?;
                    Ok(BudgetGroupState { project_id, fields })
                })
            },
            move |tx, _principal, current| {
                Box::pin(async move {
                    let input = apply_budget_group_patch(current.fields, &patch)?;
                    check_limit_templates(
                        &mut **tx,
                        current.project_id.as_deref(),
                        &[input.limit_template.as_deref()],
                    )
                    .await?;
                    let etag = Uuid::now_v7();
                    sqlx::query(
                        "UPDATE olp.budget_groups \
                         SET name = $1, daily_cost_limit = $2::text::numeric, \
                             monthly_cost_limit = $3::text::numeric, etag = $4, updated_at = now(), \
                             limit_template = $6, requests_per_minute = $7, tokens_per_minute = $8, \
                             max_concurrency = $9, weekly_cost_limit = $10::text::numeric, \
                             cost_basis = $11 \
                         WHERE id = $5",
                    )
                    .bind(&input.name)
                    .bind(input.daily_cost_limit.as_deref())
                    .bind(input.monthly_cost_limit.as_deref())
                    .bind(etag)
                    .bind(id)
                    .bind(input.limit_template.as_deref())
                    .bind(input.requests_per_minute)
                    .bind(input.tokens_per_minute)
                    .bind(input.max_concurrency)
                    .bind(input.weekly_cost_limit.as_deref())
                    .bind(&input.cost_basis)
                    .execute(&mut **tx)
                    .await?;
                    advance_authority(tx).await?;
                    let etag_str = etag.to_string();
                    Ok((
                        Reply::detail(
                            BudgetGroupMutationResponse {
                                etag: etag_str.clone(),
                            },
                            etag_str,
                        ),
                        AuditEvent::success("budget_group.update", "budget_group", id.to_string()),
                    ))
                })
            },
        )
        .await
}

#[cfg(test)]
mod tests {
    use super::*;
    use serde_json::json;

    #[test]
    fn validates_and_normalizes_budget_group_input() {
        let valid = validate_and_normalize_budget_group(&BudgetGroupInput {
            name: "  shared-pool  ".to_owned(),
            daily_cost_limit: Some(" 25.50 ".to_owned()),
            ..BudgetGroupInput::default()
        })
        .expect("valid group");
        assert_eq!(valid.name, "shared-pool");
        assert_eq!(valid.daily_cost_limit.as_deref(), Some("25.50"));
        assert_eq!(valid.cost_basis, "cost");

        let no_limits = validate_and_normalize_budget_group(&BudgetGroupInput {
            name: "empty".to_owned(),
            ..BudgetGroupInput::default()
        })
        .expect_err("requires limit");
        assert_eq!(no_limits.field.as_deref(), Some("daily_cost_limit"));

        let template_only = validate_and_normalize_budget_group(&BudgetGroupInput {
            name: "templated".to_owned(),
            limit_template: Some("tier-1".to_owned()),
            cost_basis: "charge".to_owned(),
            ..BudgetGroupInput::default()
        })
        .expect("template counts as limit");
        assert_eq!(template_only.cost_basis, "charge");
    }

    #[test]
    fn validates_and_applies_budget_group_patch() {
        let mut unknown = Map::new();
        unknown.insert("project_id".to_owned(), json!("123"));
        assert!(validate_budget_group_patch(&unknown).is_err());

        let mut null_name = Map::new();
        null_name.insert("name".to_owned(), Value::Null);
        assert!(validate_budget_group_patch(&null_name).is_err());

        let current = json!({
            "name": "pool-a",
            "daily_cost_limit": "10.00",
            "monthly_cost_limit": "100.00",
            "weekly_cost_limit": null,
            "limit_template": null,
            "requests_per_minute": null,
            "tokens_per_minute": null,
            "max_concurrency": null,
            "cost_basis": "cost"
        });
        let mut clear_daily = Map::new();
        clear_daily.insert("daily_cost_limit".to_owned(), Value::Null);
        clear_daily.insert("name".to_owned(), json!("pool-b"));
        let patched = apply_budget_group_patch(current, &clear_daily).expect("patched");
        assert_eq!(patched.name, "pool-b");
        assert_eq!(patched.daily_cost_limit, None);
        assert_eq!(patched.monthly_cost_limit.as_deref(), Some("100.00"));
    }
}
