use chrono::{DateTime, Utc};
use olp_domain::code::{Allowance, Refusal};
use olp_routing::score;
use sqlx::{AssertSqlSafe, Postgres, Row, Transaction};
use uuid::Uuid;

use crate::contract::{Account, Operation};
use crate::cooldowns::{blocking_deadline, earliest_recovery};
use crate::decisions::Candidate;
use crate::sessions::tokens::{
    choose_available_code_account, code_account_busy, is_code_generation,
};
use crate::sessions::{Admission, LIVE_GRANT_CONDITION, SessionError, sql_adapter};

#[derive(Debug, Clone)]
pub struct CodeCandidateRow {
    pub account: Account,
    pub outcome: Candidate,
    pub cooldown_retry: Option<DateTime<Utc>>,
}

#[derive(Debug, Clone, Default)]
pub struct CodeSelection {
    pub account: Account,
    pub candidates: Vec<Candidate>,
}

impl CodeSelection {
    pub fn chosen(&self) -> Option<&Candidate> {
        self.candidates
            .iter()
            .find(|candidate| candidate.account_id == self.account.id)
    }
}

pub async fn code_account(
    tx: &mut Transaction<'_, Postgres>,
    input: &Admission,
    id: &str,
    root: &str,
    tree: &[String],
) -> Result<CodeSelection, SessionError> {
    if input
        .route
        .paid_targets
        .contains_key(&input.operation.model)
    {
        return Err(Refusal::new(503, "code_account_unavailable").into());
    }
    let required = required_models(input, id);
    let cooldown_models = cooldown_models(input, id);
    let route_id = Uuid::parse_str(&input.route.id)
        .map_err(|err| SessionError::Other(format!("invalid route id: {err}")))?;
    let exclusion = input
        .recovery
        .as_ref()
        .filter(|rec| rec.account_id.is_empty())
        .map(|rec| rec.from.as_str());
    let query = candidate_query();
    let rows = sqlx::query(AssertSqlSafe(query))
        .bind(&input.route.pool_id)
        .bind(&input.route.project_id)
        .bind(serde_json::to_value(&required)?)
        .bind(id)
        .bind(&input.providers)
        .bind(tree)
        .bind(&input.route.revision_id)
        .bind(root)
        .bind(exclusion)
        .bind(&cooldown_models)
        .fetch_all(&mut **tx)
        .await?;
    let now = Utc::now();
    let affinity = format!(
        "{}:{}",
        input.api_key_id, input.operation.identity.conversation
    );
    let mut candidates = Vec::with_capacity(rows.len());
    for row in rows {
        candidates.push(decode_candidate_row(
            &row,
            route_id,
            &input.operation,
            affinity.as_bytes(),
        )?);
    }
    let check_capacity =
        is_code_generation(&input.operation.name) || (id.is_empty() && root.is_empty());
    let initial_outcomes: Vec<Candidate> = candidates.iter().map(|c| c.outcome.clone()).collect();
    let (chosen, outcomes) =
        choose_available_code_account(tx, check_capacity, initial_outcomes).await?;
    if !chosen.eligible() {
        return Err(unavailable_code_account(
            &chosen,
            &candidates,
            &outcomes,
            now,
        ));
    }
    let Some(selected) = candidates
        .into_iter()
        .find(|candidate| candidate.account.id == chosen.account_id)
    else {
        return Err(Refusal::new(503, "code_account_unavailable").into());
    };
    Ok(CodeSelection {
        account: selected.account,
        candidates: outcomes,
    })
}

fn required_models(input: &Admission, id: &str) -> Vec<String> {
    if !id.is_empty() && matches!(input.operation.name.as_str(), "connect" | "connect_model") {
        Vec::new()
    } else if input.operation.name == "connect" {
        input.route.models.clone()
    } else {
        vec![input.operation.model.clone()]
    }
}

fn cooldown_models(input: &Admission, id: &str) -> Vec<String> {
    if input.operation.name != "connect" {
        vec![input.operation.model.clone()]
    } else if !id.is_empty() {
        Vec::new()
    } else {
        input.route.models.clone()
    }
}

