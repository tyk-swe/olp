use std::sync::OnceLock;

use base64::Engine;
use base64::engine::general_purpose::STANDARD;
use ed25519_dalek::{Signature, Signer, SigningKey, Verifier, VerifyingKey};
use serde::de::DeserializeOwned;
use serde::{Deserialize, Serialize};
use thiserror::Error;

pub const MAX_SIGNATURE_FILE: usize = 64 << 10;
pub const DEVELOPMENT_KEY_ID: &str = "dev-2026a";
pub const RELEASE_KEY_ID: &str = "release-2026a";

#[cfg(feature = "release")]
pub const CHANNEL: &str = "release";
#[cfg(not(feature = "release"))]
pub const CHANNEL: &str = "development";

const DEVELOPMENT_PUBLIC_KEY_B64: &str = "8FPiQcGvJqYX0/Kb56ly8UK67gpnU0DERDlQfuFIqtw=";
const RELEASE_PUBLIC_KEY_B64: &str = "DhzCvhBBGXWpg+mNX7Z1fE4hJBUSVi0Llmxe6U7A+Nk=";

#[derive(Debug, Error, PartialEq, Eq)]
pub enum SigningError {
    #[error("the signature file is malformed")]
    MalformedSignature,
    #[error("no trusted key signed the document")]
    UnknownKey,
    #[error("a trusted key's signature does not verify: key {0}")]
    InvalidSignature(String),
    #[error("signing key {0:?} is malformed")]
    MalformedKey(String),
    #[error("signing key {0:?} is declared twice")]
    DuplicateKey(String),
    #[error("the signing key or its identifier is malformed")]
    InvalidSigningInput,
    #[error("the public key must be 32 base64-encoded bytes")]
    InvalidPublicKey,
    #[error("the signing seed must be 32 base64-encoded bytes")]
    InvalidSeed,
    #[error("key {0:?} is not compiled into this build")]
    UnknownCompiledKey(String),
    #[error("format version is not supported: {0:?}")]
    UnsupportedVersion(String),
    #[error("{0} exceeds its size limit")]
    DocumentTooLarge(String),
    #[error("{0} has data after its document")]
    TrailingDocumentData(String),
    #[error("{0} is malformed")]
    MalformedDocument(String),
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct Key {
    pub id: String,
    pub public: VerifyingKey,
}

#[derive(Debug, Clone)]
pub struct Keyring {
    keys: Vec<Key>,
}

#[derive(Debug, Clone, Serialize, Deserialize)]
struct SignatureFile {
    signatures: Vec<SignatureEntry>,
}

#[derive(Debug, Clone, Serialize, Deserialize)]
struct SignatureEntry {
    key_id: String,
    signature: String,
}

impl Keyring {
    pub fn new(keys: Vec<Key>) -> Result<Self, SigningError> {
        for key in &keys {
            if !is_valid_key_id(&key.id) {
                return Err(SigningError::MalformedKey(key.id.clone()));
            }
        }
        let mut sorted = keys;
        sorted.sort_by(|a, b| a.id.cmp(&b.id));
        for pair in sorted.windows(2) {
            if pair[0].id == pair[1].id {
                return Err(SigningError::DuplicateKey(pair[0].id.clone()));
            }
        }
        Ok(Self { keys: sorted })
    }

    pub fn ids(&self) -> Vec<&str> {
        self.keys.iter().map(|key| key.id.as_str()).collect()
    }

    pub fn verify(&self, document: &[u8], signatures: &[u8]) -> Result<String, SigningError> {
        let parsed = parse_signature_file(signatures)?;
        let mut first_trusted: Option<String> = None;
        for (key_id, signature) in parsed {
            let Some(public) = self.lookup(&key_id) else {
                continue;
            };
            if public.verify(document, &signature).is_err() {
                return Err(SigningError::InvalidSignature(key_id));
            }
            if first_trusted.is_none() {
                first_trusted = Some(key_id);
            }
        }
        first_trusted.ok_or(SigningError::UnknownKey)
    }

