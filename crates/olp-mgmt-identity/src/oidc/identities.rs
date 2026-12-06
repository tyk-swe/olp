use std::collections::BTreeSet;
use std::sync::Arc;

use chrono::{DateTime, Utc};
use olp_access::{
    AccessError, AuditEvent, AuthPrincipal, PathId, Principal, RawReply, Reply, RequestMeta,
};
use olp_domain::problem::Problem;
use olp_platform::secrets::SealPurpose;
use serde::{Deserialize, Serialize};
use sqlx::PgExecutor;
use sqlx::types::Json;
use uuid::Uuid;

use crate::federated::{RoleMappingPolicy, resolve_mapped_role};
use crate::oidc::config::{OidcConfiguration, OidcRoleClaims};
use crate::saml;
use crate::sessions::change_sign_in_method;
use crate::shared::{ensure_remaining_sign_in, ensure_usable_owner, session_strength};
use crate::state::IdentityState;

#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct OidcIdentityItem {
    pub id: String,
    pub issuer: String,
    pub email_at_link: Option<String>,
    pub created_at: DateTime<Utc>,
    pub last_login_at: Option<DateTime<Utc>>,
    pub can_unlink: bool,
}

#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct OidcIdentitiesResponse {
    pub items: Vec<OidcIdentityItem>,
    pub linking_available: bool,
    pub has_local_password: bool,
    pub oidc_reauthentication_available: bool,
}

pub fn mapped_role(cfg: &OidcConfiguration, address: &str, groups: &[String]) -> String {
    let policy = RoleMappingPolicy {
        default_role: cfg.default_role.clone(),
        email_mappings: cfg.email_role_mappings.clone(),
        group_mappings: cfg.group_role_mappings.clone(),
    };
    resolve_mapped_role(&policy, address, groups)
}

pub fn oidc_sign_in_role(
    cfg: &OidcConfiguration,
    locally_managed: bool,
    role: &str,
    claims: Option<&OidcRoleClaims>,
) -> String {
    if !cfg.has_client_secret {
        return String::new();
    }
    let Some(claims) = claims else {
        return String::new();
    };
    if claims.client_id != cfg.client_id
        || claims.email_claim != cfg.email_claim
        || claims.groups_claim != cfg.groups_claim
    {
        return String::new();
    }
    if claims.scopes.is_empty() {
        return String::new();
    }
    for scope in &claims.scopes {
        if !cfg.scopes.iter().any(|s| s == scope) {
            return String::new();
        }
    }
    if locally_managed {
        return role.to_owned();
    }
    mapped_role(cfg, &claims.email, &claims.groups)
}

type UsableOwnerRow = (
    Json<OidcConfiguration>,
    bool,
    bool,
    Option<Json<OidcRoleClaims>>,
);

pub async fn usable_oidc_owner<'e, E>(executor: E) -> Result<bool, AccessError>
where
    E: PgExecutor<'e>,
{
    let rows: Vec<UsableOwnerRow> = sqlx::query_as(
        "SELECT c.document, \
                EXISTS(SELECT 1 FROM olp.secrets s WHERE s.id = c.id AND s.purpose = $1), \
                u.role_management <> 'oidc', \
                i.role_claims \
         FROM olp.oidc_configuration c \
         JOIN olp.oidc_identities i ON i.issuer = (c.document ->> 'issuer') \
         JOIN olp.users u ON u.id = i.user_id \
         WHERE c.singleton \
           AND COALESCE((c.document ->> 'enabled')::boolean, false) \
           AND u.active AND u.oidc_authorized AND u.role = 'owner' AND u.access_scope = 'global'",
    )
    .bind(SealPurpose::OidcClientSecret.as_str())
    .fetch_all(executor)
    .await?;
    for (Json(mut cfg), has_secret, locally_managed, claims) in rows {
        cfg.has_client_secret = has_secret;
        let role = oidc_sign_in_role(
            &cfg,
            locally_managed,
            "owner",
            claims.as_ref().map(|c| &c.0),
        );
        if role == "owner" {
            return Ok(true);
        }
    }
    Ok(false)
}

type UsableIdentityRow = (
    Json<OidcConfiguration>,
    bool,
    String,
    Option<Json<OidcRoleClaims>>,
);

pub async fn usable_oidc_identities<'e, E>(
    executor: E,
    principal: &Principal,
    local: bool,
) -> Result<BTreeSet<String>, AccessError>
where
    E: PgExecutor<'e>,
{
    let user_uuid = Uuid::parse_str(&principal.user.id).map_err(|_| Problem::not_found())?;
    let rows: Vec<UsableIdentityRow> = sqlx::query_as(
        "SELECT c.document, \
                EXISTS(SELECT 1 FROM olp.secrets s WHERE s.id = c.id AND s.purpose = $1), \
                i.id::text, \
                i.role_claims \
         FROM olp.oidc_configuration c \
         JOIN olp.oidc_identities i ON i.issuer = (c.document ->> 'issuer') \
         WHERE c.singleton \
           AND COALESCE((c.document ->> 'enabled')::boolean, false) \
           AND i.user_id = $2",
    )
    .bind(SealPurpose::OidcClientSecret.as_str())
    .bind(user_uuid)
    .fetch_all(executor)
    .await?;
    let mut usable = BTreeSet::new();
    for (Json(mut cfg), has_secret, id, claims) in rows {
        cfg.has_client_secret = has_secret;
        let role = oidc_sign_in_role(
            &cfg,
            local,
            &principal.user.role,
            claims.as_ref().map(|c| &c.0),
        );
        if !role.is_empty() {
            usable.insert(id);
        }
    }
    Ok(usable)
}

