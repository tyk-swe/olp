use std::sync::Arc;

use axum::extract::RawQuery;
use http::StatusCode;
use olp_access::{
    AccessError, Actor, Principal, Reply, RequestMeta, audit_record, clear_cookie, cookie_value,
};
use olp_domain::ids::new_uuid_v7;
use olp_domain::problem::Problem;
use olp_platform::secrets::{DigestPurpose, delete_by_id};
use sqlx::types::Json;
use sqlx::{Postgres, Transaction};
use subtle::ConstantTimeEq;
use uuid::Uuid;

use super::acs::strict_form_decode;
use super::config::{load_saml, saml_mapped_role};
use super::flow::read_saml_flow_tx;
use super::types::{SamlConfiguration, SamlFacts, SamlFlow};
use crate::federated::{
    authenticate_flow_session, reauthenticated_location, sync_federated_authority,
};
use crate::sessions::{change_sign_in_method, grant_recent, new_session};
use crate::shared::SessionAuth;
use crate::state::IdentityState;

pub async fn complete_saml(
    state: Arc<IdentityState>,
    meta: RequestMeta,
    RawQuery(raw_query): RawQuery,
) -> Result<Reply<()>, AccessError> {
    let state_param = extract_single_state(raw_query.as_deref())
        .ok_or_else(|| Problem::fail(403, "saml_flow_invalid", "Start SAML sign-in again."))?;
    let state_clone = Arc::clone(&state);
    let meta_clone = meta.clone();

    state
        .access()
        .serialize(move |tx| {
            Box::pin(async move {
                let (flow, cookie_digest, received) =
                    read_saml_flow_tx(&state_clone, tx, &state_param).await?;
                let cookie_name = format!("__Host-olp_saml_{}", flow.id);
                let provided_digest = state_clone.access().auth_key().digest(
                    DigestPurpose::SamlCookie,
                    &cookie_value(&meta_clone.headers, &cookie_name),
                );
                let cookie_matches = cookie_digest.len() == provided_digest.len()
                    && bool::from(cookie_digest.as_slice().ct_eq(provided_digest.as_slice()));
                if received.is_none() || flow.facts.is_none() || !cookie_matches {
                    return Err(Problem::fail(
                        403,
                        "saml_flow_invalid",
                        "Use the browser that started SAML sign-in.",
                    )
                    .into());
                }
                let cfg = load_saml(&mut **tx).await?;
                if !cfg.enabled || cfg.etag != flow.configuration_etag {
                    return Err(Problem::fail(
                        403,
                        "saml_flow_invalid",
                        "The SAML configuration changed.",
                    )
                    .into());
                }
                let flow_uuid = Uuid::parse_str(&flow.id)
                    .map_err(|_| AccessError::Unexpected("invalid_flow_uuid"))?;
                let consumed = delete_by_id(tx, &[flow_uuid]).await?;
                if consumed != 1 {
                    return Err(Problem::fail(
                        403,
                        "saml_flow_invalid",
                        "Start SAML sign-in again.",
                    )
                    .into());
                }
                match accept_saml(&state_clone, &meta_clone, tx, &cfg, &flow).await {
                    Ok(reply) => Ok((Ok(reply.with_cookie(clear_cookie(cookie_name))), true)),
                    Err(err) => {
                        let commit_deauth = matches!(
                            &err,
                            AccessError::Problem(p) if p.code == "saml_provisioning_denied"
                        );
                        Ok((Err(err), commit_deauth))
                    }
                }
            })
        })
        .await?
}

