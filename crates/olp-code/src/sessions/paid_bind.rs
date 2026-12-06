use chrono::Utc;
use olp_domain::code::{Identity, Refusal, Route};
use olp_domain::ids;
use sqlx::{Postgres, Row, Transaction};

use crate::aliases::RouteExt;
use crate::contract::{Binding, Operation};
use crate::sessions::binding::{code_pins, live_code_tree};
use crate::sessions::recovery::{code_recovery_destination, code_recovery_source};
use crate::sessions::{PaidAdmission, SessionError};

#[derive(Debug, Clone, Default)]
pub struct PaidCodeBinding {
    pub id: String,
    pub parent_id: Option<String>,
    pub root_id: String,
    pub model: String,
    pub public_model: String,
    pub provider_id: String,
    pub slot_id: String,
    pub credential_id: String,
    pub subscription_root_id: Option<String>,
}

pub async fn paid_code_bind(
    tx: &mut Transaction<'_, Postgres>,
    input: &PaidAdmission,
    current: &Route,
) -> Result<PaidCodeBinding, SessionError> {
    let Some(cred_id) = input.slot.credential_id.as_deref() else {
        return Err(Refusal::new(403, "code_paid_target_denied").into());
    };
    let requested = &input.admission.operation.identity;
    let existing = paid_code_conversation(tx, input, &requested.conversation).await?;
    let model_bound = existing
        .as_ref()
        .is_some_and(|b| b.public_model == input.admission.operation.public_model());
    let (reference_conversation, reference_root) =
        check_paid_reference(tx, input, existing.as_ref(), cred_id).await?;
    let identity = if existing.is_some()
        || !requested.parent.is_empty()
        || reference_conversation.is_empty()
        || reference_conversation == requested.conversation
    {
        requested.clone()
    } else {
        Identity {
            conversation: requested.conversation.clone(),
            parent: reference_conversation,
        }
    };
    let source = resolve_paid_source(
        tx,
        input,
        current,
        existing.as_ref(),
        model_bound,
        &identity,
    )
    .await?;
    if input.admission.recovery.is_some() && source.is_none() {
        return Err(Refusal::new(409, "code_recovery_unsafe").into());
    }
    if let Some(binding) = &existing {
        if model_bound
            && (binding.model != input.admission.operation.model
                || binding.provider_id != input.provider.id
                || binding.slot_id != input.slot.id
                || binding.credential_id != cred_id)
        {
            return Err(Refusal::new(409, "code_paid_target_conflict").into());
        }
        if !identity.parent.is_empty() {
            let parent: Option<String> = sqlx::query_scalar(
                "SELECT conversation FROM olp.code_paid_bindings WHERE id=$1::uuid",
            )
            .bind(binding.parent_id.as_deref())
            .fetch_optional(&mut **tx)
            .await?;
            if parent.as_deref() != Some(identity.parent.as_str()) {
                return Err(Refusal::new(409, "code_parent_conflict").into());
            }
        }
        if model_bound {
            return Ok(binding.clone());
        }
    }
    insert_paid_code_binding(
        tx,
        input,
        existing.as_ref(),
        &identity,
        &reference_root,
        source.as_deref(),
        cred_id,
    )
    .await
}

async fn check_paid_reference(
    tx: &mut Transaction<'_, Postgres>,
    input: &PaidAdmission,
    existing: Option<&PaidCodeBinding>,
    cred_id: &str,
) -> Result<(String, String), SessionError> {
    if input.admission.previous_response.is_empty() {
        return Ok((String::new(), String::new()));
    }
    let maybe_row: Option<(String, String)> = sqlx::query_as(
        "SELECT b.conversation,b.root_id::text FROM olp.code_paid_references r \
        JOIN olp.code_paid_bindings b ON b.id=r.binding_id JOIN olp.code_paid_bindings root ON root.id=b.root_id \
        WHERE r.route_id=$1::uuid AND r.api_key_id=$2::uuid AND r.external_id=$3 AND NOT r.ambiguous \
        AND b.model=$4 AND b.provider_id=$5::uuid AND b.slot_id=$6::uuid AND b.credential_id=$7::uuid AND root.retired_at IS NULL",
    )
    .bind(&input.admission.route.id)
    .bind(&input.admission.api_key_id)
    .bind(&input.admission.previous_response)
    .bind(input.admission.operation.public_model())
    .bind(&input.provider.id)
    .bind(&input.slot.id)
    .bind(cred_id)
    .fetch_optional(&mut **tx)
    .await?;
    let Some((ref_conv, ref_root)) = maybe_row else {
        return Err(Refusal::new(409, "code_response_account_conflict").into());
    };
    let requested = &input.admission.operation.identity;
    let ref_identity = Identity {
        conversation: ref_conv.clone(),
        parent: String::new(),
    };
    if ref_conv != requested.conversation && (requested.is_generic() || ref_identity.is_generic()) {
        return Err(Refusal::new(409, "code_response_account_conflict").into());
    }
    if existing.is_some_and(|b| b.root_id != ref_root) {
        return Err(Refusal::new(409, "code_response_account_conflict").into());
    }
    Ok((ref_conv, ref_root))
}

