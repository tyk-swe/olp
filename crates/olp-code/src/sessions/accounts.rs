use std::sync::Arc;

use chrono::Utc;
use olp_connectors::{AuthMode, ConnectorKind};
use olp_domain::code::{Adapter, PaidTarget, Protocol, Refusal, research_endpoint};
use olp_plugins::PluginHost;
use olp_routing::{Configuration, Eligibility, Slot};
use olp_runtime::Credentials;
use sqlx::{Executor, PgPool, Postgres, Row};

use crate::adapter::{Vendor, for_connection};
use crate::contract::{Account, Authorization, Dispatch};
use crate::plans::ZAI_PROFILE;
use crate::sessions::SessionError;

pub struct AccountAuthorizer {
    pub pool: PgPool,
    pub credentials: Arc<dyn Credentials>,
    pub plugins: Arc<PluginHost>,
}

impl AccountAuthorizer {
    pub async fn authorize_research(
        &self,
        cfg: &Configuration,
        account: &Account,
        service: &str,
    ) -> Result<Authorization, SessionError> {
        if cfg.identity.profile_id != ZAI_PROFILE || research_endpoint(service).is_none() {
            return Err(Refusal::new(503, "code_configuration_unsupported").into());
        }
        let dispatch = Dispatch {
            adapter: Adapter::ZaiCoding,
            protocol: Protocol::Chat,
            client_path: "v1/chat/completions".to_owned(),
        };
        let auth = self.authorize_code(cfg, account, &dispatch).await?;
        let current: bool = sqlx::query_scalar(
            "SELECT EXISTS(SELECT 1 FROM olp.provider_grants WHERE credential_id=$1::uuid AND generation=$2 AND lapsed_at IS NULL)",
        )
        .bind(&account.credential_id)
        .bind(auth.grant_generation)
        .fetch_one(&self.pool)
        .await
        .unwrap_or(false);
        if !current {
            return Err(Refusal::new(503, "code_credential_unavailable").into());
        }
        Ok(auth)
    }

    pub async fn authorize_code(
        &self,
        cfg: &Configuration,
        account: &Account,
        dispatch: &Dispatch,
    ) -> Result<Authorization, SessionError> {
        let Ok(kind) = cfg.identity.kind.parse::<ConnectorKind>() else {
            return Err(Refusal::new(503, "code_configuration_unsupported").into());
        };
        let Ok(auth_mode) = cfg.identity.auth_mode.parse::<AuthMode>() else {
            return Err(Refusal::new(503, "code_configuration_unsupported").into());
        };
        let Some(vendor) = for_connection(kind, auth_mode, &cfg.identity.profile_id) else {
            return Err(Refusal::new(503, "code_configuration_unsupported").into());
        };
        let Some(endpoint) = vendor.endpoint(&dispatch.client_path) else {
            return Err(Refusal::new(503, "code_configuration_unsupported").into());
        };
        if vendor.adapter != dispatch.adapter || endpoint.protocol != dispatch.protocol {
            return Err(Refusal::new(503, "code_configuration_unsupported").into());
        }
        validate_connection(&self.plugins, cfg, &vendor).await?;
        let eligible: bool = sqlx::query_scalar(
            "SELECT EXISTS(SELECT 1 FROM olp.provider_credentials c \
            JOIN olp.provider_grants g ON g.credential_id=c.id JOIN olp.providers p ON p.id=c.provider_id \
            WHERE c.id=$1::uuid AND c.provider_id=$2::uuid AND p.project_id=$3::uuid AND c.principal=$4 AND c.plugin_digest=$5 AND c.profile_id=$7 \
            AND c.revoked_at IS NULL AND g.lapsed_at IS NULL \
            AND CASE WHEN $6 THEN g.expires_at IS NULL AND g.refresh_token_id IS NULL ELSE g.expires_at>now() END)",
        )
        .bind(&account.credential_id)
        .bind(&account.provider_id)
        .bind(&account.project_id)
        .bind(&account.principal)
        .bind(&cfg.identity.profile_revision)
        .bind(vendor.key_grant)
        .bind(&cfg.identity.profile_id)
        .fetch_one(&self.pool)
        .await
        .unwrap_or(false);
        if !eligible
            || !account.enabled
            || account.principal.is_empty()
            || self.credentials.eligibility(&account.credential_id) != Eligibility::Eligible
        {
            return Err(Refusal::new(503, "code_credential_unavailable").into());
        }
        let Ok((secret, generation)) = self.credentials.secret(None, &account.credential_id).await
        else {
            return Err(Refusal::new(503, "code_credential_unavailable").into());
        };
        if generation < 1 {
            return Err(Refusal::new(503, "code_credential_unavailable").into());
        }
        let mut auth = vendor.authorize(
            &secret,
            &cfg.identity.profile_id,
            &account.principal,
            dispatch,
            Utc::now(),
        )?;
        auth.credential_id.clone_from(&account.credential_id);
        auth.grant_generation = generation;
        Ok(auth)
    }
}

