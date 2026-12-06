use std::sync::Arc;

use chrono::{DateTime, Utc};
use olp_access::{
    AccessError, AuditEvent, AuthPrincipal, PathId, Principal, RawReply, Reply, RequestMeta,
};
use olp_domain::problem::Problem;
use sqlx::PgExecutor;
use sqlx::types::Json;
use uuid::Uuid;

use super::config::{load_saml_optional, saml_mapped_role, validate_saml};
use super::types::{SamlConfiguration, SamlFacts, SamlIdentitiesResponse, SamlIdentityItem};
use crate::sessions::change_sign_in_method;
use crate::shared::{ensure_remaining_sign_in, ensure_usable_owner, session_strength};
use crate::state::IdentityState;

pub fn saml_sign_in_role(
    cfg: &SamlConfiguration,
    managed: &str,
    assigned: &str,
    data: Option<&[u8]>,
) -> String {
    if !cfg.enabled {
        return String::new();
    }
    let Some(raw) = data.filter(|bytes| !bytes.is_empty()) else {
        return String::new();
    };
    let Ok(facts) = serde_json::from_slice::<SamlFacts>(raw) else {
        return String::new();
    };
    if facts.email_attribute != cfg.email_attribute
        || facts.groups_attribute != cfg.groups_attribute
    {
        return String::new();
    }
    if managed != "saml" {
        return assigned.to_owned();
    }
    saml_mapped_role(cfg, &facts.email, &facts.groups)
}

type OwnerRow = (
    Json<SamlConfiguration>,
    String,
    String,
    Option<String>,
    Option<String>,
);

pub async fn usable_saml_owner<'e, E>(executor: E) -> Result<bool, AccessError>
where
    E: PgExecutor<'e>,
{
    let rows: Vec<OwnerRow> = sqlx::query_as(
        "SELECT c.document, c.id::text, c.etag::text, u.role_management, i.role_claims::text \
         FROM olp.saml_configuration c \
         LEFT JOIN ( \
             olp.users u JOIN olp.saml_identities i ON i.user_id = u.id \
         ) ON u.active AND u.oidc_authorized AND u.role = 'owner' \
              AND u.access_scope = 'global' \
              AND i.issuer = c.document->>'idp_entity_id' \
         WHERE c.singleton",
    )
    .fetch_all(executor)
    .await?;

    let Some((Json(mut cfg), id, etag, _, _)) = rows.first().cloned() else {
        return Ok(false);
    };
    cfg.id = id;
    cfg.etag = etag;
    if !cfg.enabled || validate_saml(&cfg, Utc::now()).is_err() {
        return Ok(false);
    }
    for (_, _, _, managed, raw_claims) in rows {
        if let Some(managed) = managed
            && saml_sign_in_role(
                &cfg,
                &managed,
                "owner",
                raw_claims.as_deref().map(str::as_bytes),
            ) == "owner"
        {
            return Ok(true);
        }
    }
    Ok(false)
}

type PrincipalIdentityRow = (
    String,
    Option<Json<SamlConfiguration>>,
    Option<String>,
    Option<String>,
    Option<String>,
    Option<String>,
);

pub async fn usable_saml_identities<'e, E>(
    executor: E,
    principal: &Principal,
) -> Result<Vec<String>, AccessError>
where
    E: PgExecutor<'e>,
{
    let user_uuid = Uuid::parse_str(&principal.user.id).map_err(|_| Problem::not_found())?;
    let rows: Vec<PrincipalIdentityRow> = sqlx::query_as(
        "SELECT u.role_management, c.document, c.id::text, c.etag::text, \
                i.id::text, i.role_claims::text \
         FROM olp.users u \
         LEFT JOIN olp.saml_configuration c ON c.singleton \
         LEFT JOIN olp.saml_identities i \
           ON i.user_id = u.id AND i.issuer = c.document->>'idp_entity_id' \
         WHERE u.id = $1",
    )
    .bind(user_uuid)
    .fetch_all(executor)
    .await?;

    let Some((management, Some(Json(mut cfg)), Some(id), Some(etag), _, _)) = rows.first().cloned()
    else {
        if rows.is_empty() {
            return Err(sqlx::Error::RowNotFound.into());
        }
        return Ok(Vec::new());
    };
    cfg.id = id;
    cfg.etag = etag;
    if !cfg.enabled || validate_saml(&cfg, Utc::now()).is_err() {
        return Ok(Vec::new());
    }
    let mut usable = Vec::new();
    for (_, _, _, _, identity_id, raw_claims) in rows {
        if let Some(identity_id) = identity_id
            && !saml_sign_in_role(
                &cfg,
                &management,
                &principal.user.role,
                raw_claims.as_deref().map(str::as_bytes),
            )
            .is_empty()
        {
            usable.push(identity_id);
        }
    }
    Ok(usable)
}

type UserIdentityRow = (
    Json<SamlConfiguration>,
    String,
    String,
    Option<String>,
    Option<String>,
);