    fn lookup(&self, id: &str) -> Option<&VerifyingKey> {
        self.keys
            .binary_search_by(|key| key.id.as_str().cmp(id))
            .ok()
            .map(|idx| &self.keys[idx].public)
    }
}

pub fn sign(
    existing_signatures: &[u8],
    id: &str,
    private_key: &SigningKey,
    document: &[u8],
) -> Result<Vec<u8>, SigningError> {
    if !is_valid_key_id(id) {
        return Err(SigningError::InvalidSigningInput);
    }
    let mut entries: Vec<SignatureEntry> = if existing_signatures.is_empty() {
        Vec::new()
    } else {
        parse_signature_file(existing_signatures)?
            .into_iter()
            .filter(|(key_id, _)| key_id != id)
            .map(|(key_id, sig)| SignatureEntry {
                key_id,
                signature: STANDARD.encode(sig.to_bytes()),
            })
            .collect()
    };
    let sig = private_key.sign(document);
    entries.push(SignatureEntry {
        key_id: id.to_owned(),
        signature: STANDARD.encode(sig.to_bytes()),
    });
    entries.sort_by(|a, b| a.key_id.cmp(&b.key_id));
    let mut encoded = serde_json::to_vec_pretty(&SignatureFile {
        signatures: entries,
    })
    .map_err(|_| SigningError::MalformedSignature)?;
    encoded.push(b'\n');
    Ok(encoded)
}

pub fn parse_public_key(encoded: &str) -> Result<VerifyingKey, SigningError> {
    let raw = STANDARD
        .decode(encoded)
        .map_err(|_| SigningError::InvalidPublicKey)?;
    let bytes: [u8; 32] = raw.try_into().map_err(|_| SigningError::InvalidPublicKey)?;
    VerifyingKey::from_bytes(&bytes).map_err(|_| SigningError::InvalidPublicKey)
}

pub fn parse_seed(encoded: &str) -> Result<SigningKey, SigningError> {
    let raw = STANDARD
        .decode(encoded)
        .map_err(|_| SigningError::InvalidSeed)?;
    let bytes: [u8; 32] = raw.try_into().map_err(|_| SigningError::InvalidSeed)?;
    Ok(SigningKey::from_bytes(&bytes))
}

pub fn trusted() -> Result<&'static Keyring, SigningError> {
    static TRUSTED: OnceLock<Result<Keyring, SigningError>> = OnceLock::new();
    let result = TRUSTED.get_or_init(|| {
        let raw_keys = trusted_encoded_keys();
        let mut keys = Vec::with_capacity(raw_keys.len());
        for &(id, pub_b64) in raw_keys {
            let public = parse_public_key(pub_b64)?;
            keys.push(Key {
                id: id.to_owned(),
                public,
            });
        }
        Keyring::new(keys)
    });
    match result {
        Ok(ring) => Ok(ring),
        Err(_) => Err(SigningError::MalformedKey(CHANNEL.to_owned())),
    }
}

pub fn known(id: &str) -> Result<Key, SigningError> {
    for &(known_id, pub_b64) in compiled_encoded_keys() {
        if known_id == id {
            let public = parse_public_key(pub_b64)?;
            return Ok(Key {
                id: known_id.to_owned(),
                public,
            });
        }
    }
    Err(SigningError::UnknownCompiledKey(id.to_owned()))
}

pub fn decode_document<T: DeserializeOwned>(
    document: &[u8],
    name: &str,
    api_version: &str,
    max_bytes: usize,
) -> Result<T, SigningError> {
    #[derive(Deserialize)]
    struct Head {
        #[serde(default)]
        api_version: String,
    }
    if document.len() > max_bytes {
        return Err(SigningError::DocumentTooLarge(name.to_owned()));
    }
    let mut head_stream = serde_json::Deserializer::from_slice(document).into_iter::<Head>();
    let head = head_stream
        .next()
        .ok_or_else(|| SigningError::MalformedDocument(name.to_owned()))?
        .map_err(|_| SigningError::MalformedDocument(name.to_owned()))?;
    if head.api_version != api_version {
        return Err(SigningError::UnsupportedVersion(head.api_version));
    }
    let mut stream = serde_json::Deserializer::from_slice(document).into_iter::<T>();
    let value = stream
        .next()
        .ok_or_else(|| SigningError::MalformedDocument(name.to_owned()))?
        .map_err(|_| SigningError::MalformedDocument(name.to_owned()))?;
    let trailing = &document[stream.byte_offset()..];
    if !trailing.iter().all(u8::is_ascii_whitespace) {
        return Err(SigningError::TrailingDocumentData(name.to_owned()));
    }
    Ok(value)
}