pub fn is_valid_code_configuration(cfg: &Configuration, vendor: &Vendor) -> bool {
    let opts = &cfg.options.options;
    let Some(address) = vendor.address(&cfg.identity.profile_id) else {
        return false;
    };
    cfg.identity.kind == ConnectorKind::Plugin.as_str()
        && cfg.identity.auth_mode == AuthMode::Grant.as_str()
        && !cfg.identity.profile_revision.is_empty()
        && (cfg.identity.endpoint.is_empty() || cfg.identity.endpoint == address)
        && cfg.identity.cloud_region.is_empty()
        && cfg.identity.cloud_project.is_empty()
        && cfg.identity.deployment.is_empty()
        && cfg.identity.api_version.is_empty()
        && opts.semantic_headers.is_empty()
        && opts.query_settings.is_empty()
        && opts.operation_defaults.is_empty()
        && opts.bindings.is_empty()
        && (opts.models.is_empty() || vendor.adapter == Adapter::Codex)
        && opts.credential_headers.is_empty()
}

pub async fn validate_connection(
    host: &PluginHost,
    cfg: &Configuration,
    vendor: &Vendor,
) -> Result<(), SessionError> {
    if !is_valid_code_configuration(cfg, vendor) {
        return Err(Refusal::new(503, "code_configuration_unsupported").into());
    }
    let Ok(manifest) = host.manifest(&cfg.identity.profile_revision).await else {
        return Err(Refusal::new(503, "code_plugin_unavailable").into());
    };
    let expected = vendor.manifest();
    if manifest.profiles != expected.profiles || manifest.origins != expected.origins {
        return Err(Refusal::new(503, "code_plugin_unavailable").into());
    }
    let profile_options_defined = expected
        .profiles
        .iter()
        .any(|profile| profile.id == cfg.identity.profile_id && !profile.options.is_empty());
    if cfg.options.options.plugin_options.is_empty() && !profile_options_defined {
        return Ok(());
    }
    let Some(profile) = expected
        .profiles
        .iter()
        .find(|profile| profile.id == cfg.identity.profile_id)
    else {
        return Err(Refusal::new(503, "code_configuration_unsupported").into());
    };
    for (key, value) in &cfg.options.options.plugin_options {
        let Some(opt) = profile.options.iter().find(|opt| opt.name == *key) else {
            return Err(Refusal::new(503, "code_configuration_unsupported").into());
        };
        if !opt.enum_values.is_empty() && !opt.enum_values.contains(value) {
            return Err(Refusal::new(503, "code_configuration_unsupported").into());
        }
    }
    for opt in &profile.options {
        if !opt.optional && !cfg.options.options.plugin_options.contains_key(&opt.name) {
            return Err(Refusal::new(503, "code_configuration_unsupported").into());
        }
    }
    Ok(())
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct SlotName {
    pub provider_id: String,
    pub provider: String,
    pub slot_id: String,
    pub slot: String,
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct SlotLimits {
    pub configuration: Configuration,
    pub slot: Slot,
}

pub async fn read_slot_names<'e, E>(executor: E) -> Result<Vec<SlotName>, SessionError>
where
    E: Executor<'e, Database = Postgres>,
{
    let rows = sqlx::query(
        "SELECT p.id::text,p.name,s.id::text,s.name FROM olp.providers p JOIN olp.provider_slots s ON s.provider_id=p.id",
    )
    .fetch_all(executor)
    .await?;
    let mut out = Vec::with_capacity(rows.len());
    for row in rows {
        out.push(SlotName {
            provider_id: row.try_get(0)?,
            provider: row.try_get(1)?,
            slot_id: row.try_get(2)?,
            slot: row.try_get(3)?,
        });
    }
    Ok(out)
}

pub async fn read_published_slot<'e, E>(
    executor: E,
    provider_name: &str,
    project_id: &str,
    slot: &str,
    credential_id: &str,
) -> Result<Option<PaidTarget>, SessionError>
where
    E: Executor<'e, Database = Postgres>,
{
    let maybe_row: Option<(String, String)> = sqlx::query_as(
        "SELECT p.id::text,s.id::text FROM olp.providers p JOIN olp.provider_revisions v ON v.id=p.active_revision_id \
        JOIN olp.provider_slots s ON s.provider_id=p.id JOIN olp.provider_credentials c ON c.id=s.credential_id \
        WHERE lower(p.name)=lower($1) AND p.project_id=$2::uuid AND s.name=$3 AND s.credential_id=$4::uuid \
        AND c.revoked_at IS NULL AND s.enabled AND p.state='active' \
        AND EXISTS(SELECT 1 FROM jsonb_array_elements(v.slots) x WHERE x->>'id'=s.id::text AND x->>'credential_id'=c.id::text AND (x->>'enabled')::boolean)",
    )
    .bind(provider_name)
    .bind(project_id)
    .bind(slot)
    .bind(credential_id)
    .fetch_optional(executor)
    .await?;
    Ok(maybe_row.map(|(provider_id, slot_id)| PaidTarget {
        provider_id,
        slot_id,
    }))
}

pub async fn read_slot_limits<'e, E>(
    executor: E,
    provider_id: &str,
    slot_id: &str,
    project_id: &str,
) -> Result<SlotLimits, SessionError>
where
    E: Executor<'e, Database = Postgres>,
{
    let (config_json, slot_json): (serde_json::Value, serde_json::Value) = sqlx::query_as(
        "SELECT p.configuration,s.limits FROM olp.providers p JOIN olp.provider_slots s ON s.provider_id=p.id \
        WHERE p.id=$1::uuid AND s.id=$2::uuid AND p.project_id=$3::uuid",
    )
    .bind(provider_id)
    .bind(slot_id)
    .bind(project_id)
    .fetch_one(executor)
    .await?;
    Ok(SlotLimits {
        configuration: serde_json::from_value(config_json)?,
        slot: serde_json::from_value(slot_json)?,
    })
}