async fn resolve_paid_source(
    tx: &mut Transaction<'_, Postgres>,
    input: &PaidAdmission,
    current: &Route,
    existing: Option<&PaidCodeBinding>,
    model_bound: bool,
    identity: &Identity,
) -> Result<Option<String>, SessionError> {
    let subscription: bool = sqlx::query_scalar(
        "SELECT EXISTS(SELECT 1 FROM olp.code_bindings b JOIN olp.code_pins p ON p.root_id=b.root_id \
        WHERE b.route_id=$1::uuid AND b.api_key_id=$2::uuid AND b.conversation=$3 AND p.model=$4)",
    )
    .bind(&input.admission.route.id)
    .bind(&input.admission.api_key_id)
    .bind(&identity.conversation)
    .bind(input.admission.operation.public_model())
    .fetch_one(&mut **tx)
    .await?;
    if !subscription {
        if input.fallback && !model_bound && identity.parent.is_empty() {
            code_paid_initial_fallback(tx, input, current).await?;
        }
        return Ok(None);
    }
    if !input.fallback {
        return Err(Refusal::new(409, "code_paid_target_conflict").into());
    }
    if let Some(root) = existing.and_then(|b| b.subscription_root_id.clone()) {
        return Ok(Some(root));
    }
    let owner = code_recovery_source(tx, &input.admission).await?;
    let pins = code_pins(tx, &owner.root).await?;
    let operations = input
        .admission
        .route
        .recovery_models(&input.admission.operation, &pins)?;
    if !operations
        .iter()
        .any(|op| op.model == input.admission.operation.model)
    {
        return Err(Refusal::new(409, "code_recovery_unsafe").into());
    }
    live_code_tree(tx, &root_probe(&owner.root)).await?;
    Ok(Some(owner.root))
}

async fn code_paid_initial_fallback(
    tx: &mut Transaction<'_, Postgres>,
    input: &PaidAdmission,
    current: &Route,
) -> Result<(), SessionError> {
    if !input.admission.initial_recovery
        || input.admission.route.initial_recovery_attempts < 1
        || !input.admission.operation.identity.parent.is_empty()
        || !input.admission.previous_response.is_empty()
        || input.admission.recovery.is_some()
    {
        return Err(Refusal::new(409, "code_recovery_unsafe").into());
    }
    let occupied: bool = sqlx::query_scalar(
        "SELECT EXISTS(SELECT 1 FROM olp.code_bindings WHERE route_id=$1::uuid AND api_key_id=$2::uuid AND conversation=$3) \
        OR EXISTS(SELECT 1 FROM olp.code_paid_bindings WHERE route_id=$1::uuid AND api_key_id=$2::uuid AND conversation=$3)",
    )
    .bind(&input.admission.route.id)
    .bind(&input.admission.api_key_id)
    .bind(&input.admission.operation.identity.conversation)
    .fetch_one(&mut **tx)
    .await?;
    if occupied {
        return Err(Refusal::new(409, "code_recovery_unsafe").into());
    }
    let public = Operation {
        name: input.admission.operation.name.clone(),
        model: input.admission.operation.public_model().to_owned(),
        requested_model: String::new(),
        identity: input.admission.operation.identity.clone(),
    };
    let operations = input.admission.route.recovery_models(&public, &[])?;
    if !operations
        .iter()
        .any(|op| op.model == input.admission.operation.model)
    {
        return Err(Refusal::new(409, "code_recovery_unsafe").into());
    }
    let current_ops = current.recovery_models(&public, &[])?;
    if !current_ops
        .iter()
        .any(|op| op.model == input.admission.operation.model)
    {
        return Err(Refusal::new(409, "code_recovery_policy_changed").into());
    }
    match code_recovery_destination(tx, &input.admission, &operations).await {
        Ok(_) => Err(Refusal::new(409, "code_paid_fallback_not_needed").into()),
        Err(SessionError::Refusal(refusal)) if refusal.code == "code_account_unavailable" => Ok(()),
        Err(err) => Err(err),
    }
}

