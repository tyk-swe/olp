pub mod aws_creds;
pub mod azure;
pub mod google;
pub mod ibm;
pub mod sigv4;

use std::collections::HashMap;
use std::sync::{Arc, Mutex};
use std::time::{Duration, SystemTime};

use olp_platform::egress::{EgressClient, FingerprintConfig, Policy};
use sha2::{Digest, Sha256};
use thiserror::Error;

pub const CLOUD_AUTH_TIMEOUT: Duration = Duration::from_secs(10);
pub const EARLY_REFRESH: Duration = Duration::from_secs(30);
pub const CACHE_LIMIT: usize = 256;
pub const STORED_CREDENTIAL_LIMIT: usize = 16_384;

pub type CacheKey = [u8; 32];

#[derive(Debug, Error, Clone, PartialEq, Eq)]
pub enum CloudAuthError {
    #[error("provider authentication failed")]
    Unavailable,
    #[error("provider credentials rejected")]
    Rejected,
}

#[derive(Debug, Clone)]
pub enum CloudCredential<'a> {
    Ambient,
    Stored(&'a [u8]),
}

#[derive(Debug, Clone)]
pub struct CachedToken {
    pub value: String,
    pub refresh_at: SystemTime,
}

impl CachedToken {
    pub fn is_fresh(&self, now: SystemTime) -> bool {
        !self.value.is_empty() && now < self.refresh_at
    }
}

#[derive(Debug)]
pub struct TokenCache<V> {
    entries: Mutex<HashMap<CacheKey, V>>,
}

impl<V> Default for TokenCache<V> {
    fn default() -> Self {
        Self {
            entries: Mutex::new(HashMap::new()),
        }
    }
}

impl<V: Clone> TokenCache<V> {
    pub fn get(&self, key: &CacheKey) -> Option<V> {
        self.entries.lock().ok()?.get(key).cloned()
    }

    pub fn put(&self, key: CacheKey, value: V) {
        let Ok(mut guard) = self.entries.lock() else {
            return;
        };
        if guard.len() >= CACHE_LIMIT {
            guard.clear();
        }
        guard.insert(key, value);
    }
}

pub type EnvLookup = Arc<dyn Fn(&str) -> Option<String> + Send + Sync>;

#[derive(Clone)]
pub struct CloudEndpoints {
    pub ibm_iam: String,
    pub azure_authority: String,
    pub google_token_uri: String,
    pub google_metadata_base: String,
    pub azure_imds_base: String,
    pub aws_imds_base: String,
}

impl Default for CloudEndpoints {
    fn default() -> Self {
        Self {
            ibm_iam: ibm::IBM_IAM_ENDPOINT.to_owned(),
            azure_authority: azure::AZURE_PUBLIC_AUTHORITY.to_owned(),
            google_token_uri: google::GOOGLE_TOKEN_URI.to_owned(),
            google_metadata_base: google::GOOGLE_METADATA_BASE.to_owned(),
            azure_imds_base: azure::AZURE_IMDS_BASE.to_owned(),
            aws_imds_base: sigv4::AWS_IMDS_BASE.to_owned(),
        }
    }
}

pub struct CloudSource {
    pub(crate) env: EnvLookup,
    pub(crate) public_client: EgressClient,
    pub(crate) metadata_client: EgressClient,
    pub(crate) endpoints: CloudEndpoints,
    pub(crate) google_tokens: TokenCache<CachedToken>,
    pub(crate) azure_tokens: TokenCache<CachedToken>,
    pub(crate) ibm_tokens: TokenCache<CachedToken>,
    pub(crate) aws_creds: TokenCache<(sigv4::AwsCredentials, SystemTime)>,
}

impl CloudSource {
    pub fn new(
        policy: &Policy,
        metadata_policy: &Policy,
        env: EnvLookup,
        endpoints: CloudEndpoints,
    ) -> Result<Self, CloudAuthError> {
        let public_client = policy
            .build_client(
                &FingerprintConfig::default(),
                None,
                &[],
                Some(CLOUD_AUTH_TIMEOUT),
            )
            .map_err(|_| CloudAuthError::Unavailable)?;
        let metadata_client = metadata_policy
            .build_client(
                &FingerprintConfig::default(),
                None,
                &[],
                Some(CLOUD_AUTH_TIMEOUT),
            )
            .map_err(|_| CloudAuthError::Unavailable)?;
        Ok(Self {
            env,
            public_client,
            metadata_client,
            endpoints,
            google_tokens: TokenCache::default(),
            azure_tokens: TokenCache::default(),
            ibm_tokens: TokenCache::default(),
            aws_creds: TokenCache::default(),
        })
    }

    pub fn standard(policy: &Policy) -> Result<Self, CloudAuthError> {
        let mut metadata_policy = policy.clone();
        if let Ok(link_local) = "169.254.169.254/32".parse() {
            metadata_policy.allowed_networks.push(link_local);
        }
        metadata_policy
            .plain_http_hosts
            .push("169.254.169.254".to_owned());
        metadata_policy
            .plain_http_hosts
            .push("metadata.google.internal".to_owned());
        Self::new(
            policy,
            &metadata_policy,
            Arc::new(|key| std::env::var(key).ok()),
            CloudEndpoints::default(),
        )
    }

    pub(crate) fn env_var(&self, key: &str) -> Option<String> {
        (self.env)(key).filter(|val| !val.is_empty())
    }
}

pub fn cache_key(parts: &[&[u8]]) -> CacheKey {
    let mut hasher = Sha256::new();
    for part in parts {
        hasher.update(part);
        hasher.update([0u8]);
    }
    hasher.finalize().into()
}

pub fn printable(value: &str, min_len: usize, max_len: usize) -> bool {
    let len = value.len();
    len >= min_len && len <= max_len && value.bytes().all(|b| (33..=126).contains(&b))
}

pub fn classify_exchange_status(status: u16) -> CloudAuthError {
    if (400..500).contains(&status) && status != 408 && status != 429 {
        CloudAuthError::Rejected
    } else {
        CloudAuthError::Unavailable
    }
}
