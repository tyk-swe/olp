use std::collections::BTreeMap;
use std::fmt;

use base64::Engine;
use base64::engine::general_purpose::URL_SAFE_NO_PAD;
use jsonwebtoken::DecodingKey;
use olp_domain::oif::{Limits, parse_json};
use p256::ecdsa::VerifyingKey as P256VerifyingKey;
use rsa::BoxedUint;
use rsa::PublicKey as RsaPublicKey;
use serde::Deserialize;

use super::config::{SUPPORTED_ALGORITHMS, WorkloadError};

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum KeyFamily {
    Rsa,
    EcP256,
    Ed25519,
}

#[derive(Clone)]
pub struct ParsedJwk {
    pub kid: String,
    pub alg: Option<String>,
    pub family: KeyFamily,
    pub decoding_key: DecodingKey,
}

impl fmt::Debug for ParsedJwk {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        f.debug_struct("ParsedJwk")
            .field("kid", &self.kid)
            .field("alg", &self.alg)
            .field("family", &self.family)
            .finish_non_exhaustive()
    }
}

#[derive(Deserialize)]
struct RawJwks {
    keys: Vec<RawJwk>,
}

#[derive(Deserialize)]
struct RawJwk {
    #[serde(default)]
    kty: String,
    #[serde(default)]
    kid: String,
    #[serde(default, rename = "use")]
    key_use: String,
    #[serde(default)]
    alg: String,
    #[serde(default)]
    crv: String,
    #[serde(default)]
    n: String,
    #[serde(default)]
    e: String,
    #[serde(default)]
    x: String,
    #[serde(default)]
    y: String,
    #[serde(default)]
    d: Option<serde_json::Value>,
    #[serde(default)]
    p: Option<serde_json::Value>,
    #[serde(default)]
    q: Option<serde_json::Value>,
    #[serde(default)]
    dp: Option<serde_json::Value>,
    #[serde(default)]
    dq: Option<serde_json::Value>,
    #[serde(default)]
    qi: Option<serde_json::Value>,
    #[serde(default)]
    oth: Option<serde_json::Value>,
}

pub fn parse_keys(data: &[u8]) -> Result<BTreeMap<String, ParsedJwk>, WorkloadError> {
    parse_json(
        data,
        Limits {
            max_bytes: 1 << 20,
            max_depth: 16,
            max_nodes: 2048,
        },
    )
    .map_err(|_| WorkloadError::Keys)?;
    let set: RawJwks = serde_json::from_slice(data).map_err(|_| WorkloadError::Keys)?;
    if set.keys.is_empty() || set.keys.len() > 64 {
        return Err(WorkloadError::Keys);
    }
    let mut keys = BTreeMap::new();
    for raw in set.keys {
        let parsed = parse_single_jwk(&raw)?;
        if keys.contains_key(&parsed.kid) {
            return Err(WorkloadError::Keys);
        }
        keys.insert(parsed.kid.clone(), parsed);
    }
    Ok(keys)
}

fn parse_single_jwk(raw: &RawJwk) -> Result<ParsedJwk, WorkloadError> {
    if raw.kid.is_empty()
        || raw.kid.len() > 128
        || (!raw.key_use.is_empty() && raw.key_use != "sig")
        || raw.d.is_some()
        || raw.p.is_some()
        || raw.q.is_some()
        || raw.dp.is_some()
        || raw.dq.is_some()
        || raw.qi.is_some()
        || raw.oth.is_some()
    {
        return Err(WorkloadError::Keys);
    }
    if !raw.alg.is_empty() && !SUPPORTED_ALGORITHMS.contains(&raw.alg.as_str()) {
        return Err(WorkloadError::Keys);
    }
    let (family, decoding_key) = match raw.kty.as_str() {
        "RSA" => parse_rsa_jwk(&raw.n, &raw.e)?,
        "EC" => parse_ec_jwk(&raw.crv, &raw.x, &raw.y)?,
        "OKP" => parse_okp_jwk(&raw.crv, &raw.x)?,
        _ => return Err(WorkloadError::Keys),
    };
    Ok(ParsedJwk {
        kid: raw.kid.clone(),
        alg: (!raw.alg.is_empty()).then(|| raw.alg.clone()),
        family,
        decoding_key,
    })
}

