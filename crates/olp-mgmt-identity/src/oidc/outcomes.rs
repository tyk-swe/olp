use http::StatusCode;
use olp_access::{AccessError, Principal, Reply, RequestMeta, SetCookie};
use olp_domain::ids::new_uuid_v7;
use olp_domain::problem::{Problem, validate_text};
use serde_json::Value;
use sqlx::types::Json;
use sqlx::{Postgres, Transaction};
use uuid::Uuid;

use crate::federated::reauthenticated_location;
use crate::oidc::begin::OidcFlow;
use crate::oidc::config::OidcConfiguration;
use crate::oidc::identities::mapped_role;
use crate::oidc::jwt::VerifiedOidcIdentity;
use crate::sessions::{change_sign_in_method, grant_recent, new_session};
use crate::shared::SessionAuth;
use crate::state::IdentityState;

pub struct OidcOutcome {
    pub user_id: String,
    pub identity_id: String,
    pub reply: Reply<()>,
}

pub struct CallbackContext<'a> {
    pub state: &'a IdentityState,
    pub meta: &'a RequestMeta,
    pub flow: &'a OidcFlow,
    pub cfg: &'a OidcConfiguration,
    pub principal: &'a Principal,
    pub linked_user_id: &'a str,
    pub linked_identity_id: &'a str,
    pub verified: &'a VerifiedOidcIdentity,
}

pub async fn dispatch_oidc_outcome(
    ctx: &CallbackContext<'_>,
    tx: &mut Transaction<'_, Postgres>,
) -> Result<OidcOutcome, AccessError> {
    match ctx.flow.kind.as_str() {
        "link" => complete_oidc_link(ctx, tx).await,
        "reauthenticate" => complete_oidc_reauth(ctx, tx).await,
        _ => complete_oidc_login(ctx, tx).await,
    }
}

async fn complete_oidc_link(
    ctx: &CallbackContext<'_>,
    tx: &mut Transaction<'_, Postgres>,
) -> Result<OidcOutcome, AccessError> {
    if !ctx.linked_user_id.is_empty() {
        return Err(Problem::fail(
            409,
            "oidc_identity_linked",
            "This identity is already linked.",
        )
        .into());
    }
    let identity_id = new_uuid_v7();
    let identity_uuid = Uuid::parse_str(&identity_id).map_err(|_| Problem::not_found())?;
    let user_uuid = Uuid::parse_str(&ctx.principal.user.id).map_err(|_| Problem::not_found())?;
    sqlx::query(
        "INSERT INTO olp.oidc_identities(id, user_id, issuer, subject, email_at_link, role_claims, last_login_at) \
         VALUES($1, $2, $3, $4, $5, $6, now())",
    )
    .bind(identity_uuid)
    .bind(user_uuid)
    .bind(&ctx.cfg.issuer)
    .bind(&ctx.verified.subject)
    .bind(&ctx.verified.email)
    .bind(Json(&ctx.verified.role_claims))
    .execute(&mut **tx)
    .await?;
    let rotated = change_sign_in_method(
        ctx.state,
        ctx.meta,
        tx,
        &ctx.principal.user.id,
        SessionAuth::oidc(),
    )
    .await?;
    Ok(OidcOutcome {
        user_id: ctx.principal.user.id.clone(),
        identity_id,
        reply: redirect_reply(&ctx.flow.return_to, rotated.cookies, rotated.csrf),
    })
}

async fn complete_oidc_reauth(
    ctx: &CallbackContext<'_>,
    tx: &mut Transaction<'_, Postgres>,
) -> Result<OidcOutcome, AccessError> {
    if ctx.linked_user_id != ctx.principal.user.id {
        return Err(Problem::fail(
            403,
            "oidc_identity_mismatch",
            "Use an identity already linked to this account.",
        )
        .into());
    }
    let grant = grant_recent(
        ctx.state,
        tx,
        ctx.principal,
        &ctx.flow.purpose,
        &ctx.flow.resource_id,
        false,
    )
    .await?;
    let location = reauthenticated_location(&ctx.flow.purpose, &ctx.flow.resource_id);
    Ok(OidcOutcome {
        user_id: ctx.linked_user_id.to_owned(),
        identity_id: ctx.linked_identity_id.to_owned(),
        reply: redirect_reply(&location, grant.cookies, None),
    })
}

