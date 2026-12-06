use std::collections::BTreeMap;
use std::fmt;

use serde::{Deserialize, Serialize};
use thiserror::Error;
use url::Url;

#[derive(Debug, Error, PartialEq, Eq)]
pub enum StoreError {
    #[error("external secret service is unavailable")]
    Unavailable,
    #[error("invalid external credential reference")]
    InvalidReference,
    #[error("AWS references require a region and immutable version ID")]
    InvalidAwsReference,
    #[error("Google references require a project secret and numeric version")]
    InvalidGcpReference,
    #[error("Azure references require a versioned vault secret")]
    InvalidAzureReference,
    #[error("Vault KV v2 references require a version and field")]
    InvalidVaultReference,
    #[error("unsupported external credential store")]
    UnsupportedStore,
    #[error("invalid wrapped master key")]
    InvalidWrappedKey,
    #[error("invalid master key encryption context")]
    InvalidEncryptionContext,
    #[error("encryption context is supported only by AWS KMS")]
    UnsupportedEncryptionContext,
    #[error("AWS KMS requires a region")]
    MissingAwsRegion,
    #[error("invalid Google KMS key")]
    InvalidGcpKey,
    #[error("invalid versioned Azure vault key")]
    InvalidAzureKey,
    #[error("invalid Vault Transit key")]
    InvalidVaultKey,
    #[error("unsupported master key wrapping service")]
    UnsupportedWrappingService,
}

#[derive(Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct Reference {
    pub store: String,
    pub secret_id: String,
    pub version: String,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub region: String,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub field: String,
}

impl fmt::Debug for Reference {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        f.write_str("SecretReference([REDACTED])")
    }
}

impl fmt::Display for Reference {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        f.write_str("SecretReference([REDACTED])")
    }
}

#[derive(Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct WrappedKey {
    pub store: String,
    pub key_id: String,
    pub ciphertext: String,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub region: String,
    #[serde(default, skip_serializing_if = "BTreeMap::is_empty")]
    pub context: BTreeMap<String, String>,
}

impl fmt::Debug for WrappedKey {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        f.write_str("WrappedKey([REDACTED])")
    }
}

impl fmt::Display for WrappedKey {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        f.write_str("WrappedKey([REDACTED])")
    }
}

impl Reference {
    pub fn parse(data: &[u8]) -> Result<Self, StoreError> {
        let reference: Self =
            serde_json::from_slice(data).map_err(|_| StoreError::InvalidReference)?;
        reference.validate()?;
        Ok(reference)
    }

    pub fn validate(&self) -> Result<(), StoreError> {
        if !is_clean(&self.secret_id, 2048)
            || !is_clean(&self.version, 128)
            || self.field.len() > 128
            || self.field.contains(['\0', '\r', '\n'])
        {
            return Err(StoreError::InvalidReference);
        }
        match self.store.as_str() {
            "aws" => {
                if !is_aws_region(&self.region)
                    || !is_version_id(&self.version)
                    || !self.field.is_empty()
                {
                    return Err(StoreError::InvalidAwsReference);
                }
            }
            "gcp" => {
                let parts: Vec<&str> = self.secret_id.split('/').collect();
                if parts.len() != 4
                    || parts[0] != "projects"
                    || parts[2] != "secrets"
                    || !is_component(parts[1])
                    || !is_component(parts[3])
                    || !is_numeric_version(&self.version)
                    || !self.region.is_empty()
                    || !self.field.is_empty()
                {
                    return Err(StoreError::InvalidGcpReference);
                }
            }
            "azure" => {
                if azure_resource(&self.secret_id, "secrets", false).is_err()
                    || !is_component(&self.version)
                    || self.version.len() != 32
                    || !self.region.is_empty()
                    || !self.field.is_empty()
                {
                    return Err(StoreError::InvalidAzureReference);
                }
            }
            "vault" => {
                if vault_resource(&self.secret_id).is_err()
                    || !is_numeric_version(&self.version)
                    || !is_clean(&self.field, 128)
                    || !self.region.is_empty()
                {
                    return Err(StoreError::InvalidVaultReference);
                }
            }
            _ => return Err(StoreError::UnsupportedStore),
        }
        Ok(())
    }
}