fn parse_rsa_jwk(n_b64: &str, e_b64: &str) -> Result<(KeyFamily, DecodingKey), WorkloadError> {
    let n_bytes = URL_SAFE_NO_PAD
        .decode(n_b64.as_bytes())
        .map_err(|_| WorkloadError::Keys)?;
    let e_bytes = URL_SAFE_NO_PAD
        .decode(e_b64.as_bytes())
        .map_err(|_| WorkloadError::Keys)?;
    let bit_len = big_endian_bit_len(&n_bytes);
    if !(2048..=8192).contains(&bit_len) || e_bytes.is_empty() {
        return Err(WorkloadError::Keys);
    }
    let n_bits = u32::try_from(n_bytes.len().saturating_mul(8))
        .map_err(|_| WorkloadError::Keys)?
        .max(64);
    let e_bits = u32::try_from(e_bytes.len().saturating_mul(8))
        .map_err(|_| WorkloadError::Keys)?
        .max(64);
    let n = BoxedUint::from_be_slice(&n_bytes, n_bits).map_err(|_| WorkloadError::Keys)?;
    let e = BoxedUint::from_be_slice(&e_bytes, e_bits).map_err(|_| WorkloadError::Keys)?;
    let _ = RsaPublicKey::new(n, e).map_err(|_| WorkloadError::Keys)?;
    let key = DecodingKey::from_rsa_components(n_b64, e_b64).map_err(|_| WorkloadError::Keys)?;
    Ok((KeyFamily::Rsa, key))
}

fn parse_ec_jwk(
    crv: &str,
    x_b64: &str,
    y_b64: &str,
) -> Result<(KeyFamily, DecodingKey), WorkloadError> {
    if crv != "P-256" {
        return Err(WorkloadError::Keys);
    }
    let x = URL_SAFE_NO_PAD
        .decode(x_b64.as_bytes())
        .map_err(|_| WorkloadError::Keys)?;
    let y = URL_SAFE_NO_PAD
        .decode(y_b64.as_bytes())
        .map_err(|_| WorkloadError::Keys)?;
    if x.len() != 32 || y.len() != 32 {
        return Err(WorkloadError::Keys);
    }
    let mut sec1 = [0_u8; 65];
    sec1[0] = 0x04;
    sec1[1..33].copy_from_slice(&x);
    sec1[33..65].copy_from_slice(&y);
    let _ = P256VerifyingKey::from_sec1_bytes(&sec1).map_err(|_| WorkloadError::Keys)?;
    let key = DecodingKey::from_ec_components(x_b64, y_b64).map_err(|_| WorkloadError::Keys)?;
    Ok((KeyFamily::EcP256, key))
}

fn parse_okp_jwk(crv: &str, x_b64: &str) -> Result<(KeyFamily, DecodingKey), WorkloadError> {
    if crv != "Ed25519" {
        return Err(WorkloadError::Keys);
    }
    let x = URL_SAFE_NO_PAD
        .decode(x_b64.as_bytes())
        .map_err(|_| WorkloadError::Keys)?;
    if x.len() != 32 {
        return Err(WorkloadError::Keys);
    }
    let key = DecodingKey::from_ed_components(x_b64).map_err(|_| WorkloadError::Keys)?;
    Ok((KeyFamily::Ed25519, key))
}

fn big_endian_bit_len(bytes: &[u8]) -> usize {
    let Some(first_idx) = bytes.iter().position(|&b| b != 0) else {
        return 0;
    };
    let significant = &bytes[first_idx..];
    let top_bits = 8 - usize::try_from(significant[0].leading_zeros()).unwrap_or(8);
    (significant.len() - 1) * 8 + top_bits
}
