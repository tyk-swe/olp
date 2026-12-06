use std::fmt::Write as _;

use olp_access::{
    AccessError, AccessServer, Actor, Operation, Principal, RequestMeta, advance_authority,
    audit_record,
};
use olp_domain::ids::new_uuid_v7;
use olp_domain::problem::{Problem, validate_text};
use serde::{Deserialize, Serialize};
use sqlx::{Postgres, Transaction};
use uuid::Uuid;

use crate::shared::retire_issued_invitations;
use crate::validation::{safe_return, validate_purpose};

pub const MAX_FEDERATED_RETURN_LEN: usize = 2048;
pub const EXPIRED_CLEANUP_LIMIT: i64 = 100;

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct RoleMapping {
    pub claim_value: String,
    pub role: String,
}

#[derive(Debug, Default, Clone, PartialEq, Eq)]
pub struct RoleMappingPolicy {
    pub default_role: Option<String>,
    pub email_mappings: Vec<RoleMapping>,
    pub group_mappings: Vec<RoleMapping>,
}

#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct AuthorizationUrlResponse {
    pub authorization_url: String,
}

#[derive(Debug, Default, Clone, Deserialize)]
pub struct FederatedBeginInput {
    #[serde(default)]
    pub return_to: String,
    #[serde(default)]
    pub purpose: String,
    #[serde(default)]
    pub resource_id: String,
}

pub fn validate_role_mappings(
    email_mappings: &[RoleMapping],
    group_mappings: &[RoleMapping],
    email_field: &'static str,
    group_field: &'static str,
    invalid_detail: &'static str,
) -> Result<(), Problem> {
    let groups = [
        (email_field, email_mappings, true),
        (group_field, group_mappings, false),
    ];
    for (field, entries, case_insensitive) in groups {
        if entries.len() > 500 {
            return Err(Problem::invalid(field, "Use at most 500 mappings."));
        }
        for (i, mapping) in entries.iter().enumerate() {
            let duplicate = entries[..i].iter().any(|prev| {
                prev.claim_value == mapping.claim_value
                    || (case_insensitive
                        && prev.claim_value.eq_ignore_ascii_case(&mapping.claim_value))
            });
            if !olp_access::valid_role(&mapping.role)
                || validate_text(field, &mapping.claim_value, 254).is_err()
                || duplicate
            {
                return Err(Problem::invalid(field, invalid_detail));
            }
        }
    }
    Ok(())
}

pub fn resolve_mapped_role(policy: &RoleMappingPolicy, address: &str, groups: &[String]) -> String {
    for mapping in &policy.email_mappings {
        if mapping.claim_value.eq_ignore_ascii_case(address) {
            return mapping.role.clone();
        }
    }
    let mut selected = "";
    let mut selected_rank = 0_u8;
    for mapping in &policy.group_mappings {
        if groups.iter().any(|g| g == &mapping.claim_value) {
            let rank = role_rank(&mapping.role);
            if rank > selected_rank {
                selected = &mapping.role;
                selected_rank = rank;
            }
        }
    }
    if !selected.is_empty() {
        return selected.to_owned();
    }
    policy.default_role.clone().unwrap_or_default()
}

fn role_rank(role: &str) -> u8 {
    match role {
        "viewer" => 1,
        "developer" => 2,
        "operator" => 3,
        "owner" => 4,
        _ => 0,
    }
}

pub fn validate_federated_begin_input(
    mut input: FederatedBeginInput,
    kind: &str,
) -> Result<FederatedBeginInput, Problem> {
    if !safe_return(&input.return_to) || input.return_to.len() > MAX_FEDERATED_RETURN_LEN {
        return Err(Problem::invalid("return_to", "Use a local console path."));
    }
    if input.return_to.is_empty() {
        input.return_to = if kind == "link" {
            "/settings/profile".to_owned()
        } else {
            "/".to_owned()
        };
    }
    if kind == "reauthenticate" {
        validate_purpose(&input.purpose, &input.resource_id)?;
    } else if !input.purpose.is_empty() || !input.resource_id.is_empty() {
        return Err(Problem::invalid(
            "purpose",
            "This flow has no recent-authentication purpose.",
        ));
    }
    Ok(input)
}

pub fn reauthenticated_at(purpose: &str) -> &'static str {
    match purpose {
        "mcp_executable_permit" => "/mcp-servers",
        "agent_delegation" => "/agents/grants",
        _ => "/settings/profile",
    }
}

pub fn reauthenticated_location(purpose: &str, resource_id: &str) -> String {
    let mut location = format!(
        "{}?reauthenticated={}",
        reauthenticated_at(purpose),
        encode_query_component(purpose)
    );
    if !resource_id.is_empty() {
        let _ = write!(
            location,
            "&resource_id={}",
            encode_query_component(resource_id)
        );
    }
    location
}

pub fn encode_query_component(value: &str) -> String {
    url::form_urlencoded::byte_serialize(value.as_bytes()).collect()
}

pub async fn authenticate_flow_session(
    server: &AccessServer,
    meta: &RequestMeta,
    tx: &mut Transaction<'_, Postgres>,
    expected_user_id: &str,
    expected_session_id: &str,
    mismatch_code: &'static str,
    mismatch_msg: &'static str,
) -> Result<Principal, AccessError> {
    let principal = server
        .authenticate_tx(tx, &meta.method, &meta.headers)
        .await?;
    principal.authorize(Operation::SelfOp)?;
    if principal.user.id != expected_user_id || principal.session_id != expected_session_id {
        return Err(Problem::fail(403, mismatch_code, mismatch_msg).into());
    }
    Ok(principal)
}

pub async fn sync_federated_authority(
    meta: &RequestMeta,
    tx: &mut Transaction<'_, Postgres>,
    user_id: &str,
    mapped: &str,
    source: &str,
) -> Result<(bool, bool), AccessError> {
    let user_uuid = Uuid::parse_str(user_id).map_err(|_| Problem::not_found())?;
    let (management, role, authorized): (String, String, bool) = sqlx::query_as(
        "SELECT role_management, role, oidc_authorized FROM olp.users WHERE id = $1",
    )
    .bind(user_uuid)
    .fetch_one(&mut **tx)
    .await?;
    if management != source {
        return Ok((false, true));
    }
    let allowed = !mapped.is_empty();
    if allowed == authorized && (!allowed || mapped == role) {
        return Ok((false, allowed));
    }
    let effective_role = if allowed { mapped } else { role.as_str() };
    let new_etag = Uuid::parse_str(&new_uuid_v7()).map_err(|_| Problem::not_found())?;
    sqlx::query(
        "UPDATE olp.users SET role = $2, oidc_authorized = $3, etag = $4, updated_at = now() WHERE id = $1",
    )
    .bind(user_uuid)
    .bind(effective_role)
    .bind(allowed)
    .bind(new_etag)
    .execute(&mut **tx)
    .await?;
    sqlx::query("DELETE FROM olp.sessions WHERE user_id = $1")
        .bind(user_uuid)
        .execute(&mut **tx)
        .await?;
    if !allowed || effective_role != "owner" {
        retire_issued_invitations(tx, meta, user_id, &Actor::System, "").await?;
    }
    advance_authority(tx).await?;
    let action = format!("user.role_sync_{source}");
    audit_record(
        tx,
        meta,
        &Actor::System,
        &action,
        "user",
        user_id,
        "success",
    )
    .await?;
    Ok((true, allowed))
}
