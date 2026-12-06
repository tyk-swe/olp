use std::collections::BTreeMap;

use chrono::{DateTime, Utc};
use olp_domain::authority::Authority;
use olp_domain::code::{Allowance, Identity, Refusal, Route};
use olp_routing::CodeTransport;
use sqlx::{AssertSqlSafe, Postgres, Row, Transaction};

use crate::aliases::RouteExt;
use crate::contract::{Binding, Operation};
use crate::sessions::authority::{AuthorityOperation, code_authority_document};
use crate::sessions::binding::{code_conversation, code_pins, code_tree};
use crate::sessions::{Admission, LIVE_GRANT_CONDITION, SessionError, Store};
use crate::threadstatus::{
    ThreadAccountEvidence, ThreadAvailability, ThreadStatus, assess_thread_status,
};

impl Store {
    pub async fn thread_status(
        &self,
        route: &Route,
        key: &str,
        identity: &Identity,
        now: DateTime<Utc>,
    ) -> Result<ThreadStatus, SessionError> {
        identity.validate()?;
        let mut tx = self.pool.begin().await?;
        let input = Admission {
            initial_recovery: false,
            recovery: None,
            attribution: BTreeMap::new(),
            route: route.clone(),
            api_key_id: key.to_owned(),
            end_user_digest: String::new(),
            operation: Operation::default(),
            model_providers: None,
            model_source: None,
            model_path: String::new(),
            model_transport: CodeTransport::Http,
            providers: Vec::new(),
            bound: None,
            previous_response: String::new(),
        };
        let mut authority = Authority::default();
        let current = match code_authority_document(
            &mut tx,
            &input,
            &mut authority,
            AuthorityOperation::ThreadStatus,
        )
        .await
        {
            Ok(route) => route,
            Err(SessionError::Refusal(_)) => {
                return Err(Refusal::new(404, "code_thread_not_found").into());
            }
            Err(err) => return Err(err),
        };
        let Some(binding) = code_conversation(&mut tx, &input, &identity.conversation).await?
        else {
            return paid_thread_status(&mut tx, &input, identity, now).await;
        };
        thread_lineage(
            &mut tx,
            "olp.code_bindings",
            binding.parent_id.as_deref(),
            identity,
        )
        .await?;
        let retired = thread_retired(&mut tx, &binding).await?;
        let pins = code_pins(&mut tx, &binding.root_id).await?;
        let pin_unavailable = pins.iter().any(|pin| {
            let op = Operation {
                model: pin.model.clone(),
                ..Operation::default()
            };
            current
                .resolve_pinned_model(&op, std::slice::from_ref(pin))
                .is_err()
                || !route.models.contains(&pin.target_model)
        });
        let (tree, principals) = code_tree(&binding, &pins);
        let mut evidence = Vec::with_capacity(tree.len());
        for account_id in tree {
            let models: Vec<String> = pins
                .iter()
                .filter(|pin| pin.account_id == account_id)
                .map(|pin| pin.target_model.clone())
                .collect();
            let principal = principals.get(&account_id).map_or("", String::as_str);
            evidence.push(
                thread_account_evidence(&mut tx, route, &account_id, principal, &models).await?,
            );
        }
        Ok(assess_thread_status(
            now,
            retired || pin_unavailable,
            &evidence,
        ))
    }
}

async fn thread_lineage(
    tx: &mut Transaction<'_, Postgres>,
    table: &str,
    parent_id: Option<&str>,
    identity: &Identity,
) -> Result<(), SessionError> {
    if identity.parent.is_empty() {
        return Ok(());
    }
    let Some(parent_id) = parent_id else {
        return Err(Refusal::new(404, "code_thread_not_found").into());
    };
    let query = format!("SELECT conversation FROM {table} WHERE id=$1::uuid");
    let parent: Option<String> = sqlx::query_scalar(AssertSqlSafe(query))
        .bind(parent_id)
        .fetch_optional(&mut **tx)
        .await?;
    if parent.as_deref() != Some(identity.parent.as_str()) {
        return Err(Refusal::new(404, "code_thread_not_found").into());
    }
    Ok(())
}

async fn thread_retired(
    tx: &mut Transaction<'_, Postgres>,
    binding: &Binding,
) -> Result<bool, SessionError> {
    if binding.retired_at.is_some() {
        return Ok(true);
    }
    let retired: bool = sqlx::query_scalar(
        "SELECT retired_at IS NOT NULL FROM olp.code_bindings WHERE id=$1::uuid",
    )
    .bind(&binding.root_id)
    .fetch_one(&mut **tx)
    .await?;
    Ok(retired)
}