pub fn encode_document<T: Serialize>(value: &T) -> Result<Vec<u8>, SigningError> {
    let mut encoded = serde_json::to_vec_pretty(value)
        .map_err(|_| SigningError::MalformedDocument("document".to_owned()))?;
    encoded.push(b'\n');
    Ok(encoded)
}

fn compiled_encoded_keys() -> &'static [(&'static str, &'static str)] {
    &[
        (DEVELOPMENT_KEY_ID, DEVELOPMENT_PUBLIC_KEY_B64),
        (RELEASE_KEY_ID, RELEASE_PUBLIC_KEY_B64),
    ]
}

#[cfg(feature = "release")]
fn trusted_encoded_keys() -> &'static [(&'static str, &'static str)] {
    &[(RELEASE_KEY_ID, RELEASE_PUBLIC_KEY_B64)]
}

#[cfg(not(feature = "release"))]
fn trusted_encoded_keys() -> &'static [(&'static str, &'static str)] {
    compiled_encoded_keys()
}

fn is_valid_key_id(id: &str) -> bool {
    let bytes = id.as_bytes();
    (3..=63).contains(&bytes.len())
        && (bytes[0].is_ascii_lowercase() || bytes[0].is_ascii_digit())
        && bytes[1..]
            .iter()
            .all(|&b| b.is_ascii_lowercase() || b.is_ascii_digit() || b == b'-')
}

fn parse_signature_file(signatures: &[u8]) -> Result<Vec<(String, Signature)>, SigningError> {
    if signatures.len() > MAX_SIGNATURE_FILE {
        return Err(SigningError::MalformedSignature);
    }
    let file: SignatureFile =
        serde_json::from_slice(signatures).map_err(|_| SigningError::MalformedSignature)?;
    if file.signatures.is_empty() {
        return Err(SigningError::MalformedSignature);
    }
    let mut parsed = Vec::with_capacity(file.signatures.len());
    let mut seen_ids = Vec::with_capacity(file.signatures.len());
    for entry in file.signatures {
        if !is_valid_key_id(&entry.key_id) {
            return Err(SigningError::MalformedSignature);
        }
        let sig_bytes = STANDARD
            .decode(&entry.signature)
            .map_err(|_| SigningError::MalformedSignature)?;
        let sig_arr: [u8; 64] = sig_bytes
            .try_into()
            .map_err(|_| SigningError::MalformedSignature)?;
        seen_ids.push(entry.key_id.clone());
        parsed.push((entry.key_id, Signature::from_bytes(&sig_arr)));
    }
    seen_ids.sort();
    for pair in seen_ids.windows(2) {
        if pair[0] == pair[1] {
            return Err(SigningError::MalformedSignature);
        }
    }
    Ok(parsed)
}

#[cfg(test)]
mod tests {
    use super::*;

    fn test_key(seed_byte: u8, id: &str) -> (Key, SigningKey) {
        let priv_key = SigningKey::from_bytes(&[seed_byte; 32]);
        let key = Key {
            id: id.to_owned(),
            public: priv_key.verifying_key(),
        };
        (key, priv_key)
    }

