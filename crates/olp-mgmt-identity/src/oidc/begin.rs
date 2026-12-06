use std::sync::Arc;
use std::time::Duration;

use axum::body::Bytes;
use axum::extract::RawQuery;
use chrono::Utc;
use http::{HeaderMap, Method, StatusCode, header};
use olp_access::{
    AccessError, AuditEvent, DEFAULT_JSON_MAX_BYTES, Principal, RECENT_COOKIE, RawReply, Reply,
    RequestMeta, SetCookie, clear_cookie, new_cookie, query_param, unlocked,
};
use olp_domain::ids::new_uuid_v7;
use olp_domain::problem::Problem;
use olp_platform::httpwire::{JsonLimits, decode_unique_json, require_json_content_type};
use olp_platform::secrets::{DigestPurpose, SealPurpose, delete_expired, random_token};
use serde::{Deserialize, Serialize};
use sqlx::{Postgres, Transaction};
use uuid::Uuid;

use crate::federated::{
    AuthorizationUrlResponse, EXPIRED_CLEANUP_LIMIT, FederatedBeginInput,
    validate_federated_begin_input,
};
use crate::oidc::config::{DiscoveredOidc, OidcConfiguration, load_oidc};
use crate::oidc::discovery::discover;
use crate::oidc::jwt::{AuthorizationUrlParams, build_authorization_url, generate_pkce_verifier};
use crate::shared::admit_auth;
use crate::state::IdentityState;

const OIDC_FLOW_TTL: Duration = Duration::from_mins(10);

#[derive(Debug, Default, Clone, Serialize, Deserialize)]
pub struct OidcFlow {
    #[serde(skip)]
    pub id: String,
    #[serde(rename = "Kind")]
    pub kind: String,
    #[serde(rename = "State")]
    pub state: String,
    #[serde(rename = "Nonce")]
    pub nonce: String,
    #[serde(rename = "Verifier")]
    pub verifier: String,
    #[serde(rename = "ReturnTo")]
    pub return_to: String,
    #[serde(rename = "UserID")]
    pub user_id: String,
    #[serde(rename = "SessionID")]
    pub session_id: String,
    #[serde(rename = "Purpose")]
    pub purpose: String,
    #[serde(rename = "ResourceID")]
    pub resource_id: String,
}

struct PreparedOidcBegin {
    kind: &'static str,
    input: FederatedBeginInput,
    config: OidcConfiguration,
    discovered: DiscoveredOidc,
}

pub async fn begin_oidc_login_get(
    state: Arc<IdentityState>,
    meta: RequestMeta,
    RawQuery(raw_query): RawQuery,
) -> Result<RawReply, AccessError> {
    let raw_input = FederatedBeginInput {
        return_to: query_param(raw_query.as_deref(), "return_to").unwrap_or_default(),
        purpose: String::new(),
        resource_id: String::new(),
    };
    begin_public_oidc(state, meta, raw_input).await
}

pub async fn begin_oidc_login_post(
    state: Arc<IdentityState>,
    meta: RequestMeta,
    body: Bytes,
) -> Result<RawReply, AccessError> {
    let raw_input = decode_optional_begin_body(&meta.headers, &body)?;
    begin_public_oidc(state, meta, raw_input).await
}

async fn begin_public_oidc(
    state: Arc<IdentityState>,
    meta: RequestMeta,
    raw_input: FederatedBeginInput,
) -> Result<RawReply, AccessError> {
    let prep = prepare_oidc_begin(&state, &meta, "login", raw_input).await?;
    let state_clone = Arc::clone(&state);
    let meta_clone = meta.clone();
    state
        .access()
        .serialize(move |tx| {
            Box::pin(async move {
                let reply = store_oidc_flow(&state_clone, &meta_clone, tx, prep, None).await?;
                Ok((reply, true))
            })
        })
        .await
}

