use std::collections::BTreeMap;
use std::sync::Arc;

use http::Method;
use olp_access::{
    AccessError, AccessServer, AuditEvent, CursorPage, ManagementRouter, Operation, PageCursor,
    PathId, PreflightOutcome, Principal, RawReply, Reply, RequestMeta, RouterError, StrictJson,
    advance_authority, check_if_match, unlocked,
};
use olp_domain::ids::new_uuid_v7;
use olp_domain::problem::Problem;
use serde_json::Value;
use sqlx::types::Json;
use sqlx::{AssertSqlSafe, PgExecutor, Postgres, Transaction};
use uuid::Uuid;

use super::cache::fetch;
use super::config::{Config, validate_workload_config, workload_policy};
use crate::keys::refs::{
    added_key_agent_resources, check_key_agent_resources, check_route_group_names,
};
use crate::projects::check_limit_templates;
use crate::state::IdentityState;

const WORKLOAD_ISSUER_JSON: &str = "i.document||jsonb_build_object(\
    'id',i.id,'etag',i.etag,'created_at',i.created_at,'updated_at',i.updated_at,'created_by',i.created_by)";

const SELECT_WORKLOAD_ISSUER: &str =
    "SELECT id::text, document, etag::text FROM olp.workload_issuers WHERE issuer = $1";

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct StoredWorkloadIssuer {
    pub id: String,
    pub config: Config,
    pub etag: String,
}

pub fn register(
    router: ManagementRouter<Arc<AccessServer>>,
    state: &Arc<IdentityState>,
) -> Result<ManagementRouter<Arc<AccessServer>>, RouterError> {
    let s1 = Arc::clone(state);
    let router = router.route(
        Method::GET,
        "/api/v1/workload-issuers",
        move |cursor: PageCursor| {
            let s = Arc::clone(&s1);
            async move { list_workload_issuers(s, cursor).await }
        },
    )?;
    let s2 = Arc::clone(state);
    let router = router.route(
        Method::POST,
        "/api/v1/workload-issuers",
        move |meta: RequestMeta, StrictJson(input): StrictJson<Config>| {
            let s = Arc::clone(&s2);
            async move { create_workload_issuer(s, meta, input).await }
        },
    )?;
    let s3 = Arc::clone(state);
    let router = router.route(
        Method::GET,
        "/api/v1/workload-issuers/{issuer_id}",
        move |PathId(id): PathId| {
            let s = Arc::clone(&s3);
            async move { get_workload_issuer(s, id.to_string()).await }
        },
    )?;
    let s4 = Arc::clone(state);
    router.route(
        Method::PUT,
        "/api/v1/workload-issuers/{issuer_id}",
        move |meta: RequestMeta, PathId(id): PathId, StrictJson(input): StrictJson<Config>| {
            let s = Arc::clone(&s4);
            async move { put_workload_issuer(s, meta, id.to_string(), input).await }
        },
    )
}

pub async fn read_workload_issuer_documents<'e, E>(executor: E) -> Result<Vec<Config>, AccessError>
where
    E: PgExecutor<'e>,
{
    let rows: Vec<Json<Config>> =
        sqlx::query_scalar("SELECT document FROM olp.workload_issuers ORDER BY issuer")
            .fetch_all(executor)
            .await?;
    Ok(rows.into_iter().map(|r| r.0).collect())
}

pub async fn find_workload_issuer<'e, E>(
    executor: E,
    issuer: &str,
) -> Result<Option<StoredWorkloadIssuer>, AccessError>
where
    E: PgExecutor<'e>,
{
    let row: Option<(String, Json<Config>, String)> = sqlx::query_as(SELECT_WORKLOAD_ISSUER)
        .bind(issuer)
        .fetch_optional(executor)
        .await?;
    Ok(row.map(|(id, config, etag)| StoredWorkloadIssuer {
        id,
        config: config.0,
        etag,
    }))
}

