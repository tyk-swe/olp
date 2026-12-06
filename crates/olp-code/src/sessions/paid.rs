use chrono::Utc;
use olp_domain::attribution;
use olp_domain::authority::Authority;
use olp_domain::code::Refusal;
use olp_domain::ids;
use olp_limits::owners::{
    aggregate_budget_id, attribution_budget_id, end_user_key_id, end_user_project_id,
    key_route_budget_id,
};
use olp_routing::{Configuration, Slot, code_paid_limits_match};
use sqlx::{AssertSqlSafe, Executor, Postgres, Row};

use crate::aliases::RouteExt;
use crate::contract::{Attempt, Operation, Pin};
use crate::sessions::authority::{
    AuthorityOperation, authority_allows_attribution, code_authority_document,
    validate_code_admission,
};
use crate::sessions::binding::code_pins;
use crate::sessions::paid_bind::paid_code_bind;
use crate::sessions::recovery::code_recovery_source;
use crate::sessions::tokens::reserve_code_tokens;
use crate::sessions::{
    Admission, LIVE_GRANT_CONDITION, PaidAdmission, PaidPermit, SessionError, Store,
};

pub fn paid_code_owners(authority: &Authority, input: &PaidAdmission) -> Vec<String> {
    let mut owners = vec![
        authority.id.clone(),
        input.admission.route.id.clone(),
        input.provider.id.clone(),
        input.slot.id.clone(),
        key_route_budget_id(&authority.id, &input.admission.route.slug),
        aggregate_budget_id("project", &input.admission.route.project_id),
    ];
    if let Some(group_id) = &authority.budget_group_id {
        owners.push(group_id.clone());
    }
    if !authority.installation_id.is_empty() {
        owners.push(aggregate_budget_id(
            "installation",
            &authority.installation_id,
        ));
    }
    if let Some(org_id) = &authority.organization_id {
        owners.push(aggregate_budget_id("organization", org_id));
    }
    for (key, value) in &input.admission.attribution {
        owners.push(attribution_budget_id(
            &input.admission.route.project_id,
            key,
            value,
        ));
    }
    if !input.admission.end_user_digest.is_empty() {
        owners.push(end_user_key_id(
            &authority.id,
            &input.admission.end_user_digest,
        ));
        owners.push(end_user_project_id(
            &input.admission.route.project_id,
            &input.admission.end_user_digest,
        ));
    }
    owners
}

impl Store {
    pub async fn admit_paid(&self, input: PaidAdmission) -> Result<PaidPermit, SessionError> {
        validate_code_admission(&input.admission)?;
        if !input.admission.route.paid_participation {
            return Err(Refusal::new(403, "code_paid_participation_disabled").into());
        }
        let mut tx = self.pool.begin().await?;
        sqlx::query("SELECT id FROM olp.installation FOR SHARE")
            .execute(&mut *tx)
            .await?;
        let mut authority = input.authority.clone();
        let current = code_authority_document(
            &mut tx,
            &input.admission,
            &mut authority,
            AuthorityOperation::PaidInference,
        )
        .await?;
        if !authority_allows_attribution(&authority, &input.admission.attribution) {
            return Err(Refusal::new(409, "code_attribution_changed").into());
        }
        let target = current.paid_target(&input.admission.operation.model, input.fallback);
        let frozen = input
            .admission
            .route
            .paid_target(&input.admission.operation.model, input.fallback);
        if input.fallback && current.initial_recovery_attempts < 1 {
            return Err(Refusal::new(409, "code_recovery_policy_changed").into());
        }
        let (Some(target), Some(frozen)) = (target, frozen) else {
            return Err(Refusal::new(403, "code_paid_target_denied").into());
        };
        if !current.paid_participation
            || target != frozen
            || target.provider_id != input.provider.id
            || target.slot_id != input.slot.id
            || input.slot.credential_id.is_none()
            || input.slot.credential_version.is_none()
        {
            return Err(Refusal::new(403, "code_paid_target_denied").into());
        }
        paid_code_target(&mut *tx, &input, true).await?;
        let lock_key = format!(
            "{}:{}",
            input.admission.route.id, input.admission.api_key_id
        );
        sqlx::query("SELECT pg_advisory_xact_lock(hashtextextended($1,0))")
            .bind(lock_key)
            .execute(&mut *tx)
            .await?;
        let binding = paid_code_bind(&mut tx, &input, &current).await?;
        let attempt = Attempt {
            id: ids::new_uuid_v7(),
            project_id: input.admission.route.project_id.clone(),
            route_id: input.admission.route.id.clone(),
            route_revision_id: input.admission.route.revision_id.clone(),
            api_key_id: input.admission.api_key_id.clone(),
            attribution: input.admission.attribution.clone(),
            end_user_digest: input.admission.end_user_digest.clone(),
            operation: input.admission.operation.name.clone(),
            model: input.admission.operation.model.clone(),
            state: "prepared".to_owned(),
            ..Attempt::default()
        };
        let attr_json: serde_json::Value =
            serde_json::from_slice(&attribution::to_json(&input.admission.attribution))?;
        let owners = paid_code_owners(&authority, &input);
        sqlx::query(
            "INSERT INTO olp.code_attempts(id,project_id,route_id,route_revision_id,api_key_id,paid_binding_id,paid_provider_id,paid_slot_id,requested_model,operation,model,state,reserved_tokens,end_user_digest,attribution,paid_cost_owners,recovery_from) \
            VALUES($1::uuid,$2::uuid,$3::uuid,$4::uuid,$5::uuid,$6::uuid,$7::uuid,$8::uuid,$9,$10,$11,'prepared',0,$12,$13,$14,$15::uuid)",
        )
        .bind(&attempt.id)
        .bind(&attempt.project_id)
        .bind(&attempt.route_id)
        .bind(&attempt.route_revision_id)
        .bind(&attempt.api_key_id)
        .bind(&binding.id)
        .bind(&target.provider_id)
        .bind(&target.slot_id)
        .bind(input.admission.operation.public_model())
        .bind(&attempt.operation)
        .bind(&attempt.model)
        .bind(&attempt.end_user_digest)
        .bind(attr_json)
        .bind(&owners)
        .bind(input.admission.recovery.as_ref().map(|rec| rec.from.as_str()))
        .execute(&mut *tx)
        .await?;
        reserve_code_tokens(&mut tx, &attempt, input.admission.bound.as_ref()).await?;
        tx.commit().await?;
        Ok(PaidPermit {
            authority,
            attempt,
            binding_id: binding.id,
        })
    }

