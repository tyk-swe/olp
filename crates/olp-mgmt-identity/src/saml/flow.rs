use std::sync::Arc;
use std::time::Duration as StdDuration;

use axum::body::Bytes;
use chrono::{DateTime, Duration, Utc};
use http::header;
use olp_access::{
    AccessError, AuditEvent, DEFAULT_JSON_MAX_BYTES, Principal, RawReply, Reply, RequestMeta,
    new_cookie, unlocked,
};
use olp_domain::ids::new_uuid_v7;
use olp_domain::problem::Problem;
use olp_platform::httpwire::{JsonLimits, decode_unique_json, require_json_content_type};
use olp_platform::secrets::{DigestPurpose, SealPurpose, delete_expired, random_token};
use sqlx::{Postgres, Transaction};
use uuid::Uuid;

use super::config::{load_saml, load_saml_provider};
use super::metadata::{build_authn_request, build_redirect_url};
use super::types::{SamlConfiguration, SamlFlow};
use crate::federated::{
    AuthorizationUrlResponse, EXPIRED_CLEANUP_LIMIT, FederatedBeginInput,
    validate_federated_begin_input,
};
use crate::shared::{admit_auth, read_secret_tx};
use crate::state::IdentityState;

pub const SAML_FLOW_TTL: StdDuration = StdDuration::from_mins(5);

struct PreparedSamlBegin {
    kind: &'static str,
    input: FederatedBeginInput,
    config: SamlConfiguration,
    request_id: String,
    state_token: String,
    browser_token: String,
    destination: String,
}

pub async fn begin_saml_login(
    state: Arc<IdentityState>,
    meta: RequestMeta,
    body: Bytes,
) -> Result<Reply<AuthorizationUrlResponse>, AccessError> {
    let prep = prepare_saml_begin(&state, &meta, "login", &body).await?;
    let state_clone = Arc::clone(&state);
    let meta_clone = meta.clone();
    state
        .access()
        .serialize(move |tx| {
            Box::pin(async move {
                let reply = store_saml_flow(&state_clone, &meta_clone, tx, &prep, None).await?;
                Ok((reply, true))
            })
        })
        .await
}

pub async fn begin_saml_link(
    state: Arc<IdentityState>,
    meta: RequestMeta,
    body: Bytes,
) -> Result<RawReply, AccessError> {
    begin_secured_saml(state, meta, "link", body).await
}

pub async fn begin_saml_reauthentication(
    state: Arc<IdentityState>,
    meta: RequestMeta,
    body: Bytes,
) -> Result<RawReply, AccessError> {
    begin_secured_saml(state, meta, "reauthenticate", body).await
}

async fn begin_secured_saml(
    state: Arc<IdentityState>,
    meta: RequestMeta,
    kind: &'static str,
    body: Bytes,
) -> Result<RawReply, AccessError> {
    let prep = prepare_saml_begin(&state, &meta, kind, &body).await?;
    let state_clone = Arc::clone(&state);
    let meta_clone = meta.clone();
    state
        .access()
        .transact(&meta, unlocked, move |tx, principal, ()| {
            Box::pin(async move {
                let reply =
                    store_saml_flow(&state_clone, &meta_clone, tx, &prep, Some(principal)).await?;
                Ok((reply, AuditEvent::default()))
            })
        })
        .await
}