pub async fn lock_workload_issuer(
    tx: &mut Transaction<'_, Postgres>,
    issuer: &str,
) -> Result<Option<StoredWorkloadIssuer>, AccessError> {
    let sql = format!("{SELECT_WORKLOAD_ISSUER} FOR UPDATE");
    let row: Option<(String, Json<Config>, String)> = sqlx::query_as(AssertSqlSafe(sql))
        .bind(issuer)
        .fetch_optional(&mut **tx)
        .await?;
    Ok(row.map(|(id, config, etag)| StoredWorkloadIssuer {
        id,
        config: config.0,
        etag,
    }))
}

async fn list_workload_issuers(
    state: Arc<IdentityState>,
    cursor: PageCursor,
) -> Result<Reply<CursorPage<Value>>, AccessError> {
    let before = Uuid::parse_str(&cursor.before)
        .map_err(|_| Problem::invalid("cursor", "Invalid pagination cursor."))?;
    let sql = format!(
        "SELECT {WORKLOAD_ISSUER_JSON} FROM olp.workload_issuers i \
         WHERE id < $1 ORDER BY id DESC LIMIT $2"
    );
    let rows: Vec<Value> = sqlx::query_scalar(AssertSqlSafe(sql))
        .bind(before)
        .bind(cursor.query_limit_plus_one())
        .fetch_all(state.access().pool())
        .await?;
    Ok(Reply::ok(CursorPage::from_rows(rows, cursor.limit, |v| {
        v.get("id")
            .and_then(Value::as_str)
            .unwrap_or_default()
            .to_owned()
    })))
}

async fn get_workload_issuer(
    state: Arc<IdentityState>,
    id: String,
) -> Result<Reply<Value>, AccessError> {
    let uuid = Uuid::parse_str(&id).map_err(|_| Problem::not_found())?;
    let sql = format!(
        "SELECT {WORKLOAD_ISSUER_JSON}, i.etag::text FROM olp.workload_issuers i WHERE id = $1"
    );
    let (data, etag): (Value, String) = sqlx::query_as(AssertSqlSafe(sql))
        .bind(uuid)
        .fetch_one(state.access().pool())
        .await?;
    Ok(Reply::detail(data, etag))
}

async fn fetch_workload_keys(state: &IdentityState, input: &Config) -> Result<(), Problem> {
    fetch(state.identity_http(), &input.jwks_url)
        .await
        .map(|_| ())
        .map_err(|_| {
            Problem::fail(
                422,
                "workload_keys_unavailable",
                "The public signing keys are unavailable or outside identity egress policy.",
            )
        })
}

async fn create_workload_issuer(
    state: Arc<IdentityState>,
    meta: RequestMeta,
    input: Config,
) -> Result<RawReply, AccessError> {
    validate_workload_config(&input)?;
    if let PreflightOutcome::Replayed(reply) =
        state.access().preflight(&meta, &input, unlocked).await?
    {
        return Ok(reply);
    }
    if input.enabled {
        fetch_workload_keys(&state, &input).await?;
    }
    let id = new_uuid_v7();
    let input_for_tx = input.clone();
    let state_clone = Arc::clone(&state);
    state
        .access()
        .mutate(&meta, &input, unlocked, move |tx, principal, ()| {
            Box::pin(async move {
                let (reply, event) =
                    write_workload_issuer(&state_clone, tx, principal, &id, &input_for_tx, true)
                        .await?;
                let etag = reply.etag.unwrap_or_default();
                let body = reply.body.unwrap_or(Value::Null);
                let created = Reply::created(body)
                    .with_etag(etag)
                    .with_location(format!("/api/v1/workload-issuers/{id}"));
                Ok((created, event))
            })
        })
        .await
}

