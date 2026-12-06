use std::collections::BTreeMap;

use chrono::{DateTime, Utc};
use olp_domain::code::{Identity, Refusal};
use olp_domain::ids;
use sqlx::{AssertSqlSafe, Postgres, Row, Transaction};

use crate::contract::{Binding, Operation, Pin};
use crate::cooldowns::earliest_recovery;
use crate::sessions::select::{CodeSelection, code_account};
use crate::sessions::{Admission, SessionError, sql_adapter};

pub const BINDING_COLUMNS: &str = "b.id::text,b.project_id::text,b.route_id::text,b.api_key_id::text,b.conversation,b.parent_id::text,b.root_id::text,b.account_id::text,b.principal,b.created_at,b.retired_at";

pub fn scan_binding(row: &sqlx::postgres::PgRow) -> Result<Binding, SessionError> {
    Ok(Binding {
        id: row.try_get(0)?,
        project_id: row.try_get(1)?,
        route_id: row.try_get(2)?,
        api_key_id: row.try_get(3)?,
        conversation: row.try_get(4)?,
        parent_id: row.try_get(5)?,
        root_id: row.try_get(6)?,
        account_id: row.try_get(7)?,
        principal: row.try_get(8)?,
        created_at: row.try_get(9)?,
        retired_at: row.try_get(10)?,
    })
}

pub async fn code_reference(
    tx: &mut Transaction<'_, Postgres>,
    input: &Admission,
) -> Result<(Option<Binding>, Admission), SessionError> {
    if input.previous_response.is_empty() {
        return Ok((None, input.clone()));
    }
    let query = format!(
        "SELECT {BINDING_COLUMNS} FROM olp.code_references x JOIN olp.code_bindings b ON b.id=x.binding_id \
        WHERE x.route_id=$1::uuid AND x.api_key_id=$2::uuid AND x.external_id=$3 AND NOT x.ambiguous AND x.account_id IS NOT NULL"
    );
    let maybe_row = sqlx::query(AssertSqlSafe(query))
        .bind(&input.route.id)
        .bind(&input.api_key_id)
        .bind(&input.previous_response)
        .fetch_optional(&mut **tx)
        .await?;
    let Some(row) = maybe_row else {
        return Err(Refusal::new(409, "code_parent_unresolved").into());
    };
    let reference = scan_binding(&row)?;
    let ref_identity = Identity {
        conversation: reference.conversation.clone(),
        parent: String::new(),
    };
    if (input.operation.identity.is_generic() || ref_identity.is_generic())
        && input.operation.identity.conversation != reference.conversation
    {
        return Err(Refusal::new(409, "code_parent_conflict").into());
    }
    if input.operation.identity.conversation != reference.conversation
        && input.operation.identity.parent.is_empty()
    {
        let exists: bool = sqlx::query_scalar(
            "SELECT EXISTS(SELECT 1 FROM olp.code_bindings WHERE route_id=$1::uuid AND api_key_id=$2::uuid AND conversation=$3)",
        )
        .bind(&input.route.id)
        .bind(&input.api_key_id)
        .bind(&input.operation.identity.conversation)
        .fetch_one(&mut **tx)
        .await?;
        if !exists {
            let mut updated = input.clone();
            updated
                .operation
                .identity
                .parent
                .clone_from(&reference.conversation);
            return Ok((Some(reference), updated));
        }
    }
    Ok((Some(reference), input.clone()))
}

pub async fn code_conversation(
    tx: &mut Transaction<'_, Postgres>,
    input: &Admission,
    conversation: &str,
) -> Result<Option<Binding>, SessionError> {
    let query = format!(
        "SELECT {BINDING_COLUMNS} FROM olp.code_bindings b WHERE b.route_id=$1::uuid AND b.api_key_id=$2::uuid AND b.conversation=$3"
    );
    let maybe_row = sqlx::query(AssertSqlSafe(query))
        .bind(&input.route.id)
        .bind(&input.api_key_id)
        .bind(conversation)
        .fetch_optional(&mut **tx)
        .await?;
    maybe_row.as_ref().map(scan_binding).transpose()
}

