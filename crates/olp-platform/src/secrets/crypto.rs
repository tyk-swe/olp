use std::collections::HashMap;
use std::fmt;
use std::path::Path;

use aes_gcm::aead::{Aead, KeyInit as AeadKeyInit, Payload};
use aes_gcm::{Aes256Gcm, Nonce};
use base64::Engine;
use base64::engine::general_purpose::STANDARD;
use hmac::{Hmac, Mac};
use rand::Rng;
use serde::Deserialize;
use sha2::Sha256;
use subtle::ConstantTimeEq;
use thiserror::Error;

use super::file::read_file;
use super::purpose::{DigestPurpose, SealPurpose};
use super::store::{KeyUnwrapper, WrappedKey};

const AES_GCM_NONCE_LEN: usize = 12;
const AES_GCM_TAG_LEN: usize = 16;
const MAX_MASTER_KEYS: usize = 32;

#[derive(Debug, Error, PartialEq, Eq)]
pub enum SecretError {
    #[error("cannot read secret file")]
    FileNotFound,
    #[error("cannot read secret file")]
    FileUnreadable,
    #[error("secret file must be regular with mode 0400, 0440, 0600, or 0640")]
    InvalidFileMode,
    #[error("secret file must contain 1\u{2013}65536 bytes")]
    InvalidFileLength,
    #[error("key must encode exactly 32 bytes as hex or base64")]
    InvalidKeyEncoding,
    #[error("invalid master key ring")]
    InvalidKeyRing,
    #[error("invalid master key entry")]
    InvalidKeyEntry,
    #[error("missing active master key")]
    MissingActiveKey,
    #[error("required master key is missing")]
    MissingKeyVersion,
    #[error("secret payload too large")]
    PayloadTooLarge,
    #[error("invalid encrypted secret")]
    InvalidCiphertext,
    #[error("encrypted secret authentication failed")]
    AuthenticationFailed,
    #[error("password hashing failed")]
    PasswordHashFailed,
    #[error("Supply bounded bearer material, or null to remove it.")]
    InvalidBearer,
    #[error("signing key exceeds size limit")]
    SigningKeyTooLarge,
    #[error("use a PKCS8 Ed25519 private key")]
    InvalidSigningKeyPem,
    #[error("invalid PKCS8 private key")]
    InvalidPkcs8Key,
    #[error("use an Ed25519 private key")]
    WrongSigningKeyAlgorithm,
    #[error("an encrypted secret names an unknown purpose")]
    UnknownPurpose,
    #[error("master key ring is missing a stored version")]
    MissingStoredVersion,
    #[error("reload the active master key before writing secrets")]
    StaleActiveVersion,
    #[error("rotation requires the current key and a nondecreasing active version")]
    InvalidRotationVersion,
    #[error("cannot inspect encrypted records")]
    StorageInspectFailed,
    #[error("cannot read encrypted record")]
    StorageReadFailed,
    #[error("encrypted record storage operation failed")]
    StorageOperationFailed,
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct RawKeyRingDoc {
    active_version: i32,
    keys: Vec<RawKeyEntry>,
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct RawKeyEntry {
    version: i32,
    key: Option<String>,
    wrapped: Option<WrappedKey>,
}

pub struct KeyRing {
    active: i32,
    ciphers: HashMap<i32, Aes256Gcm>,
}

impl fmt::Debug for KeyRing {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        f.write_str("KeyRing([REDACTED])")
    }
}

impl fmt::Display for KeyRing {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        f.write_str("KeyRing([REDACTED])")
    }
}

impl KeyRing {
    pub fn from_raw_keys(active: i32, keys: &[(i32, [u8; 32])]) -> Result<Self, SecretError> {
        if active < 1 || keys.is_empty() || keys.len() > MAX_MASTER_KEYS {
            return Err(SecretError::InvalidKeyRing);
        }
        let mut ciphers = HashMap::with_capacity(keys.len());
        for &(version, ref key_bytes) in keys {
            if version < 1 || ciphers.contains_key(&version) {
                return Err(SecretError::InvalidKeyEntry);
            }
            let cipher = Aes256Gcm::new(key_bytes.into());
            ciphers.insert(version, cipher);
        }
        if !ciphers.contains_key(&active) {
            return Err(SecretError::MissingActiveKey);
        }
        Ok(Self { active, ciphers })
    }

