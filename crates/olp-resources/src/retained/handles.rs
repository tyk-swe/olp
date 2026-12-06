use chrono::{DateTime, Duration, Utc};
use olp_platform::secrets::{KeyRing, SealPurpose};
use serde::{Deserialize, Serialize};
use uuid::Uuid;

use crate::retained::continuation::{DURABLE_LIFETIME_SECS, MAX_CONTINUATION_BYTES};
use crate::retained::{ResourceError, TenantBoundary};
use crate::util::{base64url_decode, base64url_encode};

const HANDLE_PREFIX: &str = "olpc1.";

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct SealedHandleClaims {
    pub resource_id: Uuid,
    pub kind: String,
    pub boundary: TenantBoundary,
    pub contract_version: String,
    pub expires_at: DateTime<Utc>,
    pub payload: Vec<u8>,
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct SealedContinuation {
    pub token: String,
    pub key_version: i32,
}

#[derive(Serialize, Deserialize)]
struct HandleEnvelope {
    v: i32,
    id: Uuid,
    ct: String,
}

pub fn seal_continuation_handle(
    keys: &KeyRing,
    installation: &str,
    claims: &SealedHandleClaims,
    now: DateTime<Utc>,
) -> Result<SealedContinuation, ResourceError> {
    if installation.is_empty()
        || claims.resource_id.is_nil()
        || claims.boundary.api_key_id.is_empty()
        || claims.contract_version.is_empty()
        || claims.contract_version.len() > 128
    {
        return Err(ResourceError::ContractUnavailable);
    }
    if claims.payload.is_empty() || claims.payload.len() > MAX_CONTINUATION_BYTES {
        return Err(ResourceError::PayloadTooLarge);
    }
    let max_expiry = now + Duration::seconds(DURABLE_LIFETIME_SECS);
    if claims.expires_at <= now || claims.expires_at > max_expiry {
        return Err(ResourceError::ContractUnavailable);
    }
    let plaintext = serde_json::to_vec(claims)?;
    let id_str = claims.resource_id.to_string();
    let ciphertext = keys.seal(
        installation,
        SealPurpose::ProviderContinuation,
        &id_str,
        &plaintext,
    )?;
    let envelope = HandleEnvelope {
        v: keys.active_version(),
        id: claims.resource_id,
        ct: base64url_encode(&ciphertext),
    };
    let encoded = serde_json::to_vec(&envelope)?;
    Ok(SealedContinuation {
        token: format!("{HANDLE_PREFIX}{}", base64url_encode(&encoded)),
        key_version: keys.active_version(),
    })
}

pub fn open_continuation_handle(
    keys: &KeyRing,
    installation: &str,
    token: &str,
    expected_boundary: &TenantBoundary,
    expected_kind: Option<&str>,
    now: DateTime<Utc>,
) -> Result<SealedHandleClaims, ResourceError> {
    let Some(raw_b64) = token.strip_prefix(HANDLE_PREFIX) else {
        return Err(ResourceError::ContractUnavailable);
    };
    let raw = base64url_decode(raw_b64).ok_or(ResourceError::ContractUnavailable)?;
    let envelope: HandleEnvelope =
        serde_json::from_slice(&raw).map_err(|_| ResourceError::ContractUnavailable)?;
    let ciphertext = base64url_decode(&envelope.ct).ok_or(ResourceError::ContractUnavailable)?;
    let id_str = envelope.id.to_string();
    let plaintext = keys.open(
        installation,
        SealPurpose::ProviderContinuation,
        &id_str,
        envelope.v,
        &ciphertext,
    )?;
    let claims: SealedHandleClaims =
        serde_json::from_slice(&plaintext).map_err(|_| ResourceError::ContractUnavailable)?;
    if claims.resource_id != envelope.id {
        return Err(ResourceError::ContractUnavailable);
    }
    claims.boundary.verify_owner(expected_boundary)?;
    if let Some(kind) = expected_kind
        && claims.kind != kind
    {
        return Err(ResourceError::ContractUnavailable);
    }
    if claims.expires_at <= now {
        return Err(ResourceError::Expired);
    }
    if claims.payload.is_empty() || claims.payload.len() > MAX_CONTINUATION_BYTES {
        return Err(ResourceError::PayloadTooLarge);
    }
    Ok(claims)
}
