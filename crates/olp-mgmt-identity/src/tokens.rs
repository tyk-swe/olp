use std::collections::HashSet;
use std::sync::Arc;

use chrono::{DateTime, Duration, Utc};
use http::Method;
use olp_access::{
    AccessError, AccessServer, AuditEvent, CursorPage, ManagementRouter, Operation, PageCursor,
    PathId, RawReply, Reply, RequestMeta, RouterError, StrictJson, check_if_match, unlocked,
};
use olp_domain::ids::new_uuid_v7;
use olp_domain::problem::{Problem, validate_text};
use olp_platform::secrets::{DigestPurpose, random_token};
use serde::{Deserialize, Serialize};
use sqlx::types::Json;
use sqlx::{Postgres, Transaction};
use uuid::Uuid;

use crate::state::IdentityState;

const LIST_TOKENS_SQL: &str = "\
SELECT t.id::text, t.lookup_id, t.name, t.scopes, t.all_projects, t.project_ids, \
       t.created_by::text, u.email, t.etag::text, t.expires_at, t.revoked_at, t.created_at \
FROM olp.management_tokens t JOIN olp.users u ON u.id = t.created_by \
WHERE t.id < $1 ORDER BY t.id DESC LIMIT $2";

const GET_TOKEN_SQL: &str = "\
SELECT t.id::text, t.lookup_id, t.name, t.scopes, t.all_projects, t.project_ids, \
       t.created_by::text, u.email, t.etag::text, t.expires_at, t.revoked_at, t.created_at \
FROM olp.management_tokens t JOIN olp.users u ON u.id = t.created_by \
WHERE t.id = $1";

#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct ManagementTokenInput {
    #[serde(default)]
    pub name: String,
    #[serde(default)]
    pub scopes: Vec<String>,
    pub expires_at: Option<DateTime<Utc>>,
    pub project_ids: Option<Vec<String>>,
}

#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct ManagementTokenRecord {
    pub id: String,
    pub lookup_id: String,
    pub name: String,
    pub scopes: Vec<String>,
    pub all_projects: bool,
    pub project_ids: Vec<String>,
    pub created_by: String,
    pub created_by_email: String,
    pub etag: String,
    pub expires_at: DateTime<Utc>,
    pub revoked_at: Option<DateTime<Utc>>,
    pub created_at: DateTime<Utc>,
}

#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct CreatedManagementToken {
    #[serde(flatten)]
    pub record: ManagementTokenRecord,
    pub secret: String,
}

#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct RevokedManagementToken {
    pub id: String,
    pub etag: String,
}

type TokenRow = (
    String,
    String,
    String,
    Json<Vec<String>>,
    bool,
    Json<Vec<String>>,
    String,
    String,
    String,
    DateTime<Utc>,
    Option<DateTime<Utc>>,
    DateTime<Utc>,
);

fn token_from_row(row: TokenRow) -> ManagementTokenRecord {
    ManagementTokenRecord {
        id: row.0,
        lookup_id: row.1,
        name: row.2,
        scopes: row.3.0,
        all_projects: row.4,
        project_ids: row.5.0,
        created_by: row.6,
        created_by_email: row.7,
        etag: row.8,
        expires_at: row.9,
        revoked_at: row.10,
        created_at: row.11,
    }
}

pub fn register(
    router: ManagementRouter<Arc<AccessServer>>,
    state: &Arc<IdentityState>,
) -> Result<ManagementRouter<Arc<AccessServer>>, RouterError> {
    let s1 = Arc::clone(state);
    let router = router.route(
        Method::GET,
        "/api/v1/management-tokens",
        move |cursor: PageCursor| {
            let s = Arc::clone(&s1);
            async move { list_tokens(s, cursor).await }
        },
    )?;
    let s2 = Arc::clone(state);
    let router = router.route(
        Method::POST,
        "/api/v1/management-tokens",
        move |meta: RequestMeta, StrictJson(input): StrictJson<ManagementTokenInput>| {
            let s = Arc::clone(&s2);
            async move { create_token(s, meta, input).await }
        },
    )?;
    let s3 = Arc::clone(state);
    let router = router.route(
        Method::GET,
        "/api/v1/management-tokens/{management_token_id}",
        move |PathId(id): PathId| {
            let s = Arc::clone(&s3);
            async move { get_token(s, id.as_uuid()).await }
        },
    )?;
    let s4 = Arc::clone(state);
    router.route(
        Method::POST,
        "/api/v1/management-tokens/{management_token_id}/revoke",
        move |meta: RequestMeta, PathId(id): PathId| {
            let s = Arc::clone(&s4);
            async move { revoke_token(s, meta, id.as_uuid()).await }
        },
    )
}