async fn put_workload_issuer(
    state: Arc<IdentityState>,
    meta: RequestMeta,
    id: String,
    input: Config,
) -> Result<RawReply, AccessError> {
    validate_workload_config(&input)?;
    let uuid = Uuid::parse_str(&id).map_err(|_| Problem::not_found())?;
    let meta_headers = meta.headers.clone();
    let issuer_check = input.issuer.clone();
    let jwks_check = input.jwks_url.clone();
    let enabled_check = input.enabled;
    let needs_fetch = state
        .access()
        .run(&meta, move |tx, _principal| {
            Box::pin(async move {
                let (etag, issuer, keys_url, enabled): (String, String, String, bool) =
                    sqlx::query_as(
                        "SELECT etag::text, issuer, document->>'jwks_url', \
                                (document->>'enabled')::boolean \
                         FROM olp.workload_issuers WHERE id = $1",
                    )
                    .bind(uuid)
                    .fetch_one(&mut **tx)
                    .await?;
                check_if_match(&meta_headers, &etag)?;
                if issuer != issuer_check {
                    return Err(Problem::invalid(
                        "issuer",
                        "An issuer URL is immutable; disable it and register a new issuer.",
                    )
                    .into());
                }
                let fetch_needed = enabled_check && (!enabled || keys_url != jwks_check);
                Ok((fetch_needed, AuditEvent::default()))
            })
        })
        .await?;
    if needs_fetch {
        fetch_workload_keys(&state, &input).await?;
    }
    let meta_headers_tx = meta.headers.clone();
    let issuer_for_lock = input.issuer.clone();
    let state_clone = Arc::clone(&state);
    state
        .access()
        .transact(
            &meta,
            move |tx, _principal| {
                Box::pin(async move {
                    let (etag, issuer): (String, String) = sqlx::query_as(
                        "SELECT etag::text, issuer FROM olp.workload_issuers WHERE id = $1 FOR UPDATE",
                    )
                    .bind(uuid)
                    .fetch_one(&mut **tx)
                    .await?;
                    check_if_match(&meta_headers_tx, &etag)?;
                    if issuer != issuer_for_lock {
                        return Err(Problem::invalid(
                            "issuer",
                            "An issuer URL is immutable; disable it and register a new issuer.",
                        )
                        .into());
                    }
                    Ok(())
                })
            },
            move |tx, principal, ()| {
                Box::pin(async move {
                    write_workload_issuer(&state_clone, tx, principal, &id, &input, false).await
                })
            },
        )
        .await
}

async fn write_workload_issuer(
    state: &IdentityState,
    tx: &mut Transaction<'_, Postgres>,
    principal: &Principal,
    id: &str,
    input: &Config,
    create: bool,
) -> Result<(Reply<Value>, AuditEvent), AccessError> {
    let etag = store_workload_issuer(state.access(), tx, principal, id, input, create).await?;
    let uuid = Uuid::parse_str(id).map_err(|_| Problem::not_found())?;
    let sql = format!("SELECT {WORKLOAD_ISSUER_JSON} FROM olp.workload_issuers i WHERE id = $1");
    let output: Value = sqlx::query_scalar(AssertSqlSafe(sql))
        .bind(uuid)
        .fetch_one(&mut **tx)
        .await?;
    let action = if create {
        "workload_issuer.create"
    } else {
        "workload_issuer.update"
    };
    Ok((
        Reply::detail(output, etag),
        AuditEvent::success(action, "workload_issuer", id),
    ))
}

pub async fn store_workload_issuer(
    server: &AccessServer,
    tx: &mut Transaction<'_, Postgres>,
    principal: &Principal,
    id: &str,
    input: &Config,
    create: bool,
) -> Result<String, AccessError> {
    principal.authorize(Operation::Access)?;
    validate_workload_config(input)?;
    let uuid = Uuid::parse_str(id).map_err(|_| Problem::not_found())?;
    let previous = if create {
        Config::default()
    } else {
        let (issuer, prev): (String, Json<Config>) = sqlx::query_as(
            "SELECT issuer, document FROM olp.workload_issuers WHERE id = $1 FOR UPDATE",
        )
        .bind(uuid)
        .fetch_one(&mut **tx)
        .await?;
        if issuer != input.issuer {
            return Err(Problem::invalid("issuer", "The issuer URL is immutable.").into());
        }
        prev.0
    };
    validate_issuer_mappings(server, tx, principal, input, &previous).await?;
    if !create {
        validate_workload_bindings(&mut **tx, id, input).await?;
        update_enrolled_workload_policies(tx, uuid, input).await?;
    }
    persist_workload_issuer_row(tx, principal, uuid, input, create).await
}