async fn paid_code_conversation(
    tx: &mut Transaction<'_, Postgres>,
    input: &PaidAdmission,
    conversation: &str,
) -> Result<Option<PaidCodeBinding>, SessionError> {
    let maybe_row = sqlx::query(
        "SELECT b.id::text,b.parent_id::text,b.root_id::text,b.selected_model,b.provider_id::text,b.slot_id::text,b.credential_id::text,root.subscription_root_id::text,root.retired_at IS NOT NULL,b.model \
        FROM olp.code_paid_bindings b JOIN olp.code_paid_bindings root ON root.id=b.root_id \
        WHERE b.route_id=$1::uuid AND b.api_key_id=$2::uuid AND b.conversation=$3 \
        ORDER BY (b.model=$4) DESC,b.id LIMIT 1 FOR SHARE OF root",
    )
    .bind(&input.admission.route.id)
    .bind(&input.admission.api_key_id)
    .bind(conversation)
    .bind(input.admission.operation.public_model())
    .fetch_optional(&mut **tx)
    .await?;
    let Some(row) = maybe_row else {
        return Ok(None);
    };
    let retired: bool = row.try_get(8)?;
    if retired {
        return Err(Refusal::new(410, "code_binding_retired").into());
    }
    let binding = PaidCodeBinding {
        id: row.try_get(0)?,
        parent_id: row.try_get(1)?,
        root_id: row.try_get(2)?,
        model: row.try_get(3)?,
        provider_id: row.try_get(4)?,
        slot_id: row.try_get(5)?,
        credential_id: row.try_get(6)?,
        subscription_root_id: row.try_get(7)?,
        public_model: row.try_get(9)?,
    };
    if let Some(sub_root) = &binding.subscription_root_id {
        live_code_tree(tx, &root_probe(sub_root)).await?;
    }
    Ok(Some(binding))
}

async fn insert_paid_code_binding(
    tx: &mut Transaction<'_, Postgres>,
    input: &PaidAdmission,
    existing: Option<&PaidCodeBinding>,
    identity: &Identity,
    reference_root: &str,
    source: Option<&str>,
    cred_id: &str,
) -> Result<PaidCodeBinding, SessionError> {
    let parent = if let Some(binding) = existing {
        Some(binding.clone())
    } else if !identity.parent.is_empty() {
        let Some(parent) = paid_code_conversation(tx, input, &identity.parent).await? else {
            return Err(Refusal::new(409, "code_parent_unresolved").into());
        };
        Some(parent)
    } else {
        None
    };
    if !reference_root.is_empty() && parent.as_ref().is_none_or(|p| p.root_id != reference_root) {
        return Err(Refusal::new(409, "code_response_account_conflict").into());
    }
    if let Some(p) = &parent {
        let maybe_pinned: Option<(String, String, String, String)> = sqlx::query_as(
            "SELECT selected_model,provider_id::text,slot_id::text,credential_id::text \
            FROM olp.code_paid_bindings WHERE root_id=$1::uuid AND model=$2 ORDER BY id LIMIT 1",
        )
        .bind(&p.root_id)
        .bind(input.admission.operation.public_model())
        .fetch_optional(&mut **tx)
        .await?;
        if let Some((model, provider_id, slot_id, credential_id)) = maybe_pinned
            && (model != input.admission.operation.model
                || provider_id != input.provider.id
                || slot_id != input.slot.id
                || credential_id != cred_id)
        {
            return Err(Refusal::new(409, "code_paid_target_conflict").into());
        }
    }
    let id = ids::new_uuid_v7();
    let root = parent
        .as_ref()
        .map_or_else(|| id.clone(), |p| p.root_id.clone());
    let parent_id = if let Some(b) = existing {
        b.parent_id.clone()
    } else {
        parent.as_ref().map(|p| p.id.clone())
    };
    sqlx::query(
        "INSERT INTO olp.code_paid_bindings(id,project_id,route_id,api_key_id,conversation,parent_id,root_id,model,selected_model,provider_id,slot_id,credential_id,subscription_root_id) \
        VALUES($1::uuid,$2::uuid,$3::uuid,$4::uuid,$5,$6::uuid,$7::uuid,$8,$9,$10::uuid,$11::uuid,$12::uuid,$13::uuid)",
    )
    .bind(&id)
    .bind(&input.admission.route.project_id)
    .bind(&input.admission.route.id)
    .bind(&input.admission.api_key_id)
    .bind(&identity.conversation)
    .bind(parent_id.as_deref())
    .bind(&root)
    .bind(input.admission.operation.public_model())
    .bind(&input.admission.operation.model)
    .bind(&input.provider.id)
    .bind(&input.slot.id)
    .bind(cred_id)
    .bind(source)
    .execute(&mut **tx)
    .await?;
    Ok(PaidCodeBinding {
        id,
        parent_id,
        root_id: root,
        model: input.admission.operation.model.clone(),
        public_model: input.admission.operation.public_model().to_owned(),
        provider_id: input.provider.id.clone(),
        slot_id: input.slot.id.clone(),
        credential_id: cred_id.to_owned(),
        subscription_root_id: source.map(str::to_owned),
    })
}

fn root_probe(root_id: &str) -> Binding {
    Binding {
        id: root_id.to_owned(),
        project_id: String::new(),
        route_id: String::new(),
        api_key_id: String::new(),
        conversation: String::new(),
        parent_id: None,
        root_id: root_id.to_owned(),
        account_id: String::new(),
        principal: String::new(),
        created_at: Utc::now(),
        retired_at: None,
    }
}
