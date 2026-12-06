use std::collections::HashMap;
use std::hash::BuildHasher;

use base64::Engine as _;
use base64::engine::general_purpose::URL_SAFE_NO_PAD;
use chrono::Utc;
use olp_domain::authority::Authority;
use olp_domain::ids;
use olp_platform::secrets::{AuthKey, DigestPurpose, KeyRing, SealPurpose};
use olp_runtime::allows_resource;
use subtle::ConstantTimeEq;

use crate::a2a::approvals::{ApprovalError, WorkflowApproval, WorkflowContinuation};
use crate::a2a::runs::principal_digest;

pub fn seal_continuation_token(
    keys: &KeyRing,
    installation: &str,
    continuation: &WorkflowContinuation,
    max_bytes: usize,
) -> Result<String, ApprovalError> {
    let first = continuation
        .approvals
        .first()
        .ok_or(ApprovalError::Unavailable)?;
    let payload = serde_json::to_vec(continuation).map_err(|_| ApprovalError::Unavailable)?;
    let sealed = keys
        .seal(
            installation,
            SealPurpose::WorkflowContinuation,
            &first.id,
            &payload,
        )
        .map_err(|_| ApprovalError::Unavailable)?;
    let token = format!(
        "olpa_{}_{}_{}",
        keys.active_version(),
        first.id,
        URL_SAFE_NO_PAD.encode(&sealed)
    );
    if max_bytes == 0 || token.len() > max_bytes {
        return Err(ApprovalError::Unavailable);
    }
    Ok(token)
}

pub fn open_continuation_token(
    keys: &KeyRing,
    installation: &str,
    token: &str,
    max_bytes: usize,
) -> Result<WorkflowContinuation, ApprovalError> {
    if max_bytes == 0 || token.len() > max_bytes {
        return Err(ApprovalError::Unavailable);
    }
    let parts: Vec<&str> = token.splitn(4, '_').collect();
    if parts.len() != 4 || parts[0] != "olpa" || !ids::valid(parts[2]) {
        return Err(ApprovalError::Unavailable);
    }
    let version: i32 = parts[1].parse().map_err(|_| ApprovalError::Unavailable)?;
    let sealed = URL_SAFE_NO_PAD
        .decode(parts[3])
        .map_err(|_| ApprovalError::Unavailable)?;
    let payload = keys
        .open(
            installation,
            SealPurpose::WorkflowContinuation,
            parts[2],
            version,
            &sealed,
        )
        .map_err(|_| ApprovalError::Unavailable)?;
    serde_json::from_slice(&payload).map_err(|_| ApprovalError::Unavailable)
}

pub fn verify_continuation_bindings<S: BuildHasher>(
    auth: &AuthKey,
    authority: &Authority,
    project_id: &str,
    transcript: &str,
    arguments: &HashMap<String, String, S>,
    approvals: &[WorkflowApproval],
) -> Result<(), ApprovalError> {
    let principal = principal_digest(auth, authority);
    let transcript_digest = auth.digest(
        DigestPurpose::Approval,
        &format!("workflow-transcript:{transcript}"),
    );
    let now = Utc::now();
    for approval in approvals {
        let Some(arg) = arguments.get(&approval.call_id) else {
            return Err(ApprovalError::Unavailable);
        };
        if serde_json::from_str::<serde_json::Value>(arg).is_err() {
            return Err(ApprovalError::Unavailable);
        }
        if !allows_resource(
            authority,
            "tools",
            &approval.binding.toolset_id,
            project_id,
            now,
        ) {
            return Err(ApprovalError::Unavailable);
        }
        let p_bytes = hex::decode(&approval.binding.principal_digest)
            .map_err(|_| ApprovalError::Unavailable)?;
        let t_bytes = hex::decode(&approval.binding.transcript_digest)
            .map_err(|_| ApprovalError::Unavailable)?;
        let a_bytes = hex::decode(&approval.binding.argument_digest)
            .map_err(|_| ApprovalError::Unavailable)?;
        let actual_arg = auth.digest(DigestPurpose::ToolInput, arg);
        if !bool::from(principal.as_slice().ct_eq(&p_bytes))
            || !bool::from(transcript_digest.as_slice().ct_eq(&t_bytes))
            || !bool::from(actual_arg.as_slice().ct_eq(&a_bytes))
        {
            return Err(ApprovalError::Unavailable);
        }
    }
    Ok(())
}
