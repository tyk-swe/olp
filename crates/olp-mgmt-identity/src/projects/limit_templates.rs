use std::collections::BTreeMap;
use std::sync::Arc;

use olp_access::{
    AccessError, AuditEvent, AuthPrincipal, ProjectAccess, RawReply, Reply, RequestMeta,
    advance_authority, check_if_match, unlocked,
};
use olp_domain::authority::{AdmissionLimits, LimitTemplates};
use olp_domain::ids;
use olp_domain::problem::Problem;
use serde::{Deserialize, Serialize};
use sqlx::PgExecutor;
use sqlx::types::Json;
use uuid::Uuid;

use crate::state::IdentityState;

use super::policies::{Policies, read_policies, write_policies};
use super::validation::StrictAdmissionLimits;

const REFERENCED_TEMPLATES_SQL: &str = "\
SELECT ARRAY(SELECT DISTINCT name FROM ( \
    SELECT policy->>'limit_template' AS name \
    FROM olp.api_keys WHERE project_id = $1 AND workload_issuer_id IS NULL AND revoked_at IS NULL \
    UNION ALL \
    SELECT policy->'end_user_policy'->>'limit_template' \
    FROM olp.api_keys WHERE project_id = $1 AND workload_issuer_id IS NULL AND revoked_at IS NULL \
    UNION ALL \
    SELECT limit_template FROM olp.budget_groups WHERE project_id = $1 \
    UNION ALL \
    SELECT end_user_policy->>'limit_template' FROM olp.projects WHERE id = $1 \
    UNION ALL \
    SELECT m->>'limit_template' \
    FROM olp.workload_issuers i \
    CROSS JOIN LATERAL jsonb_array_elements(i.document->'mappings') m \
    WHERE (i.document->>'enabled')::boolean AND m->>'project_id' = $1::text \
) refs WHERE name IS NOT NULL)";

#[derive(Debug, Deserialize)]
#[serde(deny_unknown_fields)]
pub(crate) struct PutLimitTemplatesInput {
    #[serde(default)]
    pub templates: Option<BTreeMap<String, StrictAdmissionLimits>>,
}

#[derive(Debug, Serialize)]
pub(crate) struct LimitTemplatesReply {
    pub templates: LimitTemplates,
    pub etag: String,
}

pub fn normalize_limit_templates(templates: &LimitTemplates) -> Result<LimitTemplates, Problem> {
    if templates.len() > 64 {
        return Err(Problem::invalid(
            "templates",
            "Use at most 64 project limit templates.",
        ));
    }
    templates
        .iter()
        .map(|(name, limits)| {
            if !ids::valid_route_slug(name) {
                return Err(Problem::invalid(
                    "templates",
                    "Use valid route-style names for templates.",
                ));
            }
            Ok((name.clone(), limits.normalized()?))
        })
        .collect()
}

pub fn resolve_limit_template(
    templates: &LimitTemplates,
    name: Option<&str>,
    local: &AdmissionLimits,
) -> Result<AdmissionLimits, Problem> {
    let Some(template_name) = name else {
        return Ok(local.clone());
    };
    let Some(base) = templates.get(template_name) else {
        return Err(Problem::invalid(
            "limit_template",
            "The referenced template must exist in the same project.",
        ));
    };
    let normalized_local = local.normalized()?;
    let normalized_base = base.normalized()?;
    Ok(normalized_local.intersect(&normalized_base))
}

pub async fn validate_template_references<'e, E>(
    executor: E,
    project_id: &str,
    templates: &LimitTemplates,
) -> Result<(), AccessError>
where
    E: PgExecutor<'e>,
{
    let project_uuid = Uuid::parse_str(project_id).map_err(|_| Problem::not_found())?;
    let names: Vec<String> = sqlx::query_scalar(REFERENCED_TEMPLATES_SQL)
        .bind(project_uuid)
        .fetch_one(executor)
        .await?;
    for name in names {
        if !templates.contains_key(&name) {
            return Err(Problem::fail(
                409,
                "template_in_use",
                "A referenced template cannot be removed; detach its members first.",
            )
            .into());
        }
    }
    Ok(())
}

pub async fn check_limit_templates<'e, E>(
    executor: E,
    project_id: Option<&str>,
    names: &[Option<&str>],
) -> Result<(), AccessError>
where
    E: PgExecutor<'e>,
{
    if !names.iter().any(Option::is_some) {
        return Ok(());
    }
    let Some(project_id) = project_id else {
        return Err(Problem::invalid("limit_template", "Templates require a project.").into());
    };
    let project_uuid = Uuid::parse_str(project_id).map_err(|_| Problem::not_found())?;
    let Json(templates): Json<LimitTemplates> =
        sqlx::query_scalar("SELECT limit_templates FROM olp.projects WHERE id = $1")
            .bind(project_uuid)
            .fetch_one(executor)
            .await?;
    for name in names {
        let _ = resolve_limit_template(&templates, *name, &AdmissionLimits::default())?;
    }
    Ok(())
}

pub(crate) async fn get_project_limit_templates(
    state: Arc<IdentityState>,
    AuthPrincipal(principal): AuthPrincipal,
    project_id: Uuid,
) -> Result<Reply<LimitTemplatesReply>, AccessError> {
    let id_str = project_id.to_string();
    principal.require_project(Some(&id_str), ProjectAccess::View)?;
    let (Json(templates), etag): (Json<LimitTemplates>, String) =
        sqlx::query_as("SELECT limit_templates, etag::text FROM olp.projects WHERE id = $1")
            .bind(project_id)
            .fetch_one(state.access().pool())
            .await?;
    Ok(Reply::detail(
        LimitTemplatesReply {
            templates,
            etag: etag.clone(),
        },
        etag,
    ))
}

pub(crate) async fn put_project_limit_templates(
    state: Arc<IdentityState>,
    meta: RequestMeta,
    project_id: Uuid,
    input: PutLimitTemplatesInput,
) -> Result<RawReply, AccessError> {
    let Some(raw_templates) = input.templates else {
        return Err(Problem::invalid(
            "templates",
            "Provide the template map, including an empty object to clear unused templates.",
        )
        .into());
    };
    let converted: LimitTemplates = raw_templates
        .into_iter()
        .map(|(k, v)| (k, AdmissionLimits::from(v)))
        .collect();
    let normalized = normalize_limit_templates(&converted)?;
    let id_str = project_id.to_string();
    let headers = meta.headers.clone();
    state
        .access()
        .transact(&meta, unlocked, move |tx, principal, ()| {
            Box::pin(async move {
                principal.require_project(Some(&id_str), ProjectAccess::Change)?;
                let (current, etag) = read_policies(tx, &id_str).await?;
                check_if_match(&headers, &etag)?;
                validate_template_references(&mut **tx, &id_str, &normalized).await?;
                let next_etag = write_policies(
                    tx,
                    &id_str,
                    &Policies {
                        templates: normalized.clone(),
                        ..current
                    },
                )
                .await?;
                advance_authority(tx).await?;
                Ok((
                    Reply::detail(
                        LimitTemplatesReply {
                            templates: normalized,
                            etag: next_etag.clone(),
                        },
                        next_etag,
                    ),
                    AuditEvent::success("project.limit_templates.update", "project", &id_str),
                ))
            })
        })
        .await
}