fn candidate_query() -> String {
    format!(
        "SELECT a.id::text,a.project_id::text,a.provider_id::text,a.credential_id::text,a.principal,a.models,a.name,a.enabled,a.etag::text,a.health,a.allowance,\
        olp.code_account_available(a),(a.health IN ('unavailable','quota_limited') AND NOT coalesce(a.unavailable_until<=now(),false)),\
        coalesce(array_position($6::text[],a.id::text),2147483647),pa.weight,a.unavailable_until,\
        EXISTS(SELECT 1 FROM olp.code_account_cooldowns cd WHERE cd.account_id=a.id AND cd.retry_at>now() AND (cd.model IS NULL OR cd.model=ANY($10::text[]))),\
        (SELECT max(cd.retry_at) FROM olp.code_account_cooldowns cd WHERE cd.account_id=a.id AND cd.retry_at>now() AND (cd.model IS NULL OR cd.model=ANY($10::text[]))),\
        a.extra_usage_enabled,a.cycle_anchor::text \
        FROM olp.code_accounts a JOIN olp.code_pool_accounts pa ON pa.account_id=a.id \
        JOIN olp.provider_credentials c ON c.id=a.credential_id JOIN olp.provider_grants g ON g.credential_id=c.id JOIN olp.providers p ON p.id=a.provider_id \
        JOIN olp.code_route_revisions v ON v.id=$7::uuid CROSS JOIN LATERAL (SELECT {} adapter) f \
        WHERE pa.pool_id=$1::uuid AND a.project_id=$2::uuid AND a.enabled AND p.state<>'disabled' AND p.project_id=a.project_id \
        AND ($4<>'' OR NOT a.draining) \
        AND c.plugin_digest=v.connections->(a.provider_id::text)->>'profile_revision' AND c.profile_id=v.connections->(a.provider_id::text)->>'profile_id' \
        AND c.provider_id=a.provider_id AND c.principal=a.principal AND c.revoked_at IS NULL AND {LIVE_GRANT_CONDITION} \
        AND ($9::uuid IS NULL OR NOT EXISTS(SELECT 1 FROM olp.code_recovery_chain($9::uuid) rejected WHERE rejected.account_id=a.id AND rejected.nonexecution)) \
        AND a.models @> $3::jsonb AND ($4='' OR a.id::text=$4) AND a.provider_id::text=ANY($5::text[]) \
        AND NOT EXISTS(SELECT 1 FROM olp.code_accounts t WHERE t.id::text=ANY($6::text[]) \
            AND coalesce(array_position($6::text[],t.id::text)<array_position($6::text[],a.id::text),true) \
            AND ({} IS NOT DISTINCT FROM f.adapter \
                OR EXISTS(SELECT 1 FROM olp.code_pins p WHERE p.root_id=nullif($8,'')::uuid AND p.account_id=t.id AND p.adapter IS NOT DISTINCT FROM f.adapter)))",
        sql_adapter("v.connections->(a.provider_id::text)"),
        sql_adapter("v.connections->(t.provider_id::text)")
    )
}

fn decode_candidate_row(
    row: &sqlx::postgres::PgRow,
    route_id: Uuid,
    operation: &Operation,
    affinity: &[u8],
) -> Result<CodeCandidateRow, SessionError> {
    let account_id: String = row.try_get(0)?;
    let models_json: serde_json::Value = row.try_get(5)?;
    let allowance_json: Option<serde_json::Value> = row.try_get(10)?;
    let available: bool = row.try_get(11)?;
    let health_cooldown: bool = row.try_get(12)?;
    let position: i32 = row.try_get(13)?;
    let weight: i64 = row.try_get(14)?;
    let unavailable_until: Option<DateTime<Utc>> = row.try_get(15)?;
    let cooling: bool = row.try_get(16)?;
    let cooldown_retry: Option<DateTime<Utc>> = row.try_get(17)?;
    let account = Account {
        id: account_id.clone(),
        project_id: row.try_get(1)?,
        provider_id: row.try_get(2)?,
        credential_id: row.try_get(3)?,
        principal: row.try_get(4)?,
        models: serde_json::from_value(models_json)?,
        name: row.try_get(6)?,
        enabled: row.try_get(7)?,
        etag: row.try_get(8)?,
        health: row.try_get(9)?,
        allowance: allowance_json
            .map(serde_json::from_value::<Allowance>)
            .transpose()?,
        unavailable_until,
        extra_usage_enabled: row.try_get(18)?,
        cycle_anchor: row.try_get(19)?,
        ..Account::default()
    };
    let parsed_id = Uuid::parse_str(&account_id)
        .map_err(|err| SessionError::Other(format!("invalid account id: {err}")))?;
    let outcome = Candidate {
        account_id,
        available: available && !cooling,
        cooldown: health_cooldown || cooling,
        busy: false,
        position,
        score: score(
            route_id,
            parsed_id,
            weight,
            &operation.name,
            "code",
            &operation.model,
            affinity,
        ),
    };
    Ok(CodeCandidateRow {
        account,
        outcome,
        cooldown_retry,
    })
}

fn unavailable_code_account(
    chosen: &Candidate,
    candidates: &[CodeCandidateRow],
    outcomes: &[Candidate],
    now: DateTime<Utc>,
) -> SessionError {
    if candidates.is_empty() {
        return Refusal::new(503, "code_account_unavailable").into();
    }
    if outcomes
        .iter()
        .any(|c| c.position == chosen.position && c.busy)
    {
        return code_account_busy().into();
    }
    let deadlines: Vec<Option<DateTime<Utc>>> = candidates
        .iter()
        .filter(|candidate| candidate.outcome.position == chosen.position)
        .map(|candidate| {
            let blocked_health = matches!(
                candidate.account.health.as_str(),
                "unavailable" | "quota_limited"
            );
            if blocked_health && candidate.account.unavailable_until.is_none() {
                return None;
            }
            let unavailable_until = if blocked_health {
                candidate.account.unavailable_until
            } else {
                None
            };
            blocking_deadline(
                now,
                unavailable_until,
                candidate.cooldown_retry,
                candidate.account.allowance.as_ref(),
            )
        })
        .collect();
    Refusal {
        status: 503,
        code: "code_account_unavailable",
        retry_at: earliest_recovery(now, &deadlines),
    }
    .into()
}
