use std::collections::BTreeMap;

use chrono::{DateTime, Utc};
use olp_domain::attribution;
use olp_domain::authority::Authority;
use olp_domain::code::{Identity, Refusal, Route, Usage};
use olp_domain::ids;
use olp_routing::CodeTransport;
use sqlx::{Postgres, Transaction};

use crate::aliases::RouteExt;
use crate::contract::{Account, Attempt, Binding, Operation, Pin};
use crate::decisions::{Decision, DecisionReason, skipped_accounts};
use crate::sessions::authority::{
    AuthorityOperation, authority_allows_attribution, code_authority_document,
    validate_code_admission,
};
use crate::sessions::binding::{
    bind_conversation, code_pins, code_reference, code_tree, create_code_pin,
};
use crate::sessions::recovery::recover_code_binding;
use crate::sessions::select::{CodeSelection, code_account};
use crate::sessions::tokens::{reserve_code_tokens, settle_code_tokens};
use crate::sessions::{Admission, GENERATION_LEASE_SECONDS, Permit, SessionError, Store};

impl Store {
    pub async fn admit(&self, input: Admission) -> Result<Permit, SessionError> {
        Box::pin(self.admit_inner(input, false)).await
    }

    pub async fn bind_connection(
        &self,
        route: Route,
        key: &str,
        identity: Identity,
        model: &str,
        providers: Vec<String>,
    ) -> Result<Permit, SessionError> {
        if route.models.is_empty() {
            return Err(Refusal::new(403, "code_model_denied").into());
        }
        let (operation_name, selected_model) = if model.is_empty() {
            ("connect", route.models[0].clone())
        } else {
            ("connect_model", model.to_owned())
        };
        let input = Admission {
            initial_recovery: false,
            recovery: None,
            attribution: BTreeMap::new(),
            route,
            api_key_id: key.to_owned(),
            end_user_digest: String::new(),
            operation: Operation {
                name: operation_name.to_owned(),
                model: selected_model,
                requested_model: String::new(),
                identity,
            },
            model_providers: None,
            model_source: None,
            model_path: String::new(),
            model_transport: CodeTransport::WebSocket,
            providers,
            bound: None,
            previous_response: String::new(),
        };
        Box::pin(self.admit_inner(input, true)).await
    }

    pub async fn mark_dispatched(&self, id: &str) -> Result<(), SessionError> {
        let result = sqlx::query(
            "UPDATE olp.code_attempts SET state='uncertain' WHERE id=$1::uuid AND state='prepared' \
            AND (account_id IS NULL OR operation='prewarm' OR created_at>statement_timestamp()-make_interval(secs=>$2))",
        )
        .bind(id)
        .bind(GENERATION_LEASE_SECONDS)
        .execute(&self.pool)
        .await?;
        if result.rows_affected() != 1 {
            return Err(Refusal::new(409, "code_attempt_already_dispatched").into());
        }
        Ok(())
    }

    pub async fn settle(&self, id: &str, usage: &Usage) -> Result<(), SessionError> {
        self.finish(id, usage, false).await
    }

    pub async fn abort(&self, id: &str) -> Result<(), SessionError> {
        self.finish(id, &Usage::default(), true).await
    }

    pub async fn confirm_nonexecution(
        &self,
        attempt: &str,
        status: i32,
    ) -> Result<(), SessionError> {
        if status != 401 && status != 429 {
            return Err(Refusal::new(409, "code_recovery_unsafe").into());
        }
        let result = sqlx::query(
            "UPDATE olp.code_attempts SET nonexecution=true \
            WHERE id=$1::uuid AND state='uncertain' AND outcome_origin='upstream' AND outcome='rejected' AND upstream_status=$2",
        )
        .bind(attempt)
        .bind(status)
        .execute(&self.pool)
        .await?;
        if result.rows_affected() != 1 {
            return Err(Refusal::new(409, "code_recovery_unsafe").into());
        }
        Ok(())
    }

    async fn finish(&self, id: &str, usage: &Usage, abort: bool) -> Result<(), SessionError> {
        let mut tx = self.pool.begin().await?;
        settle_code_tokens(&mut tx, id, usage, abort).await?;
        tx.commit().await?;
        Ok(())
    }