    pub async fn resolve_paid_model(
        &self,
        input: &Admission,
        verified: &Authority,
    ) -> Result<Operation, SessionError> {
        if input.operation.public_model() == input.operation.model {
            return Ok(input.operation.clone());
        }
        let mut tx = self.pool.begin().await?;
        let selected: Option<String> = sqlx::query_scalar(
            "SELECT (SELECT selected_model FROM (\
                SELECT b.selected_model,anchor.conversation,0 AS ownership,\
                    anchor.id=(SELECT r.binding_id FROM olp.code_paid_references r WHERE r.route_id=$1::uuid AND r.api_key_id=$2::uuid AND r.external_id=$6 AND NOT r.ambiguous) AS referenced \
                FROM olp.code_paid_bindings b JOIN olp.code_paid_bindings anchor ON anchor.root_id=b.root_id \
                WHERE b.route_id=$1::uuid AND b.api_key_id=$2::uuid AND b.model=$3 \
                UNION ALL \
                SELECT p.target_model,b.conversation,1,\
                    b.id=(SELECT r.binding_id FROM olp.code_references r WHERE r.route_id=$1::uuid AND r.api_key_id=$2::uuid AND r.external_id=$6 AND NOT r.ambiguous AND r.account_id IS NOT NULL) \
                FROM olp.code_bindings b JOIN olp.code_pins p ON p.root_id=b.root_id \
                WHERE b.route_id=$1::uuid AND b.api_key_id=$2::uuid AND p.model=$3 \
            ) owners WHERE conversation=$4 OR conversation=$5 OR referenced \
            ORDER BY CASE WHEN conversation=$4 THEN 0 WHEN conversation=$5 THEN 1 ELSE 2 END,ownership LIMIT 1)",
        )
        .bind(&input.route.id)
        .bind(&input.api_key_id)
        .bind(input.operation.public_model())
        .bind(&input.operation.identity.conversation)
        .bind(&input.operation.identity.parent)
        .bind(&input.previous_response)
        .fetch_one(&mut *tx)
        .await?;
        let pins: Vec<Pin> = selected
            .into_iter()
            .map(|target_model| Pin {
                model: input.operation.public_model().to_owned(),
                target_model,
                account_id: String::new(),
                principal: String::new(),
                created_at: Utc::now(),
            })
            .collect();
        let operation = input.route.resolve_pinned_model(&input.operation, &pins)?;
        let mut fresh = verified.clone();
        code_authority_document(
            &mut tx,
            &input.with_operation(operation.clone()),
            &mut fresh,
            AuthorityOperation::PaidInference,
        )
        .await?;
        Ok(operation)
    }

