use std::sync::Arc;

use http::Method;
use olp_access::{
    AccessError, AccessServer, AuditEvent, ManagementRouter, PathParams, RawReply, Reply,
    RequestMeta, RouterError, StrictJson, unlocked, valid_role,
};
use olp_domain::ids::new_uuid_v7;
use olp_domain::problem::{Problem, validate_text};
use serde::Deserialize;
use sqlx::{Postgres, Transaction};
use uuid::Uuid;

use crate::shared::{ensure_usable_owner, load_user, retire_issued_invitations};
use crate::state::IdentityState;
use crate::validation::normalize_email;

#[derive(Deserialize)]
struct RawProvisionInput {
    #[serde(default)]
    email: String,
    #[serde(default)]
    display_name: String,
    #[serde(default)]
    role: String,
    active: Option<bool>,
}

struct ProvisionInput {
    source: String,
    external_id: String,
    email: String,
    display_name: String,
    role: String,
    active: bool,
}

pub fn register(
    router: ManagementRouter<Arc<AccessServer>>,
    state: &Arc<IdentityState>,
) -> Result<ManagementRouter<Arc<AccessServer>>, RouterError> {
    let s1 = Arc::clone(state);
    let router = router.route(
        Method::PUT,
        "/api/v1/provisioning/{source}/users/{external_id}",
        move |meta: RequestMeta,
              params: PathParams,
              StrictJson(raw): StrictJson<RawProvisionInput>| {
            let s = Arc::clone(&s1);
            async move { provision_user(s, meta, params, raw).await }
        },
    )?;
    let s2 = Arc::clone(state);
    router.route(
        Method::DELETE,
        "/api/v1/provisioning/{source}/users/{external_id}",
        move |meta: RequestMeta, params: PathParams| {
            let s = Arc::clone(&s2);
            async move { deprovision_user(s, meta, params).await }
        },
    )
}

pub fn validate_provisioning_id(
    value: &str,
    field: &'static str,
    max_len: usize,
) -> Result<String, Problem> {
    if field == "source" && value == "scim" {
        return Err(Problem::fail(
            409,
            "managed_provisioning_source",
            "Use the SCIM API to manage its identities.",
        ));
    }
    if value.is_empty()
        || value.len() > max_len
        || value.contains('/')
        || value.contains('\r')
        || value.contains('\n')
        || value.chars().any(char::is_control)
    {
        return Err(Problem::invalid(field, "Invalid provisioning identifier."));
    }
    Ok(value.to_owned())
}

fn parse_provision_input(
    params: &PathParams,
    raw: RawProvisionInput,
) -> Result<ProvisionInput, Problem> {
    let source = validate_provisioning_id(params.get("source").unwrap_or_default(), "source", 100)?;
    let external_id = validate_provisioning_id(
        params.get("external_id").unwrap_or_default(),
        "external_id",
        255,
    )?;
    let email = normalize_email(&raw.email)?;
    validate_text("display_name", &raw.display_name, 100)?;
    if !valid_role(&raw.role) {
        return Err(Problem::invalid(
            "role",
            "Use owner, operator, developer, or viewer.",
        ));
    }
    let Some(active) = raw.active else {
        return Err(Problem::invalid("active", "Provide the active state."));
    };
    Ok(ProvisionInput {
        source,
        external_id,
        email,
        display_name: raw.display_name.trim().to_owned(),
        role: raw.role,
        active,
    })
}

async fn lookup_provisioned_user(
    tx: &mut Transaction<'_, Postgres>,
    source: &str,
    external_id: &str,
) -> Result<Option<String>, AccessError> {
    let row: Option<(String, String)> = sqlx::query_as(
        "SELECT pu.user_id::text, u.role_management \
         FROM olp.provisioned_users pu JOIN olp.users u ON u.id = pu.user_id \
         WHERE pu.source = $1 AND pu.external_id = $2 FOR UPDATE",
    )
    .bind(source)
    .bind(external_id)
    .fetch_optional(&mut **tx)
    .await?;
    let Some((user_id, management)) = row else {
        return Ok(None);
    };
    if management != "provisioned" {
        return Err(Problem::fail(
            409,
            "provisioning_ownership_changed",
            "This identity is now managed locally and cannot be reconciled.",
        )
        .into());
    }
    Ok(Some(user_id))
}

async fn ensure_provision_email_available(
    tx: &mut Transaction<'_, Postgres>,
    email: &str,
    exclude_user_id: Option<&str>,
) -> Result<(), AccessError> {
    let taken: bool = if let Some(exclude) = exclude_user_id {
        let exclude_uuid = Uuid::parse_str(exclude).map_err(|_| Problem::not_found())?;
        sqlx::query_scalar("SELECT EXISTS(SELECT 1 FROM olp.users WHERE email = $1 AND id <> $2)")
            .bind(email)
            .bind(exclude_uuid)
            .fetch_one(&mut **tx)
            .await?
    } else {
        sqlx::query_scalar("SELECT EXISTS(SELECT 1 FROM olp.users WHERE email = $1)")
            .bind(email)
            .fetch_one(&mut **tx)
            .await?
    };
    if taken {
        return Err(Problem::fail(
            409,
            "email_unavailable",
            "Another account already uses this email address.",
        )
        .into());
    }
    Ok(())
}