    #[test]
    fn dev_seed_matches_go_public_key_and_signature_vector() {
        let dev_seed = match parse_seed("BNHFPXb/+yFwldjgk+QqwBHjBKirR5WthosOdbN69EA=") {
            Ok(k) => k,
            Err(err) => panic!("parse_seed failed: {err}"),
        };
        let known_dev = match known(DEVELOPMENT_KEY_ID) {
            Ok(k) => k,
            Err(err) => panic!("known dev key failed: {err}"),
        };
        assert_eq!(dev_seed.verifying_key(), known_dev.public);

        let go_sig_file = br#"{
  "signatures": [
    {
      "key_id": "dev-2026a",
      "signature": "56tpJwzCiOm3pTNQgAyPLO/cHzkpwQ52A4EkBs1GTu+8zQekOdcopwZSmzVfuDe796bv90ATKXVDpTlFXR6kDA=="
    }
  ]
}"#;
        let ring = match trusted() {
            Ok(r) => r,
            Err(err) => panic!("trusted ring failed: {err}"),
        };
        #[cfg(not(feature = "release"))]
        {
            assert_eq!(CHANNEL, "development");
            assert_eq!(ring.ids(), vec!["dev-2026a", "release-2026a"]);
            assert_eq!(
                ring.verify(b"hello-olp-doc", go_sig_file),
                Ok(DEVELOPMENT_KEY_ID.to_owned())
            );
        }
        #[cfg(feature = "release")]
        {
            assert_eq!(CHANNEL, "release");
            assert_eq!(ring.ids(), vec!["release-2026a"]);
            assert_eq!(
                ring.verify(b"hello-olp-doc", go_sig_file),
                Err(SigningError::UnknownKey)
            );
        }
    }

    #[test]
    fn only_trusted_keys_count_and_forged_trusted_signature_is_never_hidden() {
        let (trusted_a, priv_a) = test_key(1, "release-a");
        let (trusted_b, priv_b) = test_key(2, "release-b");
        let (stranger, priv_s) = test_key(3, "stranger");
        let doc = b"document";

        let by_stranger = match sign(&[], &stranger.id, &priv_s, doc) {
            Ok(s) => s,
            Err(err) => panic!("sign failed: {err}"),
        };
        let single_ring = match Keyring::new(vec![trusted_a.clone()]) {
            Ok(r) => r,
            Err(err) => panic!("keyring failed: {err}"),
        };
        assert_eq!(
            single_ring.verify(doc, &by_stranger),
            Err(SigningError::UnknownKey)
        );

        let both = match sign(&by_stranger, &trusted_a.id, &priv_a, doc) {
            Ok(s) => s,
            Err(err) => panic!("sign both failed: {err}"),
        };
        assert_eq!(single_ring.verify(doc, &both), Ok("release-a".to_owned()));

        let dual_ring = match Keyring::new(vec![trusted_b.clone(), trusted_a.clone()]) {
            Ok(r) => r,
            Err(err) => panic!("dual keyring failed: {err}"),
        };
        let stale_a = match sign(&[], &trusted_a.id, &priv_a, b"previous release") {
            Ok(s) => s,
            Err(err) => panic!("sign stale failed: {err}"),
        };
        let mixed = match sign(&stale_a, &trusted_b.id, &priv_b, doc) {
            Ok(s) => s,
            Err(err) => panic!("sign mixed failed: {err}"),
        };
        assert_eq!(
            dual_ring.verify(doc, &mixed),
            Err(SigningError::InvalidSignature("release-a".to_owned()))
        );

        let resigned = match sign(&mixed, &trusted_a.id, &priv_a, doc) {
            Ok(s) => s,
            Err(err) => panic!("resign failed: {err}"),
        };
        assert_eq!(dual_ring.verify(doc, &resigned), Ok("release-a".to_owned()));
    }

    #[test]
    fn decode_document_checks_version_size_and_trailing_data() {
        #[derive(Debug, PartialEq, Eq, Serialize, Deserialize)]
        #[serde(deny_unknown_fields)]
        struct Doc {
            api_version: String,
            name: String,
        }
        let doc = Doc {
            api_version: "v1".to_owned(),
            name: "catalog".to_owned(),
        };
        let encoded = match encode_document(&doc) {
            Ok(bytes) => bytes,
            Err(err) => panic!("encode failed: {err}"),
        };
        assert_eq!(
            decode_document::<Doc>(&encoded, "catalog", "v1", 1024),
            Ok(doc)
        );
        assert!(matches!(
            decode_document::<Doc>(&encoded, "catalog", "v2", 1024),
            Err(SigningError::UnsupportedVersion(_))
        ));
        assert!(matches!(
            decode_document::<Doc>(&encoded, "catalog", "v1", 5),
            Err(SigningError::DocumentTooLarge(_))
        ));
        let mut with_trailing = encoded;
        with_trailing.extend_from_slice(b"{}");
        assert!(matches!(
            decode_document::<Doc>(&with_trailing, "catalog", "v1", 1024),
            Err(SigningError::TrailingDocumentData(_))
        ));
    }
}
