use olp_routing::{
    Provider, ProviderRevision, Route, RouteRevision, Slot, Target, decode_provider_revision,
    decode_route_revision, pinned_slot,
};
use sqlx::{PgPool, Row};

use crate::retained::{Resource, ResourceError};

pub use crate::retained::refs::{
    Reference, correlate_adoption, lookup_family, poll_path, references_in_request,
};

#[derive(Debug, Clone)]
pub struct ResolvedPin {
    pub provider: Provider,
    pub slot: Slot,
    pub model: String,
    pub route: Route,
    pub target: Target,
}

#[derive(Clone)]
pub struct PinResolver {
    pool: PgPool,
}

impl PinResolver {
    pub fn new(pool: PgPool) -> Self {
        Self { pool }
    }

    pub async fn resolve_current(
        &self,
        resource: &Resource,
        operation: &str,
    ) -> Result<ResolvedPin, ResourceError> {
        let (provider, slot) = self.load_pinned_provider(resource).await?;
        let (route, target) = self
            .load_pinned_route(resource, &provider.id, operation)
            .await?;
        self.verify_credential_active(resource.credential_id.as_deref())
            .await?;
        Ok(ResolvedPin {
            provider,
            slot,
            model: target.provider_model.clone(),
            route,
            target,
        })
    }

    async fn load_pinned_provider(
        &self,
        resource: &Resource,
    ) -> Result<(Provider, Slot), ResourceError> {
        let row = sqlx::query(
            "SELECT r.provider_id::text, r.configuration::text, r.models::text, r.slots::text, \
                    r.name, p.state, p.project_id::text, \
                    (SELECT ip.manifest::text FROM olp.installed_plugins ip \
                     WHERE ip.digest = r.configuration->>'profile_revision' LIMIT 1) \
             FROM olp.provider_revisions r JOIN olp.providers p ON p.id=r.provider_id \
             WHERE r.id=$1::uuid",
        )
        .bind(&resource.provider_revision_id)
        .fetch_optional(&self.pool)
        .await?
        .ok_or(ResourceError::RevisionUnavailable)?;

        let provider_id: String = row.try_get(0)?;
        if provider_id != resource.provider_id {
            return Err(ResourceError::RevisionUnavailable);
        }
        let cfg: String = row.try_get(1)?;
        let models: String = row.try_get(2)?;
        let slots: String = row.try_get(3)?;
        let installed_plugin: Option<String> = row.try_get(7)?;
        let rev = ProviderRevision {
            id: provider_id,
            revision_id: resource.provider_revision_id.clone(),
            name: row.try_get(4)?,
            state: row.try_get(5)?,
            project_id: row.try_get(6)?,
            configuration: cfg.into_bytes(),
            models: models.into_bytes(),
            slots: slots.into_bytes(),
            installed_plugin: installed_plugin.map(String::into_bytes),
        };
        let provider =
            decode_provider_revision(&rev).map_err(|e| ResourceError::Routing(e.to_string()))?;
        let slot = pinned_slot(
            &provider,
            &resource.slot_id,
            resource.credential_id.as_deref(),
        )
        .ok_or(ResourceError::RevisionUnavailable)?;
        Ok((provider, slot))
    }

    async fn load_pinned_route(
        &self,
        resource: &Resource,
        provider_id: &str,
        operation: &str,
    ) -> Result<(Route, Target), ResourceError> {
        let row = sqlx::query(
            "SELECT v.route_id::text, v.slug, v.revision, v.operations::text, v.overall_timeout_ms, \
                    v.max_attempts, v.targets::text, v.activated_at, v.routing_policy::text, \
                    r.project_id::text, v.fidelity::text, v.behavior::text \
             FROM olp.route_revisions v JOIN olp.routes r ON r.id=v.route_id \
             WHERE v.id=$1::uuid",
        )
        .bind(&resource.route_revision_id)
        .fetch_optional(&self.pool)
        .await?
        .ok_or(ResourceError::RevisionUnavailable)?;

        let slug: String = row.try_get(1)?;
        if slug != resource.route_slug {
            return Err(ResourceError::RevisionUnavailable);
        }
        let ops: String = row.try_get(3)?;
        let targets: String = row.try_get(6)?;
        let policy: Option<String> = row.try_get(8)?;
        let fidelity: String = row.try_get(10)?;
        let behavior: String = row.try_get(11)?;
        let rev = RouteRevision {
            id: row.try_get(0)?,
            slug,
            revision_id: resource.route_revision_id.clone(),
            revision: row.try_get(2)?,
            overall_timeout: i64::from(row.try_get::<i32, _>(4)?),
            max_attempts: row.try_get(5)?,
            published_at: row.try_get(7)?,
            project_id: row.try_get(9)?,
            operations: ops.into_bytes(),
            targets: targets.into_bytes(),
            policy: policy.map(String::into_bytes),
            fidelity: fidelity.into_bytes(),
            behavior: behavior.into_bytes(),
        };
        let route =
            decode_route_revision(&rev).map_err(|e| ResourceError::Routing(e.to_string()))?;
        if !route.operations.iter().any(|op| op == operation) {
            return Err(ResourceError::RevisionUnavailable);
        }
        let target = match_pinned_target(&route.targets, &resource.target_id, provider_id)
            .ok_or(ResourceError::RevisionUnavailable)?;
        Ok((route, target))
    }

    async fn verify_credential_active(
        &self,
        credential_id: Option<&str>,
    ) -> Result<(), ResourceError> {
        let Some(cred_id) = credential_id else {
            return Ok(());
        };
        let revoked: Option<bool> = sqlx::query_scalar(
            "SELECT revoked_at IS NOT NULL FROM olp.provider_credentials WHERE id=$1::uuid",
        )
        .bind(cred_id)
        .fetch_optional(&self.pool)
        .await?;
        match revoked {
            Some(false) => Ok(()),
            _ => Err(ResourceError::CredentialUnavailable),
        }
    }
}

pub fn match_pinned_target(
    targets: &[Target],
    target_id: &str,
    provider_id: &str,
) -> Option<Target> {
    if target_id.is_empty() {
        return None;
    }
    let mut matched = None;
    for target in targets {
        if target.id == target_id
            && target.provider_id == provider_id
            && !target.provider_model.is_empty()
        {
            if matched.is_some() {
                return None;
            }
            matched = Some(target.clone());
        }
    }
    matched
}
