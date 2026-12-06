use std::sync::Arc;

use olp_access::{
    AccessError, AuditEvent, Principal, RawReply, Reply, RequestMeta, check_if_match, unlocked,
};
use olp_domain::ids::new_uuid_v7;
use olp_domain::problem::Problem;
use olp_platform::egress::{Policy, check_identity_url};
use olp_platform::secrets::{SealPurpose, delete_by_id, delete_purpose};
use sqlx::types::Json;
use sqlx::{Postgres, Transaction};
use subtle::ConstantTimeEq;
use url::Url;
use uuid::Uuid;

use crate::oidc::config::{
    DiscoveredOidc, OidcConfigInput, OidcConfiguration, OidcDiscoveryMetadata, load_oidc,
    load_oidc_optional, normalize_oidc_config_input, oidc_discovery_binding,
    select_oidc_auth_style,
};
use crate::shared::{ensure_usable_owner, read_secret_tx};
use crate::state::IdentityState;

async fn fetch_oidc_metadata(
    state: &IdentityState,
    discovery_url: &str,
) -> Result<OidcDiscoveryMetadata, AccessError> {
    if let Err(err) = check_identity_url(discovery_url) {
        return Err(Problem::invalid("discovery_url", err.to_string()).into());
    }
    let (status, body) = state
        .identity_http()
        .get_bounded(discovery_url)
        .await
        .map_err(|_| {
            Problem::fail(
                422,
                "oidc_discovery_failed",
                "The OIDC discovery endpoint is unavailable or outside the identity egress policy.",
            )
        })?;
    if status != http::StatusCode::OK {
        return Err(Problem::invalid("discovery_url", "Invalid OIDC discovery document.").into());
    }
    serde_json::from_slice(&body)
        .map_err(|_| Problem::invalid("discovery_url", "Invalid OIDC discovery document.").into())
}

async fn validate_oidc_endpoints(metadata: &OidcDiscoveryMetadata) -> Result<(), Problem> {
    let policy = Policy::default();
    for endpoint in [
        metadata.issuer.as_str(),
        metadata.authorization_endpoint.as_str(),
        metadata.token_endpoint.as_str(),
        metadata.jwks_uri.as_str(),
    ] {
        if check_identity_url(endpoint).is_err() {
            return Err(Problem::invalid(
                "discovery_url",
                "The issuer advertises an unsafe endpoint.",
            ));
        }
        let Ok(parsed) = Url::parse(endpoint) else {
            return Err(Problem::invalid(
                "discovery_url",
                "The issuer advertises an unsafe endpoint.",
            ));
        };
        let Some(host) = parsed.host_str() else {
            return Err(Problem::invalid(
                "discovery_url",
                "The issuer advertises an unsafe endpoint.",
            ));
        };
        if policy.resolve(host).await.is_err() {
            return Err(Problem::invalid(
                "discovery_url",
                "The issuer advertises an unsafe endpoint.",
            ));
        }
    }
    Ok(())
}

pub async fn discover(
    state: &IdentityState,
    cfg: &OidcConfiguration,
) -> Result<DiscoveredOidc, AccessError> {
    let metadata = fetch_oidc_metadata(state, &cfg.discovery_url).await?;
    if metadata.issuer != cfg.issuer {
        return Err(Problem::invalid("issuer", "The issuer must exactly match discovery.").into());
    }
    validate_oidc_endpoints(&metadata).await?;
    let auth_style =
        select_oidc_auth_style(metadata.token_endpoint_auth_methods_supported.as_deref())?;
    let binding = oidc_discovery_binding(
        &metadata.issuer,
        &metadata.authorization_endpoint,
        &metadata.token_endpoint,
        &metadata.jwks_uri,
        auth_style,
    )?;
    if !cfg.id.is_empty() && cfg.discovery_binding != binding {
        return Err(Problem::fail(
            422,
            "oidc_discovery_changed",
            "OIDC discovery changed or is not bound. An owner must review and save the configuration again.",
        )
        .into());
    }
    Ok(DiscoveredOidc {
        metadata,
        auth_style,
        binding,
        redirect_uri: format!("{}/api/v1/oidc/callback", state.access().origin()),
    })
}