    pub async fn load_with_unwrapper(
        path: impl AsRef<Path>,
        unwrapper: Option<&dyn KeyUnwrapper>,
    ) -> Result<Self, SecretError> {
        let mut data = read_file(path)?;
        let result = Self::parse_with_unwrapper(&data, unwrapper).await;
        data.fill(0);
        result
    }

    pub async fn parse_with_unwrapper(
        data: &[u8],
        unwrapper: Option<&dyn KeyUnwrapper>,
    ) -> Result<Self, SecretError> {
        let doc =
            decode_strict_json::<RawKeyRingDoc>(data).map_err(|()| SecretError::InvalidKeyRing)?;
        if doc.active_version < 1 || doc.keys.is_empty() || doc.keys.len() > MAX_MASTER_KEYS {
            return Err(SecretError::InvalidKeyRing);
        }
        let mut ciphers = HashMap::with_capacity(doc.keys.len());
        for entry in doc.keys {
            if entry.version < 1
                || ciphers.contains_key(&entry.version)
                || entry.key.is_some() == entry.wrapped.is_some()
            {
                return Err(SecretError::InvalidKeyEntry);
            }
            let mut key_bytes = match (entry.key, entry.wrapped) {
                (Some(raw), None) => decode_key(&raw).map_err(|_| SecretError::InvalidKeyEntry)?,
                (None, Some(wrapped)) => {
                    wrapped
                        .validate()
                        .map_err(|_| SecretError::InvalidKeyEntry)?;
                    let Some(unwrapper) = unwrapper else {
                        return Err(SecretError::InvalidKeyEntry);
                    };
                    unwrapper
                        .unwrap(&wrapped)
                        .await
                        .map_err(|_| SecretError::InvalidKeyEntry)?
                }
                _ => return Err(SecretError::InvalidKeyEntry),
            };
            let cipher = Aes256Gcm::new((&key_bytes).into());
            key_bytes.fill(0);
            ciphers.insert(entry.version, cipher);
        }
        if !ciphers.contains_key(&doc.active_version) {
            return Err(SecretError::MissingActiveKey);
        }
        Ok(Self {
            active: doc.active_version,
            ciphers,
        })
    }

    pub const fn active_version(&self) -> i32 {
        self.active
    }

    pub fn has(&self, version: i32) -> bool {
        self.ciphers.contains_key(&version)
    }

    pub fn seal(
        &self,
        installation: &str,
        purpose: SealPurpose,
        id: &str,
        plaintext: &[u8],
    ) -> Result<Vec<u8>, SecretError> {
        let mut nonce = [0_u8; AES_GCM_NONCE_LEN];
        rand::rng().fill_bytes(&mut nonce);
        self.seal_with_nonce(installation, purpose, id, plaintext, &nonce)
    }

    pub fn seal_with_nonce(
        &self,
        installation: &str,
        purpose: SealPurpose,
        id: &str,
        plaintext: &[u8],
        nonce_bytes: &[u8; AES_GCM_NONCE_LEN],
    ) -> Result<Vec<u8>, SecretError> {
        let cipher = self
            .ciphers
            .get(&self.active)
            .ok_or(SecretError::MissingKeyVersion)?;
        let aad = encode_go_json_tuple4("olp-secret-v1", installation, purpose.as_str(), id);
        let nonce: Nonce<aes_gcm::aes::cipher::consts::U12> = (*nonce_bytes).into();
        let encrypted = cipher
            .encrypt(
                &nonce,
                Payload {
                    msg: plaintext,
                    aad: &aad,
                },
            )
            .map_err(|_| SecretError::PayloadTooLarge)?;
        let mut out = Vec::with_capacity(AES_GCM_NONCE_LEN + encrypted.len());
        out.extend_from_slice(nonce_bytes);
        out.extend_from_slice(&encrypted);
        Ok(out)
    }

