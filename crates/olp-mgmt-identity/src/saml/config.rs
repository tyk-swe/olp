use std::sync::Arc;

use axum::response::{IntoResponse, Response};
use chrono::{DateTime, Utc};
use http::{HeaderValue, StatusCode, header};
use olp_access::{
    AccessError, AuditEvent, Operation, Principal, RawReply, Reply, RequestMeta, StrictJson,
    check_if_match, unlocked, valid_role,
};
use olp_domain::ids::new_uuid_v7;
use olp_domain::problem::{Problem, validate_text};
use olp_platform::egress::check_identity_url;
use olp_platform::secrets::{SealPurpose, delete_purpose};
use sqlx::types::Json;
use sqlx::{PgExecutor, Postgres, Transaction};
use uuid::Uuid;

use super::metadata::{Metadata, build_sp_metadata_xml, parse_metadata};
use super::types::{
    SamlConfiguration, SamlConfigurationWrite, SamlDefinition, SamlImportedMetadata,
    SamlMetadataImport, SamlSigningKey, ServiceProviderConfig,
};
use super::x509::{
    encode_pem_certificate, generate_sp_signing_key, parse_sp_rsa_private_key, parse_x509_der,
};
use crate::federated::{RoleMappingPolicy, resolve_mapped_role, validate_role_mappings};
use crate::shared::ensure_usable_owner;
use crate::state::IdentityState;

pub const SAML_MAX_BODY_BYTES: usize = 2 << 20;

pub async fn load_saml<'e, E>(executor: E) -> Result<SamlConfiguration, AccessError>
where
    E: PgExecutor<'e>,
{
    let (Json(mut cfg), id, etag): (Json<SamlConfiguration>, String, String) = sqlx::query_as(
        "SELECT document, id::text, etag::text FROM olp.saml_configuration WHERE singleton",
    )
    .fetch_one(executor)
    .await?;
    cfg.id = id;
    cfg.etag = etag;
    Ok(cfg)
}

pub async fn load_saml_optional<'e, E>(
    executor: E,
) -> Result<Option<SamlConfiguration>, AccessError>
where
    E: PgExecutor<'e>,
{
    let row: Option<(Json<SamlConfiguration>, String, String)> = sqlx::query_as(
        "SELECT document, id::text, etag::text FROM olp.saml_configuration WHERE singleton",
    )
    .fetch_optional(executor)
    .await?;
    Ok(row.map(|(Json(mut cfg), id, etag)| {
        cfg.id = id;
        cfg.etag = etag;
        cfg
    }))
}

pub fn validate_saml_definition(definition: &SamlDefinition) -> Result<Metadata, Problem> {
    let cfg = SamlConfiguration::from_definition(definition.clone(), String::new());
    validate_saml(&cfg, Utc::now())
}

pub fn validate_saml(cfg: &SamlConfiguration, now: DateTime<Utc>) -> Result<Metadata, Problem> {
    let metadata = parse_metadata(cfg.metadata_xml.as_bytes()).map_err(|_| {
        Problem::invalid(
            "metadata_xml",
            "Import one SAML 2.0 IdP descriptor with signing certificates and an HTTP-Redirect sign-in endpoint.",
        )
    })?;
    validate_saml_metadata_trust(&metadata, cfg.enabled, now)?;
    validate_saml_attributes(cfg)?;
    if let Some(ref role) = cfg.default_role
        && !valid_role(role)
    {
        return Err(Problem::invalid("default_role", "Choose a valid role."));
    }
    validate_role_mappings(
        &cfg.email_role_mappings,
        &cfg.group_role_mappings,
        "email_role_mappings",
        "group_role_mappings",
        "Use unique values and valid roles.",
    )?;
    Ok(metadata)
}

fn validate_saml_metadata_trust(
    metadata: &Metadata,
    enabled: bool,
    now: DateTime<Utc>,
) -> Result<(), Problem> {
    if enabled
        && let Some(valid_until) = metadata.valid_until
        && valid_until <= now
    {
        return Err(Problem::invalid(
            "metadata_xml",
            "The imported identity metadata has expired.",
        ));
    }
    if enabled && !metadata.certificates.iter().any(|c| c.is_valid_at(now)) {
        return Err(Problem::invalid(
            "metadata_xml",
            "The identity metadata needs a currently valid signing certificate.",
        ));
    }
    if check_identity_url(&metadata.redirect_url).is_err() {
        return Err(Problem::invalid(
            "metadata_xml",
            "The identity provider sign-in endpoint must use a safe HTTPS URL.",
        ));
    }
    Ok(())
}

fn validate_saml_attributes(cfg: &SamlConfiguration) -> Result<(), Problem> {
    let attrs = [
        ("email_attribute", cfg.email_attribute.as_str(), true),
        ("groups_attribute", cfg.groups_attribute.as_str(), false),
        ("name_attribute", cfg.name_attribute.as_str(), false),
    ];
    for (field, value, required) in attrs {
        if value.is_empty() && !required {
            continue;
        }
        if validate_text(field, value, 256).is_err() {
            return Err(Problem::invalid(
                field,
                "Use a bounded SAML attribute name.",
            ));
        }
    }
    Ok(())
}