impl WrappedKey {
    pub fn validate(&self) -> Result<(), StoreError> {
        if !is_clean(&self.key_id, 2048)
            || !is_clean(&self.ciphertext, 32_768)
            || self.context.len() > 32
        {
            return Err(StoreError::InvalidWrappedKey);
        }
        for (name, value) in &self.context {
            if !is_clean(name, 256) || !is_clean(value, 1024) {
                return Err(StoreError::InvalidEncryptionContext);
            }
        }
        if self.store != "aws" && !self.context.is_empty() {
            return Err(StoreError::UnsupportedEncryptionContext);
        }
        match self.store.as_str() {
            "aws" => {
                if !is_aws_region(&self.region) {
                    return Err(StoreError::MissingAwsRegion);
                }
            }
            "gcp" => validate_gcp_key(&self.key_id, &self.region)?,
            "azure" => {
                if azure_resource(&self.key_id, "keys", true).is_err() || !self.region.is_empty() {
                    return Err(StoreError::InvalidAzureKey);
                }
            }
            "vault" => {
                let resource =
                    vault_resource(&self.key_id).map_err(|_| StoreError::InvalidVaultKey)?;
                let parts: Vec<&str> = resource.path().split('/').collect();
                if parts.len() < 5
                    || parts[parts.len() - 2] != "keys"
                    || !self.region.is_empty()
                    || !self.ciphertext.starts_with("vault:v")
                {
                    return Err(StoreError::InvalidVaultKey);
                }
            }
            _ => return Err(StoreError::UnsupportedWrappingService),
        }
        Ok(())
    }
}

fn validate_gcp_key(key_id: &str, region: &str) -> Result<(), StoreError> {
    let parts: Vec<&str> = key_id.split('/').collect();
    if parts.len() != 8
        || parts[0] != "projects"
        || parts[2] != "locations"
        || parts[4] != "keyRings"
        || parts[6] != "cryptoKeys"
        || !region.is_empty()
    {
        return Err(StoreError::InvalidGcpKey);
    }
    for idx in [1, 3, 5, 7] {
        if !is_component(parts[idx]) {
            return Err(StoreError::InvalidGcpKey);
        }
    }
    Ok(())
}

pub(crate) fn is_clean(value: &str, max: usize) -> bool {
    !value.is_empty()
        && value.len() <= max
        && !value.contains(['\0', '\r', '\n', '\t'])
        && value.trim() == value
}

pub(crate) fn is_component(value: &str) -> bool {
    !value.is_empty()
        && value
            .bytes()
            .all(|b| b.is_ascii_alphanumeric() || b == b'_' || b == b'-')
}

fn is_version_id(value: &str) -> bool {
    (32..=64).contains(&value.len())
        && value
            .bytes()
            .all(|b| b.is_ascii_alphanumeric() || b == b'-')
}

fn is_numeric_version(value: &str) -> bool {
    let bytes = value.as_bytes();
    (1..=19).contains(&bytes.len())
        && (b'1'..=b'9').contains(&bytes[0])
        && bytes[1..].iter().all(u8::is_ascii_digit)
}

fn is_aws_region(value: &str) -> bool {
    let parts: Vec<&str> = value.split('-').collect();
    if parts.len() < 3 {
        return false;
    }
    let first = parts[0];
    let last = parts[parts.len() - 1];
    first.len() == 2
        && first.bytes().all(|b| b.is_ascii_lowercase())
        && !last.is_empty()
        && last.bytes().all(|b| b.is_ascii_digit())
        && parts[1..parts.len() - 1]
            .iter()
            .all(|part| !part.is_empty() && part.bytes().all(|b| b.is_ascii_lowercase()))
}

pub(crate) fn azure_resource(raw: &str, kind: &str, versioned: bool) -> Result<Url, StoreError> {
    if raw.contains('%') || raw.contains('?') || raw.contains('#') {
        return Err(StoreError::Unavailable);
    }
    let parsed = Url::parse(raw).map_err(|_| StoreError::Unavailable)?;
    if parsed.scheme() != "https"
        || !parsed.username().is_empty()
        || parsed.password().is_some()
        || parsed.port().is_some()
        || parsed.query().is_some()
        || parsed.fragment().is_some()
        || parsed
            .host_str()
            .is_none_or(|host| !host.ends_with(".vault.azure.net"))
    {
        return Err(StoreError::Unavailable);
    }
    let trimmed = parsed.path().strip_prefix('/').unwrap_or(parsed.path());
    let parts: Vec<&str> = trimmed.split('/').collect();
    let want = if versioned { 3 } else { 2 };
    if parts.len() != want || parts[0] != kind {
        return Err(StoreError::Unavailable);
    }
    for part in &parts[1..] {
        if !is_component(part) {
            return Err(StoreError::Unavailable);
        }
    }
    if versioned && parts[2].len() != 32 {
        return Err(StoreError::Unavailable);
    }
    Ok(parsed)
}