async fn save_oidc_client_secret(
    state: &IdentityState,
    tx: &mut Transaction<'_, Postgres>,
    config_id: Uuid,
    had_secret: bool,
    secret: &str,
) -> Result<bool, AccessError> {
    let previous = if had_secret {
        read_secret_tx(
            state.access().key_ring(),
            tx,
            state.access().installation(),
            config_id,
            SealPurpose::OidcClientSecret,
        )
        .await?
    } else {
        Vec::new()
    };
    if !bool::from(previous.as_slice().ct_eq(secret.as_bytes())) {
        sqlx::query(
            "UPDATE olp.oidc_identities SET role_claims = NULL WHERE role_claims IS NOT NULL",
        )
        .execute(&mut **tx)
        .await?;
    }
    if secret.is_empty() {
        delete_by_id(tx, &[config_id]).await?;
        return Ok(false);
    }
    state
        .access()
        .key_ring()
        .store(
            tx,
            state.access().installation(),
            config_id,
            SealPurpose::OidcClientSecret,
            secret.as_bytes(),
            None,
        )
        .await?;
    Ok(true)
}

pub async fn get_configuration(
    state: Arc<IdentityState>,
) -> Result<Reply<OidcConfiguration>, AccessError> {
    let mut cfg = load_oidc(state.access().pool()).await?;
    cfg.discovery_binding.clear();
    let etag = cfg.etag.clone();
    Ok(Reply::detail(cfg, etag))
}

pub async fn put_configuration(
    state: Arc<IdentityState>,
    meta: RequestMeta,
    input: OidcConfigInput,
) -> Result<RawReply, AccessError> {
    let client_secret = input.client_secret.clone();
    let mut cfg = normalize_oidc_config_input(input)?;
    if cfg.enabled {
        let discovered = discover(&state, &cfg).await?;
        cfg.discovery_binding = discovered.binding;
    }
    let state_clone = Arc::clone(&state);
    let meta_clone = meta.clone();
    state
        .access()
        .transact(&meta, unlocked, move |tx, principal, ()| {
            Box::pin(async move {
                apply_put_configuration(
                    &state_clone,
                    &meta_clone,
                    tx,
                    principal,
                    cfg,
                    client_secret,
                )
                .await
            })
        })
        .await
}

async fn apply_put_configuration(
    state: &IdentityState,
    meta: &RequestMeta,
    tx: &mut Transaction<'_, Postgres>,
    principal: &Principal,
    mut next: OidcConfiguration,
    client_secret: Option<String>,
) -> Result<(Reply<OidcConfiguration>, AuditEvent), AccessError> {
    let old = load_oidc_optional(&mut **tx).await?;
    let had_secret = if let Some(existing) = old {
        check_if_match(&meta.headers, &existing.etag)?;
        next.id = existing.id;
        next.has_client_secret = existing.has_client_secret;
        existing.has_client_secret
    } else {
        let has_if_match = meta
            .headers
            .get(http::header::IF_MATCH)
            .and_then(|v| v.to_str().ok())
            .is_some_and(|v| !v.is_empty());
        if has_if_match {
            return Err(Problem::fail(
                412,
                "etag_mismatch",
                "The OIDC configuration does not exist.",
            )
            .into());
        }
        next.id = new_uuid_v7();
        false
    };
    next.etag = new_uuid_v7();
    next.updated_by_email.clone_from(&principal.user.email);
    let config_uuid = Uuid::parse_str(&next.id).map_err(|_| Problem::not_found())?;
    let etag_uuid = Uuid::parse_str(&next.etag).map_err(|_| Problem::not_found())?;
    let updated_by_uuid = Uuid::parse_str(principal.user_id()).map_err(|_| Problem::not_found())?;
    if let Some(secret) = client_secret.as_deref() {
        next.has_client_secret =
            save_oidc_client_secret(state, tx, config_uuid, had_secret, secret).await?;
    }
    sqlx::query(
        "INSERT INTO olp.oidc_configuration(singleton, id, document, etag, updated_by) \
         VALUES(true, $1, $2, $3, $4) \
         ON CONFLICT(singleton) DO UPDATE \
         SET document = excluded.document, etag = excluded.etag, updated_by = excluded.updated_by",
    )
    .bind(config_uuid)
    .bind(Json(&next))
    .bind(etag_uuid)
    .bind(updated_by_uuid)
    .execute(&mut **tx)
    .await?;
    ensure_usable_owner(tx, state.access().local_login_disabled()).await?;
    delete_purpose(tx, SealPurpose::OidcFlow).await?;
    next.discovery_binding.clear();
    let etag = next.etag.clone();
    let id = next.id.clone();
    Ok((
        Reply::detail(next, etag),
        AuditEvent::success("oidc.configuration.update", "oidc_configuration", id),
    ))
}
