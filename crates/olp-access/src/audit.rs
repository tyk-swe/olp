use std::sync::Arc;

use axum::extract::State;
use chrono::{DateTime, Utc};
use http::Uri;
use olp_domain::ids;
use olp_domain::problem::Problem;
use serde_json::{Map, Value};
use sqlx::{Postgres, Transaction};
use uuid::Uuid;

use crate::authz::{Actor, Principal};
use crate::error::AccessError;
use crate::extract::{AuthPrincipal, CursorPage, PageCursor, query_param};
use crate::http_guard::RequestMeta;
use crate::reply::Reply;
use crate::server::AccessServer;

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct AuditEntry {
    pub user_id: Option<Uuid>,
    pub token_id: Option<Uuid>,
    pub action: String,
    pub resource_type: String,
    pub resource_id: String,
    pub outcome: String,
    pub source_ip: Option<String>,
    pub user_agent_family: String,
    pub project_id: Option<Uuid>,
}

const INSERT_SQL: &str = "\
INSERT INTO olp.audit(id, actor_user_id, actor_management_token_id, action, \
    resource_type, resource_id, outcome, source_ip, user_agent_family, project_id) \
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)";

const PURGE_SQL: &str = "\
WITH expired AS ( \
    SELECT ctid FROM olp.audit WHERE occurred_at < $1 LIMIT $2 FOR UPDATE SKIP LOCKED \
) \
DELETE FROM olp.audit entry USING expired WHERE entry.ctid = expired.ctid";

const INSERT_IN_RESOURCE_PROJECT_SQL: &str = "\
WITH subject AS ( \
    SELECT CASE WHEN $6::text ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' \
                THEN $6::uuid END AS id \
) \
INSERT INTO olp.audit(id, actor_user_id, actor_management_token_id, action, \
    resource_type, resource_id, outcome, source_ip, user_agent_family, project_id) \
SELECT $1, $2, $3, $4, $5, $6, $7, $8, $9, COALESCE($10::uuid, CASE $5 \
    WHEN 'project' THEN (SELECT p.id FROM olp.projects p WHERE p.id = subject.id) \
    WHEN 'api_key' THEN (SELECT k.project_id FROM olp.api_keys k WHERE k.id = subject.id) \
    WHEN 'budget_group' THEN (SELECT g.project_id FROM olp.budget_groups g WHERE g.id = subject.id) \
    WHEN 'provider_resource' THEN (SELECT COALESCE(k.project_id, p.project_id, rt.project_id) \
        FROM olp.provider_resources r JOIN olp.api_keys k ON k.id = r.api_key_id \
        JOIN olp.providers p ON p.id = r.provider_id LEFT JOIN olp.routes rt ON rt.slug = r.route_slug \
        WHERE r.id = subject.id) \
    WHEN 'provider' THEN (SELECT p.project_id FROM olp.providers p WHERE p.id = subject.id) \
    WHEN 'provider_credential' THEN (SELECT p.project_id FROM olp.provider_credentials c \
        JOIN olp.providers p ON p.id = c.provider_id WHERE c.id = subject.id) \
    WHEN 'provider_slot' THEN (SELECT p.project_id FROM olp.provider_slots s \
        JOIN olp.providers p ON p.id = s.provider_id WHERE s.id = subject.id) \
    WHEN 'provider_model' THEN (SELECT p.project_id FROM olp.provider_models m \
        JOIN olp.providers p ON p.id = m.provider_id WHERE m.id = subject.id) \
    WHEN 'route' THEN (SELECT r.project_id FROM olp.routes r WHERE r.id = subject.id) \
    WHEN 'route_draft' THEN (SELECT d.project_id FROM olp.route_drafts d WHERE d.id = subject.id) \
    WHEN 'route_revision' THEN (SELECT r.project_id FROM olp.route_revisions rr \
        JOIN olp.routes r ON r.id = rr.route_id WHERE rr.id = subject.id) \
    WHEN 'notification_destination' THEN (SELECT d.project_id FROM olp.notification_destinations d WHERE d.id = subject.id) \
    WHEN 'notification_rule' THEN (SELECT r.project_id FROM olp.notification_rules r WHERE r.id = subject.id) \
    WHEN 'export_sink' THEN (SELECT s.project_id FROM olp.export_sinks s WHERE s.id = subject.id) \
    WHEN 'sink' THEN (SELECT s.project_id FROM olp.managed_export_sinks s WHERE s.id = subject.id) \
    WHEN 'mcp_server' THEN (SELECT s.project_id FROM olp.mcp_servers s WHERE s.id = subject.id) \
    WHEN 'retrieval_binding' THEN (SELECT b.project_id FROM olp.retrieval_bindings b WHERE b.id = subject.id) \
    WHEN 'capture_policy' THEN (SELECT p.project_id FROM olp.capture_policies p WHERE p.id = subject.id) \
END) FROM subject";

