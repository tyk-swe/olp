use std::collections::HashSet;

use olp_domain::oif::decode_strict;

use crate::abi::{GRANT_INPUT_SECRET, Manifest, Profile};
use crate::errors::{CODE_DIALECT_UNKNOWN, CODE_MANIFEST_INVALID, PluginError};
use crate::http::canonical_origin;

pub const MAX_MANIFEST_BYTES: usize = 64 << 10;

pub const PLUGIN_DIALECTS: &[&str] = &[
    "openai-chat",
    "openai-responses",
    "anthropic-messages",
    "gemini-generate-content",
];

pub fn decode_manifest(raw: &[u8]) -> Result<Manifest, PluginError> {
    if raw.len() > MAX_MANIFEST_BYTES {
        return Err(invalid_manifest("manifest", "The manifest exceeds 64 KiB."));
    }
    let manifest: Manifest = decode_strict(raw).map_err(|err| {
        invalid_manifest(
            "manifest",
            format!("The manifest is not one this OLP understands: {err}."),
        )
    })?;
    validate_manifest(&manifest)?;
    Ok(manifest)
}

pub fn validate_manifest(manifest: &Manifest) -> Result<(), PluginError> {
    if !valid_identifier(&manifest.name) {
        return Err(invalid_manifest(
            "manifest.name",
            "Name the plugin with 1-64 lowercase letters, digits and hyphens, starting and ending with a letter or digit.",
        ));
    }
    if !valid_version_label(&manifest.version) {
        return Err(invalid_manifest(
            "manifest.version",
            "Label the version with 1-64 letters, digits, dots, hyphens, underscores and plus signs.",
        ));
    }
    if !display_text(&manifest.description, 0, 500) {
        return Err(invalid_manifest(
            "manifest.description",
            "Describe the plugin in at most 500 characters, without control characters.",
        ));
    }
    if manifest.origins.len() > 16 {
        return Err(invalid_manifest(
            "manifest.origins",
            "Declare at most 16 origins.",
        ));
    }
    let mut seen_origins = HashSet::with_capacity(manifest.origins.len());
    for (idx, origin) in manifest.origins.iter().enumerate() {
        let field = format!("manifest.origins[{idx}]");
        if !valid_origin(origin) {
            return Err(invalid_manifest(
                field,
                "Declare an http or https origin in canonical form, such as https://api.example.com: lowercase, without a path, credentials or default port.",
            ));
        }
        if !seen_origins.insert(origin.as_str()) {
            return Err(invalid_manifest(field, "Declare each origin once."));
        }
    }
    if manifest.profiles.is_empty()
        && !manifest.capabilities.guardrail
        && !manifest.capabilities.route_predicate
    {
        return Err(invalid_manifest(
            "manifest.profiles",
            "Declare 1-16 profiles, or declare guardrail or route_predicate capability.",
        ));
    }
    if manifest.profiles.len() > 16 {
        return Err(invalid_manifest(
            "manifest.profiles",
            "Declare at most 16 profiles.",
        ));
    }
    let mut seen_profiles = HashSet::with_capacity(manifest.profiles.len());
    for (idx, profile) in manifest.profiles.iter().enumerate() {
        validate_profile(manifest, idx, profile, &mut seen_profiles)?;
    }
    Ok(())
}

fn validate_profile<'a>(
    manifest: &Manifest,
    idx: usize,
    profile: &'a Profile,
    seen_ids: &mut HashSet<&'a str>,
) -> Result<(), PluginError> {
    let field = format!("manifest.profiles[{idx}]");
    if !valid_identifier(&profile.id) {
        return Err(invalid_manifest(
            format!("{field}.id"),
            "Identify the profile with 1-64 lowercase letters, digits and hyphens, starting and ending with a letter or digit.",
        ));
    }
    if !seen_ids.insert(profile.id.as_str()) {
        return Err(invalid_manifest(
            format!("{field}.id"),
            "Use each profile ID once.",
        ));
    }
    if !display_text(&profile.label, 1, 100) {
        return Err(invalid_manifest(
            format!("{field}.label"),
            "Label the profile with 1-100 characters, without control characters.",
        ));
    }
    if profile.dialect.is_empty() {
        return Err(invalid_manifest(
            format!("{field}.dialect"),
            "Name the built-in dialect the profile serves.",
        ));
    }
    if !PLUGIN_DIALECTS.contains(&profile.dialect.as_str()) {
        return Err(PluginError::refuse_field(
            CODE_DIALECT_UNKNOWN,
            format!("{field}.dialect"),
            format!(
                "Plugin profiles can't serve a dialect named {:?}. A plugin names one of the built-in dialects {}, whose traffic is HTTP and SSE, and never defines one.",
                profile.dialect,
                PLUGIN_DIALECTS.join(", ")
            ),
        ));
    }
    if let Some(grant) = &profile.grant
        && !grant.input.is_empty()
        && grant.input != GRANT_INPUT_SECRET
    {
        return Err(invalid_manifest(
            format!("{field}.grant.input"),
            "Declare the grant input as \"secret\", or leave it out for a callback URL or code.",
        ));
    }
    let Some(address_origin) = canonical_origin(&profile.hosting.address) else {
        return Err(invalid_manifest(
            format!("{field}.hosting.address"),
            "Declare an absolute http or https address.",
        ));
    };
    if !manifest
        .origins
        .iter()
        .any(|origin| origin == &address_origin)
    {
        return Err(invalid_manifest(
            format!("{field}.hosting.address"),
            "Declare the address at one of the plugin's origins, in the same form.",
        ));
    }
    Ok(())
}

pub fn valid_origin(origin: &str) -> bool {
    if origin.contains(['/', '?', '#']) && origin.matches('/').count() > 2 {
        return false;
    }
    canonical_origin(origin).is_some_and(|norm| norm == origin)
}

fn invalid_manifest(field: impl Into<String>, detail: impl Into<String>) -> PluginError {
    PluginError::refuse_field(CODE_MANIFEST_INVALID, field, detail)
}

fn valid_identifier(value: &str) -> bool {
    let bytes = value.as_bytes();
    if bytes.is_empty() || bytes.len() > 64 {
        return false;
    }
    let valid_edge = |b: u8| b.is_ascii_lowercase() || b.is_ascii_digit();
    valid_edge(bytes[0])
        && valid_edge(bytes[bytes.len() - 1])
        && bytes
            .iter()
            .all(|&b| b.is_ascii_lowercase() || b.is_ascii_digit() || b == b'-')
}

fn valid_version_label(value: &str) -> bool {
    let bytes = value.as_bytes();
    if bytes.is_empty() || bytes.len() > 64 {
        return false;
    }
    bytes[0].is_ascii_alphanumeric()
        && bytes
            .iter()
            .all(|&b| b.is_ascii_alphanumeric() || matches!(b, b'.' | b'+' | b'_' | b'-'))
}

fn display_text(text: &str, min_len: usize, max_len: usize) -> bool {
    let count = text.chars().count();
    count >= min_len
        && count <= max_len
        && text.trim() == text
        && !text.chars().any(char::is_control)
}
