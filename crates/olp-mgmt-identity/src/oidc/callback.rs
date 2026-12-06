use std::sync::Arc;

use axum::extract::RawQuery;
use http::{StatusCode, header};
use olp_access::{
    AccessError, Actor, Principal, Reply, RequestMeta, audit_record, clear_cookie, cookie_value,
    query_param,
};
use olp_domain::problem::Problem;
use olp_platform::secrets::{DigestPurpose, SealPurpose, delete_by_id};
use sqlx::types::Json;
use sqlx::{Postgres, Transaction};
use subtle::ConstantTimeEq;
use uuid::Uuid;

use crate::federated::{
    authenticate_flow_session, encode_query_component, sync_federated_authority,
};
use crate::oidc::begin::OidcFlow;
use crate::oidc::config::{OidcConfiguration, load_oidc};
use crate::oidc::discovery::discover;
use crate::oidc::identities::mapped_role;
use crate::oidc::jwt::{VerifiedOidcIdentity, exchange_oidc_identity};
use crate::oidc::outcomes::{CallbackContext, dispatch_oidc_outcome};
use crate::shared::{admit_auth, read_secret_tx};
use crate::state::IdentityState;
use crate::validation::safe_return;

enum CallbackTxOutcome {
    Commit(Reply<()>),
    CommitErr(AccessError),
}

async fn consume_flow(
    state: &IdentityState,
    meta: &RequestMeta,
    state_param: String,
) -> Result<(OidcFlow, OidcConfiguration), AccessError> {
    let state_clone = state.clone();
    let headers = meta.headers.clone();
    state
        .access()
        .serialize(move |tx| {
            Box::pin(async move {
                let state_digest = state_clone
                    .access()
                    .auth_key()
                    .digest(DigestPurpose::OidcState, &state_param);
                let row: Option<(String, String, Vec<u8>)> = sqlx::query_as(
                    "SELECT id::text, configuration_etag::text, cookie_digest \
                     FROM olp.oidc_flows \
                     WHERE state_digest = $1 AND expires_at > now()",
                )
                .bind(state_digest.as_slice())
                .fetch_optional(&mut **tx)
                .await?;
                let Some((id, etag, digest)) = row else {
                    return Err(Problem::fail(
                        403,
                        "oidc_flow_invalid",
                        "This sign-in request expired or was already used.",
                    )
                    .into());
                };
                let cookie_name = format!("__Host-olp_oidc_login_{id}");
                let provided_digest = state_clone.access().auth_key().digest(
                    DigestPurpose::OidcCookie,
                    &cookie_value(&headers, &cookie_name),
                );
                if !bool::from(digest.as_slice().ct_eq(provided_digest.as_slice())) {
                    return Err(Problem::fail(
                        403,
                        "oidc_flow_invalid",
                        "The sign-in request belongs to a different browser.",
                    )
                    .into());
                }
                let id_uuid = Uuid::parse_str(&id).map_err(|_| Problem::not_found())?;
                let data = read_secret_tx(
                    state_clone.access().key_ring(),
                    tx,
                    state_clone.access().installation(),
                    id_uuid,
                    SealPurpose::OidcFlow,
                )
                .await?;
                let mut flow: OidcFlow = serde_json::from_slice(&data)
                    .map_err(|_| AccessError::Unexpected("oidc_flow_unmarshal_failed"))?;
                flow.id = id;
                let cfg = load_oidc(&mut **tx).await?;
                if cfg.etag != etag || !cfg.enabled {
                    return Err(Problem::fail(
                        403,
                        "oidc_flow_invalid",
                        "OIDC configuration changed during sign-in.",
                    )
                    .into());
                }
                delete_by_id(tx, &[id_uuid]).await?;
                Ok(((flow, cfg), true))
            })
        })
        .await
}

pub async fn oidc_callback(
    state: Arc<IdentityState>,
    meta: RequestMeta,
    RawQuery(raw_query): RawQuery,
) -> Result<Reply<()>, AccessError> {
    let mut consumed_flow = None;
    let result = run_oidc_callback(&state, &meta, raw_query.as_deref(), &mut consumed_flow).await;
    if let Err(err) = result {
        let accept = meta
            .headers
            .get(header::ACCEPT)
            .and_then(|v| v.to_str().ok())
            .unwrap_or_default();
        if accept.contains("text/html") && !accept.contains("application/json") {
            return Ok(oidc_failure_redirect(consumed_flow.as_ref(), &err));
        }
        return Err(err);
    }
    result
}