async fn prepare_saml_begin(
    state: &IdentityState,
    meta: &RequestMeta,
    kind: &'static str,
    body: &Bytes,
) -> Result<PreparedSamlBegin, AccessError> {
    admit_auth(state.access(), meta, "saml_begin", "").await?;
    let raw_input = parse_optional_begin_input(&meta.headers, body)?;
    let input = validate_federated_begin_input(raw_input, kind)?;
    let cfg = load_saml(state.access().pool()).await?;
    if !cfg.enabled {
        return Err(Problem::fail(403, "saml_disabled", "SAML sign-in is disabled.").into());
    }
    let loaded = load_saml_provider(state, &cfg).await?;
    let force_authn = kind != "login";
    let request = build_authn_request(
        &loaded.sp,
        &loaded.metadata.redirect_url,
        force_authn,
        Utc::now(),
    );
    let state_token = random_token();
    let browser_token = random_token();
    let destination = build_redirect_url(
        &request,
        &loaded.metadata.redirect_url,
        &state_token,
        Some(&loaded.signing_key),
    )
    .map_err(|_| {
        Problem::fail(
            503,
            "saml_unavailable",
            "SAML sign-in could not be started.",
        )
    })?;
    Ok(PreparedSamlBegin {
        kind,
        input,
        config: cfg,
        request_id: request.id,
        state_token,
        browser_token,
        destination,
    })
}

fn parse_optional_begin_input(
    headers: &http::HeaderMap,
    body: &Bytes,
) -> Result<FederatedBeginInput, Problem> {
    if body.is_empty() {
        return Ok(FederatedBeginInput::default());
    }
    let content_type = headers
        .get(header::CONTENT_TYPE)
        .and_then(|v| v.to_str().ok())
        .unwrap_or_default();
    require_json_content_type(content_type)?;
    decode_unique_json::<FederatedBeginInput>(
        body,
        JsonLimits::with_max_bytes(DEFAULT_JSON_MAX_BYTES),
    )
}

async fn store_saml_flow(
    state: &IdentityState,
    meta: &RequestMeta,
    tx: &mut Transaction<'_, Postgres>,
    prep: &PreparedSamlBegin,
    principal: Option<&Principal>,
) -> Result<Reply<AuthorizationUrlResponse>, AccessError> {
    let current = load_saml(&mut **tx).await?;
    if current.etag != prep.config.etag || !current.enabled {
        return Err(Problem::fail(
            409,
            "saml_configuration_changed",
            "SAML configuration changed. Start again.",
        )
        .into());
    }
    let flow_id = new_uuid_v7();
    let flow_uuid =
        Uuid::parse_str(&flow_id).map_err(|_| AccessError::Unexpected("invalid_flow_uuid"))?;
    let etag_uuid = Uuid::parse_str(&prep.config.etag)
        .map_err(|_| AccessError::Unexpected("invalid_config_etag"))?;
    let expires_at = Utc::now() + Duration::seconds(SAML_FLOW_TTL.as_secs().cast_signed());
    let mut flow = SamlFlow {
        id: flow_id.clone(),
        kind: prep.kind.to_owned(),
        return_to: prep.input.return_to.clone(),
        purpose: prep.input.purpose.clone(),
        resource: prep.input.resource_id.clone(),
        user_id: String::new(),
        session_id: String::new(),
        request_id: prep.request_id.clone(),
        configuration_etag: prep.config.etag.clone(),
        expires_at,
        subject: String::new(),
        name: String::new(),
        facts: None,
    };
    if let Some(p) = principal {
        flow.user_id.clone_from(&p.user.id);
        flow.session_id.clone_from(&p.session_id);
        if prep.kind == "link" {
            state
                .access()
                .consume_recent(tx, &meta.headers, p, "saml_link", "")
                .await?;
        }
    }
    delete_expired(tx, EXPIRED_CLEANUP_LIMIT).await?;
    let mut raw =
        serde_json::to_vec(&flow).map_err(|_| AccessError::Unexpected("flow_marshal_failed"))?;
    let store_res = state
        .access()
        .key_ring()
        .store(
            tx,
            state.access().installation(),
            flow_uuid,
            SealPurpose::SamlFlow,
            &raw,
            Some(flow.expires_at),
        )
        .await;
    raw.fill(0);
    store_res?;

    let state_digest = state
        .access()
        .auth_key()
        .digest(DigestPurpose::SamlState, &prep.state_token);
    let cookie_digest = state
        .access()
        .auth_key()
        .digest(DigestPurpose::SamlCookie, &prep.browser_token);
    sqlx::query(
        "INSERT INTO olp.saml_flows(id, state_digest, cookie_digest, configuration_etag, request_id, expires_at) \
         VALUES($1, $2, $3, $4, $5, $6)",
    )
    .bind(flow_uuid)
    .bind(state_digest.as_slice())
    .bind(cookie_digest.as_slice())
    .bind(etag_uuid)
    .bind(&prep.request_id)
    .bind(flow.expires_at)
    .execute(&mut **tx)
    .await?;

    Ok(Reply::ok(AuthorizationUrlResponse {
        authorization_url: prep.destination.clone(),
    })
    .with_cookie(new_cookie(
        format!("__Host-olp_saml_{flow_id}"),
        prep.browser_token.clone(),
        SAML_FLOW_TTL,
        true,
    )))
}