pub async fn begin_oidc_link(
    state: Arc<IdentityState>,
    meta: RequestMeta,
    body: Bytes,
) -> Result<RawReply, AccessError> {
    let raw_input = decode_optional_begin_body(&meta.headers, &body)?;
    begin_secured_oidc(state, meta, "link", raw_input).await
}

pub async fn begin_oidc_reauthentication(
    state: Arc<IdentityState>,
    meta: RequestMeta,
    body: Bytes,
) -> Result<RawReply, AccessError> {
    let raw_input = decode_optional_begin_body(&meta.headers, &body)?;
    begin_secured_oidc(state, meta, "reauthenticate", raw_input).await
}

async fn begin_secured_oidc(
    state: Arc<IdentityState>,
    meta: RequestMeta,
    kind: &'static str,
    raw_input: FederatedBeginInput,
) -> Result<RawReply, AccessError> {
    let prep = prepare_oidc_begin(&state, &meta, kind, raw_input).await?;
    let state_clone = Arc::clone(&state);
    let meta_clone = meta.clone();
    state
        .access()
        .transact(&meta, unlocked, move |tx, principal, ()| {
            Box::pin(async move {
                let reply =
                    store_oidc_flow_json(&state_clone, &meta_clone, tx, prep, Some(principal))
                        .await?;
                Ok((reply, AuditEvent::default()))
            })
        })
        .await
}