async fn run_oidc_callback(
    state: &IdentityState,
    meta: &RequestMeta,
    raw_query: Option<&str>,
    consumed_flow: &mut Option<OidcFlow>,
) -> Result<Reply<()>, AccessError> {
    admit_auth(state.access(), meta, "oidc_callback", "").await?;
    let state_param = query_param(raw_query, "state").unwrap_or_default();
    let (flow, cfg) = consume_flow(state, meta, state_param).await?;
    *consumed_flow = Some(flow.clone());

    let error_param = query_param(raw_query, "error").unwrap_or_default();
    let code_param = query_param(raw_query, "code").unwrap_or_default();
    if !error_param.is_empty() || code_param.is_empty() {
        return Err(Problem::fail(
            403,
            "oidc_authorization_denied",
            "The identity provider did not authorize sign-in.",
        )
        .into());
    }

    let discovered = discover(state, &cfg).await?;
    let verified = exchange_oidc_identity(
        state,
        &discovered,
        &cfg,
        &code_param,
        &flow.verifier,
        &flow.nonce,
        &flow.kind,
    )
    .await?;

    let state_clone = state.clone();
    let meta_clone = meta.clone();
    let outcome = state
        .access()
        .serialize(move |tx| {
            Box::pin(async move {
                let res =
                    finish_oidc_callback(&state_clone, &meta_clone, tx, &flow, &cfg, &verified)
                        .await?;
                Ok((res, true))
            })
        })
        .await?;
    match outcome {
        CallbackTxOutcome::Commit(reply) => Ok(reply),
        CallbackTxOutcome::CommitErr(err) => Err(err),
    }
}

async fn verify_oidc_callback_config(
    tx: &mut Transaction<'_, Postgres>,
    expected_etag: &str,
) -> Result<(), AccessError> {
    let current = load_oidc(&mut **tx).await?;
    if current.etag != expected_etag || !current.enabled {
        return Err(Problem::fail(
            403,
            "oidc_flow_invalid",
            "The OIDC configuration changed during sign-in.",
        )
        .into());
    }
    Ok(())
}

async fn lookup_oidc_identity(
    tx: &mut Transaction<'_, Postgres>,
    issuer: &str,
    subject: &str,
) -> Result<(String, String), AccessError> {
    let row: Option<(String, String)> = sqlx::query_as(
        "SELECT user_id::text, id::text FROM olp.oidc_identities WHERE issuer = $1 AND subject = $2",
    )
    .bind(issuer)
    .bind(subject)
    .fetch_optional(&mut **tx)
    .await?;
    Ok(row.unwrap_or_default())
}

async fn authorize_oidc_callback(
    state: &IdentityState,
    meta: &RequestMeta,
    tx: &mut Transaction<'_, Postgres>,
    flow: &OidcFlow,
    linked_user_id: &str,
) -> Result<Principal, AccessError> {
    if flow.kind == "login" {
        return Ok(Principal::anonymous());
    }
    let principal = authenticate_flow_session(
        state.access(),
        meta,
        tx,
        &flow.user_id,
        &flow.session_id,
        "oidc_session_changed",
        "The browser identity changed during authorization.",
    )
    .await?;
    if flow.kind == "reauthenticate" && linked_user_id != principal.user.id {
        return Err(Problem::fail(
            403,
            "oidc_identity_mismatch",
            "Use an identity already linked to this account.",
        )
        .into());
    }
    Ok(principal)
}

