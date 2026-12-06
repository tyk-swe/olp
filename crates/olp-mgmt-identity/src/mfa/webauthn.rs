use base64::Engine;
use base64::engine::general_purpose::URL_SAFE_NO_PAD;
use chrono::{DateTime, Duration, Utc};
use rand::Rng;
use serde::{Deserialize, Serialize};
use sha2::{Digest, Sha256};
use subtle::ConstantTimeEq;
use url::Url;

use super::cose::{
    COSE_ALG_ES256, COSE_ALG_RS256, extract_auth_data_from_attestation,
    parse_registration_auth_data, verify_assertion_auth_data,
};
pub use super::cose::{CosePublicKey, parse_cose_public_key};

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct StoredCredential {
    pub id: Vec<u8>,
    pub public_key: Vec<u8>,
    pub sign_count: u32,
}

#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct WebAuthnSession {
    pub challenge: String,
    pub rp_id: String,
    pub user_id: String,
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub allowed_credential_ids: Vec<Vec<u8>>,
    pub expires: DateTime<Utc>,
}

#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct CredentialCreationEnvelope {
    #[serde(rename = "publicKey")]
    pub public_key: CreationOptions,
}

#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct CreationOptions {
    pub rp: RpEntity,
    pub user: UserEntity,
    pub challenge: String,
    #[serde(rename = "pubKeyCredParams")]
    pub pub_key_cred_params: Vec<PubKeyCredParam>,
    pub timeout: u64,
    #[serde(rename = "excludeCredentials", skip_serializing_if = "Vec::is_empty")]
    pub exclude_credentials: Vec<CredentialDescriptor>,
    #[serde(rename = "authenticatorSelection")]
    pub authenticator_selection: AuthenticatorSelection,
    pub attestation: String,
}

#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct RpEntity {
    pub id: String,
    pub name: String,
}

#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct UserEntity {
    pub id: String,
    pub name: String,
    #[serde(rename = "displayName")]
    pub display_name: String,
}

#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct PubKeyCredParam {
    #[serde(rename = "type")]
    pub kind: String,
    pub alg: i64,
}

#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct CredentialDescriptor {
    #[serde(rename = "type")]
    pub kind: String,
    pub id: String,
}

#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct AuthenticatorSelection {
    #[serde(rename = "userVerification")]
    pub user_verification: String,
}

#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct CredentialAssertionEnvelope {
    #[serde(rename = "publicKey")]
    pub public_key: AssertionOptions,
}

#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct AssertionOptions {
    pub challenge: String,
    pub timeout: u64,
    #[serde(rename = "rpId")]
    pub rp_id: String,
    #[serde(rename = "allowCredentials", skip_serializing_if = "Vec::is_empty")]
    pub allow_credentials: Vec<CredentialDescriptor>,
    #[serde(rename = "userVerification")]
    pub user_verification: String,
}

#[derive(Debug, Clone)]
pub struct WebAuthnConfig {
    pub rp_id: String,
    pub origin: String,
}

