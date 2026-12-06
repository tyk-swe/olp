use std::collections::BTreeMap;
use std::fmt;

use base64::Engine;
use base64::engine::general_purpose::URL_SAFE_NO_PAD;
use chrono::{DateTime, Utc};
use jsonwebtoken::Algorithm;
use olp_domain::oif::{Document, Kind, Limits, parse_json};

use super::config::{Config, MAX_TOKEN_BYTES, Mapping, WorkloadError, unique_strings};
use super::jwk::{KeyFamily, ParsedJwk};

const MAX_DATE_SECONDS: i64 = 1_i64 << 53;

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct Token {
    raw: String,
    issuer: String,
    kid: String,
    algorithm: String,
    expires: i64,
    issued: i64,
    not_before: i64,
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct Identity {
    pub subject: String,
    pub mapping: Mapping,
    pub end_user: String,
    pub expires_at: DateTime<Utc>,
}

#[derive(Clone, PartialEq, Eq)]
pub struct UserAssertion {
    raw: String,
    expires: DateTime<Utc>,
}

impl UserAssertion {
    pub fn token(&self) -> &str {
        &self.raw
    }

    pub const fn expires_at(&self) -> DateTime<Utc> {
        self.expires
    }
}

impl fmt::Display for UserAssertion {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        f.write_str("[redacted user assertion]")
    }
}

impl fmt::Debug for UserAssertion {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        f.write_str("[redacted user assertion]")
    }
}

impl Token {
    pub fn parse(raw: &str) -> Result<Self, WorkloadError> {
        if raw.len() > MAX_TOKEN_BYTES || raw.bytes().filter(|&b| b == b'.').count() != 2 {
            return Err(WorkloadError::Token);
        }
        let mut parts = raw.split('.');
        let (Some(header_b64), Some(claims_b64), Some(_sig), None) =
            (parts.next(), parts.next(), parts.next(), parts.next())
        else {
            return Err(WorkloadError::Token);
        };
        let header_bytes = URL_SAFE_NO_PAD
            .decode(header_b64.as_bytes())
            .map_err(|_| WorkloadError::Token)?;
        if header_bytes.len() > 4096 {
            return Err(WorkloadError::Token);
        }
        let header_doc = parse_json(
            &header_bytes,
            Limits {
                max_bytes: 4096,
                max_depth: 8,
                max_nodes: 64,
            },
        )
        .map_err(|_| WorkloadError::Token)?;
        let kid = string_claim(&header_doc, "/kid").ok_or(WorkloadError::Token)?;
        if kid.len() > 128 {
            return Err(WorkloadError::Token);
        }
        let algorithm = string_claim(&header_doc, "/alg").ok_or(WorkloadError::Token)?;
        let claims_doc = decode_claims(claims_b64)?;
        let issuer = string_claim(&claims_doc, "/iss").ok_or(WorkloadError::Token)?;
        if issuer.len() > 2048 {
            return Err(WorkloadError::Token);
        }
        let expires = date_claim(&claims_doc, "/exp").ok_or(WorkloadError::Token)?;
        let iat = date_claim(&claims_doc, "/iat").ok_or(WorkloadError::Token)?;
        let not_before = if claims_doc.lookup("/nbf").is_some() {
            date_claim(&claims_doc, "/nbf").ok_or(WorkloadError::Token)?
        } else {
            0
        };
        Ok(Self {
            raw: raw.to_owned(),
            issuer,
            kid,
            algorithm,
            expires,
            issued: iat,
            not_before,
        })
    }

    pub fn issuer(&self) -> &str {
        &self.issuer
    }

    pub fn key_id(&self) -> &str {
        &self.kid
    }

    pub fn allowed(&self, cfg: &Config, now: DateTime<Utc>) -> bool {
        let now_sec = now.timestamp();
        if self.expires <= now_sec
            || self.issued > now_sec
            || self.expires <= self.issued
            || self.expires - self.issued > cfg.max_lifetime_seconds
            || self.not_before > now_sec
            || self.not_before >= self.expires
        {
            return false;
        }
        cfg.enabled
            && self.issuer == cfg.issuer
            && cfg.algorithms.iter().any(|a| a == &self.algorithm)
            && !cfg.disabled_key_ids.iter().any(|k| k == &self.kid)
    }

    pub fn verify(
        &self,
        cfg: &Config,
        keys: &BTreeMap<String, ParsedJwk>,
        now: DateTime<Utc>,
    ) -> Result<Identity, WorkloadError> {
        if !cfg.enabled
            || self.issuer != cfg.issuer
            || !cfg.algorithms.iter().any(|a| a == &self.algorithm)
            || cfg.disabled_key_ids.iter().any(|k| k == &self.kid)
        {
            return Err(WorkloadError::Token);
        }
        let key = keys.get(&self.kid).ok_or(WorkloadError::Token)?;
        if key.alg.as_deref().is_some_and(|a| a != self.algorithm) {
            return Err(WorkloadError::Token);
        }
        let (alg, expected_family) = jwt_algorithm(&self.algorithm)?;
        if key.family != expected_family {
            return Err(WorkloadError::Token);
        }
        let (signing_input, sig_b64) = self.raw.rsplit_once('.').ok_or(WorkloadError::Token)?;
        let valid_sig =
            jsonwebtoken::crypto::verify(sig_b64, signing_input.as_bytes(), &key.decoding_key, alg)
                .map_err(|_| WorkloadError::Token)?;
        if !valid_sig {
            return Err(WorkloadError::Token);
        }
        let claims_b64 = signing_input
            .split_once('.')
            .map(|(_, c)| c)
            .ok_or(WorkloadError::Token)?;
        let doc = decode_claims(claims_b64)?;
        verify_claims(&doc, cfg, now)
    }