pub async fn usable_saml_identities_for<'e, E>(
    executor: E,
    user_id: &str,
    role: &str,
    management: &str,
) -> Result<Vec<String>, AccessError>
where
    E: PgExecutor<'e>,
{
    let user_uuid = Uuid::parse_str(user_id).map_err(|_| Problem::not_found())?;
    let rows: Vec<UserIdentityRow> = sqlx::query_as(
        "SELECT c.document, c.id::text, c.etag::text, i.id::text, i.role_claims::text \
         FROM olp.saml_configuration c \
         LEFT JOIN olp.saml_identities i \
           ON i.user_id = $1 AND i.issuer = c.document->>'idp_entity_id' \
         WHERE c.singleton",
    )
    .bind(user_uuid)
    .fetch_all(executor)
    .await?;

    let Some((Json(mut cfg), id, etag, _, _)) = rows.first().cloned() else {
        return Ok(Vec::new());
    };
    cfg.id = id;
    cfg.etag = etag;
    if !cfg.enabled || validate_saml(&cfg, Utc::now()).is_err() {
        return Ok(Vec::new());
    }
    let mut usable = Vec::new();
    for (_, _, _, identity_id, raw_claims) in rows {
        if let Some(identity_id) = identity_id
            && !saml_sign_in_role(
                &cfg,
                management,
                role,
                raw_claims.as_deref().map(str::as_bytes),
            )
            .is_empty()
        {
            usable.push(identity_id);
        }
    }
    Ok(usable)
}

type IdentityListRow = (
    String,
    String,
    String,
    String,
    DateTime<Utc>,
    Option<DateTime<Utc>>,
);

pub async fn get_saml_identities(
    state: Arc<IdentityState>,
    AuthPrincipal(principal): AuthPrincipal,
) -> Result<Reply<SamlIdentitiesResponse>, AccessError> {
    let user_uuid = Uuid::parse_str(&principal.user.id).map_err(|_| Problem::not_found())?;
    let rows: Vec<IdentityListRow> = sqlx::query_as(
        "SELECT id::text, issuer, subject, email_at_link, created_at, last_login_at \
         FROM olp.saml_identities \
         WHERE user_id = $1 \
         ORDER BY created_at, id",
    )
    .bind(user_uuid)
    .fetch_all(state.access().pool())
    .await?;

    let items = rows
        .into_iter()
        .map(|row| SamlIdentityItem {
            id: row.0,
            issuer: row.1,
            subject: row.2,
            email_at_link: row.3,
            created_at: row.4,
            last_login_at: row.5,
        })
        .collect();

    let usable = usable_saml_identities(state.access().pool(), &principal).await?;
    let cfg = load_saml_optional(state.access().pool()).await?;

    Ok(Reply::ok(SamlIdentitiesResponse {
        items,
        linking_available: cfg.is_some_and(|c| c.enabled),
        reauthentication_available: !usable.is_empty(),
    }))
}

pub async fn unlink_saml(
    state: Arc<IdentityState>,
    meta: RequestMeta,
    PathId(identity_id): PathId,
) -> Result<RawReply, AccessError> {
    let identity_uuid = identity_id.as_uuid();
    let id_str = identity_id.to_string();
    let state_clone = Arc::clone(&state);
    let meta_clone = meta.clone();

    state
        .access()
        .transact(
            &meta,
            move |tx, principal| {
                Box::pin(async move {
                    let user_uuid =
                        Uuid::parse_str(&principal.user.id).map_err(|_| Problem::not_found())?;
                    let found: Option<String> = sqlx::query_scalar(
                        "SELECT user_id::text FROM olp.saml_identities \
                         WHERE id = $1 AND user_id = $2 FOR UPDATE",
                    )
                    .bind(identity_uuid)
                    .bind(user_uuid)
                    .fetch_optional(&mut **tx)
                    .await?;
                    if found.is_none() {
                        return Err(Problem::fail(
                            404,
                            "not_found",
                            "The linked identity was not found.",
                        )
                        .into());
                    }
                    Ok(())
                })
            },
            move |tx, principal, ()| {
                Box::pin(async move {
                    state_clone
                        .access()
                        .consume_recent(tx, &meta_clone.headers, principal, "saml_unlink", &id_str)
                        .await?;
                    let user_uuid =
                        Uuid::parse_str(&principal.user.id).map_err(|_| Problem::not_found())?;
                    sqlx::query("DELETE FROM olp.saml_identities WHERE id = $1 AND user_id = $2")
                        .bind(identity_uuid)
                        .bind(user_uuid)
                        .execute(&mut **tx)
                        .await?;
                    ensure_remaining_sign_in(tx, state_clone.access(), principal).await?;
                    ensure_usable_owner(tx, state_clone.access().local_login_disabled()).await?;
                    let strength = session_strength(&mut **tx, &principal.session_id).await?;
                    let session = change_sign_in_method(
                        &state_clone,
                        &meta_clone,
                        tx,
                        &principal.user.id,
                        strength,
                    )
                    .await?;
                    let mut reply = Reply::no_content().with_cookies(session.cookies);
                    if let Some(csrf) = session.csrf {
                        reply = reply.with_csrf(csrf);
                    }
                    Ok((
                        reply,
                        AuditEvent::success("saml.unlink", "saml_identity", id_str),
                    ))
                })
            },
        )
        .await
}
