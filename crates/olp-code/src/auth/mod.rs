pub mod antigravity;
pub mod claude;
pub mod codex;

use std::time::Duration;

use olp_connectors::EgressPluginTransport;
use olp_platform::egress::{ConnectionOptions, EgressError, FingerprintConfig, Policy};
use olp_platform::secrets::{KeyRing, SealPurpose, SecretError};

use crate::contract::GrantCredential;

pub const DEFAULT_AUTH_TIMEOUT: Duration = Duration::from_secs(30);

pub fn build_auth_transport(
    policy: &Policy,
    options: Option<&ConnectionOptions>,
    secret: &[u8],
    timeout: Option<Duration>,
) -> Result<EgressPluginTransport, EgressError> {
    let client = policy.build_client(
        &FingerprintConfig::default(),
        options,
        secret,
        Some(timeout.unwrap_or(DEFAULT_AUTH_TIMEOUT)),
    )?;
    Ok(EgressPluginTransport::new(client))
}

pub fn seal_grant_credential(
    keyring: &KeyRing,
    installation: &str,
    credential_id: &str,
    credential: &GrantCredential,
) -> Result<(i32, Vec<u8>), SecretError> {
    let payload = serde_json::to_vec(credential).map_err(|_| SecretError::InvalidCiphertext)?;
    let sealed = keyring.seal(
        installation,
        SealPurpose::ProviderCredential,
        credential_id,
        &payload,
    )?;
    Ok((keyring.active_version(), sealed))
}

pub fn open_grant_credential(
    keyring: &KeyRing,
    installation: &str,
    credential_id: &str,
    version: i32,
    ciphertext: &[u8],
) -> Result<GrantCredential, SecretError> {
    let plain = keyring.open(
        installation,
        SealPurpose::ProviderCredential,
        credential_id,
        version,
        ciphertext,
    )?;
    serde_json::from_slice(&plain).map_err(|_| SecretError::InvalidCiphertext)
}

pub fn seal_grant_refresh_token(
    keyring: &KeyRing,
    installation: &str,
    record_id: &str,
    refresh_token: &str,
) -> Result<(i32, Vec<u8>), SecretError> {
    let sealed = keyring.seal(
        installation,
        SealPurpose::ProviderGrantRefresh,
        record_id,
        refresh_token.as_bytes(),
    )?;
    Ok((keyring.active_version(), sealed))
}

pub fn open_grant_refresh_token(
    keyring: &KeyRing,
    installation: &str,
    record_id: &str,
    version: i32,
    ciphertext: &[u8],
) -> Result<String, SecretError> {
    let plain = keyring.open(
        installation,
        SealPurpose::ProviderGrantRefresh,
        record_id,
        version,
        ciphertext,
    )?;
    String::from_utf8(plain).map_err(|_| SecretError::InvalidCiphertext)
}

pub fn seal_enrollment_session(
    keyring: &KeyRing,
    installation: &str,
    enrollment_id: &str,
    session: &str,
) -> Result<(i32, Vec<u8>), SecretError> {
    let sealed = keyring.seal(
        installation,
        SealPurpose::GrantEnrollment,
        enrollment_id,
        session.as_bytes(),
    )?;
    Ok((keyring.active_version(), sealed))
}

pub fn open_enrollment_session(
    keyring: &KeyRing,
    installation: &str,
    enrollment_id: &str,
    version: i32,
    ciphertext: &[u8],
) -> Result<String, SecretError> {
    let plain = keyring.open(
        installation,
        SealPurpose::GrantEnrollment,
        enrollment_id,
        version,
        ciphertext,
    )?;
    String::from_utf8(plain).map_err(|_| SecretError::InvalidCiphertext)
}
