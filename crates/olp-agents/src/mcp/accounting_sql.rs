use chrono::Utc;
use olp_domain::ids;
use olp_limits::debits::{Affinity, Kind as DebitKind, State as DebitState};
use olp_limits::{Intent, LimitsError};
use sqlx::{PgConnection, Row};

use crate::mcp::accounting::{
    AccountingError, AttemptEvidence, Reservation, ReserveInput, RetainedCall, ToolCallStatus,
    pricing_state_for,
};

const CALL_IDENTITY_BINDING_SECS: f64 = 24.0 * 3600.0;

pub(crate) fn build_reservation_and_intent(
    input: &ReserveInput,
    project_id: String,
    currency: String,
) -> Result<(Reservation, Intent), AccountingError> {
    let run_id = if input.run_id.is_empty() {
        ids::new_uuid_v7()
    } else {
        if !ids::valid(&input.run_id) || input.ordinal < 0 {
            return Err(AccountingError::Authority);
        }
        input.run_id.clone()
    };
    let reservation = Reservation {
        approval: input.approval.clone(),
        authority: input.authority.clone(),
        dispatch_id: ids::new_uuid_v7(),
        claim_id: ids::new_uuid_v7(),
        run_id,
        step_id: ids::new_uuid_v7(),
        attempt_id: ids::new_uuid_v7(),
        api_key_id: input.authority.id.clone(),
        project_id,
        toolset_id: input.toolset_id.clone(),
        toolset_revision_id: input.toolset_revision_id.clone(),
        tool_alias: input.tool_alias.clone(),
        input_digest: input.input_digest.clone(),
        call_digest: input.call_digest.clone(),
        agent_principal_id: input.authority.delegation_agent_id.clone(),
        member_principal_id: input.authority.delegation_member_id.clone(),
        delegation_pair_digest: input.authority.delegation_pair_digest.clone(),
        unit_price: input.unit_price.clone(),
        currency: currency.clone(),
    };
    let bound = reservation.amount().to_owned();
    let mut affinity = Affinity {
        release_id: input.release_id.clone(),
        revision_id: input.toolset_revision_id.clone(),
        tool_alias: input.tool_alias.clone(),
        input_digest: input.input_digest.clone(),
        ..Affinity::default()
    };
    if let Some(approval) = &input.approval {
        affinity
            .route_revision_id
            .clone_from(&approval.binding.route_revision_id);
        affinity
            .transcript_digest
            .clone_from(&approval.binding.transcript_digest);
    }
    let intent = Intent {
        id: reservation.dispatch_id.clone(),
        api_key_id: reservation.api_key_id.clone(),
        project_id: reservation.project_id.clone(),
        run_id: reservation.run_id.clone(),
        step_id: reservation.step_id.clone(),
        kind: DebitKind::Tool,
        claim_id: reservation.claim_id.clone(),
        affinity,
        currency,
        cost_bound: bound.clone(),
        charge_bound: bound,
        prepared_until: Utc::now() + chrono::Duration::seconds(90),
    };
    Ok((reservation, intent))
}

pub(crate) async fn claim_call_tx(
    conn: &mut PgConnection,
    input: &ReserveInput,
    reservation: &Reservation,
) -> Result<Option<RetainedCall>, AccountingError> {
    let inserted = sqlx::query(
        "INSERT INTO olp.mcp_call_identities(api_key_id,project_id,call_digest,dispatch_id,attempt_id,toolset_id,toolset_revision_id,tool_alias,input_digest,expires_at)
         VALUES($1::uuid,$2::uuid,$3,$4::uuid,$5::uuid,$6::uuid,$7::uuid,$8,$9,clock_timestamp()+make_interval(secs=>$10))
         ON CONFLICT(api_key_id,call_digest) DO NOTHING",
    )
    .bind(&reservation.api_key_id)
    .bind(&reservation.project_id)
    .bind(&input.call_digest)
    .bind(&reservation.dispatch_id)
    .bind(&reservation.attempt_id)
    .bind(&input.toolset_id)
    .bind(&input.toolset_revision_id)
    .bind(&input.tool_alias)
    .bind(&input.input_digest)
    .bind(CALL_IDENTITY_BINDING_SECS)
    .execute(&mut *conn)
    .await?;
    if inserted.rows_affected() == 1 {
        return Ok(None);
    }
    let row = sqlx::query(
        "SELECT i.dispatch_id::text,i.attempt_id::text,i.project_id::text,i.toolset_revision_id::text,i.tool_alias,i.input_digest,i.expires_at<=clock_timestamp(),d.state,COALESCE(c.status,'')
         FROM olp.mcp_call_identities i JOIN olp.execution_debits d ON d.id=i.dispatch_id LEFT JOIN olp.mcp_tool_calls c ON c.dispatch_id=i.dispatch_id
         WHERE i.api_key_id=$1::uuid AND i.call_digest=$2 FOR UPDATE OF i",
    )
    .bind(&reservation.api_key_id)
    .bind(&input.call_digest)
    .fetch_one(&mut *conn)
    .await?;
    let dispatch_id: String = row.try_get(0)?;
    let attempt_id: String = row.try_get(1)?;
    let project_id: String = row.try_get(2)?;
    let revision_id: String = row.try_get(3)?;
    let alias: String = row.try_get(4)?;
    let input_digest: String = row.try_get(5)?;
    let expired: bool = row.try_get(6)?;
    let debit_state =
        DebitState::parse(&row.try_get::<String, _>(7)?).unwrap_or(DebitState::Conflict);
    let raw_status: String = row.try_get(8)?;

    if expired
        || (debit_state == DebitState::Released
            && (raw_status.is_empty()
                || (!input.run_id.is_empty() && raw_status == "guardrail_blocked")))
    {
        sqlx::query(
            "UPDATE olp.mcp_call_identities SET project_id=$3::uuid,dispatch_id=$4::uuid,attempt_id=$5::uuid,toolset_id=$6::uuid,toolset_revision_id=$7::uuid,tool_alias=$8,input_digest=$9,created_at=clock_timestamp(),expires_at=clock_timestamp()+make_interval(secs=>$10)
             WHERE api_key_id=$1::uuid AND call_digest=$2",
        )
        .bind(&reservation.api_key_id)
        .bind(&input.call_digest)
        .bind(&reservation.project_id)
        .bind(&reservation.dispatch_id)
        .bind(&reservation.attempt_id)
        .bind(&input.toolset_id)
        .bind(&input.toolset_revision_id)
        .bind(&input.tool_alias)
        .bind(&input.input_digest)
        .bind(CALL_IDENTITY_BINDING_SECS)
        .execute(&mut *conn)
        .await?;
        return Ok(None);
    }

    let status = resolve_repeat_status(&raw_status, debit_state);
    let conflict = project_id != reservation.project_id
        || revision_id != input.toolset_revision_id
        || alias != input.tool_alias
        || input_digest != input.input_digest;
    Ok(Some(RetainedCall {
        attempt_id,
        dispatch_id,
        status,
        conflict,
    }))
}