pub fn validate_management_token_at(
    input: &ManagementTokenInput,
    now: DateTime<Utc>,
) -> Result<Vec<String>, Problem> {
    validate_text("name", &input.name, 100)?;
    let delegable = Operation::token_scopes();
    if input.scopes.is_empty() || input.scopes.len() > delegable.len() {
        return Err(Problem::invalid(
            "scopes",
            format!("Select 1\u{2013}{} unique scopes.", delegable.len()),
        ));
    }
    let mut seen_scopes = HashSet::with_capacity(input.scopes.len());
    for scope in &input.scopes {
        let Some(op) = Operation::parse(scope) else {
            return Err(Problem::invalid(
                "scopes",
                "Use unique management operation scopes.",
            ));
        };
        if !op.is_delegable() || !seen_scopes.insert(scope.as_str()) {
            return Err(Problem::invalid(
                "scopes",
                "Use unique management operation scopes.",
            ));
        }
    }
    let project_ids = validate_token_projects(input.project_ids.as_deref())?;
    let Some(expires_at) = input.expires_at else {
        return Err(Problem::invalid("expires_at", "Choose an expiry."));
    };
    if expires_at <= now || expires_at > now + Duration::days(366) {
        return Err(Problem::invalid(
            "expires_at",
            "Choose a future expiry no more than 366 days ahead.",
        ));
    }
    Ok(project_ids)
}

fn validate_token_projects(raw: Option<&[String]>) -> Result<Vec<String>, Problem> {
    let Some(ids) = raw else {
        return Ok(Vec::new());
    };
    if ids.is_empty() || ids.len() > 100 {
        return Err(Problem::invalid(
            "project_ids",
            "Select 1\u{2013}100 unique projects, or omit the field for all projects.",
        ));
    }
    let mut seen = HashSet::with_capacity(ids.len());
    let mut normalized = Vec::with_capacity(ids.len());
    for raw_id in ids {
        let Ok(parsed) = Uuid::parse_str(raw_id) else {
            return Err(Problem::invalid(
                "project_ids",
                "Use unique project identifiers.",
            ));
        };
        let canonical = parsed.to_string();
        if !seen.insert(canonical.clone()) {
            return Err(Problem::invalid(
                "project_ids",
                "Use unique project identifiers.",
            ));
        }
        normalized.push(canonical);
    }
    Ok(normalized)
}

async fn resolve_token_projects(
    tx: &mut Transaction<'_, Postgres>,
    input: &ManagementTokenInput,
) -> Result<Vec<String>, AccessError> {
    let project_ids = validate_management_token_at(input, Utc::now())?;
    if input.project_ids.is_none() {
        return Ok(project_ids);
    }
    let uuids: Vec<Uuid> = project_ids
        .iter()
        .filter_map(|id| Uuid::parse_str(id).ok())
        .collect();
    let known: i64 =
        sqlx::query_scalar("SELECT count(*) FROM olp.projects WHERE id = ANY($1::uuid[])")
            .bind(&uuids)
            .fetch_one(&mut **tx)
            .await?;
    if usize::try_from(known).ok() != Some(project_ids.len()) {
        return Err(Problem::invalid("project_ids", "Every project must exist.").into());
    }
    Ok(project_ids)
}

async fn list_tokens(
    state: Arc<IdentityState>,
    cursor: PageCursor,
) -> Result<Reply<CursorPage<ManagementTokenRecord>>, AccessError> {
    let before = Uuid::parse_str(&cursor.before)
        .map_err(|_| Problem::invalid("cursor", "Invalid pagination cursor."))?;
    let rows: Vec<TokenRow> = sqlx::query_as(LIST_TOKENS_SQL)
        .bind(before)
        .bind(cursor.query_limit_plus_one())
        .fetch_all(state.access().pool())
        .await?;
    let items: Vec<ManagementTokenRecord> = rows.into_iter().map(token_from_row).collect();
    Ok(Reply::ok(CursorPage::from_rows(items, cursor.limit, |r| {
        r.id.clone()
    })))
}

async fn get_token(
    state: Arc<IdentityState>,
    id: Uuid,
) -> Result<Reply<ManagementTokenRecord>, AccessError> {
    let row: TokenRow = sqlx::query_as(GET_TOKEN_SQL)
        .bind(id)
        .fetch_one(state.access().pool())
        .await?;
    let rec = token_from_row(row);
    let etag = rec.etag.clone();
    Ok(Reply::detail(rec, etag))
}