async fn accept_saml(
    state: &IdentityState,
    meta: &RequestMeta,
    tx: &mut Transaction<'_, Postgres>,
    cfg: &SamlConfiguration,
    flow: &SamlFlow,
) -> Result<Reply<()>, AccessError> {
    let Some(facts) = flow.facts.as_ref() else {
        return Err(Problem::fail(403, "saml_flow_invalid", "Start SAML sign-in again.").into());
    };
    let (user_id, identity_id, principal) =
        resolve_saml_identity(state, meta, tx, cfg, flow, facts).await?;
    let mapped = saml_mapped_role(cfg, &facts.email, &facts.groups);
    let (changed, allowed) = sync_federated_authority(meta, tx, &user_id, &mapped, "saml").await?;
    if !allowed {
        return Err(Problem::fail(
            403,
            "saml_provisioning_denied",
            "No role mapping authorizes this identity.",
        )
        .into());
    }
    if changed && flow.kind == "reauthenticate" {
        return Err(Problem::fail(
            403,
            "saml_provisioning_denied",
            "Your access changed; sign in again.",
        )
        .into());
    }
    let user_uuid = Uuid::parse_str(&user_id).map_err(|_| Problem::not_found())?;
    let active: bool =
        sqlx::query_scalar("SELECT active AND oidc_authorized FROM olp.users WHERE id = $1")
            .bind(user_uuid)
            .fetch_one(&mut **tx)
            .await?;
    if !active {
        return Err(Problem::fail(403, "account_disabled", "This account is disabled.").into());
    }
    let reply = finish_saml_outcome(state, meta, tx, flow, principal.as_ref(), &user_id).await?;
    let action = format!("saml.{}", flow.kind);
    audit_record(
        tx,
        meta,
        &Actor::user(&user_id),
        &action,
        "saml_identity",
        &identity_id,
        "success",
    )
    .await?;
    Ok(reply)
}

async fn resolve_saml_identity(
    state: &IdentityState,
    meta: &RequestMeta,
    tx: &mut Transaction<'_, Postgres>,
    cfg: &SamlConfiguration,
    flow: &SamlFlow,
    facts: &SamlFacts,
) -> Result<(String, String, Option<Principal>), AccessError> {
    let existing: Option<(String, String)> = sqlx::query_as(
        "SELECT user_id::text, id::text FROM olp.saml_identities WHERE issuer = $1 AND subject = $2",
    )
    .bind(&cfg.idp_entity_id)
    .bind(&flow.subject)
    .fetch_optional(&mut **tx)
    .await?;

    let (mut user_id, existing_identity_id) = existing.unwrap_or_default();
    let mut principal = None;

    if flow.kind != "login" {
        let auth = authenticate_flow_session(
            state.access(),
            meta,
            tx,
            &flow.user_id,
            &flow.session_id,
            "saml_session_changed",
            "Your browser session changed during sign-in.",
        )
        .await?;
        if flow.kind == "reauthenticate" && auth.user.id != user_id {
            return Err(Problem::fail(
                403,
                "saml_identity_mismatch",
                "Use an identity linked to your current account.",
            )
            .into());
        }
        principal = Some(auth);
    }

    if flow.kind == "link" {
        if !existing_identity_id.is_empty() {
            return Err(Problem::fail(
                409,
                "saml_identity_linked",
                "The SAML identity is already linked.",
            )
            .into());
        }
        if let Some(ref auth) = principal {
            user_id.clone_from(&auth.user.id);
        }
    }

    if user_id.is_empty() {
        user_id = provision_saml_user(tx, cfg, flow, facts).await?;
    }

    let resolved_identity_id =
        upsert_saml_identity(tx, cfg, flow, facts, &user_id, &existing_identity_id).await?;
    Ok((user_id, resolved_identity_id, principal))
}

async fn provision_saml_user(
    tx: &mut Transaction<'_, Postgres>,
    cfg: &SamlConfiguration,
    flow: &SamlFlow,
    facts: &SamlFacts,
) -> Result<String, AccessError> {
    let (complete, existing): (bool, bool) = sqlx::query_as(
        "SELECT setup_complete, EXISTS(SELECT 1 FROM olp.users WHERE email = $1) \
         FROM olp.installation WHERE singleton",
    )
    .bind(&facts.email)
    .fetch_one(&mut **tx)
    .await?;
    if !complete {
        return Err(Problem::fail(
            403,
            "setup_required",
            "Complete owner setup before SAML sign-in.",
        )
        .into());
    }
    if existing {
        return Err(Problem::fail(
            409,
            "saml_link_required",
            "Sign in to the existing account and explicitly link this identity.",
        )
        .into());
    }
    let role = saml_mapped_role(cfg, &facts.email, &facts.groups);
    if role.is_empty() {
        return Err(Problem::fail(
            403,
            "saml_provisioning_denied",
            "No role mapping authorizes this identity.",
        )
        .into());
    }
    let user_id = new_uuid_v7();
    let user_uuid =
        Uuid::parse_str(&user_id).map_err(|_| AccessError::Unexpected("invalid_user_uuid"))?;
    let etag_uuid = Uuid::parse_str(&new_uuid_v7())
        .map_err(|_| AccessError::Unexpected("invalid_etag_uuid"))?;
    sqlx::query(
        "INSERT INTO olp.users(id, email, display_name, role, etag, role_management) \
         VALUES($1, $2, $3, $4, $5, 'saml')",
    )
    .bind(user_uuid)
    .bind(&facts.email)
    .bind(&flow.name)
    .bind(&role)
    .bind(etag_uuid)
    .execute(&mut **tx)
    .await?;
    Ok(user_id)
}