    async fn admit_inner(
        &self,
        admission: Admission,
        connection: bool,
    ) -> Result<Permit, SessionError> {
        let resolved = admission.route.resolve_model(&admission.operation)?;
        let input = admission.with_operation(resolved);
        validate_code_admission(&input)?;
        let mut tx = self.pool.begin().await?;
        let mut authority = Authority::default();
        lock_admit_scope(&mut tx, &input, &mut authority).await?;
        let (referenced, binding, root_selection, recovery_selection) =
            resolve_admit_binding(&mut tx, &input).await?;
        let (pins, active_input) =
            resolve_admit_operation(&mut tx, &referenced, &binding.root_id, &mut authority).await?;
        let (pin, selection, reason) =
            resolve_admit_pin(&mut tx, &active_input, &binding, &pins, connection).await?;
        verify_admit_ownership(
            &mut tx,
            &active_input,
            &authority,
            &pin,
            &selection.account,
            connection,
        )
        .await?;
        if connection {
            commit_connection_admission(
                tx,
                &active_input,
                authority,
                binding,
                pin,
                selection,
                root_selection.as_ref(),
            )
            .await
        } else {
            commit_generation_admission(
                tx,
                &active_input,
                authority,
                binding,
                pin,
                selection,
                reason,
                root_selection.as_ref(),
                recovery_selection.as_ref(),
            )
            .await
        }
    }
}

async fn lock_admit_scope(
    tx: &mut Transaction<'_, Postgres>,
    input: &Admission,
    authority: &mut Authority,
) -> Result<(), SessionError> {
    sqlx::query("SELECT id FROM olp.installation WHERE singleton FOR SHARE")
        .execute(&mut **tx)
        .await?;
    code_authority_document(tx, input, authority, AuthorityOperation::Inference).await?;
    let lock_key = format!("{}:{}", input.route.id, input.api_key_id);
    sqlx::query("SELECT pg_advisory_xact_lock(hashtextextended($1,0))")
        .bind(lock_key)
        .execute(&mut **tx)
        .await?;
    Ok(())
}

async fn resolve_admit_binding(
    tx: &mut Transaction<'_, Postgres>,
    input: &Admission,
) -> Result<
    (
        Admission,
        Binding,
        Option<CodeSelection>,
        Option<CodeSelection>,
    ),
    SessionError,
> {
    let (reference, referenced) = code_reference(tx, input).await?;
    let recovery_selection = if referenced.recovery.is_some() {
        recover_code_binding(tx, &referenced).await?
    } else {
        None
    };
    let (binding, root_selection) = bind_conversation(tx, &referenced).await?;
    if !referenced.previous_response.is_empty()
        && reference
            .as_ref()
            .is_some_and(|ref_binding| ref_binding.root_id != binding.root_id)
    {
        return Err(Refusal::new(409, "code_parent_conflict").into());
    }
    Ok((referenced, binding, root_selection, recovery_selection))
}

async fn resolve_admit_operation(
    tx: &mut Transaction<'_, Postgres>,
    referenced: &Admission,
    root_id: &str,
    authority: &mut Authority,
) -> Result<(Vec<Pin>, Admission), SessionError> {
    let pins = code_pins(tx, root_id).await?;
    let selected = referenced
        .route
        .resolve_pinned_model(&referenced.operation, &pins)?;
    let updated = referenced.with_operation(selected.clone());
    if selected.model != referenced.operation.model {
        code_authority_document(tx, &updated, authority, AuthorityOperation::Inference).await?;
    }
    Ok((pins, updated))
}

async fn resolve_admit_pin(
    tx: &mut Transaction<'_, Postgres>,
    input: &Admission,
    binding: &Binding,
    pins: &[Pin],
    connection: bool,
) -> Result<(Pin, CodeSelection, DecisionReason), SessionError> {
    if let Some(pin) = pins
        .iter()
        .find(|pin| pin.model == input.operation.public_model())
    {
        let (tree, _) = code_tree(binding, pins);
        let selection = code_account(tx, input, &pin.account_id, &binding.root_id, &tree).await?;
        return Ok((pin.clone(), selection, DecisionReason::Pin));
    }
    if connection {
        let pin = Pin {
            model: String::new(),
            target_model: String::new(),
            account_id: binding.account_id.clone(),
            principal: binding.principal.clone(),
            created_at: Utc::now(),
        };
        let selection = code_account(tx, input, &pin.account_id, "", &[]).await?;
        return Ok((pin, selection, DecisionReason::Connection));
    }
    let (pin, selection) = create_code_pin(tx, input, binding, pins).await?;
    Ok((pin, selection, DecisionReason::Chosen))
}

