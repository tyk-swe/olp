use std::sync::Arc;

use http::Method;
use olp_access::{
    AccessError, AccessServer, Actor, ManagementRouter, RawReply, Reply, RequestMeta, RouteOptions,
    RouterError, StrictJson, audit_record,
};
use olp_domain::ids::new_uuid_v7;
use olp_domain::problem::{Problem, validate_text};
use olp_platform::database::complete_installation_setup;
use olp_platform::secrets::{hash_password, verify_password};
use serde::{Deserialize, Serialize};
use subtle::ConstantTimeEq;
use uuid::Uuid;

use crate::mfa;
use crate::sessions::new_session;
use crate::settings;
use crate::shared::{SessionAuth, admit_auth, is_local_login_enabled};
use crate::state::IdentityState;
use crate::validation::{normalize_email, validate_password};

#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct SetupStatusResponse {
    pub setup_required: bool,
    pub bootstrap_token_configured: bool,
}

#[allow(clippy::struct_excessive_bools)] // OpenAPI /api/v1/auth/capabilities DTO carries 7 capability booleans.
#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct AuthCapabilitiesResponse {
    pub local_login_enabled: bool,
    pub oidc_login_enabled: bool,
    pub saml_login_enabled: bool,
    pub limits_enforced: bool,
    pub management_network_restricted: bool,
    pub payload_capture_active: bool,
    pub response_cache_configured: bool,
}

#[derive(Deserialize)]
struct SetupRawInput {
    #[serde(default)]
    email: String,
    #[serde(default)]
    password: String,
    #[serde(default)]
    display_name: String,
    #[serde(default)]
    installation_name: String,
}

#[derive(Deserialize)]
struct LoginInput {
    #[serde(default)]
    email: String,
    #[serde(default)]
    password: String,
}

pub fn register(
    router: ManagementRouter<Arc<AccessServer>>,
    state: &Arc<IdentityState>,
) -> Result<ManagementRouter<Arc<AccessServer>>, RouterError> {
    let s1 = Arc::clone(state);
    let router = router.public(
        Method::GET,
        "/api/v1/setup/status",
        RouteOptions::default(),
        move || {
            let s = Arc::clone(&s1);
            async move { setup_status(s).await }
        },
    )?;
    let s2 = Arc::clone(state);
    let router = router.public(
        Method::POST,
        "/api/v1/setup",
        RouteOptions::default(),
        move |meta: RequestMeta, StrictJson(raw): StrictJson<SetupRawInput>| {
            let s = Arc::clone(&s2);
            async move { setup(s, meta, raw).await }
        },
    )?;
    let s3 = Arc::clone(state);
    let router = router.public(
        Method::GET,
        "/api/v1/auth/capabilities",
        RouteOptions::default(),
        move || {
            let s = Arc::clone(&s3);
            async move { capabilities(s).await }
        },
    )?;
    let s4 = Arc::clone(state);
    router.public(
        Method::POST,
        "/api/v1/sessions",
        RouteOptions::default(),
        move |meta: RequestMeta, StrictJson(input): StrictJson<LoginInput>| {
            let s = Arc::clone(&s4);
            async move { login(s, meta, input).await }
        },
    )
}

async fn setup_status(
    state: Arc<IdentityState>,
) -> Result<Reply<SetupStatusResponse>, AccessError> {
    let complete: bool =
        sqlx::query_scalar("SELECT setup_complete FROM olp.installation WHERE singleton")
            .fetch_one(state.access().pool())
            .await?;
    let configured = state.bootstrap_token().is_some();
    Ok(Reply::ok(SetupStatusResponse {
        setup_required: !complete,
        bootstrap_token_configured: configured,
    }))
}

async fn setup(
    state: Arc<IdentityState>,
    meta: RequestMeta,
    raw: SetupRawInput,
) -> Result<RawReply, AccessError> {
    admit_auth(state.access(), &meta, "setup", "").await?;
    let provided = meta
        .headers
        .get("x-olp-setup-token")
        .and_then(|v| v.to_str().ok())
        .unwrap_or_default();
    let token = state.bootstrap_token().ok_or_else(|| {
        Problem::fail(
            403,
            "setup_token_invalid",
            "The bootstrap token is invalid.",
        )
    })?;
    if !bool::from(token.as_bytes().ct_eq(provided.as_bytes())) {
        return Err(Problem::fail(
            403,
            "setup_token_invalid",
            "The bootstrap token is invalid.",
        )
        .into());
    }
    let email = normalize_email(&raw.email)?;
    validate_password(&raw.password)?;
    validate_text("display_name", &raw.display_name, 100)?;
    let install_name = if raw.installation_name.is_empty() {
        "OpenLLMProxy".to_owned()
    } else {
        raw.installation_name
    };
    validate_text("installation_name", &install_name, 100)?;
    let display_name = raw.display_name.trim().to_owned();
    let install_name = install_name.trim().to_owned();
    let pwd = raw.password;
    let hash = state.passwords().run(move || hash_password(&pwd)).await??;

    let state_clone = Arc::clone(&state);
    state
        .access()
        .serialize(move |tx| {
            Box::pin(async move {
                let complete: bool = sqlx::query_scalar(
                    "SELECT setup_complete FROM olp.installation WHERE singleton",
                )
                .fetch_one(&mut **tx)
                .await?;
                if complete {
                    return Err(Problem::fail(
                        409,
                        "setup_complete",
                        "This installation already has an owner.",
                    )
                    .into());
                }
                let id_str = new_uuid_v7();
                let id = Uuid::parse_str(&id_str).map_err(|_| Problem::not_found())?;
                let etag = Uuid::parse_str(&new_uuid_v7()).map_err(|_| Problem::not_found())?;
                sqlx::query(
                    "INSERT INTO olp.users(id, email, display_name, password_hash, role, etag) \
                     VALUES($1, $2, $3, $4, 'owner', $5)",
                )
                .bind(id)
                .bind(&email)
                .bind(&display_name)
                .bind(&hash)
                .bind(etag)
                .execute(&mut **tx)
                .await?;
                complete_installation_setup(tx, &install_name).await?;
                settings::seed_defaults(tx, &id_str).await?;
                audit_record(
                    tx,
                    &meta,
                    &Actor::user(&id_str),
                    "installation.setup",
                    "installation",
                    state_clone.access().installation(),
                    "success",
                )
                .await?;
                let reply =
                    new_session(&state_clone, &meta, tx, &id_str, SessionAuth::local(false))
                        .await?;
                let raw = reply
                    .into_raw()
                    .map_err(|_| AccessError::Unexpected("reply_marshal_failed"))?;
                Ok((raw, true))
            })
        })
        .await
}