pub fn saml_mapped_role(cfg: &SamlConfiguration, address: &str, groups: &[String]) -> String {
    let policy = RoleMappingPolicy {
        default_role: cfg.default_role.clone(),
        email_mappings: cfg.email_role_mappings.clone(),
        group_mappings: cfg.group_role_mappings.clone(),
    };
    resolve_mapped_role(&policy, address, groups)
}

pub struct LoadedSamlProvider {
    pub sp: ServiceProviderConfig,
    pub metadata: Metadata,
    pub signing_key: rsa::PrivateKey,
    pub certificate_der: Vec<u8>,
}

pub async fn load_saml_provider(
    state: &IdentityState,
    cfg: &SamlConfiguration,
) -> Result<LoadedSamlProvider, AccessError> {
    let metadata = validate_saml(cfg, Utc::now())?;
    let config_uuid =
        Uuid::parse_str(&cfg.id).map_err(|_| AccessError::Unexpected("invalid_saml_id"))?;
    let mut raw = state
        .access()
        .key_ring()
        .read(
            state.access().pool(),
            state.access().installation(),
            config_uuid,
            SealPurpose::SamlKey,
        )
        .await?;
    let key: SamlSigningKey = serde_json::from_slice(&raw)
        .map_err(|_| AccessError::Unexpected("invalid_saml_key_json"))?;
    raw.fill(0);
    let signing_key = parse_sp_rsa_private_key(&key.private)
        .map_err(|_| AccessError::Unexpected("invalid_saml_signing_key"))?;
    let _parsed_cert = parse_x509_der(&key.certificate)
        .map_err(|_| AccessError::Unexpected("invalid_saml_signing_cert"))?;
    let origin = state.access().origin();
    let sp = ServiceProviderConfig {
        entity_id: format!("{origin}/api/v1/saml/metadata"),
        acs_url: format!("{origin}/api/v1/saml/acs"),
    };
    Ok(LoadedSamlProvider {
        sp,
        metadata,
        signing_key,
        certificate_der: key.certificate.clone(),
    })
}

pub async fn get_saml_configuration(
    state: Arc<IdentityState>,
) -> Result<Reply<SamlConfiguration>, AccessError> {
    let cfg = load_saml(state.access().pool()).await?;
    let etag = cfg.etag.clone();
    Ok(Reply::detail(cfg, etag))
}

pub async fn put_saml_configuration(
    state: Arc<IdentityState>,
    meta: RequestMeta,
    StrictJson(input): StrictJson<SamlConfigurationWrite, SAML_MAX_BODY_BYTES>,
) -> Result<RawReply, AccessError> {
    let (definition, rotate) = input.into_parts();
    validate_saml_definition(&definition)?;
    let state_clone = Arc::clone(&state);
    let headers = meta.headers.clone();
    state
        .access()
        .transact(&meta, unlocked, move |tx, principal, ()| {
            Box::pin(async move {
                let old = load_saml_optional(&mut **tx).await?;
                if let Some(ref existing) = old {
                    check_if_match(&headers, &existing.etag)?;
                } else if headers
                    .get(header::IF_MATCH)
                    .and_then(|v| v.to_str().ok())
                    .is_some_and(|s| !s.is_empty())
                {
                    return Err(Problem::fail(
                        412,
                        "etag_mismatch",
                        "No SAML configuration exists.",
                    )
                    .into());
                }
                let saved = store_definition(
                    &state_clone,
                    tx,
                    principal,
                    old.as_ref(),
                    definition,
                    rotate,
                )
                .await?;
                let id = saved.id.clone();
                let etag = saved.etag.clone();
                Ok((
                    Reply::detail(saved, etag),
                    AuditEvent::success("saml.configuration.update", "saml_configuration", id),
                ))
            })
        })
        .await
}

