use std::time::Duration;

use olp_access::{AccessError, Principal, RECENT_COOKIE, Reply, new_cookie};
use olp_domain::problem::Problem;
use olp_platform::secrets::{DigestPurpose, random_token};
use sqlx::{Postgres, Transaction};
use uuid::Uuid;

use crate::shared::mfa_configured;
use crate::state::IdentityState;

const RECENT_AUTH_TTL: Duration = Duration::from_mins(5);

pub async fn grant_recent(
    state: &IdentityState,
    tx: &mut Transaction<'_, Postgres>,
    principal: &Principal,
    purpose: &str,
    resource: &str,
    factor_verified: bool,
) -> Result<Reply<()>, AccessError> {
    if purpose == "mfa_manage"
        && !factor_verified
        && mfa_configured(&mut **tx, &principal.user.id).await?
    {
        return Err(Problem::fail(
            403,
            "mfa_factor_required",
            "Verify an enrolled factor or recovery code to manage local MFA.",
        )
        .into());
    }
    let token = random_token();
    let session_uuid = Uuid::parse_str(&principal.session_id).map_err(|_| Problem::not_found())?;
    let target = if resource.is_empty() {
        None
    } else {
        Some(Uuid::parse_str(resource).map_err(|_| Problem::not_found())?)
    };
    sqlx::query("DELETE FROM olp.recent_auth WHERE session_id = $1 OR expires_at <= now()")
        .bind(session_uuid)
        .execute(&mut **tx)
        .await?;
    let digest = state
        .access()
        .auth_key()
        .digest(DigestPurpose::RecentAuth, &token);
    sqlx::query(
        "INSERT INTO olp.recent_auth(digest, session_id, purpose, resource_id, expires_at) \
         VALUES($1, $2, $3, $4, now() + interval '5 minutes')",
    )
    .bind(digest.as_slice())
    .bind(session_uuid)
    .bind(purpose)
    .bind(target)
    .execute(&mut **tx)
    .await?;
    Ok(Reply::no_content().with_cookie(new_cookie(RECENT_COOKIE, token, RECENT_AUTH_TTL, true)))
}

pub async fn consume_recent(
    tx: &mut Transaction<'_, Postgres>,
    digest: &[u8],
    session_id: &str,
    purpose: &str,
    resource: &str,
) -> Result<(), AccessError> {
    let session_uuid = Uuid::parse_str(session_id).map_err(|_| {
        Problem::fail(
            428,
            "reauthentication_required",
            "Confirm your identity again before this operation.",
        )
    })?;
    let target = if resource.is_empty() {
        None
    } else {
        Some(Uuid::parse_str(resource).map_err(|_| {
            Problem::fail(
                428,
                "reauthentication_required",
                "Confirm your identity again before this operation.",
            )
        })?)
    };
    let result = sqlx::query(
        "DELETE FROM olp.recent_auth \
         WHERE digest = $1 AND session_id = $2 AND purpose = $3 \
           AND resource_id IS NOT DISTINCT FROM $4::uuid AND expires_at > now()",
    )
    .bind(digest)
    .bind(session_uuid)
    .bind(purpose)
    .bind(target)
    .execute(&mut **tx)
    .await?;
    if result.rows_affected() != 1 {
        return Err(Problem::fail(
            428,
            "reauthentication_required",
            "Confirm your identity again before this operation.",
        )
        .into());
    }
    Ok(())
}