async fn create_token(
    state: Arc<IdentityState>,
    meta: RequestMeta,
    input: ManagementTokenInput,
) -> Result<RawReply, AccessError> {
    let all_projects = input.project_ids.is_none();
    let state_clone = Arc::clone(&state);
    let input_apply = input.clone();
    state
        .access()
        .mutate(&meta, &input, unlocked, move |tx, principal, ()| {
            Box::pin(async move {
                let project_ids = resolve_token_projects(tx, &input_apply).await?;
                let id_str = new_uuid_v7();
                let id = Uuid::parse_str(&id_str).map_err(|_| Problem::not_found())?;
                let lookup = random_token();
                let etag_str = new_uuid_v7();
                let etag = Uuid::parse_str(&etag_str).map_err(|_| Problem::not_found())?;
                let secret = format!("olpm_{lookup}_{}", random_token());
                let name = input_apply.name.trim().to_owned();
                let creator =
                    Uuid::parse_str(&principal.user.id).map_err(|_| Problem::not_found())?;
                let expires_at = input_apply
                    .expires_at
                    .ok_or_else(|| Problem::invalid("expires_at", "Choose an expiry."))?;
                let digest = state_clone
                    .access()
                    .auth_key()
                    .digest(DigestPurpose::ManagementToken, &secret);
                let created_at: DateTime<Utc> = sqlx::query_scalar(
                    "INSERT INTO olp.management_tokens \
                     (id, lookup_id, digest, name, scopes, all_projects, project_ids, created_by, etag, expires_at) \
                     VALUES($1, $2, $3, $4, $5, $6, $7, $8, $9, $10) RETURNING created_at",
                )
                .bind(id)
                .bind(&lookup)
                .bind(digest.as_slice())
                .bind(&name)
                .bind(Json(&input_apply.scopes))
                .bind(all_projects)
                .bind(Json(&project_ids))
                .bind(creator)
                .bind(etag)
                .bind(expires_at)
                .fetch_one(&mut **tx)
                .await?;
                let body = CreatedManagementToken {
                    record: ManagementTokenRecord {
                        id: id_str.clone(),
                        lookup_id: lookup,
                        name,
                        scopes: input_apply.scopes,
                        all_projects,
                        project_ids,
                        created_by: principal.user.id.clone(),
                        created_by_email: principal.user.email.clone(),
                        etag: etag_str.clone(),
                        expires_at,
                        revoked_at: None,
                        created_at,
                    },
                    secret,
                };
                let reply = Reply::created(body)
                    .with_etag(etag_str)
                    .with_location(format!("/api/v1/management-tokens/{id_str}"));
                Ok((
                    reply,
                    AuditEvent::success("management_token.create", "management_token", id_str),
                ))
            })
        })
        .await
}

async fn revoke_token(
    state: Arc<IdentityState>,
    meta: RequestMeta,
    id: Uuid,
) -> Result<RawReply, AccessError> {
    let headers = meta.headers.clone();
    let id_str = id.to_string();
    state
        .access()
        .mutate(
            &meta,
            &serde_json::Value::Null,
            move |tx, _principal| {
                Box::pin(async move {
                    let row: (String, Option<DateTime<Utc>>) = sqlx::query_as(
                        "SELECT etag::text, revoked_at FROM olp.management_tokens WHERE id = $1 FOR UPDATE",
                    )
                    .bind(id)
                    .fetch_one(&mut **tx)
                    .await?;
                    Ok(row)
                })
            },
            move |tx, _principal, (etag, revoked)| {
                Box::pin(async move {
                    check_if_match(&headers, &etag)?;
                    if revoked.is_some() {
                        return Err(Problem::fail(
                            409,
                            "management_token_revoked",
                            "This token is already revoked.",
                        )
                        .into());
                    }
                    let next_etag_str = new_uuid_v7();
                    let next_etag =
                        Uuid::parse_str(&next_etag_str).map_err(|_| Problem::not_found())?;
                    sqlx::query(
                        "UPDATE olp.management_tokens SET revoked_at = now(), etag = $1 WHERE id = $2",
                    )
                    .bind(next_etag)
                    .bind(id)
                    .execute(&mut **tx)
                    .await?;
                    let body = RevokedManagementToken {
                        id: id_str.clone(),
                        etag: next_etag_str.clone(),
                    };
                    Ok((
                        Reply::detail(body, next_etag_str),
                        AuditEvent::success("management_token.revoke", "management_token", id_str),
                    ))
                })
            },
        )
        .await
}