pub async fn live_code_tree(
    tx: &mut Transaction<'_, Postgres>,
    binding: &Binding,
) -> Result<(), SessionError> {
    let retired: bool = sqlx::query_scalar(
        "SELECT retired_at IS NOT NULL FROM olp.code_bindings WHERE id=$1::uuid FOR SHARE",
    )
    .bind(&binding.root_id)
    .fetch_one(&mut **tx)
    .await?;
    if retired || binding.retired_at.is_some() {
        return Err(Refusal::new(410, "code_binding_retired").into());
    }
    Ok(())
}

pub async fn code_pins(
    tx: &mut Transaction<'_, Postgres>,
    root_id: &str,
) -> Result<Vec<Pin>, SessionError> {
    let rows = sqlx::query(
        "SELECT model,target_model,account_id::text,principal,created_at FROM olp.code_pins WHERE root_id=$1::uuid ORDER BY seq",
    )
    .bind(root_id)
    .fetch_all(&mut **tx)
    .await?;
    let mut pins = Vec::with_capacity(rows.len());
    for row in rows {
        pins.push(Pin {
            model: row.try_get(0)?,
            target_model: row.try_get(1)?,
            account_id: row.try_get(2)?,
            principal: row.try_get(3)?,
            created_at: row.try_get(4)?,
        });
    }
    Ok(pins)
}

pub fn code_tree(binding: &Binding, pins: &[Pin]) -> (Vec<String>, BTreeMap<String, String>) {
    let mut tree = vec![binding.account_id.clone()];
    let mut principals = BTreeMap::from([(binding.account_id.clone(), binding.principal.clone())]);
    for pin in pins {
        if !principals.contains_key(&pin.account_id) {
            tree.push(pin.account_id.clone());
            principals.insert(pin.account_id.clone(), pin.principal.clone());
        }
    }
    (tree, principals)
}

pub async fn bind_conversation(
    tx: &mut Transaction<'_, Postgres>,
    input: &Admission,
) -> Result<(Binding, Option<CodeSelection>), SessionError> {
    let identity = &input.operation.identity;
    if let Some(existing) = code_conversation(tx, input, &identity.conversation).await? {
        live_code_tree(tx, &existing).await?;
        if !identity.parent.is_empty() {
            let parent: Option<String> =
                sqlx::query_scalar("SELECT conversation FROM olp.code_bindings WHERE id=$1::uuid")
                    .bind(existing.parent_id.as_deref())
                    .fetch_optional(&mut **tx)
                    .await?;
            if parent.as_deref() != Some(identity.parent.as_str()) {
                return Err(Refusal::new(409, "code_parent_conflict").into());
            }
        }
        return Ok((existing, None));
    }
    let id = ids::new_uuid_v7();
    let mut binding = Binding {
        id: id.clone(),
        root_id: id,
        project_id: input.route.project_id.clone(),
        route_id: input.route.id.clone(),
        api_key_id: input.api_key_id.clone(),
        conversation: identity.conversation.clone(),
        parent_id: None,
        account_id: String::new(),
        principal: String::new(),
        created_at: Utc::now(),
        retired_at: None,
    };
    let root_selection = if identity.parent.is_empty() {
        let selection = match code_account(tx, input, "", "", &[]).await {
            Ok(selection) => selection,
            Err(err) => return Err(connection_model_hint_error(tx, input, err).await),
        };
        binding.account_id.clone_from(&selection.account.id);
        binding.principal.clone_from(&selection.account.principal);
        Some(selection)
    } else {
        let Some(parent) = code_conversation(tx, input, &identity.parent).await? else {
            return Err(Refusal::new(409, "code_parent_unresolved").into());
        };
        live_code_tree(tx, &parent).await?;
        binding.parent_id = Some(parent.id);
        binding.root_id = parent.root_id;
        binding.account_id = parent.account_id;
        binding.principal = parent.principal;
        None
    };
    let socket_bound = matches!(input.operation.name.as_str(), "connect" | "connect_model");
    let created_at: DateTime<Utc> = sqlx::query_scalar(
        "INSERT INTO olp.code_bindings(id,project_id,route_id,api_key_id,conversation,parent_id,root_id,account_id,principal,socket_bound) \
        VALUES($1::uuid,$2::uuid,$3::uuid,$4::uuid,$5,$6::uuid,$7::uuid,$8::uuid,$9,$10) RETURNING created_at",
    )
    .bind(&binding.id)
    .bind(&binding.project_id)
    .bind(&binding.route_id)
    .bind(&binding.api_key_id)
    .bind(&binding.conversation)
    .bind(binding.parent_id.as_deref())
    .bind(&binding.root_id)
    .bind(&binding.account_id)
    .bind(&binding.principal)
    .bind(socket_bound)
    .fetch_one(&mut **tx)
    .await?;
    binding.created_at = created_at;
    Ok((binding, root_selection))
}