async fn provision_oidc_user(
    tx: &mut Transaction<'_, Postgres>,
    cfg: &OidcConfiguration,
    verified: &VerifiedOidcIdentity,
) -> Result<(String, String), AccessError> {
    let existing: bool =
        sqlx::query_scalar("SELECT EXISTS(SELECT 1 FROM olp.users WHERE email = $1)")
            .bind(&verified.email)
            .fetch_one(&mut **tx)
            .await?;
    if existing {
        return Err(Problem::fail(
            409,
            "oidc_link_required",
            "Sign in to your existing account and link this identity from your profile.",
        )
        .into());
    }
    let role = mapped_role(cfg, &verified.email, &verified.groups);
    if role.is_empty() {
        return Err(Problem::fail(
            403,
            "oidc_provisioning_denied",
            "No role mapping authorizes this identity.",
        )
        .into());
    }
    let complete: bool =
        sqlx::query_scalar("SELECT setup_complete FROM olp.installation WHERE singleton")
            .fetch_one(&mut **tx)
            .await?;
    if !complete {
        return Err(Problem::fail(
            403,
            "setup_required",
            "Complete owner setup before OIDC sign-in.",
        )
        .into());
    }
    let user_id = new_uuid_v7();
    let identity_id = new_uuid_v7();
    let user_uuid = Uuid::parse_str(&user_id).map_err(|_| Problem::not_found())?;
    let identity_uuid = Uuid::parse_str(&identity_id).map_err(|_| Problem::not_found())?;
    let etag_uuid = Uuid::parse_str(&new_uuid_v7()).map_err(|_| Problem::not_found())?;
    let name = verified
        .claims
        .get("name")
        .and_then(Value::as_str)
        .filter(|n| validate_text("display_name", n, 100).is_ok())
        .unwrap_or(&verified.email);
    sqlx::query(
        "INSERT INTO olp.users(id, email, display_name, role, etag, role_management) \
         VALUES($1, $2, $3, $4, $5, 'oidc')",
    )
    .bind(user_uuid)
    .bind(&verified.email)
    .bind(name)
    .bind(&role)
    .bind(etag_uuid)
    .execute(&mut **tx)
    .await?;
    sqlx::query(
        "INSERT INTO olp.oidc_identities(id, user_id, issuer, subject, email_at_link, role_claims, last_login_at) \
         VALUES($1, $2, $3, $4, $5, $6, now())",
    )
    .bind(identity_uuid)
    .bind(user_uuid)
    .bind(&cfg.issuer)
    .bind(&verified.subject)
    .bind(&verified.email)
    .bind(Json(&verified.role_claims))
    .execute(&mut **tx)
    .await?;
    Ok((user_id, identity_id))
}

async fn complete_oidc_login(
    ctx: &CallbackContext<'_>,
    tx: &mut Transaction<'_, Postgres>,
) -> Result<OidcOutcome, AccessError> {
    let (user_id, identity_id) = if ctx.linked_user_id.is_empty() {
        provision_oidc_user(tx, ctx.cfg, ctx.verified).await?
    } else {
        (
            ctx.linked_user_id.to_owned(),
            ctx.linked_identity_id.to_owned(),
        )
    };
    let user_uuid = Uuid::parse_str(&user_id).map_err(|_| Problem::not_found())?;
    let active: bool = sqlx::query_scalar("SELECT active FROM olp.users WHERE id = $1")
        .bind(user_uuid)
        .fetch_one(&mut **tx)
        .await?;
    if !active {
        return Err(Problem::fail(403, "account_disabled", "This account is disabled.").into());
    }
    let session = new_session(ctx.state, ctx.meta, tx, &user_id, SessionAuth::oidc()).await?;
    Ok(OidcOutcome {
        user_id,
        identity_id,
        reply: redirect_reply(&ctx.flow.return_to, session.cookies, session.csrf),
    })
}

fn redirect_reply(location: &str, cookies: Vec<SetCookie>, csrf: Option<String>) -> Reply<()> {
    let mut reply = Reply::empty(StatusCode::SEE_OTHER)
        .with_location(location)
        .with_cookies(cookies);
    if let Some(token) = csrf {
        reply = reply.with_csrf(token);
    }
    reply
}