async fn verify_admit_ownership(
    tx: &mut Transaction<'_, Postgres>,
    input: &Admission,
    authority: &Authority,
    pin: &Pin,
    account: &Account,
    connection: bool,
) -> Result<(), SessionError> {
    if account.principal != pin.principal {
        return Err(Refusal::new(403, "code_principal_changed").into());
    }
    if !input.previous_response.is_empty() {
        let owned: bool = sqlx::query_scalar(
            "SELECT EXISTS(SELECT 1 FROM olp.code_references WHERE route_id=$1::uuid AND api_key_id=$2::uuid AND external_id=$3 AND account_id=$4::uuid AND NOT ambiguous)",
        )
        .bind(&input.route.id)
        .bind(&input.api_key_id)
        .bind(&input.previous_response)
        .bind(&account.id)
        .fetch_one(&mut **tx)
        .await?;
        if !owned {
            return Err(Refusal::new(409, "code_response_account_conflict").into());
        }
    }
    if !connection && !authority_allows_attribution(authority, &input.attribution) {
        return Err(Refusal::new(409, "code_attribution_changed").into());
    }
    Ok(())
}

async fn commit_connection_admission(
    mut tx: Transaction<'_, Postgres>,
    input: &Admission,
    authority: Authority,
    binding: Binding,
    pin: Pin,
    selection: CodeSelection,
    root_selection: Option<&CodeSelection>,
) -> Result<Permit, SessionError> {
    sqlx::query(
        "UPDATE olp.code_bindings SET socket_bound=true WHERE id=$1::uuid AND NOT socket_bound",
    )
    .bind(&binding.root_id)
    .execute(&mut *tx)
    .await?;
    let decision_selection = root_selection
        .filter(|root| root.account.id == selection.account.id)
        .unwrap_or(&selection);
    record_code_decision(
        &mut tx,
        input,
        &binding,
        None,
        decision_selection,
        DecisionReason::Connection,
    )
    .await?;
    tx.commit().await?;
    Ok(Permit {
        initial_recovery: false,
        authority,
        binding,
        pin,
        account: selection.account,
        attempt: Attempt::default(),
    })
}

#[allow(
    clippy::too_many_arguments,
    reason = "commits all verified generation admission artifacts inside a single database transaction"
)]
async fn commit_generation_admission(
    mut tx: Transaction<'_, Postgres>,
    input: &Admission,
    authority: Authority,
    binding: Binding,
    pin: Pin,
    selection: CodeSelection,
    reason: DecisionReason,
    root_selection: Option<&CodeSelection>,
    recovery_selection: Option<&CodeSelection>,
) -> Result<Permit, SessionError> {
    let initial_recovery = input.initial_recovery
        && binding.parent_id.is_none()
        && input.operation.identity.parent.is_empty()
        && input.previous_response.is_empty()
        && input.route.initial_recovery_attempts > 0;
    let mut attempt = Attempt {
        id: ids::new_uuid_v7(),
        project_id: input.route.project_id.clone(),
        route_id: input.route.id.clone(),
        route_revision_id: input.route.revision_id.clone(),
        api_key_id: input.api_key_id.clone(),
        attribution: input.attribution.clone(),
        end_user_digest: input.end_user_digest.clone(),
        binding_id: binding.id.clone(),
        account_id: selection.account.id.clone(),
        operation: input.operation.name.clone(),
        model: input.operation.model.clone(),
        requested_model: Some(input.operation.public_model().to_owned()),
        state: "prepared".to_owned(),
        ..Attempt::default()
    };
    if let Some(bound) = &input.bound {
        bound.validate()?;
        attempt.reserved_tokens = bound.tokens;
        attempt.bound_evidence = Some(bound.evidence.clone());
    }
    let attr_json: serde_json::Value =
        serde_json::from_slice(&attribution::to_json(&input.attribution))?;
    let created_at: DateTime<Utc> = sqlx::query_scalar(
        "INSERT INTO olp.code_attempts(id,project_id,route_id,api_key_id,binding_id,account_id,operation,model,state,reserved_tokens,bound_evidence,route_revision_id,end_user_digest,attribution,initial_recovery,recovery_from,requested_model,created_at) \
        VALUES($1::uuid,$2::uuid,$3::uuid,$4::uuid,$5::uuid,$6::uuid,$7,$8,'prepared',$9,$10,$11::uuid,$12,$13,$14,$15::uuid,$16,statement_timestamp()) RETURNING created_at",
    )
    .bind(&attempt.id)
    .bind(&attempt.project_id)
    .bind(&attempt.route_id)
    .bind(&attempt.api_key_id)
    .bind(&attempt.binding_id)
    .bind(&attempt.account_id)
    .bind(&attempt.operation)
    .bind(&attempt.model)
    .bind(attempt.reserved_tokens)
    .bind(attempt.bound_evidence.as_deref())
    .bind(&attempt.route_revision_id)
    .bind(&attempt.end_user_digest)
    .bind(attr_json)
    .bind(initial_recovery)
    .bind(input.recovery.as_ref().map(|rec| rec.from.as_str()))
    .bind(input.operation.public_model())
    .fetch_one(&mut *tx)
    .await?;
    attempt.created_at = created_at;
    let (decision_selection, decision_reason) = match (recovery_selection, root_selection) {
        (Some(rec), _) if rec.account.id == selection.account.id => (rec, DecisionReason::Chosen),
        (_, Some(root))
            if reason == DecisionReason::Chosen && root.account.id == selection.account.id =>
        {
            (root, reason)
        }
        _ => (&selection, reason),
    };
    record_code_decision(
        &mut tx,
        input,
        &binding,
        Some(&attempt.id),
        decision_selection,
        decision_reason,
    )
    .await?;
    reserve_code_tokens(&mut tx, &attempt, input.bound.as_ref()).await?;
    tx.commit().await?;
    Ok(Permit {
        initial_recovery,
        authority,
        binding,
        pin,
        account: selection.account,
        attempt,
    })
}