impl WebAuthnConfig {
    pub fn from_origin(raw_origin: &str) -> Result<Self, &'static str> {
        let parsed = Url::parse(raw_origin).map_err(|_| "invalid origin")?;
        if !is_allowed_webauthn_origin(&parsed) {
            return Err("WebAuthn requires a secure DNS origin");
        }
        let host = parsed
            .host_str()
            .ok_or("missing origin host")?
            .to_ascii_lowercase();
        Ok(Self {
            rp_id: host,
            origin: raw_origin.trim_end_matches('/').to_owned(),
        })
    }

    pub fn begin_registration(
        &self,
        user_id: &str,
        email: &str,
        display_name: &str,
        existing: &[StoredCredential],
        ttl: Duration,
    ) -> (CredentialCreationEnvelope, WebAuthnSession) {
        let challenge = random_challenge();
        let exclude_credentials = existing
            .iter()
            .map(|cred| CredentialDescriptor {
                kind: "public-key".to_owned(),
                id: URL_SAFE_NO_PAD.encode(&cred.id),
            })
            .collect();
        let options = CredentialCreationEnvelope {
            public_key: CreationOptions {
                rp: RpEntity {
                    id: self.rp_id.clone(),
                    name: "OpenLLMProxy".to_owned(),
                },
                user: UserEntity {
                    id: URL_SAFE_NO_PAD.encode(user_id.as_bytes()),
                    name: email.to_owned(),
                    display_name: display_name.to_owned(),
                },
                challenge: challenge.clone(),
                pub_key_cred_params: vec![
                    PubKeyCredParam {
                        kind: "public-key".to_owned(),
                        alg: COSE_ALG_ES256,
                    },
                    PubKeyCredParam {
                        kind: "public-key".to_owned(),
                        alg: COSE_ALG_RS256,
                    },
                ],
                timeout: 300_000,
                exclude_credentials,
                authenticator_selection: AuthenticatorSelection {
                    user_verification: "required".to_owned(),
                },
                attestation: "none".to_owned(),
            },
        };
        let session = WebAuthnSession {
            challenge,
            rp_id: self.rp_id.clone(),
            user_id: user_id.to_owned(),
            allowed_credential_ids: Vec::new(),
            expires: Utc::now() + ttl,
        };
        (options, session)
    }

    pub fn begin_login(
        &self,
        user_id: &str,
        credentials: &[StoredCredential],
        ttl: Duration,
    ) -> (CredentialAssertionEnvelope, WebAuthnSession) {
        let challenge = random_challenge();
        let allow_credentials = credentials
            .iter()
            .map(|cred| CredentialDescriptor {
                kind: "public-key".to_owned(),
                id: URL_SAFE_NO_PAD.encode(&cred.id),
            })
            .collect();
        let allowed_credential_ids = credentials.iter().map(|c| c.id.clone()).collect();
        let options = CredentialAssertionEnvelope {
            public_key: AssertionOptions {
                challenge: challenge.clone(),
                timeout: 300_000,
                rp_id: self.rp_id.clone(),
                allow_credentials,
                user_verification: "required".to_owned(),
            },
        };
        let session = WebAuthnSession {
            challenge,
            rp_id: self.rp_id.clone(),
            user_id: user_id.to_owned(),
            allowed_credential_ids,
            expires: Utc::now() + ttl,
        };
        (options, session)
    }

    pub fn verify_registration(
        &self,
        session: &WebAuthnSession,
        raw_credential: &[u8],
        now: DateTime<Utc>,
    ) -> Result<StoredCredential, &'static str> {
        if session.expires <= now || session.rp_id != self.rp_id {
            return Err("webauthn session expired");
        }
        let parsed: RegistrationResponseJson =
            serde_json::from_slice(raw_credential).map_err(|_| "invalid registration json")?;
        if parsed.kind != "public-key" {
            return Err("invalid credential type");
        }
        let client_data_bytes = decode_b64url(&parsed.response.client_data_json)?;
        verify_client_data(
            &client_data_bytes,
            "webauthn.create",
            &session.challenge,
            &self.origin,
        )?;
        let attestation_bytes = decode_b64url(&parsed.response.attestation_object)?;
        let auth_data = extract_auth_data_from_attestation(&attestation_bytes)?;
        let (cred_id, cose_key, sign_count) =
            parse_registration_auth_data(&auth_data, &self.rp_id)?;
        if cred_id.is_empty() || cred_id.len() > 1024 {
            return Err("invalid credential id length");
        }
        let _ = parse_cose_public_key(&cose_key)?;
        Ok(StoredCredential {
            id: cred_id,
            public_key: cose_key,
            sign_count,
        })
    }

    pub fn verify_assertion(
        &self,
        session: &WebAuthnSession,
        credentials: &[StoredCredential],
        raw_credential: &[u8],
        now: DateTime<Utc>,
    ) -> Result<StoredCredential, &'static str> {
        if session.expires <= now || session.rp_id != self.rp_id {
            return Err("webauthn session expired");
        }
        let parsed: AssertionResponseJson =
            serde_json::from_slice(raw_credential).map_err(|_| "invalid assertion json")?;
        if parsed.kind != "public-key" {
            return Err("invalid credential type");
        }
        let raw_id = decode_b64url(&parsed.raw_id)?;
        let stored = credentials
            .iter()
            .find(|c| c.id == raw_id)
            .ok_or("unknown credential")?;
        if !session.allowed_credential_ids.is_empty()
            && !session
                .allowed_credential_ids
                .iter()
                .any(|id| id == &raw_id)
        {
            return Err("credential not allowed");
        }
        let client_data_bytes = decode_b64url(&parsed.response.client_data_json)?;
        verify_client_data(
            &client_data_bytes,
            "webauthn.get",
            &session.challenge,
            &self.origin,
        )?;
        let auth_data = decode_b64url(&parsed.response.authenticator_data)?;
        let sign_count = verify_assertion_auth_data(&auth_data, &self.rp_id)?;
        if (stored.sign_count > 0 || sign_count > 0) && sign_count <= stored.sign_count {
            return Err("clone warning");
        }
        let signature = decode_b64url(&parsed.response.signature)?;
        let client_data_hash = Sha256::digest(&client_data_bytes);
        let mut signed_payload = Vec::with_capacity(auth_data.len() + 32);
        signed_payload.extend_from_slice(&auth_data);
        signed_payload.extend_from_slice(&client_data_hash);

        let pub_key = parse_cose_public_key(&stored.public_key)?;
        pub_key.verify(&signed_payload, &signature)?;

        Ok(StoredCredential {
            id: stored.id.clone(),
            public_key: stored.public_key.clone(),
            sign_count,
        })
    }
}