    pub fn open(
        &self,
        installation: &str,
        purpose: SealPurpose,
        id: &str,
        version: i32,
        ciphertext: &[u8],
    ) -> Result<Vec<u8>, SecretError> {
        let cipher = self
            .ciphers
            .get(&version)
            .ok_or(SecretError::MissingKeyVersion)?;
        if ciphertext.len() < AES_GCM_NONCE_LEN + AES_GCM_TAG_LEN {
            return Err(SecretError::InvalidCiphertext);
        }
        let mut nonce_arr = [0_u8; AES_GCM_NONCE_LEN];
        nonce_arr.copy_from_slice(&ciphertext[..AES_GCM_NONCE_LEN]);
        let nonce: Nonce<aes_gcm::aes::cipher::consts::U12> = nonce_arr.into();
        let aad = encode_go_json_tuple4("olp-secret-v1", installation, purpose.as_str(), id);
        cipher
            .decrypt(
                &nonce,
                Payload {
                    msg: &ciphertext[AES_GCM_NONCE_LEN..],
                    aad: &aad,
                },
            )
            .map_err(|_| SecretError::AuthenticationFailed)
    }
}

pub struct AuthKey {
    key: Vec<u8>,
    installation: String,
}

impl Drop for AuthKey {
    fn drop(&mut self) {
        self.key.fill(0);
    }
}

impl fmt::Debug for AuthKey {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        f.write_str("AuthKey([REDACTED])")
    }
}

impl fmt::Display for AuthKey {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        f.write_str("AuthKey([REDACTED])")
    }
}

impl AuthKey {
    pub fn new(key: &[u8], installation: impl Into<String>) -> Self {
        Self {
            key: key.to_vec(),
            installation: installation.into(),
        }
    }

    pub fn digest(&self, purpose: DigestPurpose, value: &str) -> [u8; 32] {
        let payload =
            encode_go_json_tuple4("olp-auth-v1", &self.installation, purpose.as_str(), value);
        let Ok(mut mac) = Hmac::<Sha256>::new_from_slice(&self.key) else {
            return [0_u8; 32];
        };
        mac.update(&payload);
        let result = mac.finalize().into_bytes();
        let mut out = [0_u8; 32];
        out.copy_from_slice(&result);
        out
    }

    pub fn verify(&self, purpose: DigestPurpose, value: &str, expected: &[u8]) -> bool {
        let actual = self.digest(purpose, value);
        bool::from(actual.ct_eq(expected))
    }
}

pub fn decode_key(raw: &str) -> Result<[u8; 32], SecretError> {
    if let Ok(decoded) = hex::decode(raw)
        && decoded.len() == 32
    {
        let mut out = [0_u8; 32];
        out.copy_from_slice(&decoded);
        return Ok(out);
    }
    if let Ok(decoded) = STANDARD.decode(raw)
        && decoded.len() == 32
    {
        let mut out = [0_u8; 32];
        out.copy_from_slice(&decoded);
        return Ok(out);
    }
    Err(SecretError::InvalidKeyEncoding)
}

pub fn encode_go_json_tuple4(a: &str, b: &str, c: &str, d: &str) -> Vec<u8> {
    let mut out = Vec::with_capacity(a.len() + b.len() + c.len() + d.len() + 16);
    out.push(b'[');
    append_go_json_string(&mut out, a);
    out.push(b',');
    append_go_json_string(&mut out, b);
    out.push(b',');
    append_go_json_string(&mut out, c);
    out.push(b',');
    append_go_json_string(&mut out, d);
    out.push(b']');
    out
}