async fn capabilities(
    state: Arc<IdentityState>,
) -> Result<Reply<AuthCapabilitiesResponse>, AccessError> {
    let (local, oidc_enabled, saml_enabled, capture_enabled): (bool, bool, bool, bool) =
        sqlx::query_as(
            "SELECT \
                COALESCE((SELECT value = 'true' FROM olp.settings WHERE key = 'auth.local_login_enabled'), true), \
                COALESCE((SELECT (document->>'enabled')::boolean FROM olp.oidc_configuration WHERE singleton), false), \
                COALESCE((SELECT (document->>'enabled')::boolean FROM olp.saml_configuration WHERE singleton), false), \
                COALESCE((SELECT enabled FROM olp.capture_configuration WHERE singleton), false)",
        )
        .fetch_one(state.access().pool())
        .await?;
    Ok(Reply::ok(AuthCapabilitiesResponse {
        local_login_enabled: local && !state.access().local_login_disabled(),
        oidc_login_enabled: oidc_enabled,
        saml_login_enabled: saml_enabled,
        limits_enforced: state.access().limits_enforced(),
        management_network_restricted: state.management_network_restricted(),
        payload_capture_active: capture_enabled,
        response_cache_configured: state.response_cache_configured(),
    }))
}

async fn login(
    state: Arc<IdentityState>,
    meta: RequestMeta,
    input: LoginInput,
) -> Result<RawReply, AccessError> {
    if state.access().local_login_disabled() {
        return Err(Problem::fail(
            404,
            "local_login_disabled",
            "Password-based local sign-in is disabled for this installation.",
        )
        .into());
    }
    let address = input.email.trim().to_ascii_lowercase();
    admit_auth(state.access(), &meta, "login", &address).await?;
    let row: Option<(String, Option<String>)> = sqlx::query_as(
        "SELECT id::text, password_hash FROM olp.users WHERE email = $1 AND active AND oidc_authorized",
    )
    .bind(&address)
    .fetch_optional(state.access().pool())
    .await?;
    let (user_id, encoded) = match row {
        Some((id, Some(hash))) => (id, hash),
        Some((id, None)) => (id, state.passwords().dummy_hash().to_owned()),
        None => (String::new(), state.passwords().dummy_hash().to_owned()),
    };
    let secret = input.password;
    let encoded_for_verify = encoded.clone();
    let valid = state
        .passwords()
        .run(move || verify_password(&secret, &encoded_for_verify))
        .await?;

    let state_clone = Arc::clone(&state);
    let outcome = state
        .access()
        .serialize(move |tx| {
            Box::pin(async move {
                let local = is_local_login_enabled(state_clone.access(), &mut **tx).await?;
                let current = if let Ok(uuid) = Uuid::parse_str(&user_id) {
                    sqlx::query_scalar::<_, bool>(
                        "SELECT EXISTS(SELECT 1 FROM olp.users WHERE id = $1 AND active AND oidc_authorized AND password_hash = $2)",
                    )
                    .bind(uuid)
                    .bind(&encoded)
                    .fetch_one(&mut **tx)
                    .await?
                } else {
                    false
                };
                if !valid || !current || !local {
                    audit_record(
                        tx,
                        &meta,
                        &Actor::System,
                        "session.login",
                        "session",
                        "",
                        "failure",
                    )
                    .await?;
                    return Ok((Err(invalid_credentials_problem()), true));
                }
                let response = mfa::local_session(&state_clone, &meta, tx, &user_id).await?;
                let action = if response.status == 202 {
                    "mfa.challenge"
                } else {
                    "session.login"
                };
                audit_record(
                    tx,
                    &meta,
                    &Actor::user(&user_id),
                    action,
                    "user",
                    &user_id,
                    "success",
                )
                .await?;
                Ok((Ok(response), true))
            })
        })
        .await?;
    outcome.map_err(AccessError::from)
}

fn invalid_credentials_problem() -> Problem {
    Problem::fail(
        401,
        "invalid_credentials",
        "Email or password is invalid, or local sign-in is unavailable.",
    )
}