async fn validate_issuer_mappings(
    server: &AccessServer,
    tx: &mut Transaction<'_, Postgres>,
    principal: &Principal,
    input: &Config,
    previous: &Config,
) -> Result<(), AccessError> {
    for mapping in &input.mappings {
        let project = Some(mapping.project_id.as_str());
        server
            .require_project(&mut **tx, principal, project)
            .await?;
        if !input.enabled {
            continue;
        }
        check_limit_templates(&mut **tx, project, &[Some(mapping.limit_template.as_str())]).await?;
        let mut resources = workload_policy(mapping);
        if previous.enabled
            && let Some(old) = previous
                .mappings
                .iter()
                .find(|m| m.name == mapping.name && m.project_id == mapping.project_id)
        {
            resources = added_key_agent_resources(&resources, &workload_policy(old));
        }
        check_key_agent_resources(tx, &resources, project).await?;
        check_route_group_names(&mut **tx, &mapping.route_groups, project).await?;
    }
    Ok(())
}

async fn update_enrolled_workload_policies(
    tx: &mut Transaction<'_, Postgres>,
    issuer_uuid: Uuid,
    input: &Config,
) -> Result<(), AccessError> {
    for mapping in &input.mappings {
        let policy = serde_json::to_value(workload_policy(mapping))
            .map_err(|_| AccessError::Unexpected("policy_encode_failed"))?;
        let next_etag = Uuid::parse_str(&new_uuid_v7()).map_err(|_| Problem::not_found())?;
        sqlx::query(
            "UPDATE olp.api_keys SET policy = $3, etag = $4 \
             WHERE workload_issuer_id = $1 AND workload_mapping = $2",
        )
        .bind(issuer_uuid)
        .bind(&mapping.name)
        .bind(policy)
        .bind(next_etag)
        .execute(&mut **tx)
        .await?;
    }
    Ok(())
}

async fn persist_workload_issuer_row(
    tx: &mut Transaction<'_, Postgres>,
    principal: &Principal,
    uuid: Uuid,
    input: &Config,
    create: bool,
) -> Result<String, AccessError> {
    let etag = new_uuid_v7();
    let etag_uuid = Uuid::parse_str(&etag).map_err(|_| Problem::not_found())?;
    let data = serde_json::to_value(input)
        .map_err(|_| AccessError::Unexpected("workload_config_encode_failed"))?;
    if create {
        let count: i64 = sqlx::query_scalar("SELECT count(*) FROM olp.workload_issuers")
            .fetch_one(&mut **tx)
            .await?;
        if count >= 64 {
            return Err(Problem::invalid(
                "issuer",
                "At most 64 workload issuers can be registered.",
            )
            .into());
        }
        let creator = Uuid::parse_str(principal.user_id()).map_err(|_| Problem::not_found())?;
        sqlx::query(
            "INSERT INTO olp.workload_issuers(id, issuer, document, created_by, etag) \
             VALUES($1, $2, $3, $4, $5)",
        )
        .bind(uuid)
        .bind(&input.issuer)
        .bind(data)
        .bind(creator)
        .bind(etag_uuid)
        .execute(&mut **tx)
        .await?;
    } else {
        sqlx::query(
            "UPDATE olp.workload_issuers SET document = $2, etag = $3, updated_at = now() \
             WHERE id = $1",
        )
        .bind(uuid)
        .bind(data)
        .bind(etag_uuid)
        .execute(&mut **tx)
        .await?;
    }
    advance_authority(tx).await?;
    Ok(etag)
}

pub async fn validate_workload_bindings<'e, E>(
    executor: E,
    id: &str,
    input: &Config,
) -> Result<(), AccessError>
where
    E: PgExecutor<'e>,
{
    let uuid = Uuid::parse_str(id).map_err(|_| Problem::not_found())?;
    let rows: Vec<(String, String)> = sqlx::query_as(
        "SELECT DISTINCT workload_mapping, project_id::text \
         FROM olp.api_keys WHERE workload_issuer_id = $1",
    )
    .bind(uuid)
    .fetch_all(executor)
    .await?;
    let bindings: BTreeMap<String, String> = rows.into_iter().collect();
    for (name, project) in bindings {
        let found = input
            .mappings
            .iter()
            .any(|m| m.name == name && m.project_id == project);
        if !found {
            return Err(Problem::fail(
                409,
                "workload_mapping_in_use",
                "A registered principal's mapping and project cannot be removed or reassigned; disable the issuer to stop access.",
            )
            .into());
        }
    }
    Ok(())
}