pub async fn read_saml_flow_pool(
    state: &IdentityState,
    state_param: &str,
) -> Result<(SamlFlow, Vec<u8>, Option<DateTime<Utc>>), AccessError> {
    if state_param.is_empty() || state_param.len() > 256 {
        return Err(Problem::fail(403, "saml_flow_invalid", "Start SAML sign-in again.").into());
    }
    let digest = state
        .access()
        .auth_key()
        .digest(DigestPurpose::SamlState, state_param);
    let row: Option<(Uuid, Vec<u8>, Option<DateTime<Utc>>)> = sqlx::query_as(
        "SELECT id, cookie_digest, received_at FROM olp.saml_flows \
         WHERE state_digest = $1 AND expires_at > clock_timestamp()",
    )
    .bind(digest.as_slice())
    .fetch_optional(state.access().pool())
    .await?;
    let Some((flow_uuid, cookie_digest, received)) = row else {
        return Err(Problem::fail(403, "saml_flow_invalid", "Start SAML sign-in again.").into());
    };
    let mut raw = state
        .access()
        .key_ring()
        .read(
            state.access().pool(),
            state.access().installation(),
            flow_uuid,
            SealPurpose::SamlFlow,
        )
        .await?;
    let parsed = serde_json::from_slice::<SamlFlow>(&raw);
    raw.fill(0);
    let flow = parsed.map_err(|_| AccessError::Unexpected("invalid_saml_flow_json"))?;
    Ok((flow, cookie_digest, received))
}

pub async fn read_saml_flow_tx(
    state: &IdentityState,
    tx: &mut Transaction<'_, Postgres>,
    state_param: &str,
) -> Result<(SamlFlow, Vec<u8>, Option<DateTime<Utc>>), AccessError> {
    if state_param.is_empty() || state_param.len() > 256 {
        return Err(Problem::fail(403, "saml_flow_invalid", "Start SAML sign-in again.").into());
    }
    let digest = state
        .access()
        .auth_key()
        .digest(DigestPurpose::SamlState, state_param);
    let row: Option<(Uuid, Vec<u8>, Option<DateTime<Utc>>)> = sqlx::query_as(
        "SELECT id, cookie_digest, received_at FROM olp.saml_flows \
         WHERE state_digest = $1 AND expires_at > clock_timestamp()",
    )
    .bind(digest.as_slice())
    .fetch_optional(&mut **tx)
    .await?;
    let Some((flow_uuid, cookie_digest, received)) = row else {
        return Err(Problem::fail(403, "saml_flow_invalid", "Start SAML sign-in again.").into());
    };
    let mut raw = read_secret_tx(
        state.access().key_ring(),
        tx,
        state.access().installation(),
        flow_uuid,
        SealPurpose::SamlFlow,
    )
    .await?;
    let parsed = serde_json::from_slice::<SamlFlow>(&raw);
    raw.fill(0);
    let flow = parsed.map_err(|_| AccessError::Unexpected("invalid_saml_flow_json"))?;
    Ok((flow, cookie_digest, received))
}