fn resolve_repeat_status(raw_status: &str, debit_state: DebitState) -> ToolCallStatus {
    match ToolCallStatus::parse(raw_status) {
        Some(
            s @ (ToolCallStatus::Succeeded
            | ToolCallStatus::UpstreamError
            | ToolCallStatus::OutcomeUnknown
            | ToolCallStatus::Settled
            | ToolCallStatus::NotAccepted
            | ToolCallStatus::GuardrailBlocked),
        ) => s,
        Some(ToolCallStatus::Dispatched) => ToolCallStatus::InProgress,
        _ if matches!(
            debit_state,
            DebitState::Prepared | DebitState::Ready | DebitState::Dispatched
        ) =>
        {
            ToolCallStatus::InProgress
        }
        _ => ToolCallStatus::OutcomeUnknown,
    }
}

pub(crate) async fn insert_attempt_tx(
    conn: &mut PgConnection,
    reservation: &Reservation,
    evidence: &AttemptEvidence,
) -> Result<(), sqlx::Error> {
    let guardrails_json = serde_json::to_value(&evidence.guardrail_decisions)
        .unwrap_or_else(|_| serde_json::Value::Array(Vec::new()));
    let identity_json = serde_json::to_value(&evidence.identity_decisions)
        .unwrap_or_else(|_| serde_json::Value::Array(Vec::new()));
    let currency = (!reservation.currency.is_empty()).then_some(reservation.currency.as_str());
    sqlx::query(
        "INSERT INTO olp.mcp_tool_calls(id,dispatch_id,api_key_id,project_id,toolset_id,toolset_revision_id,server_id,server_revision_id,tool_alias,input_digest,call_digest,result_digest,status,is_error,started_at,completed_at,unit_price,pricing_state,currency,guardrail_decisions,identity_decisions,agent_principal_id,member_principal_id,delegation_pair_digest)
         VALUES($1::uuid,$2::uuid,$3::uuid,$4::uuid,$5::uuid,$6::uuid,$7::uuid,$8::uuid,$9,$10,$11,$12,$13,$14,$15,$16,$17::text::numeric,$18,$19,$20,$21,NULLIF($22,'')::uuid,NULLIF($23,'')::uuid,NULLIF($24,''))
         ON CONFLICT(dispatch_id) DO UPDATE SET result_digest=EXCLUDED.result_digest,status=EXCLUDED.status,is_error=EXCLUDED.is_error,completed_at=EXCLUDED.completed_at,guardrail_decisions=EXCLUDED.guardrail_decisions,
         identity_decisions=CASE WHEN jsonb_array_length(EXCLUDED.identity_decisions)=0 THEN mcp_tool_calls.identity_decisions ELSE EXCLUDED.identity_decisions END
         WHERE mcp_tool_calls.status='dispatched' OR (mcp_tool_calls.status='outcome_unknown' AND EXCLUDED.status IN ('succeeded','upstream_error','guardrail_blocked'))",
    )
    .bind(&reservation.attempt_id)
    .bind(&reservation.dispatch_id)
    .bind(&reservation.api_key_id)
    .bind(&reservation.project_id)
    .bind(&reservation.toolset_id)
    .bind(&reservation.toolset_revision_id)
    .bind(&evidence.server_id)
    .bind(&evidence.server_revision_id)
    .bind(&reservation.tool_alias)
    .bind(&reservation.input_digest)
    .bind(&reservation.call_digest)
    .bind(&evidence.result_digest)
    .bind(evidence.status.as_str())
    .bind(evidence.is_error)
    .bind(evidence.started_at)
    .bind(evidence.completed_at)
    .bind(reservation.unit_price.as_deref())
    .bind(pricing_state_for(reservation.unit_price.as_deref()).as_str())
    .bind(currency)
    .bind(guardrails_json)
    .bind(identity_json)
    .bind(&reservation.agent_principal_id)
    .bind(&reservation.member_principal_id)
    .bind(&reservation.delegation_pair_digest)
    .execute(conn)
    .await?;
    Ok(())
}

pub(crate) fn map_limits_err(err: LimitsError) -> AccountingError {
    match err {
        LimitsError::Exceeded(exc) => AccountingError::BudgetExceeded {
            retry_after: exc.retry_after,
        },
        LimitsError::Authority => AccountingError::Authority,
        LimitsError::Conflict | LimitsError::State => AccountingError::Conflict,
        other => AccountingError::Limits(other),
    }
}