pub async fn slot_credential_current<'e, E>(
    executor: E,
    slot_id: &str,
    provider_id: &str,
    credential_id: &str,
    require_enabled: bool,
) -> Result<bool, SessionError>
where
    E: Executor<'e, Database = Postgres>,
{
    let current: bool = sqlx::query_scalar(
        "SELECT EXISTS(SELECT 1 FROM olp.provider_slots s JOIN olp.provider_credentials c ON c.id=s.credential_id \
        WHERE s.id=$1::uuid AND s.provider_id=$2::uuid AND c.id=$3::uuid AND c.revoked_at IS NULL AND ($4=false OR s.enabled))",
    )
    .bind(slot_id)
    .bind(provider_id)
    .bind(credential_id)
    .bind(require_enabled)
    .fetch_one(executor)
    .await?;
    Ok(current)
}

pub async fn credential_enrolled_for<'e, E>(
    executor: E,
    credential_id: &str,
    plugin_digest: &str,
    profile_id: &str,
) -> Result<bool, SessionError>
where
    E: Executor<'e, Database = Postgres>,
{
    let enrolled: bool = sqlx::query_scalar(
        "SELECT coalesce(plugin_digest=$2 AND profile_id=$3,false) FROM olp.provider_credentials WHERE id=$1::uuid",
    )
    .bind(credential_id)
    .bind(plugin_digest)
    .bind(profile_id)
    .fetch_one(executor)
    .await?;
    Ok(enrolled)
}