fn decode_optional_begin_body(
    headers: &HeaderMap,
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

async fn prepare_oidc_begin(
    state: &IdentityState,
    meta: &RequestMeta,
    kind: &'static str,
    raw_input: FederatedBeginInput,
) -> Result<PreparedOidcBegin, AccessError> {
    admit_auth(state.access(), meta, "oidc_begin", "").await?;
    let input = validate_federated_begin_input(raw_input, kind)?;
    let cfg = load_oidc(state.access().pool()).await?;
    if !cfg.enabled {
        return Err(Problem::fail(403, "oidc_disabled", "OIDC sign-in is disabled.").into());
    }
    let discovered = discover(state, &cfg).await?;
    Ok(PreparedOidcBegin {
        kind,
        input,
        config: cfg,
        discovered,
    })
}

async fn validate_oidc_flow_principal(
    state: &IdentityState,
    meta: &RequestMeta,
    tx: &mut Transaction<'_, Postgres>,
    principal: &Principal,
    kind: &str,
    issuer: &str,
) -> Result<(), AccessError> {
    if kind == "link" {
        return state
            .access()
            .consume_recent(tx, &meta.headers, principal, "oidc_link", "")
            .await;
    }
    if kind != "reauthenticate" {
        return Ok(());
    }
    let user_uuid = Uuid::parse_str(&principal.user.id).map_err(|_| Problem::not_found())?;
    let linked: bool = sqlx::query_scalar(
        "SELECT EXISTS(SELECT 1 FROM olp.oidc_identities WHERE user_id = $1 AND issuer = $2)",
    )
    .bind(user_uuid)
    .bind(issuer)
    .fetch_one(&mut **tx)
    .await?;
    if !linked {
        return Err(Problem::fail(
            403,
            "oidc_identity_required",
            "Link an identity before using OIDC reauthentication.",
        )
        .into());
    }
    Ok(())
}

async fn persist_oidc_flow(
    state: &IdentityState,
    meta: &RequestMeta,
    tx: &mut Transaction<'_, Postgres>,
    prep: PreparedOidcBegin,
    principal: Option<&Principal>,
) -> Result<(String, Vec<SetCookie>), AccessError> {
    let current = load_oidc(&mut **tx).await?;
    if current.etag != prep.config.etag {
        return Err(Problem::fail(
            409,
            "oidc_configuration_changed",
            "The OIDC configuration changed. Try again.",
        )
        .into());
    }
    let mut flow = OidcFlow {
        id: String::new(),
        kind: prep.kind.to_owned(),
        state: random_token(),
        nonce: random_token(),
        verifier: generate_pkce_verifier(),
        return_to: prep.input.return_to,
        user_id: String::new(),
        session_id: String::new(),
        purpose: prep.input.purpose,
        resource_id: prep.input.resource_id,
    };
    if let Some(p) = principal {
        validate_oidc_flow_principal(state, meta, tx, p, prep.kind, &prep.config.issuer).await?;
        flow.user_id.clone_from(&p.user.id);
        flow.session_id.clone_from(&p.session_id);
        "/settings/profile".clone_into(&mut flow.return_to);
    }
    let id = new_uuid_v7();
    let id_uuid = Uuid::parse_str(&id).map_err(|_| Problem::not_found())?;
    let config_etag_uuid = Uuid::parse_str(&prep.config.etag).map_err(|_| Problem::not_found())?;
    let cookie_token = random_token();
    let expires = Utc::now() + chrono::Duration::minutes(10);
    let data = serde_json::to_vec(&flow)
        .map_err(|_| AccessError::Unexpected("oidc_flow_marshal_failed"))?;
    delete_expired(tx, EXPIRED_CLEANUP_LIMIT).await?;
    state
        .access()
        .key_ring()
        .store(
            tx,
            state.access().installation(),
            id_uuid,
            SealPurpose::OidcFlow,
            &data,
            Some(expires),
        )
        .await?;
    let state_digest = state
        .access()
        .auth_key()
        .digest(DigestPurpose::OidcState, &flow.state);
    let cookie_digest = state
        .access()
        .auth_key()
        .digest(DigestPurpose::OidcCookie, &cookie_token);
    sqlx::query(
        "INSERT INTO olp.oidc_flows(id, state_digest, cookie_digest, configuration_etag, expires_at) \
         VALUES($1, $2, $3, $4, $5)",
    )
    .bind(id_uuid)
    .bind(state_digest.as_slice())
    .bind(cookie_digest.as_slice())
    .bind(config_etag_uuid)
    .bind(expires)
    .execute(&mut **tx)
    .await?;
    let auth_url = build_authorization_url(&AuthorizationUrlParams {
        auth_endpoint: &prep.discovered.metadata.authorization_endpoint,
        client_id: &prep.config.client_id,
        redirect_uri: &prep.discovered.redirect_uri,
        scopes: &prep.config.scopes,
        state: &flow.state,
        nonce: &flow.nonce,
        verifier: &flow.verifier,
        reauthenticate: prep.kind == "reauthenticate",
    })?;
    let mut cookies = vec![new_cookie(
        format!("__Host-olp_oidc_login_{id}"),
        cookie_token,
        OIDC_FLOW_TTL,
        true,
    )];
    if prep.kind == "link" {
        cookies.push(clear_cookie(RECENT_COOKIE));
    }
    Ok((auth_url, cookies))
}

async fn store_oidc_flow(
    state: &IdentityState,
    meta: &RequestMeta,
    tx: &mut Transaction<'_, Postgres>,
    prep: PreparedOidcBegin,
    principal: Option<&Principal>,
) -> Result<RawReply, AccessError> {
    let (authorization_url, cookies) = persist_oidc_flow(state, meta, tx, prep, principal).await?;
    if meta.method == Method::GET {
        return Reply::empty(StatusCode::SEE_OTHER)
            .with_location(authorization_url)
            .with_cookies(cookies)
            .into_raw()
            .map_err(|_| AccessError::Unexpected("reply_marshal_failed"));
    }
    Reply::ok(AuthorizationUrlResponse { authorization_url })
        .with_cookies(cookies)
        .into_raw()
        .map_err(|_| AccessError::Unexpected("reply_marshal_failed"))
}

async fn store_oidc_flow_json(
    state: &IdentityState,
    meta: &RequestMeta,
    tx: &mut Transaction<'_, Postgres>,
    prep: PreparedOidcBegin,
    principal: Option<&Principal>,
) -> Result<Reply<AuthorizationUrlResponse>, AccessError> {
    let (authorization_url, cookies) = persist_oidc_flow(state, meta, tx, prep, principal).await?;
    Ok(Reply::ok(AuthorizationUrlResponse { authorization_url }).with_cookies(cookies))
}