    pub fn entra_user(
        &self,
        issuer: &str,
        audience: &str,
        now: DateTime<Utc>,
    ) -> Result<UserAssertion, WorkloadError> {
        let expires = DateTime::from_timestamp(self.expires, 0).ok_or(WorkloadError::Token)?;
        if self.issuer != issuer || expires <= now {
            return Err(WorkloadError::Token);
        }
        let mut parts = self.raw.split('.');
        let (_, Some(claims_b64), _, None) =
            (parts.next(), parts.next(), parts.next(), parts.next())
        else {
            return Err(WorkloadError::Token);
        };
        let doc = decode_claims(claims_b64)?;
        let actual_aud = string_claim(&doc, "/aud").ok_or(WorkloadError::Token)?;
        let scopes = string_claim(&doc, "/scp").ok_or(WorkloadError::Token)?;
        if actual_aud != audience
            || scopes.len() > 4096
            || scopes.split_whitespace().next().is_none()
        {
            return Err(WorkloadError::Token);
        }
        if doc.lookup("/idtyp").is_some() {
            let kind = string_claim(&doc, "/idtyp").ok_or(WorkloadError::Token)?;
            if kind != "user" {
                return Err(WorkloadError::Token);
            }
        }
        Ok(UserAssertion {
            raw: self.raw.clone(),
            expires,
        })
    }
}

fn verify_claims(
    doc: &Document,
    cfg: &Config,
    now: DateTime<Utc>,
) -> Result<Identity, WorkloadError> {
    let issuer = string_claim(doc, "/iss").unwrap_or_default();
    let subject = string_claim(doc, "/sub").ok_or(WorkloadError::Token)?;
    if subject.len() > 1024 || issuer != cfg.issuer {
        return Err(WorkloadError::Token);
    }
    let now_sec = now.timestamp();
    let exp = date_claim(doc, "/exp").ok_or(WorkloadError::Token)?;
    let iat = date_claim(doc, "/iat").ok_or(WorkloadError::Token)?;
    if iat > now_sec || exp <= now_sec || exp <= iat || exp - iat > cfg.max_lifetime_seconds {
        return Err(WorkloadError::Token);
    }
    if doc.lookup("/nbf").is_some() {
        let nbf = date_claim(doc, "/nbf").ok_or(WorkloadError::Token)?;
        if nbf > now_sec || nbf >= exp {
            return Err(WorkloadError::Token);
        }
    }
    let audiences = parse_audiences(doc)?;
    if !unique_strings(&audiences, 1, 32, 256)
        || !audiences
            .iter()
            .any(|a| cfg.audiences.iter().any(|allowed| allowed == a))
    {
        return Err(WorkloadError::Token);
    }
    let expires_at = DateTime::from_timestamp(exp, 0).ok_or(WorkloadError::Token)?;
    for mapping in &cfg.mappings {
        let matches = mapping
            .match_claims
            .iter()
            .all(|(ptr, expected)| string_claim(doc, ptr).as_deref() == Some(expected.as_str()));
        if !matches {
            continue;
        }
        let end_user = match mapping.end_user_claim.as_deref() {
            Some(ptr) => string_claim(doc, ptr).ok_or(WorkloadError::Token)?,
            None => String::new(),
        };
        return Ok(Identity {
            subject,
            mapping: mapping.clone(),
            end_user,
            expires_at,
        });
    }
    Err(WorkloadError::Token)
}

fn parse_audiences(doc: &Document) -> Result<Vec<String>, WorkloadError> {
    let aud = doc.lookup("/aud").ok_or(WorkloadError::Token)?;
    if let Some(single) = aud.text() {
        return Ok(vec![single]);
    }
    serde_json::from_str::<Vec<String>>(aud.raw()).map_err(|_| WorkloadError::Token)
}

fn decode_claims(encoded: &str) -> Result<Document, WorkloadError> {
    let data = URL_SAFE_NO_PAD
        .decode(encoded.as_bytes())
        .map_err(|_| WorkloadError::Token)?;
    parse_json(
        &data,
        Limits {
            max_bytes: MAX_TOKEN_BYTES,
            max_depth: 32,
            max_nodes: 4096,
        },
    )
    .map_err(|_| WorkloadError::Token)
}

fn string_claim(doc: &Document, pointer: &str) -> Option<String> {
    let value = doc.lookup(pointer)?;
    let text = value.text()?;
    (!text.is_empty()).then_some(text)
}

fn date_claim(doc: &Document, pointer: &str) -> Option<i64> {
    let value = doc.lookup(pointer)?;
    if value.kind() != Kind::Number {
        return None;
    }
    let sec = value.raw().parse::<i64>().ok()?;
    (sec > 0 && sec < MAX_DATE_SECONDS).then_some(sec)
}

fn jwt_algorithm(name: &str) -> Result<(Algorithm, KeyFamily), WorkloadError> {
    match name {
        "RS256" => Ok((Algorithm::RS256, KeyFamily::Rsa)),
        "ES256" => Ok((Algorithm::ES256, KeyFamily::EcP256)),
        "EdDSA" => Ok((Algorithm::EdDSA, KeyFamily::Ed25519)),
        _ => Err(WorkloadError::Token),
    }
}