async fn upsert_provisioned_user(
    tx: &mut Transaction<'_, Postgres>,
    input: &ProvisionInput,
    existing_id: Option<&str>,
) -> Result<String, AccessError> {
    let etag = Uuid::parse_str(&new_uuid_v7()).map_err(|_| Problem::not_found())?;
    if let Some(existing) = existing_id {
        let user_uuid = Uuid::parse_str(existing).map_err(|_| Problem::not_found())?;
        sqlx::query(
            "UPDATE olp.users \
             SET email = $1, display_name = $2, role = $3, active = $4, etag = $5, updated_at = now() \
             WHERE id = $6",
        )
        .bind(&input.email)
        .bind(&input.display_name)
        .bind(&input.role)
        .bind(input.active)
        .bind(etag)
        .bind(user_uuid)
        .execute(&mut **tx)
        .await?;
        sqlx::query(
            "UPDATE olp.provisioned_users SET updated_at = now() \
             WHERE source = $1 AND external_id = $2",
        )
        .bind(&input.source)
        .bind(&input.external_id)
        .execute(&mut **tx)
        .await?;
        return Ok(existing.to_owned());
    }
    let user_id = new_uuid_v7();
    let user_uuid = Uuid::parse_str(&user_id).map_err(|_| Problem::not_found())?;
    sqlx::query(
        "INSERT INTO olp.users(id, email, display_name, role, active, etag, role_management) \
         VALUES($1, $2, $3, $4, $5, $6, 'provisioned')",
    )
    .bind(user_uuid)
    .bind(&input.email)
    .bind(&input.display_name)
    .bind(&input.role)
    .bind(input.active)
    .bind(etag)
    .execute(&mut **tx)
    .await?;
    sqlx::query(
        "INSERT INTO olp.provisioned_users(source, external_id, user_id) VALUES($1, $2, $3)",
    )
    .bind(&input.source)
    .bind(&input.external_id)
    .bind(user_uuid)
    .execute(&mut **tx)
    .await?;
    Ok(user_id)
}

async fn provision_user(
    state: Arc<IdentityState>,
    meta: RequestMeta,
    params: PathParams,
    raw: RawProvisionInput,
) -> Result<RawReply, AccessError> {
    let input = parse_provision_input(&params, raw)?;
    let state_clone = Arc::clone(&state);
    let meta_clone = meta.clone();
    state
        .access()
        .transact(&meta, unlocked, move |tx, principal, ()| {
            Box::pin(async move {
                let existing =
                    lookup_provisioned_user(tx, &input.source, &input.external_id).await?;
                ensure_provision_email_available(tx, &input.email, existing.as_deref()).await?;
                let user_id = upsert_provisioned_user(tx, &input, existing.as_deref()).await?;
                let user_uuid = Uuid::parse_str(&user_id).map_err(|_| Problem::not_found())?;
                sqlx::query("DELETE FROM olp.sessions WHERE user_id = $1")
                    .bind(user_uuid)
                    .execute(&mut **tx)
                    .await?;
                if !input.active || input.role != "owner" {
                    retire_issued_invitations(
                        tx,
                        &meta_clone,
                        &user_id,
                        &principal.actor(),
                        principal.user_id(),
                    )
                    .await?;
                }
                ensure_usable_owner(tx, state_clone.access().local_login_disabled()).await?;
                let user = load_user(&mut **tx, &user_id).await?;
                let etag = user.etag.clone();
                Ok((
                    Reply::detail(user, etag),
                    AuditEvent::success("user.provision", "user", user_id),
                ))
            })
        })
        .await
}

async fn deprovision_user(
    state: Arc<IdentityState>,
    meta: RequestMeta,
    params: PathParams,
) -> Result<RawReply, AccessError> {
    let source = validate_provisioning_id(params.get("source").unwrap_or_default(), "source", 100)?;
    let external_id = validate_provisioning_id(
        params.get("external_id").unwrap_or_default(),
        "external_id",
        255,
    )?;
    let state_clone = Arc::clone(&state);
    let meta_clone = meta.clone();
    state
        .access()
        .transact(
            &meta,
            move |tx, _principal| {
                Box::pin(async move {
                    let Some(user_id) = lookup_provisioned_user(tx, &source, &external_id).await?
                    else {
                        return Err(Problem::not_found().into());
                    };
                    let user_uuid = Uuid::parse_str(&user_id).map_err(|_| Problem::not_found())?;
                    sqlx::query("SELECT id FROM olp.users WHERE id = $1 FOR UPDATE")
                        .bind(user_uuid)
                        .execute(&mut **tx)
                        .await?;
                    Ok((user_id, user_uuid))
                })
            },
            move |tx, principal, (user_id, user_uuid)| {
                Box::pin(async move {
                    let etag = Uuid::parse_str(&new_uuid_v7()).map_err(|_| Problem::not_found())?;
                    sqlx::query(
                        "UPDATE olp.users SET active = false, etag = $1, updated_at = now() WHERE id = $2",
                    )
                    .bind(etag)
                    .bind(user_uuid)
                    .execute(&mut **tx)
                    .await?;
                    sqlx::query("DELETE FROM olp.sessions WHERE user_id = $1")
                        .bind(user_uuid)
                        .execute(&mut **tx)
                        .await?;
                    retire_issued_invitations(
                        tx,
                        &meta_clone,
                        &user_id,
                        &principal.actor(),
                        principal.user_id(),
                    )
                    .await?;
                    ensure_usable_owner(tx, state_clone.access().local_login_disabled()).await?;
                    Ok((
                        Reply::no_content(),
                        AuditEvent::success("user.deprovision", "user", user_id),
                    ))
                })
            },
        )
        .await
}