const LIST_AUDIT_SQL: &str = "\
SELECT jsonb_build_object( \
    'id', a.id, \
    'actor_user_id', a.actor_user_id, \
    'actor_management_token_id', a.actor_management_token_id, \
    'actor_type', CASE \
        WHEN a.actor_user_id IS NOT NULL THEN 'user' \
        WHEN a.actor_management_token_id IS NOT NULL THEN 'management_token' \
        ELSE 'system' END, \
    'actor_label', COALESCE(u.email, t.name), \
    'actor_email', u.email, \
    'action', a.action, \
    'resource_type', a.resource_type, \
    'resource_id', a.resource_id, \
    'outcome', a.outcome, \
    'source_ip', a.source_ip, \
    'user_agent_family', a.user_agent_family, \
    'occurred_at', a.occurred_at \
) \
FROM olp.audit a \
LEFT JOIN olp.users u ON u.id = a.actor_user_id \
LEFT JOIN olp.management_tokens t ON t.id = a.actor_management_token_id \
WHERE a.id < $1 \
  AND ($2 = '' OR a.action = $2) \
  AND ($3 = '' OR a.resource_type = $3) \
  AND ($4 = '' OR a.resource_id = $4) \
  AND ($5::uuid IS NULL OR a.actor_user_id = $5) \
  AND ($6 = '' OR a.outcome = $6) \
  AND ($7::timestamptz IS NULL OR a.occurred_at >= $7) \
  AND ($8::timestamptz IS NULL OR a.occurred_at <= $8) \
ORDER BY a.id DESC \
LIMIT $9";

pub async fn insert_audit(
    tx: &mut Transaction<'_, Postgres>,
    entry: &AuditEntry,
) -> Result<(), sqlx::Error> {
    exec_audit_insert(tx, INSERT_SQL, entry).await
}

pub async fn insert_audit_in_resource_project(
    tx: &mut Transaction<'_, Postgres>,
    entry: &AuditEntry,
) -> Result<(), sqlx::Error> {
    exec_audit_insert(tx, INSERT_IN_RESOURCE_PROJECT_SQL, entry).await
}

async fn exec_audit_insert(
    tx: &mut Transaction<'_, Postgres>,
    sql: &'static str,
    entry: &AuditEntry,
) -> Result<(), sqlx::Error> {
    sqlx::query(sql)
        .bind(Uuid::now_v7())
        .bind(entry.user_id)
        .bind(entry.token_id)
        .bind(&entry.action)
        .bind(&entry.resource_type)
        .bind(&entry.resource_id)
        .bind(&entry.outcome)
        .bind(entry.source_ip.as_deref())
        .bind(&entry.user_agent_family)
        .bind(entry.project_id)
        .execute(&mut **tx)
        .await?;
    Ok(())
}

pub async fn purge_audit(
    tx: &mut Transaction<'_, Postgres>,
    before: DateTime<Utc>,
    limit: i64,
) -> Result<u64, sqlx::Error> {
    let result = sqlx::query(PURGE_SQL)
        .bind(before)
        .bind(limit)
        .execute(&mut **tx)
        .await?;
    Ok(result.rows_affected())
}

#[derive(Debug, Clone, Copy)]
pub struct AuditTarget<'a> {
    pub action: &'a str,
    pub resource: &'a str,
    pub id: &'a str,
    pub outcome: &'a str,
    pub project_id: Option<&'a str>,
}

pub async fn audit_record(
    tx: &mut Transaction<'_, Postgres>,
    meta: &RequestMeta,
    actor: &Actor,
    action: &str,
    resource: &str,
    id: &str,
    outcome: &str,
) -> Result<(), AccessError> {
    audit_for_project(
        tx,
        meta,
        actor,
        AuditTarget {
            action,
            resource,
            id,
            outcome,
            project_id: None,
        },
    )
    .await
}