async fn sync_oidc_callback_identity(
    meta: &RequestMeta,
    tx: &mut Transaction<'_, Postgres>,
    flow: &OidcFlow,
    cfg: &OidcConfiguration,
    linked_user_id: &str,
    linked_identity_id: &str,
    verified: &VerifiedOidcIdentity,
) -> Result<Option<Problem>, AccessError> {
    if linked_identity_id.is_empty() {
        return Ok(None);
    }
    let id_uuid = Uuid::parse_str(linked_identity_id).map_err(|_| Problem::not_found())?;
    sqlx::query(
        "UPDATE olp.oidc_identities SET role_claims = $2, last_login_at = now() WHERE id = $1",
    )
    .bind(id_uuid)
    .bind(Json(&verified.role_claims))
    .execute(&mut **tx)
    .await?;
    if flow.kind == "link" {
        return Ok(None);
    }
    let mapped = mapped_role(cfg, &verified.email, &verified.groups);
    let (changed, allowed) =
        sync_federated_authority(meta, tx, linked_user_id, &mapped, "oidc").await?;
    if !allowed {
        return Ok(Some(Problem::fail(
            403,
            "oidc_provisioning_denied",
            "No role mapping authorizes this identity.",
        )));
    }
    if changed && flow.kind == "reauthenticate" {
        return Ok(Some(Problem::fail(
            403,
            "oidc_session_changed",
            "Your access changed. Sign in again before verifying your identity.",
        )));
    }
    Ok(None)
}

async fn finish_oidc_callback(
    state: &IdentityState,
    meta: &RequestMeta,
    tx: &mut Transaction<'_, Postgres>,
    flow: &OidcFlow,
    cfg: &OidcConfiguration,
    verified: &VerifiedOidcIdentity,
) -> Result<CallbackTxOutcome, AccessError> {
    verify_oidc_callback_config(tx, &cfg.etag).await?;
    let (linked_user_id, linked_identity_id) =
        lookup_oidc_identity(tx, &cfg.issuer, &verified.subject).await?;
    let principal = authorize_oidc_callback(state, meta, tx, flow, &linked_user_id).await?;
    if let Some(commit_problem) = sync_oidc_callback_identity(
        meta,
        tx,
        flow,
        cfg,
        &linked_user_id,
        &linked_identity_id,
        verified,
    )
    .await?
    {
        return Ok(CallbackTxOutcome::CommitErr(commit_problem.into()));
    }
    let ctx = CallbackContext {
        state,
        meta,
        flow,
        cfg,
        principal: &principal,
        linked_user_id: &linked_user_id,
        linked_identity_id: &linked_identity_id,
        verified,
    };
    let outcome = dispatch_oidc_outcome(&ctx, tx).await?;
    let action = format!("oidc.{}", flow.kind);
    audit_record(
        tx,
        meta,
        &Actor::user(&outcome.user_id),
        &action,
        "oidc_identity",
        &outcome.identity_id,
        "success",
    )
    .await?;
    let mut reply = outcome.reply;
    let mut cookies = vec![clear_cookie(format!("__Host-olp_oidc_login_{}", flow.id))];
    cookies.extend(reply.cookies);
    reply.cookies = cookies;
    Ok(CallbackTxOutcome::Commit(reply))
}

pub fn oidc_failure_redirect(flow: Option<&OidcFlow>, err: &AccessError) -> Reply<()> {
    let reason = match err {
        AccessError::Problem(problem) => match problem.code.as_ref() {
            "oidc_authorization_denied" => "cancelled",
            "oidc_flow_invalid" | "oidc_session_changed" | "oidc_recent_auth_required" => "expired",
            "oidc_provisioning_denied" | "account_disabled" => "denied",
            "oidc_identity_linked" | "oidc_link_required" | "oidc_identity_mismatch" => "link",
            _ => "provider",
        },
        _ => "provider",
    };
    let is_profile_flow = flow.is_some_and(|f| f.kind == "link" || f.kind == "reauthenticate");
    let destination = if is_profile_flow {
        "/settings/profile"
    } else {
        "/login"
    };
    let mut location = format!("{destination}?oidc_error={reason}");
    if !is_profile_flow
        && let Some(return_to) = flow
            .map(|f| f.return_to.as_str())
            .filter(|r| !r.is_empty() && safe_return(r))
    {
        location.push_str("&return_to=");
        location.push_str(&encode_query_component(return_to));
    }
    let mut reply = Reply::empty(StatusCode::SEE_OTHER).with_location(location);
    if let Some(id) = flow.map(|f| f.id.as_str()).filter(|id| !id.is_empty()) {
        reply = reply.with_cookie(clear_cookie(format!("__Host-olp_oidc_login_{id}")));
    }
    reply
}