type IdentityRow = (
    String,
    String,
    Option<String>,
    DateTime<Utc>,
    Option<DateTime<Utc>>,
);

pub async fn list_identities(
    state: Arc<IdentityState>,
    AuthPrincipal(principal): AuthPrincipal,
) -> Result<Reply<OidcIdentitiesResponse>, AccessError> {
    let pool = state.access().pool();
    let user_uuid = Uuid::parse_str(&principal.user.id).map_err(|_| Problem::not_found())?;
    let (local, local_enabled, enabled, locally_managed): (bool, bool, bool, bool) =
        sqlx::query_as(
            "SELECT password_hash IS NOT NULL, \
                    COALESCE((SELECT value = 'true' FROM olp.settings WHERE key = 'auth.local_login_enabled'), true), \
                    COALESCE((SELECT (document ->> 'enabled')::boolean FROM olp.oidc_configuration WHERE singleton), false), \
                    role_management <> 'oidc' \
             FROM olp.users WHERE id = $1",
        )
        .bind(user_uuid)
        .fetch_one(pool)
        .await?;
    let usable = usable_oidc_identities(pool, &principal, locally_managed).await?;
    let saml_usable = saml::usable_saml_identities(pool, &principal).await?;
    let has_fallback = locally_managed
        && ((local && local_enabled && !state.access().local_login_disabled())
            || !saml_usable.is_empty());
    let rows: Vec<IdentityRow> = sqlx::query_as(
        "SELECT id::text, issuer, email_at_link, created_at, last_login_at \
         FROM olp.oidc_identities \
         WHERE user_id = $1 ORDER BY created_at, id LIMIT 100",
    )
    .bind(user_uuid)
    .fetch_all(pool)
    .await?;
    let items = rows
        .into_iter()
        .map(|(id, issuer, email_at_link, created_at, last_login_at)| {
            let remaining = usable
                .len()
                .saturating_sub(usize::from(usable.contains(&id)));
            OidcIdentityItem {
                id,
                issuer,
                email_at_link,
                created_at,
                last_login_at,
                can_unlink: remaining > 0 || has_fallback,
            }
        })
        .collect();
    Ok(Reply::ok(OidcIdentitiesResponse {
        items,
        linking_available: enabled,
        has_local_password: local,
        oidc_reauthentication_available: !usable.is_empty(),
    }))
}

pub async fn unlink_identity(
    state: Arc<IdentityState>,
    meta: RequestMeta,
    PathId(identity_id): PathId,
) -> Result<RawReply, AccessError> {
    let id_uuid = identity_id.as_uuid();
    let id_str = id_uuid.to_string();
    let state_clone = Arc::clone(&state);
    let meta_clone = meta.clone();
    state
        .access()
        .transact(
            &meta,
            move |tx, principal| {
                Box::pin(async move {
                    let owner: String = sqlx::query_scalar(
                        "SELECT user_id::text FROM olp.oidc_identities WHERE id = $1 FOR UPDATE",
                    )
                    .bind(id_uuid)
                    .fetch_one(&mut **tx)
                    .await?;
                    if owner != principal.user.id {
                        return Err(Problem::forbidden().into());
                    }
                    Ok(())
                })
            },
            move |tx, principal, ()| {
                Box::pin(async move {
                    state_clone
                        .access()
                        .consume_recent(tx, &meta_clone.headers, principal, "oidc_unlink", &id_str)
                        .await?;
                    sqlx::query("DELETE FROM olp.oidc_identities WHERE id = $1")
                        .bind(id_uuid)
                        .execute(&mut **tx)
                        .await?;
                    ensure_remaining_sign_in(tx, state_clone.access(), principal).await?;
                    ensure_usable_owner(tx, state_clone.access().local_login_disabled()).await?;
                    let strength = session_strength(&mut **tx, &principal.session_id).await?;
                    let rotated = change_sign_in_method(
                        &state_clone,
                        &meta_clone,
                        tx,
                        &principal.user.id,
                        strength,
                    )
                    .await?;
                    let mut reply = Reply::no_content().with_cookies(rotated.cookies);
                    if let Some(csrf) = rotated.csrf {
                        reply = reply.with_csrf(csrf);
                    }
                    Ok((
                        reply,
                        AuditEvent::success("oidc.unlink", "oidc_identity", id_str),
                    ))
                })
            },
        )
        .await
}