async fn store_definition(
    state: &IdentityState,
    tx: &mut Transaction<'_, Postgres>,
    principal: &Principal,
    old: Option<&SamlConfiguration>,
    definition: SamlDefinition,
    rotate: bool,
) -> Result<SamlConfiguration, AccessError> {
    principal.authorize(Operation::Access)?;
    let sp_id = format!("{}/api/v1/saml/metadata", state.access().origin());
    let mut next = SamlConfiguration::from_definition(definition, sp_id);
    let metadata = validate_saml(&next, Utc::now())?;
    next.idp_entity_id = metadata.entity_id;
    next.id = old.map_or_else(new_uuid_v7, |o| o.id.clone());
    next.etag = new_uuid_v7();

    let config_uuid =
        Uuid::parse_str(&next.id).map_err(|_| AccessError::Unexpected("invalid_saml_id"))?;
    let etag_uuid =
        Uuid::parse_str(&next.etag).map_err(|_| AccessError::Unexpected("invalid_saml_etag"))?;
    let updated_by = Uuid::parse_str(principal.user_id())
        .map_err(|_| AccessError::Unexpected("invalid_actor_uuid"))?;

    next.signing_certificate = if old.is_none() || rotate {
        rotate_saml_signing_key(state, tx, config_uuid).await?
    } else {
        old.map_or_else(String::new, |o| o.signing_certificate.clone())
    };

    sqlx::query(
        "INSERT INTO olp.saml_configuration(singleton, id, document, etag, updated_by) \
         VALUES(true, $1, $2, $3, $4) \
         ON CONFLICT(singleton) DO UPDATE \
         SET document = excluded.document, etag = excluded.etag, \
             updated_by = excluded.updated_by, updated_at = now()",
    )
    .bind(config_uuid)
    .bind(Json(&next))
    .bind(etag_uuid)
    .bind(updated_by)
    .execute(&mut **tx)
    .await?;

    invalidate_saml_after_config_change(state, tx, old, &next).await?;
    Ok(next)
}

async fn rotate_saml_signing_key(
    state: &IdentityState,
    tx: &mut Transaction<'_, Postgres>,
    config_uuid: Uuid,
) -> Result<String, AccessError> {
    let key = tokio::task::spawn_blocking(generate_sp_signing_key)
        .await
        .map_err(|_| AccessError::Unexpected("saml_keygen_task_failed"))?
        .map_err(|_| AccessError::Unexpected("saml_keygen_failed"))?;
    let mut raw =
        serde_json::to_vec(&key).map_err(|_| AccessError::Unexpected("saml_key_marshal_failed"))?;
    let store_result = state
        .access()
        .key_ring()
        .store(
            tx,
            state.access().installation(),
            config_uuid,
            SealPurpose::SamlKey,
            &raw,
            None,
        )
        .await;
    raw.fill(0);
    store_result?;
    Ok(encode_pem_certificate(&key.certificate))
}

async fn invalidate_saml_after_config_change(
    state: &IdentityState,
    tx: &mut Transaction<'_, Postgres>,
    old: Option<&SamlConfiguration>,
    next: &SamlConfiguration,
) -> Result<(), AccessError> {
    let identity_shape_changed = old.is_none_or(|o| {
        o.idp_entity_id != next.idp_entity_id
            || o.email_attribute != next.email_attribute
            || o.groups_attribute != next.groups_attribute
    });
    if identity_shape_changed {
        sqlx::query("UPDATE olp.saml_identities SET role_claims = NULL")
            .execute(&mut **tx)
            .await?;
    }
    ensure_usable_owner(tx, state.access().local_login_disabled()).await?;
    delete_purpose(tx, SealPurpose::SamlFlow).await?;
    if !next.enabled {
        sqlx::query("DELETE FROM olp.sessions WHERE auth_method = 'saml'")
            .execute(&mut **tx)
            .await?;
    }
    Ok(())
}

pub async fn import_saml_metadata(
    state: Arc<IdentityState>,
    StrictJson(input): StrictJson<SamlMetadataImport>,
) -> Result<Reply<SamlImportedMetadata>, AccessError> {
    if check_identity_url(&input.url).is_err() {
        return Err(Problem::invalid("url", "Use a safe identity metadata URL.").into());
    }
    let (status, body) = state
        .identity_http()
        .get_bounded(&input.url)
        .await
        .map_err(|_| {
            Problem::invalid(
                "url",
                "The metadata endpoint is unavailable or outside identity egress policy.",
            )
        })?;
    if status != StatusCode::OK {
        return Err(Problem::invalid(
            "url",
            "The metadata endpoint did not return a valid document.",
        )
        .into());
    }
    let metadata = parse_metadata(&body)
        .map_err(|_| Problem::invalid("url", "Invalid or unsupported SAML identity metadata."))?;
    if check_identity_url(&metadata.redirect_url).is_err() {
        return Err(
            Problem::invalid("url", "Invalid or unsupported SAML identity metadata.").into(),
        );
    }
    let metadata_xml = String::from_utf8(body)
        .map_err(|_| Problem::invalid("url", "Invalid or unsupported SAML identity metadata."))?;
    Ok(Reply::ok(SamlImportedMetadata {
        metadata_xml,
        idp_entity_id: metadata.entity_id,
    }))
}

pub async fn get_saml_metadata(state: Arc<IdentityState>) -> Result<Response, AccessError> {
    let cfg = load_saml(state.access().pool()).await?;
    let loaded = load_saml_provider(&state, &cfg).await?;
    let xml = build_sp_metadata_xml(
        &loaded.sp.entity_id,
        &loaded.sp.acs_url,
        &loaded.certificate_der,
    );
    let mut response = (StatusCode::OK, xml).into_response();
    response.headers_mut().insert(
        header::CONTENT_TYPE,
        HeaderValue::from_static("application/samlmetadata+xml"),
    );
    Ok(response)
}