async fn record_code_decision(
    tx: &mut Transaction<'_, Postgres>,
    input: &Admission,
    binding: &Binding,
    attempt_id: Option<&str>,
    selection: &CodeSelection,
    reason: DecisionReason,
) -> Result<(), SessionError> {
    let Some(chosen) = selection.chosen() else {
        return Err(SessionError::Other(
            "code decision chosen account missing from candidates".to_owned(),
        ));
    };
    let (recovery_envelope, recovery_ordinal) = match &input.recovery {
        None => (None, None),
        Some(rec) if rec.envelope.is_empty() => (None, Some(rec.number)),
        Some(rec) => (Some(rec.envelope.clone()), Some(rec.number)),
    };
    let decision = Decision {
        id: ids::new_uuid_v7(),
        attempt_id: attempt_id.map(str::to_owned),
        project_id: input.route.project_id.clone(),
        route_id: input.route.id.clone(),
        route_revision_id: input.route.revision_id.clone(),
        api_key_id: input.api_key_id.clone(),
        binding_id: binding.id.clone(),
        root_id: binding.root_id.clone(),
        chosen_account_id: selection.account.id.clone(),
        reason,
        skipped: skipped_accounts(&selection.candidates, chosen),
        recovery_envelope,
        recovery_ordinal,
        created_at: Utc::now(),
    };
    decision
        .validate()
        .map_err(|msg| SessionError::Other(msg.to_owned()))?;
    let skipped_json = serde_json::to_value(&decision.skipped)?;
    sqlx::query(
        "INSERT INTO olp.code_decisions(id,attempt_id,project_id,route_id,route_revision_id,api_key_id,binding_id,root_id,chosen_account_id,reason,skipped,recovery_envelope,recovery_ordinal) \
        VALUES($1::uuid,$2::uuid,$3::uuid,$4::uuid,$5::uuid,$6::uuid,$7::uuid,$8::uuid,$9::uuid,$10,$11,$12,$13)",
    )
    .bind(&decision.id)
    .bind(decision.attempt_id.as_deref())
    .bind(&decision.project_id)
    .bind(&decision.route_id)
    .bind(&decision.route_revision_id)
    .bind(&decision.api_key_id)
    .bind(&decision.binding_id)
    .bind(&decision.root_id)
    .bind(&decision.chosen_account_id)
    .bind(decision.reason.as_str())
    .bind(skipped_json)
    .bind(decision.recovery_envelope.as_deref())
    .bind(decision.recovery_ordinal)
    .execute(&mut **tx)
    .await?;
    Ok(())
}