async fn thread_account_evidence(
    tx: &mut Transaction<'_, Postgres>,
    route: &Route,
    account_id: &str,
    principal: &str,
    models: &[String],
) -> Result<ThreadAccountEvidence, SessionError> {
    let query = format!(
        "SELECT a.principal,a.models,a.health,a.health_observed_at,a.unavailable_until,a.allowance,\
        (a.enabled AND p.state<>'disabled' AND p.project_id=a.project_id AND a.project_id=$2::uuid \
            AND EXISTS(SELECT 1 FROM olp.code_pool_accounts pa WHERE pa.pool_id=$3::uuid AND pa.account_id=a.id) \
            AND EXISTS(SELECT 1 FROM olp.code_route_revisions v WHERE v.id=$5::uuid AND v.connections->(a.provider_id::text) IS NOT NULL) \
            AND c.provider_id=a.provider_id AND c.principal=a.principal AND c.revoked_at IS NULL AND {LIVE_GRANT_CONDITION}),\
        (SELECT max(cd.retry_at) FROM olp.code_account_cooldowns cd WHERE cd.account_id=a.id AND (cd.model IS NULL OR cd.model=ANY($4::text[]))),\
        (SELECT max(cd.observed_at) FROM olp.code_account_cooldowns cd WHERE cd.account_id=a.id AND (cd.model IS NULL OR cd.model=ANY($4::text[]))) \
        FROM olp.code_accounts a JOIN olp.providers p ON p.id=a.provider_id \
        JOIN olp.provider_credentials c ON c.id=a.credential_id JOIN olp.provider_grants g ON g.credential_id=c.id \
        WHERE a.id=$1::uuid"
    );
    let maybe_row = sqlx::query(AssertSqlSafe(query))
        .bind(account_id)
        .bind(&route.project_id)
        .bind(&route.pool_id)
        .bind(models)
        .bind(&route.revision_id)
        .fetch_optional(&mut **tx)
        .await?;
    let Some(row) = maybe_row else {
        return Ok(ThreadAccountEvidence::default());
    };
    let account_principal: String = row.try_get(0)?;
    let account_models_json: serde_json::Value = row.try_get(1)?;
    let account_models: Vec<String> = serde_json::from_value(account_models_json)?;
    let health: String = row.try_get(2)?;
    let health_observed_at: Option<DateTime<Utc>> = row.try_get(3)?;
    let unavailable_until: Option<DateTime<Utc>> = row.try_get(4)?;
    let allowance_json: Option<serde_json::Value> = row.try_get(5)?;
    let allowance = allowance_json
        .map(serde_json::from_value::<Allowance>)
        .transpose()?;
    let eligible: bool = row.try_get(6)?;
    let cooldown_retry_at: Option<DateTime<Utc>> = row.try_get(7)?;
    let cooldown_observed_at: Option<DateTime<Utc>> = row.try_get(8)?;
    let serves_all = models.iter().all(|model| account_models.contains(model));
    Ok(ThreadAccountEvidence {
        eligible: eligible && account_principal == principal && serves_all,
        health,
        health_observed_at,
        unavailable_until,
        allowance,
        cooldown_retry_at,
        cooldown_observed_at,
    })
}

async fn paid_thread_status(
    tx: &mut Transaction<'_, Postgres>,
    input: &Admission,
    identity: &Identity,
    now: DateTime<Utc>,
) -> Result<ThreadStatus, SessionError> {
    let maybe_row: Option<(Option<String>, bool)> = sqlx::query_as(
        "SELECT b.parent_id::text, root.retired_at IS NOT NULL OR subscription.retired_at IS NOT NULL \
        FROM olp.code_paid_bindings b JOIN olp.code_paid_bindings root ON root.id=b.root_id \
        LEFT JOIN olp.code_bindings subscription ON subscription.id=root.subscription_root_id \
        WHERE b.route_id=$1::uuid AND b.api_key_id=$2::uuid AND b.conversation=$3 ORDER BY b.id LIMIT 1",
    )
    .bind(&input.route.id)
    .bind(&input.api_key_id)
    .bind(&identity.conversation)
    .fetch_optional(&mut **tx)
    .await?;
    let Some((parent_id, retired)) = maybe_row else {
        return Err(Refusal::new(404, "code_thread_not_found").into());
    };
    thread_lineage(
        &mut *tx,
        "olp.code_paid_bindings",
        parent_id.as_deref(),
        identity,
    )
    .await?;
    Ok(ThreadStatus {
        status: if retired {
            ThreadAvailability::Unavailable
        } else {
            ThreadAvailability::Unknown
        },
        checked_at: now,
        last_observed_at: None,
        retry_at: None,
    })
}