async fn upsert_saml_identity(
    tx: &mut Transaction<'_, Postgres>,
    cfg: &SamlConfiguration,
    flow: &SamlFlow,
    facts: &SamlFacts,
    user_id: &str,
    existing_identity_id: &str,
) -> Result<String, AccessError> {
    if !existing_identity_id.is_empty() {
        let identity_uuid = Uuid::parse_str(existing_identity_id)
            .map_err(|_| AccessError::Unexpected("invalid_identity_uuid"))?;
        sqlx::query(
            "UPDATE olp.saml_identities SET role_claims = $2, last_login_at = now() WHERE id = $1",
        )
        .bind(identity_uuid)
        .bind(Json(facts))
        .execute(&mut **tx)
        .await?;
        return Ok(existing_identity_id.to_owned());
    }
    let identity_id = new_uuid_v7();
    let identity_uuid = Uuid::parse_str(&identity_id)
        .map_err(|_| AccessError::Unexpected("invalid_identity_uuid"))?;
    let user_uuid = Uuid::parse_str(user_id).map_err(|_| Problem::not_found())?;
    sqlx::query(
        "INSERT INTO olp.saml_identities(id, user_id, issuer, subject, email_at_link, role_claims, last_login_at) \
         VALUES($1, $2, $3, $4, $5, $6, now())",
    )
    .bind(identity_uuid)
    .bind(user_uuid)
    .bind(&cfg.idp_entity_id)
    .bind(&flow.subject)
    .bind(&facts.email)
    .bind(Json(facts))
    .execute(&mut **tx)
    .await?;
    Ok(identity_id)
}

async fn finish_saml_outcome(
    state: &IdentityState,
    meta: &RequestMeta,
    tx: &mut Transaction<'_, Postgres>,
    flow: &SamlFlow,
    principal: Option<&Principal>,
    user_id: &str,
) -> Result<Reply<()>, AccessError> {
    if flow.kind == "reauthenticate" {
        let Some(p) = principal else {
            return Err(
                Problem::fail(403, "saml_flow_invalid", "Start SAML sign-in again.").into(),
            );
        };
        let grant = grant_recent(state, tx, p, &flow.purpose, &flow.resource, false).await?;
        return Ok(Reply::empty(StatusCode::SEE_OTHER)
            .with_location(reauthenticated_location(&flow.purpose, &flow.resource))
            .with_cookies(grant.cookies));
    }
    let session = if flow.kind == "link" {
        change_sign_in_method(state, meta, tx, user_id, SessionAuth::saml()).await?
    } else {
        new_session(state, meta, tx, user_id, SessionAuth::saml()).await?
    };
    let mut reply = Reply::empty(StatusCode::SEE_OTHER)
        .with_location(flow.return_to.clone())
        .with_cookies(session.cookies);
    if let Some(csrf) = session.csrf {
        reply = reply.with_csrf(csrf);
    }
    Ok(reply)
}

fn extract_single_state(query: Option<&str>) -> Option<String> {
    let query = query?;
    let mut found = None;
    for pair in query.split('&') {
        if pair.is_empty() {
            continue;
        }
        let (raw_key, raw_val) = pair.split_once('=').unwrap_or((pair, ""));
        let key = strict_form_decode(raw_key)?;
        if key == "state" {
            if found.is_some() {
                return None;
            }
            found = Some(strict_form_decode(raw_val)?);
        }
    }
    found
}