pub async fn audit_for_project(
    tx: &mut Transaction<'_, Postgres>,
    meta: &RequestMeta,
    actor: &Actor,
    target: AuditTarget<'_>,
) -> Result<(), AccessError> {
    let (user_raw, token_raw) = actor.subject();
    let user_id = user_raw
        .map(Uuid::parse_str)
        .transpose()
        .map_err(|_| AccessError::Unexpected("invalid_audit_user_id"))?;
    let token_id = token_raw
        .map(Uuid::parse_str)
        .transpose()
        .map_err(|_| AccessError::Unexpected("invalid_audit_token_id"))?;
    let project_uuid = target
        .project_id
        .filter(|s| !s.is_empty())
        .map(Uuid::parse_str)
        .transpose()
        .map_err(|_| AccessError::Unexpected("invalid_audit_project_id"))?;
    let source_ip = (!meta.client_ip.is_empty()).then(|| meta.client_ip.clone());
    let entry = AuditEntry {
        user_id,
        token_id,
        action: target.action.to_owned(),
        resource_type: target.resource.to_owned(),
        resource_id: target.id.to_owned(),
        outcome: target.outcome.to_owned(),
        source_ip,
        user_agent_family: meta.user_agent_family().to_owned(),
        project_id: project_uuid,
    };
    insert_audit_in_resource_project(tx, &entry).await?;
    Ok(())
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct AuditFilter {
    pub action: String,
    pub resource_type: String,
    pub resource_id: String,
    pub actor_user_id: Option<Uuid>,
    pub outcome: String,
    pub occurred_after: Option<DateTime<Utc>>,
    pub occurred_before: Option<DateTime<Utc>>,
}

impl AuditFilter {
    pub fn parse(query: Option<&str>) -> Result<Self, Problem> {
        let outcome = query_param(query, "outcome").unwrap_or_default();
        if !outcome.is_empty() && outcome != "success" && outcome != "failure" {
            return Err(Problem::invalid("outcome", "Use success or failure."));
        }
        let actor_user_id = match query_param(query, "actor_user_id") {
            Some(raw) if !raw.is_empty() => {
                let normalized = ids::parse(&raw)?;
                let parsed = Uuid::parse_str(&normalized)
                    .map_err(|_| Problem::invalid("id", "Use a valid UUID."))?;
                Some(parsed)
            }
            _ => None,
        };
        let occurred_after = parse_time_filter(query, "occurred_after")?;
        let occurred_before = parse_time_filter(query, "occurred_before")?;
        if let (Some(after), Some(before)) = (occurred_after, occurred_before)
            && after > before
        {
            return Err(Problem::invalid(
                "occurred_before",
                "The end must follow the start.",
            ));
        }
        let action = validate_filter_text(query, "action")?;
        let resource_type = validate_filter_text(query, "resource_type")?;
        let resource_id = validate_filter_text(query, "resource_id")?;
        Ok(Self {
            action,
            resource_type,
            resource_id,
            actor_user_id,
            outcome,
            occurred_after,
            occurred_before,
        })
    }
}

fn validate_filter_text(query: Option<&str>, key: &'static str) -> Result<String, Problem> {
    let value = query_param(query, key).unwrap_or_default();
    if value.len() > 200 || value.contains(['\r', '\n']) {
        return Err(Problem::invalid(key, "Invalid audit filter."));
    }
    Ok(value)
}

fn parse_time_filter(
    query: Option<&str>,
    key: &'static str,
) -> Result<Option<DateTime<Utc>>, Problem> {
    let Some(raw) = query_param(query, key).filter(|s| !s.is_empty()) else {
        return Ok(None);
    };
    let parsed = DateTime::parse_from_rfc3339(&raw)
        .map_err(|_| Problem::invalid(key, "Use an RFC3339 date and time."))?;
    Ok(Some(parsed.with_timezone(&Utc)))
}

pub async fn list_audit(
    server: &AccessServer,
    page: &PageCursor,
    filter: &AuditFilter,
    _principal: &Principal,
) -> Result<Reply<CursorPage<Map<String, Value>>>, AccessError> {
    let before_uuid = Uuid::parse_str(&page.before)
        .map_err(|_| Problem::invalid("cursor", "Invalid pagination cursor."))?;
    let rows: Vec<Value> = sqlx::query_scalar(LIST_AUDIT_SQL)
        .bind(before_uuid)
        .bind(&filter.action)
        .bind(&filter.resource_type)
        .bind(&filter.resource_id)
        .bind(filter.actor_user_id)
        .bind(&filter.outcome)
        .bind(filter.occurred_after)
        .bind(filter.occurred_before)
        .bind(page.query_limit_plus_one())
        .fetch_all(server.pool())
        .await?;

    let mut items = Vec::with_capacity(rows.len());
    for row in rows {
        let Value::Object(map) = row else {
            return Err(AccessError::Unexpected("audit_row_not_object"));
        };
        items.push(map);
    }
    let page_body = CursorPage::from_rows(items, page.limit, |item| {
        item.get("id")
            .and_then(Value::as_str)
            .unwrap_or_default()
            .to_owned()
    });
    Ok(Reply::ok(page_body))
}

pub async fn list_audit_handler(
    State(server): State<Arc<AccessServer>>,
    AuthPrincipal(principal): AuthPrincipal,
    page: PageCursor,
    uri: Uri,
) -> Result<Reply<CursorPage<Map<String, Value>>>, AccessError> {
    let filter = AuditFilter::parse(uri.query())?;
    list_audit(&server, &page, &filter, &principal).await
}