pub fn append_go_json_string(out: &mut Vec<u8>, value: &str) {
    out.push(b'"');
    for ch in value.chars() {
        match ch {
            '"' => out.extend_from_slice(br#"\""#),
            '\\' => out.extend_from_slice(br"\\"),
            '\u{0008}' => out.extend_from_slice(br"\b"),
            '\t' => out.extend_from_slice(br"\t"),
            '\n' => out.extend_from_slice(br"\n"),
            '\u{000c}' => out.extend_from_slice(br"\f"),
            '\r' => out.extend_from_slice(br"\r"),
            '<' => out.extend_from_slice(br"\u003c"),
            '>' => out.extend_from_slice(br"\u003e"),
            '&' => out.extend_from_slice(br"\u0026"),
            '\u{2028}' => out.extend_from_slice(br"\u2028"),
            '\u{2029}' => out.extend_from_slice(br"\u2029"),
            c if (c as u32) < 0x20 => {
                let byte = c as u8;
                let hex_digits = b"0123456789abcdef";
                out.extend_from_slice(br"\u00");
                out.push(hex_digits[usize::from(byte >> 4)]);
                out.push(hex_digits[usize::from(byte & 0x0f)]);
            }
            c => {
                let mut buf = [0_u8; 4];
                out.extend_from_slice(c.encode_utf8(&mut buf).as_bytes());
            }
        }
    }
    out.push(b'"');
}

pub fn random_token() -> String {
    const BASE32_ALPHABET: &[u8; 32] = b"ABCDEFGHIJKLMNOPQRSTUVWXYZ234567";
    let mut bytes = [0_u8; 16];
    rand::rng().fill_bytes(&mut bytes);
    let mut out = String::with_capacity(26);
    let mut buffer: u32 = 0;
    let mut bits: u32 = 0;
    for byte in bytes {
        buffer = (buffer << 8) | u32::from(byte);
        bits += 8;
        while bits >= 5 {
            bits -= 5;
            let idx = ((buffer >> bits) & 0x1f) as usize;
            out.push(char::from(BASE32_ALPHABET[idx]));
        }
    }
    if bits > 0 {
        let idx = ((buffer << (5 - bits)) & 0x1f) as usize;
        out.push(char::from(BASE32_ALPHABET[idx]));
    }
    out
}

fn decode_strict_json<T: for<'de> Deserialize<'de>>(data: &[u8]) -> Result<T, ()> {
    let mut stream = serde_json::Deserializer::from_slice(data).into_iter::<T>();
    let value = stream.next().ok_or(())?.map_err(|_| ())?;
    if stream.next().is_some() {
        return Err(());
    }
    let trailing = &data[stream.byte_offset()..];
    if !trailing.iter().all(u8::is_ascii_whitespace) {
        return Err(());
    }
    Ok(value)
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn go_wire_format_hmac_and_aes_gcm_vectors_match_byte_for_byte() {
        let aad = encode_go_json_tuple4(
            "olp-auth-v1",
            "inst<1>&\"x",
            "api_key",
            "ctrl\x00\x08\t\n\x0c\r\x1f",
        );
        assert_eq!(
            String::from_utf8_lossy(&aad),
            r#"["olp-auth-v1","inst\u003c1\u003e\u0026\"x","api_key","ctrl\u0000\b\t\n\f\r\u001f"]"#
        );

        let unicode_aad = encode_go_json_tuple4(
            "olp-auth-v1",
            "inst<1>&\"x",
            "api_key",
            "unicode-日本語-\u{2028}-\u{2029}",
        );
        assert_eq!(
            String::from_utf8_lossy(&unicode_aad),
            "[\"olp-auth-v1\",\"inst\\u003c1\\u003e\\u0026\\\"x\",\"api_key\",\"unicode-日本語-\\u2028-\\u2029\"]"
        );

        let auth = AuthKey::new(&[0x42; 32], "inst<1>&\"x");
        let digest = auth.digest(DigestPurpose::ApiKey, "ctrl\x00\n\t\x1f");
        assert_eq!(
            hex::encode(digest),
            "9c8485701622203ba73756635d87ea88449b797bb6ca3efce2bb5aba4217105f"
        );
        assert!(auth.verify(DigestPurpose::ApiKey, "ctrl\x00\n\t\x1f", &digest));

        let ring = match KeyRing::from_raw_keys(1, &[(1, [0x01; 32])]) {
            Ok(r) => r,
            Err(err) => panic!("ring build failed: {err}"),
        };
        let go_sealed = match hex::decode(
            "000102030405060708090a0bdcc9b851498c63548e0b9ea84f08ac76544abd48b4d5fc600ea401cd7c2f42",
        ) {
            Ok(b) => b,
            Err(err) => panic!("hex decode failed: {err}"),
        };
        let opened = ring.open(
            "install-a",
            SealPurpose::ProviderCredential,
            "record-1",
            1,
            &go_sealed,
        );
        assert_eq!(opened.ok().as_deref(), Some(b"go-wire-payload".as_slice()));

        let re_sealed = ring.seal_with_nonce(
            "install-a",
            SealPurpose::ProviderCredential,
            "record-1",
            b"go-wire-payload",
            &[0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11],
        );
        assert_eq!(re_sealed.ok(), Some(go_sealed));
    }

    #[tokio::test]
    async fn keyring_rotation_redaction_and_aad_isolation() {
        let k1 = "01".repeat(32);
        let k2 = "02".repeat(32);
        let doc1 = format!(r#"{{"active_version":1,"keys":[{{"version":1,"key":"{k1}"}}]}}"#);
        let old = match KeyRing::parse_with_unwrapper(doc1.as_bytes(), None).await {
            Ok(r) => r,
            Err(err) => panic!("parse old failed: {err}"),
        };
        assert_eq!(format!("{old}"), "KeyRing([REDACTED])");
        assert_eq!(format!("{old:?}"), "KeyRing([REDACTED])");

        let sealed = match old.seal(
            "install-a",
            SealPurpose::ProviderCredential,
            "rec-1",
            b"secret",
        ) {
            Ok(ct) => ct,
            Err(err) => panic!("seal failed: {err}"),
        };

        let doc2 = format!(
            r#"{{"active_version":2,"keys":[{{"version":1,"key":"{k1}"}},{{"version":2,"key":"{k2}"}}]}}"#
        );
        let rotated = match KeyRing::parse_with_unwrapper(doc2.as_bytes(), None).await {
            Ok(r) => r,
            Err(err) => panic!("parse rotated failed: {err}"),
        };
        assert!(rotated.has(1));
        assert!(rotated.has(2));
        assert!(!rotated.has(3));
        assert_eq!(
            rotated
                .open(
                    "install-a",
                    SealPurpose::ProviderCredential,
                    "rec-1",
                    1,
                    &sealed
                )
                .ok()
                .as_deref(),
            Some(b"secret".as_slice())
        );
        assert!(
            rotated
                .open(
                    "install-b",
                    SealPurpose::ProviderCredential,
                    "rec-1",
                    1,
                    &sealed
                )
                .is_err()
        );
        assert!(
            rotated
                .open("install-a", SealPurpose::MfaTotp, "rec-1", 1, &sealed)
                .is_err()
        );
        assert!(
            rotated
                .open(
                    "install-a",
                    SealPurpose::ProviderCredential,
                    "rec-2",
                    1,
                    &sealed
                )
                .is_err()
        );
        assert!(
            rotated
                .open(
                    "install-a",
                    SealPurpose::ProviderCredential,
                    "rec-1",
                    2,
                    &sealed
                )
                .is_err()
        );
    }

    #[tokio::test]
    async fn parse_ring_rejects_malformed_and_trailing_documents() {
        let k1 = "01".repeat(32);
        let valid = format!(r#"{{"active_version":1,"keys":[{{"version":1,"key":"{k1}"}}]}}"#);
        let trailing = format!("{valid} {{}}");
        let unknown_field =
            format!(r#"{{"active_version":1,"bogus":true,"keys":[{{"version":1,"key":"{k1}"}}]}}"#);
        let dup = format!(
            r#"{{"active_version":1,"keys":[{{"version":1,"key":"{k1}"}},{{"version":1,"key":"{k1}"}}]}}"#
        );
        let missing_active =
            format!(r#"{{"active_version":2,"keys":[{{"version":1,"key":"{k1}"}}]}}"#);

        for doc in [
            "{",
            &trailing,
            &unknown_field,
            r#"{"active_version":1,"keys":[]}"#,
            &missing_active,
            &dup,
            r#"{"active_version":1,"keys":[{"version":0,"key":"abcd"}]}"#,
            r#"{"active_version":1,"keys":[{"version":1}]}"#,
        ] {
            assert!(
                KeyRing::parse_with_unwrapper(doc.as_bytes(), None)
                    .await
                    .is_err(),
                "expected invalid ring doc to fail: {doc}"
            );
        }
    }

    #[test]
    fn decode_key_accepts_hex_and_base64() {
        let hex_key = "ab".repeat(32);
        let bytes = match decode_key(&hex_key) {
            Ok(b) => b,
            Err(err) => panic!("hex decode failed: {err}"),
        };
        assert_eq!(hex::encode(bytes), hex_key);
        let b64_key = STANDARD.encode(bytes);
        assert_eq!(decode_key(&b64_key).ok(), Some(bytes));
        assert!(decode_key("short").is_err());
        assert_eq!(random_token().len(), 26);
    }
}
