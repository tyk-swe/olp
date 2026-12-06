use std::collections::HashMap;

use hmac::{Hmac, KeyInit, Mac};
use http::HeaderMap;
use http::header::{HeaderName, HeaderValue};
use sha2::Sha256;

use super::policy::EgressError;
use crate::httpwire::{JsonLimits, validate_unique_json};

pub const SIGNATURE_HEADER: &str = "X-OLP-Signature";

type HmacSha256 = Hmac<Sha256>;

pub fn apply_credential_headers(
    headers: &mut HeaderMap,
    configured_names: &[&str],
    credential_json: &[u8],
) -> Result<(), EgressError> {
    validate_unique_json(credential_json, JsonLimits::with_max_bytes(256 << 10)).map_err(|_| {
        EgressError::Credential("Credential must be a JSON object of header values.".to_owned())
    })?;
    let parsed: HashMap<String, serde_json::Value> = serde_json::from_slice(credential_json)
        .map_err(|_| {
            EgressError::Credential("Credential must be a JSON object of header values.".to_owned())
        })?;

    if parsed.is_empty() || parsed.len() != configured_names.len() {
        return Err(EgressError::Credential(
            "Credential headers must exactly match the configured names.".to_owned(),
        ));
    }

    let mut normalized: HashMap<HeaderName, HeaderValue> = HashMap::with_capacity(parsed.len());
    for (raw_name, raw_val) in parsed {
        let Some(text) = raw_val.as_str() else {
            return Err(EgressError::Credential(
                "Credential header values must be strings.".to_owned(),
            ));
        };
        if text.contains(['\r', '\n', '\0']) {
            return Err(EgressError::Credential(
                "Credential header values must be strings.".to_owned(),
            ));
        }
        let header_name = HeaderName::from_bytes(raw_name.as_bytes()).map_err(|_| {
            EgressError::Credential(
                "Credential headers must exactly match the configured names.".to_owned(),
            )
        })?;
        let header_value = HeaderValue::from_str(text).map_err(|_| {
            EgressError::Credential("Credential header values must be strings.".to_owned())
        })?;
        if normalized.insert(header_name, header_value).is_some() {
            return Err(EgressError::Credential(
                "Credential header names must be unique.".to_owned(),
            ));
        }
    }

    for name in normalized.keys() {
        let matched = configured_names
            .iter()
            .any(|configured| configured.eq_ignore_ascii_case(name.as_str()));
        if !matched {
            return Err(EgressError::Credential(
                "Credential headers must exactly match the configured names.".to_owned(),
            ));
        }
    }

    for (name, value) in normalized {
        headers.insert(name, value);
    }
    Ok(())
}

pub fn sign_body(headers: &mut HeaderMap, secret: &[u8], body: &[u8]) {
    if let Ok(mut mac) = HmacSha256::new_from_slice(secret) {
        mac.update(body);
        let signature = format!("sha256={}", hex::encode(mac.finalize().into_bytes()));
        if let Ok(value) = HeaderValue::from_str(&signature) {
            headers.insert(HeaderName::from_static("x-olp-signature"), value);
        }
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn applies_exact_case_insensitive_credential_headers_and_signs_body() {
        let mut headers = HeaderMap::new();
        let cred = br#"{"x-api-key":"secret-value","X-Org-Id":"org-1"}"#;
        assert!(apply_credential_headers(&mut headers, &["X-Api-Key", "x-org-id"], cred).is_ok());
        assert_eq!(
            headers.get("x-api-key").and_then(|v| v.to_str().ok()),
            Some("secret-value")
        );

        let dup_case = br#"{"x-api-key":"a","X-API-KEY":"b"}"#;
        assert!(
            apply_credential_headers(&mut headers, &["x-api-key", "x-other"], dup_case).is_err()
        );

        let null_val = br#"{"x-api-key":null}"#;
        assert!(apply_credential_headers(&mut headers, &["x-api-key"], null_val).is_err());

        sign_body(&mut headers, b"signing-secret", b"payload");
        let sig = headers
            .get("x-olp-signature")
            .and_then(|v| v.to_str().ok())
            .unwrap_or("");
        assert!(sig.starts_with("sha256="));
        assert_eq!(sig.len(), 7 + 64);
    }
}