pub fn is_allowed_webauthn_origin(origin: &Url) -> bool {
    let Some(host) = origin.host_str() else {
        return false;
    };
    if host.is_empty() {
        return false;
    }
    if origin.scheme() == "https" {
        return true;
    }
    if origin.scheme() != "http" {
        return false;
    }
    let lower = host.to_ascii_lowercase();
    lower == "localhost" || (lower.len() > ".localhost".len() && lower.ends_with(".localhost"))
}

fn random_challenge() -> String {
    let mut bytes = [0_u8; 32];
    rand::rng().fill_bytes(&mut bytes);
    URL_SAFE_NO_PAD.encode(bytes)
}

fn decode_b64url(raw: &str) -> Result<Vec<u8>, &'static str> {
    URL_SAFE_NO_PAD
        .decode(raw.trim_end_matches('=').as_bytes())
        .map_err(|_| "invalid base64url")
}

#[derive(Deserialize)]
struct RegistrationResponseJson {
    #[serde(rename = "type")]
    kind: String,
    response: RegistrationInnerJson,
}

#[derive(Deserialize)]
struct RegistrationInnerJson {
    #[serde(rename = "clientDataJSON")]
    client_data_json: String,
    #[serde(rename = "attestationObject")]
    attestation_object: String,
}

#[derive(Deserialize)]
struct AssertionResponseJson {
    #[serde(rename = "rawId")]
    raw_id: String,
    #[serde(rename = "type")]
    kind: String,
    response: AssertionInnerJson,
}

#[derive(Deserialize)]
struct AssertionInnerJson {
    #[serde(rename = "clientDataJSON")]
    client_data_json: String,
    #[serde(rename = "authenticatorData")]
    authenticator_data: String,
    signature: String,
}

#[derive(Deserialize)]
struct ClientData {
    #[serde(rename = "type")]
    kind: String,
    challenge: String,
    origin: String,
    #[serde(rename = "crossOrigin", default)]
    cross_origin: bool,
}

fn verify_client_data(
    raw: &[u8],
    expected_type: &str,
    expected_challenge: &str,
    expected_origin: &str,
) -> Result<(), &'static str> {
    let parsed: ClientData = serde_json::from_slice(raw).map_err(|_| "invalid client data")?;
    if parsed.kind != expected_type || parsed.cross_origin {
        return Err("client data type mismatch");
    }
    if !bool::from(
        parsed
            .challenge
            .as_bytes()
            .ct_eq(expected_challenge.as_bytes()),
    ) {
        return Err("challenge mismatch");
    }
    if parsed.origin.trim_end_matches('/') != expected_origin {
        return Err("origin mismatch");
    }
    Ok(())
}