pub(crate) fn vault_resource(raw: &str) -> Result<Url, StoreError> {
    if raw.contains('%') || raw.contains('?') || raw.contains('#') || raw.contains("..") {
        return Err(StoreError::Unavailable);
    }
    let parsed = Url::parse(raw).map_err(|_| StoreError::Unavailable)?;
    if parsed.host_str().is_none_or(str::is_empty)
        || (parsed.scheme() != "https" && parsed.scheme() != "http")
        || !parsed.username().is_empty()
        || parsed.password().is_some()
        || parsed.query().is_some()
        || parsed.fragment().is_some()
        || !parsed.path().starts_with("/v1/")
    {
        return Err(StoreError::Unavailable);
    }
    let rest = parsed.path().strip_prefix("/v1/").unwrap_or("");
    for part in rest.split('/') {
        if !is_component(part) {
            return Err(StoreError::Unavailable);
        }
    }
    Ok(parsed)
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn reference_validation_enforces_immutable_versions_across_all_stores() {
        let aws_ver = "0123456789abcdef0123456789abcdef";
        let valid = [
            Reference {
                store: "aws".to_owned(),
                secret_id: "arn:aws:secretsmanager:us-east-1:111122223333:secret:provider"
                    .to_owned(),
                version: aws_ver.to_owned(),
                region: "us-east-1".to_owned(),
                field: String::new(),
            },
            Reference {
                store: "gcp".to_owned(),
                secret_id: "projects/olp/secrets/provider".to_owned(),
                version: "7".to_owned(),
                region: String::new(),
                field: String::new(),
            },
            Reference {
                store: "azure".to_owned(),
                secret_id: "https://olp.vault.azure.net/secrets/provider".to_owned(),
                version: aws_ver.to_owned(),
                region: String::new(),
                field: String::new(),
            },
            Reference {
                store: "vault".to_owned(),
                secret_id: "https://vault.internal/v1/secret/data/provider".to_owned(),
                version: "3".to_owned(),
                region: String::new(),
                field: "api_key".to_owned(),
            },
        ];

        for reference in &valid {
            assert_eq!(reference.validate(), Ok(()));
            assert_eq!(format!("{reference}"), "SecretReference([REDACTED])");
            for alias in ["", "latest", "AWSCURRENT", "0", "-1"] {
                let mut moving = reference.clone();
                moving.version = alias.to_owned();
                assert!(moving.validate().is_err());
            }
        }

        let mut bad_vault = valid[3].clone();
        bad_vault.secret_id = "https://vault.internal/v1/secret/data/a%2Fb".to_owned();
        assert!(bad_vault.validate().is_err());

        let mut bad_azure = valid[2].clone();
        bad_azure.secret_id = "https://olp.vault.azure.net.example.com/secrets/provider".to_owned();
        assert!(bad_azure.validate().is_err());
    }

    #[test]
    fn wrapped_key_validation_matches_go_rules() {
        let mut aws_ctx = BTreeMap::new();
        aws_ctx.insert("installation".to_owned(), "olp".to_owned());
        let valid = [
            WrappedKey {
                store: "aws".to_owned(),
                key_id: "alias/olp".to_owned(),
                ciphertext: "c2VhbGVk".to_owned(),
                region: "eu-west-1".to_owned(),
                context: aws_ctx,
            },
            WrappedKey {
                store: "gcp".to_owned(),
                key_id: "projects/olp/locations/global/keyRings/olp/cryptoKeys/master".to_owned(),
                ciphertext: "c2VhbGVk".to_owned(),
                region: String::new(),
                context: BTreeMap::new(),
            },
            WrappedKey {
                store: "azure".to_owned(),
                key_id: "https://olp.vault.azure.net/keys/master/0123456789abcdef0123456789abcdef"
                    .to_owned(),
                ciphertext: "c2VhbGVk".to_owned(),
                region: String::new(),
                context: BTreeMap::new(),
            },
            WrappedKey {
                store: "vault".to_owned(),
                key_id: "https://vault.internal/v1/transit/keys/master".to_owned(),
                ciphertext: "vault:v1:sealed".to_owned(),
                region: String::new(),
                context: BTreeMap::new(),
            },
        ];

        for key in &valid {
            assert_eq!(key.validate(), Ok(()));
            assert_eq!(format!("{key}"), "WrappedKey([REDACTED])");
        }

        let mut bad_gcp = valid[1].clone();
        bad_gcp
            .context
            .insert("installation".to_owned(), "olp".to_owned());
        assert_eq!(
            bad_gcp.validate(),
            Err(StoreError::UnsupportedEncryptionContext)
        );

        let mut bad_vault = valid[3].clone();
        bad_vault.ciphertext = "c2VhbGVk".to_owned();
        assert_eq!(bad_vault.validate(), Err(StoreError::InvalidVaultKey));
    }
}
