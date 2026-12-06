use std::collections::HashSet;
use std::sync::OnceLock;

use chrono::{DateTime, SubsecRound, Utc};
use olp_domain::ids::valid_plugin_digest;
use olp_platform::signing::{self, Keyring};
use serde::{Deserialize, Serialize};
use sha2::{Digest, Sha256};

use crate::errors::PluginError;
use crate::http::canonical_origin;

pub const API_VERSION: &str = "openllmproxy.dev/plugin-index/v1";
pub const MAX_BYTES: usize = 1 << 20;

const EMBEDDED_DOCUMENT: &[u8] = include_bytes!("index.json");
const EMBEDDED_SIGNATURE: &[u8] = include_bytes!("index.json.sig");

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct PluginIndex {
    pub api_version: String,
    pub published_at: DateTime<Utc>,
    pub plugins: Vec<IndexPlugin>,
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct IndexPlugin {
    pub name: String,
    pub description: String,
    pub maintainer: String,
    pub documentation_url: String,
    pub repository: String,
    pub path: String,
    pub releases: Vec<IndexRelease>,
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct IndexRelease {
    pub version: String,
    pub digest: String,
    pub abi_version: i32,
    pub size_bytes: i64,
    pub origins: Vec<String>,
    pub profiles: Vec<String>,
    pub commit: String,
    pub reviewed_at: DateTime<Utc>,
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct SignedIndex {
    pub index: PluginIndex,
    pub sha256: String,
    pub key_id: String,
}

impl PluginIndex {
    pub fn validate(&self) -> Result<(), PluginError> {
        if self.api_version != API_VERSION {
            return Err(PluginError::Index(
                "the plugin index needs its format version and a publication time".to_owned(),
            ));
        }
        let mut seen_names = HashSet::with_capacity(self.plugins.len());
        let mut seen_digests = HashSet::new();
        for plugin in &self.plugins {
            validate_plugin(
                plugin,
                self.published_at,
                &mut seen_names,
                &mut seen_digests,
            )?;
        }
        Ok(())
    }

    pub fn find_release(&self, digest: &str) -> Option<(&IndexPlugin, &IndexRelease)> {
        self.plugins.iter().find_map(|plugin| {
            plugin
                .releases
                .iter()
                .find(|release| release.digest == digest)
                .map(|release| (plugin, release))
        })
    }
}

fn validate_plugin<'a>(
    plugin: &'a IndexPlugin,
    published_at: DateTime<Utc>,
    seen_names: &mut HashSet<&'a str>,
    seen_digests: &mut HashSet<&'a str>,
) -> Result<(), PluginError> {
    if !valid_plugin_name(&plugin.name)
        || !seen_names.insert(plugin.name.as_str())
        || plugin.description.is_empty()
        || plugin.maintainer.is_empty()
        || plugin.path.is_empty()
        || plugin.path.contains("..")
    {
        return Err(PluginError::Index(format!(
            "plugin {:?} is malformed or repeated",
            plugin.name
        )));
    }
    for link in [&plugin.documentation_url, &plugin.repository] {
        if !is_https_url(link) {
            return Err(PluginError::Index(format!(
                "plugin {} needs HTTPS documentation and repository URLs",
                plugin.name
            )));
        }
    }
    if plugin.releases.is_empty() {
        return Err(PluginError::Index(format!(
            "plugin {} has no reviewed release",
            plugin.name
        )));
    }
    for release in &plugin.releases {
        if !valid_version(&release.version)
            || !valid_plugin_digest(&release.digest)
            || !seen_digests.insert(release.digest.as_str())
            || release.abi_version < 1
            || release.size_bytes < 1
            || !valid_commit_hex(&release.commit)
            || release.reviewed_at > published_at
        {
            return Err(PluginError::Index(format!(
                "plugin {} release {:?} is malformed or repeats a digest",
                plugin.name, release.version
            )));
        }
        if release.origins.is_empty() || release.profiles.is_empty() {
            return Err(PluginError::Index(format!(
                "plugin {} release {} declares no origins or profiles",
                plugin.name, release.version
            )));
        }
    }
    Ok(())
}

pub fn decode(document: &[u8]) -> Result<PluginIndex, PluginError> {
    signing::decode_document(document, "the plugin index", API_VERSION, MAX_BYTES)
        .map_err(|err| PluginError::Index(err.to_string()))
}

pub fn encode(index: &PluginIndex) -> Result<Vec<u8>, PluginError> {
    let mut normalized = index.clone();
    normalized.published_at = index.published_at.trunc_subsecs(0);
    for plugin in &mut normalized.plugins {
        for release in &mut plugin.releases {
            release.origins.sort();
            release.origins.dedup();
            release.profiles.sort();
            release.profiles.dedup();
            release.reviewed_at = release.reviewed_at.trunc_subsecs(0);
        }
        plugin
            .releases
            .sort_by_key(|a| std::cmp::Reverse(a.reviewed_at));
    }
    normalized.plugins.sort_by(|a, b| a.name.cmp(&b.name));
    signing::encode_document(&normalized).map_err(|err| PluginError::Index(err.to_string()))
}

pub fn format(document: &[u8]) -> Result<Vec<u8>, PluginError> {
    let index = decode(document)?;
    index.validate()?;
    encode(&index)
}

pub fn load(document: &[u8], signature: &[u8], keys: &Keyring) -> Result<SignedIndex, PluginError> {
    let key_id = keys
        .verify(document, signature)
        .map_err(|err| PluginError::Index(format!("plugin index signature: {err}")))?;
    let index = decode(document)?;
    index
        .validate()
        .map_err(|err| PluginError::Index(format!("plugin index: {err}")))?;
    let digest = Sha256::digest(document);
    Ok(SignedIndex {
        index,
        sha256: hex::encode(digest),
        key_id,
    })
}

pub fn embedded() -> Result<&'static SignedIndex, PluginError> {
    static EMBEDDED: OnceLock<Result<SignedIndex, String>> = OnceLock::new();
    let result = EMBEDDED.get_or_init(|| {
        let keys = signing::trusted().map_err(|err| err.to_string())?;
        load(EMBEDDED_DOCUMENT, EMBEDDED_SIGNATURE, keys).map_err(|err| err.to_string())
    });
    match result {
        Ok(signed) => Ok(signed),
        Err(message) => Err(PluginError::Index(message.clone())),
    }
}

fn valid_plugin_name(value: &str) -> bool {
    let bytes = value.as_bytes();
    (1..=64).contains(&bytes.len())
        && bytes[0].is_ascii_lowercase()
        && bytes[1..]
            .iter()
            .all(|&b| b.is_ascii_lowercase() || b.is_ascii_digit() || b == b'-')
}

fn valid_version(value: &str) -> bool {
    let bytes = value.as_bytes();
    (1..=64).contains(&bytes.len())
        && bytes[0].is_ascii_alphanumeric()
        && bytes[1..]
            .iter()
            .all(|&b| b.is_ascii_alphanumeric() || matches!(b, b'.' | b'+' | b'-'))
}

fn valid_commit_hex(value: &str) -> bool {
    value.len() == 40
        && value
            .bytes()
            .all(|b| matches!(b, b'0'..=b'9' | b'a'..=b'f'))
}

fn is_https_url(value: &str) -> bool {
    value.starts_with("https://") && canonical_origin(value).is_some()
}
