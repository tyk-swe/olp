use ciborium::Value as CborValue;
use p256::ecdsa::signature::Verifier as _;
use p256::ecdsa::{DerSignature, VerifyingKey as P256VerifyingKey};
use rsa::BoxedUint;
use rsa::PublicKey as RsaPublicKey;
use rsa::pkcs1v15::{Signature as RsaSignature, VerifyingKey as RsaVerifyingKey};
use sha2::{Digest, Sha256};
use subtle::ConstantTimeEq;

pub const COSE_ALG_ES256: i64 = -7;
pub const COSE_ALG_RS256: i64 = -257;

const FLAG_UP: u8 = 0x01;
const FLAG_UV: u8 = 0x04;
const FLAG_AT: u8 = 0x40;

pub enum CosePublicKey {
    Es256(P256VerifyingKey),
    Rs256(RsaVerifyingKey<Sha256>),
}

impl CosePublicKey {
    pub fn verify(&self, payload: &[u8], signature: &[u8]) -> Result<(), &'static str> {
        match self {
            Self::Es256(key) => {
                let sig =
                    DerSignature::from_bytes(signature).map_err(|_| "invalid ecdsa signature")?;
                key.verify(payload, &sig)
                    .map_err(|_| "ecdsa verification failed")
            }
            Self::Rs256(key) => {
                let sig = RsaSignature::try_from(signature).map_err(|_| "invalid rsa signature")?;
                key.verify(payload, &sig)
                    .map_err(|_| "rsa verification failed")
            }
        }
    }
}

pub fn extract_auth_data_from_attestation(raw: &[u8]) -> Result<Vec<u8>, &'static str> {
    let value: CborValue = ciborium::from_reader(raw).map_err(|_| "invalid attestation cbor")?;
    let CborValue::Map(entries) = value else {
        return Err("attestation must be cbor map");
    };
    for (k, v) in entries {
        if k.as_text() == Some("authData")
            && let CborValue::Bytes(bytes) = v
        {
            return Ok(bytes);
        }
    }
    Err("missing authData in attestation")
}

pub fn parse_registration_auth_data(
    auth_data: &[u8],
    rp_id: &str,
) -> Result<(Vec<u8>, Vec<u8>, u32), &'static str> {
    if auth_data.len() < 55 {
        return Err("authData too short");
    }
    let expected_rp = Sha256::digest(rp_id.as_bytes());
    if !bool::from(auth_data[..32].ct_eq(expected_rp.as_slice())) {
        return Err("rpIdHash mismatch");
    }
    let flags = auth_data[32];
    if (flags & FLAG_UP) == 0 || (flags & FLAG_UV) == 0 || (flags & FLAG_AT) == 0 {
        return Err("missing UP/UV/AT flags");
    }
    let sign_count =
        u32::from_be_bytes([auth_data[33], auth_data[34], auth_data[35], auth_data[36]]);
    let cred_len = usize::from(u16::from_be_bytes([auth_data[53], auth_data[54]]));
    let key_start = 55_usize.checked_add(cred_len).ok_or("overflow")?;
    if auth_data.len() <= key_start {
        return Err("truncated attested credential data");
    }
    let cred_id = auth_data[55..key_start].to_vec();
    let mut cursor = std::io::Cursor::new(&auth_data[key_start..]);
    let _cose_val: CborValue =
        ciborium::from_reader(&mut cursor).map_err(|_| "invalid cose key cbor")?;
    let consumed = usize::try_from(cursor.position()).map_err(|_| "invalid cbor length")?;
    let cose_bytes = auth_data[key_start..key_start + consumed].to_vec();
    Ok((cred_id, cose_bytes, sign_count))
}

pub fn verify_assertion_auth_data(auth_data: &[u8], rp_id: &str) -> Result<u32, &'static str> {
    if auth_data.len() < 37 {
        return Err("authData too short");
    }
    let expected_rp = Sha256::digest(rp_id.as_bytes());
    if !bool::from(auth_data[..32].ct_eq(expected_rp.as_slice())) {
        return Err("rpIdHash mismatch");
    }
    let flags = auth_data[32];
    if (flags & FLAG_UP) == 0 || (flags & FLAG_UV) == 0 {
        return Err("missing UP/UV flags");
    }
    Ok(u32::from_be_bytes([
        auth_data[33],
        auth_data[34],
        auth_data[35],
        auth_data[36],
    ]))
}

pub fn parse_cose_public_key(cose_bytes: &[u8]) -> Result<CosePublicKey, &'static str> {
    let value: CborValue = ciborium::from_reader(cose_bytes).map_err(|_| "invalid cose cbor")?;
    let CborValue::Map(entries) = value else {
        return Err("cose key must be map");
    };
    let kty = cbor_int(&entries, 1)?;
    let alg = cbor_int(&entries, 3)?;
    match (kty, alg) {
        (2, COSE_ALG_ES256) => {
            let crv = cbor_int(&entries, -1)?;
            if crv != 1 {
                return Err("unsupported ec curve");
            }
            let x = cbor_bytes(&entries, -2)?;
            let y = cbor_bytes(&entries, -3)?;
            if x.len() != 32 || y.len() != 32 {
                return Err("invalid p256 coordinates");
            }
            let mut uncompressed = [0_u8; 65];
            uncompressed[0] = 0x04;
            uncompressed[1..33].copy_from_slice(x);
            uncompressed[33..65].copy_from_slice(y);
            let verifying_key =
                P256VerifyingKey::from_sec1_bytes(&uncompressed).map_err(|_| "invalid p256 key")?;
            Ok(CosePublicKey::Es256(verifying_key))
        }
        (3, COSE_ALG_RS256) => {
            let n_bytes = cbor_bytes(&entries, -1)?;
            let e_bytes = cbor_bytes(&entries, -2)?;
            let n_bits = u32::try_from(n_bytes.len().saturating_mul(8))
                .map_err(|_| "invalid rsa modulus length")?
                .max(64);
            let e_bits = u32::try_from(e_bytes.len().saturating_mul(8))
                .map_err(|_| "invalid rsa exponent length")?
                .max(64);
            let n = BoxedUint::from_be_slice(n_bytes, n_bits).map_err(|_| "invalid rsa modulus")?;
            let e =
                BoxedUint::from_be_slice(e_bytes, e_bits).map_err(|_| "invalid rsa exponent")?;
            let rsa_key = RsaPublicKey::new(n, e).map_err(|_| "invalid rsa key")?;
            Ok(CosePublicKey::Rs256(RsaVerifyingKey::<Sha256>::new(
                rsa_key,
            )))
        }
        _ => Err("unsupported cose key algorithm"),
    }
}

fn cbor_int(entries: &[(CborValue, CborValue)], key: i64) -> Result<i64, &'static str> {
    for (k, v) in entries {
        if k.as_integer().and_then(|i| i64::try_from(i).ok()) == Some(key) {
            return v
                .as_integer()
                .and_then(|i| i64::try_from(i).ok())
                .ok_or("expected cbor integer");
        }
    }
    Err("missing cbor integer field")
}

fn cbor_bytes(entries: &[(CborValue, CborValue)], key: i64) -> Result<&[u8], &'static str> {
    for (k, v) in entries {
        if k.as_integer().and_then(|i| i64::try_from(i).ok()) == Some(key)
            && let CborValue::Bytes(bytes) = v
        {
            return Ok(bytes.as_slice());
        }
    }
    Err("missing cbor bytes field")
}