    pub async fn resolve_paid_fallback(
        &self,
        input: &Admission,
    ) -> Result<Option<Operation>, SessionError> {
        let mut tx = self.pool.begin().await?;
        if input.recovery.is_none() {
            let selected: Option<String> = sqlx::query_scalar(
                "SELECT (SELECT b.selected_model FROM olp.code_paid_bindings b JOIN olp.code_paid_bindings anchor ON anchor.root_id=b.root_id \
                WHERE b.route_id=$1::uuid AND b.api_key_id=$2::uuid AND b.model=$3 \
                AND (anchor.conversation=$4 OR anchor.conversation=$5 OR anchor.id=(SELECT r.binding_id FROM olp.code_paid_references r WHERE r.route_id=$1::uuid AND r.api_key_id=$2::uuid AND r.external_id=$6 AND NOT r.ambiguous)) \
                ORDER BY CASE WHEN anchor.conversation=$4 THEN 0 WHEN anchor.conversation=$5 THEN 1 ELSE 2 END LIMIT 1)",
            )
            .bind(&input.route.id)
            .bind(&input.api_key_id)
            .bind(input.operation.public_model())
            .bind(&input.operation.identity.conversation)
            .bind(&input.operation.identity.parent)
            .bind(&input.previous_response)
            .fetch_one(&mut *tx)
            .await?;
            let Some(target_model) = selected else {
                if !input.initial_recovery
                    || !input.operation.identity.parent.is_empty()
                    || !input.previous_response.is_empty()
                    || input.route.initial_recovery_attempts < 1
                {
                    return Ok(None);
                }
                return Ok(input.route.paid_fallback_model(&input.operation, &[])?);
            };
            let pin = Pin {
                model: input.operation.public_model().to_owned(),
                target_model,
                account_id: String::new(),
                principal: String::new(),
                created_at: Utc::now(),
            };
            let operation = input.route.resolve_pinned_model(&input.operation, &[pin])?;
            if !input
                .route
                .paid_fallback_targets
                .contains_key(&operation.model)
            {
                return Err(Refusal::new(403, "code_paid_target_denied").into());
            }
            return Ok(Some(operation));
        }
        let owner = code_recovery_source(&mut tx, input).await?;
        let pins = code_pins(&mut tx, &owner.root).await?;
        Ok(input.route.paid_fallback_model(&input.operation, &pins)?)
    }
}

pub async fn paid_code_target<'e, E>(
    executor: E,
    input: &PaidAdmission,
    lock: bool,
) -> Result<(), SessionError>
where
    E: Executor<'e, Database = Postgres>,
{
    let locking = if lock { " FOR SHARE OF p,s,c" } else { "" };
    let Some(cred_id) = input.slot.credential_id.as_deref() else {
        return Err(Refusal::new(403, "code_paid_target_denied").into());
    };
    let Some(cred_version) = input.slot.credential_version else {
        return Err(Refusal::new(403, "code_paid_target_denied").into());
    };
    let query = format!(
        "SELECT s.restrictions,p.configuration,s.limits FROM olp.providers p \
        JOIN olp.provider_slots s ON s.provider_id=p.id JOIN olp.provider_credentials c ON c.id=s.credential_id AND c.provider_id=p.id \
        LEFT JOIN olp.provider_grants g ON g.credential_id=c.id \
        WHERE p.id=$1::uuid AND p.project_id=$2::uuid AND p.state='active' AND p.active_revision_id=$3::uuid \
        AND s.id=$4::uuid AND s.enabled AND s.credential_id=$5::uuid AND c.revoked_at IS NULL AND c.version=$6 \
        AND (g.credential_id IS NULL OR ({LIVE_GRANT_CONDITION})) \
        AND EXISTS(SELECT 1 FROM olp.provider_models m WHERE m.provider_id=p.id AND m.upstream_model=$7 AND m.enabled){locking}"
    );
    let maybe_row = sqlx::query(AssertSqlSafe(query))
        .bind(&input.provider.id)
        .bind(&input.admission.route.project_id)
        .bind(&input.provider.revision_id)
        .bind(&input.slot.id)
        .bind(cred_id)
        .bind(cred_version)
        .bind(&input.admission.operation.model)
        .fetch_optional(executor)
        .await?;
    let Some(row) = maybe_row else {
        return Err(Refusal::new(403, "code_paid_target_denied").into());
    };
    let live_restrictions: serde_json::Value = row.try_get(0)?;
    let live_configuration: serde_json::Value = row.try_get(1)?;
    let live_limits: serde_json::Value = row.try_get(2)?;
    let mut live_slot: Slot = serde_json::from_value(live_restrictions)?;
    let slot_limits: Slot = serde_json::from_value(live_limits)?;
    let configuration: Configuration = serde_json::from_value(live_configuration)?;
    live_slot.enabled = true;
    let allows = |slot: &Slot| {
        if input.admission.api_key_id.is_empty() {
            slot.allows_model_route(
                &input.admission.operation.model,
                &input.admission.route.slug,
            )
        } else {
            slot.allows(
                &input.admission.operation.model,
                &input.admission.route.slug,
                &input.admission.api_key_id,
            )
        }
    };
    if !allows(&live_slot)
        || !allows(&input.slot)
        || !code_paid_limits_match(
            configuration.options.limits.as_ref(),
            input.provider.limits.as_ref(),
            &slot_limits,
            &input.slot,
        )
    {
        return Err(Refusal::new(403, "code_paid_target_denied").into());
    }
    Ok(())
}