async fn connection_model_hint_error(
    tx: &mut Transaction<'_, Postgres>,
    input: &Admission,
    err: SessionError,
) -> SessionError {
    if err.refusal().map(|r| r.code) != Some("code_account_unavailable")
        || input.operation.name != "connect"
        || input.route.models.len() <= 1
    {
        return err;
    }
    let mut retry_ats = Vec::new();
    for model in &input.route.models {
        let hinted = input.with_operation(Operation {
            name: "connect_model".to_owned(),
            model: model.clone(),
            requested_model: String::new(),
            identity: input.operation.identity.clone(),
        });
        match code_account(tx, &hinted, "", "", &[]).await {
            Ok(_) => return Refusal::new(400, "code_connection_model_required").into(),
            Err(SessionError::Refusal(refusal)) => retry_ats.push(refusal.retry_at),
            Err(other) => return other,
        }
    }
    if retry_ats.iter().all(Option::is_none) {
        return err;
    }
    Refusal {
        status: 400,
        code: "code_connection_model_required",
        retry_at: earliest_recovery(Utc::now(), &retry_ats),
    }
    .into()
}

pub async fn create_code_pin(
    tx: &mut Transaction<'_, Postgres>,
    input: &Admission,
    binding: &Binding,
    pins: &[Pin],
) -> Result<(Pin, CodeSelection), SessionError> {
    let (tree, principals) = code_tree(binding, pins);
    let selection = code_account(tx, input, "", &binding.root_id, &tree).await?;
    let principal = principals
        .get(&selection.account.id)
        .cloned()
        .unwrap_or_else(|| selection.account.principal.clone());
    let mut pin = Pin {
        model: input.operation.public_model().to_owned(),
        target_model: input.operation.model.clone(),
        account_id: selection.account.id.clone(),
        principal,
        created_at: Utc::now(),
    };
    let query = format!(
        "INSERT INTO olp.code_pins(root_id,model,account_id,principal,adapter,target_model) \
        SELECT $1::uuid,$2,$3::uuid,$4,{},$7 FROM olp.code_route_revisions v WHERE v.id=$6::uuid RETURNING created_at",
        sql_adapter("v.connections->($5::text)")
    );
    let created_at: DateTime<Utc> = sqlx::query_scalar(AssertSqlSafe(query))
        .bind(&binding.root_id)
        .bind(&pin.model)
        .bind(&pin.account_id)
        .bind(&pin.principal)
        .bind(&selection.account.provider_id)
        .bind(&input.route.revision_id)
        .bind(&pin.target_model)
        .fetch_one(&mut **tx)
        .await?;
    pin.created_at = created_at;
    Ok((pin, selection))
}
