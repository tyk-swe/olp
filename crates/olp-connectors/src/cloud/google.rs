use std::path::PathBuf;
use std::time::{Duration, SystemTime, UNIX_EPOCH};

use jsonwebtoken::{Algorithm, EncodingKey, Header, encode};
use serde::{Deserialize, Serialize};

use super::{
    CacheKey, CachedToken, CloudAuthError, CloudCredential, CloudSource, EARLY_REFRESH,
    STORED_CREDENTIAL_LIMIT, classify_exchange_status, printable,
};
use crate::hosting::GOOGLE_CLOUD_SCOPE;

pub const GOOGLE_TOKEN_URI: &str = "https://oauth2.googleapis.com/token";
pub const GOOGLE_METADATA_BASE: &str = "http://metadata.google.internal/computeMetadata/v1";

#[derive(Debug, Clone, Deserialize)]
pub struct ServiceAccountKey {
    #[serde(rename = "type")]
    pub kind: String,
    pub client_email: String,
    pub private_key: String,
    #[serde(default)]
    pub private_key_id: String,
    #[serde(default)]
    pub token_uri: String,
}

#[derive(Debug, Clone, Deserialize)]
struct AuthorizedUserKey {
    client_id: String,
    client_secret: String,
    refresh_token: String,
    #[serde(default)]
    token_uri: String,
}

#[derive(Debug, Serialize)]
struct ServiceAccountClaims<'a> {
    iss: &'a str,
    sub: &'a str,
    aud: &'a str,
    scope: &'a str,
    iat: u64,
    exp: u64,
}

#[derive(Debug, Deserialize)]
struct TokenReply {
    access_token: String,
    #[serde(default)]
    expires_in: u64,
}

pub fn build_service_account_jwt(
    key: &ServiceAccountKey,
    token_uri: &str,
    scope: &str,
    now: SystemTime,
) -> Result<String, CloudAuthError> {
    if key.kind != "service_account"
        || !printable(&key.client_email, 3, 256)
        || key.private_key.trim().is_empty()
    {
        return Err(CloudAuthError::Rejected);
    }
    let iat = now
        .duration_since(UNIX_EPOCH)
        .map_err(|_| CloudAuthError::Unavailable)?
        .as_secs();
    let claims = ServiceAccountClaims {
        iss: &key.client_email,
        sub: &key.client_email,
        aud: token_uri,
        scope,
        iat,
        exp: iat.saturating_add(3600),
    };
    let mut header = Header::new(Algorithm::RS256);
    if !key.private_key_id.is_empty() {
        header.kid = Some(key.private_key_id.clone());
    }
    let encoding_key = EncodingKey::from_rsa_pem(key.private_key.as_bytes())
        .map_err(|_| CloudAuthError::Rejected)?;
    encode(&header, &claims, &encoding_key).map_err(|_| CloudAuthError::Rejected)
}

impl CloudSource {
    pub async fn google_token(
        &self,
        key: CacheKey,
        credential: CloudCredential<'_>,
    ) -> Result<String, CloudAuthError> {
        let now = SystemTime::now();
        if let Some(cached) = self.google_tokens.get(&key)
            && cached.is_fresh(now)
        {
            return Ok(cached.value);
        }
        let token = match credential {
            CloudCredential::Stored(secret) => self.exchange_service_account(secret, now).await?,
            CloudCredential::Ambient => self.resolve_adc(now).await?,
        };
        let value = token.value.clone();
        self.google_tokens.put(key, token);
        Ok(value)
    }

    async fn exchange_service_account(
        &self,
        secret: &[u8],
        now: SystemTime,
    ) -> Result<CachedToken, CloudAuthError> {
        if secret.len() > STORED_CREDENTIAL_LIMIT {
            return Err(CloudAuthError::Rejected);
        }
        let sa: ServiceAccountKey =
            serde_json::from_slice(secret).map_err(|_| CloudAuthError::Rejected)?;
        let token_uri = if sa.token_uri.is_empty() {
            self.endpoints.google_token_uri.as_str()
        } else {
            sa.token_uri.as_str()
        };
        let assertion = build_service_account_jwt(&sa, token_uri, GOOGLE_CLOUD_SCOPE, now)?;
        let form = [
            ("grant_type", "urn:ietf:params:oauth:grant-type:jwt-bearer"),
            ("assertion", assertion.as_str()),
        ];
        self.post_google_token_form(token_uri, &form, now).await
    }

    async fn resolve_adc(&self, now: SystemTime) -> Result<CachedToken, CloudAuthError> {
        if let Some(path) = self.env_var("GOOGLE_APPLICATION_CREDENTIALS") {
            let bytes = tokio::fs::read(&path)
                .await
                .map_err(|_| CloudAuthError::Rejected)?;
            return self.exchange_adc_file(&bytes, now).await;
        }
        if let Some(well_known) = well_known_adc_path(&self.env)
            && let Ok(bytes) = tokio::fs::read(&well_known).await
        {
            return self.exchange_adc_file(&bytes, now).await;
        }
        self.fetch_gce_metadata_token(now).await
    }

    async fn exchange_adc_file(
        &self,
        bytes: &[u8],
        now: SystemTime,
    ) -> Result<CachedToken, CloudAuthError> {
        #[derive(Deserialize)]
        struct Header {
            #[serde(rename = "type")]
            kind: String,
        }
        let header: Header = serde_json::from_slice(bytes).map_err(|_| CloudAuthError::Rejected)?;
        match header.kind.as_str() {
            "service_account" => self.exchange_service_account(bytes, now).await,
            "authorized_user" => {
                let user: AuthorizedUserKey =
                    serde_json::from_slice(bytes).map_err(|_| CloudAuthError::Rejected)?;
                let token_uri = if user.token_uri.is_empty() {
                    self.endpoints.google_token_uri.as_str()
                } else {
                    user.token_uri.as_str()
                };
                let form = [
                    ("grant_type", "refresh_token"),
                    ("client_id", user.client_id.as_str()),
                    ("client_secret", user.client_secret.as_str()),
                    ("refresh_token", user.refresh_token.as_str()),
                ];
                self.post_google_token_form(token_uri, &form, now).await
            }
            _ => Err(CloudAuthError::Rejected),
        }
    }

    async fn post_google_token_form(
        &self,
        token_uri: &str,
        form: &[(&str, &str)],
        now: SystemTime,
    ) -> Result<CachedToken, CloudAuthError> {
        let req = self
            .public_client
            .reqwest_client()
            .post(token_uri)
            .form(form)
            .build()
            .map_err(|_| CloudAuthError::Unavailable)?;
        let resp = self
            .public_client
            .execute(req)
            .await
            .map_err(|_| CloudAuthError::Unavailable)?;
        let status = resp.status().as_u16();
        if status != 200 {
            return Err(classify_exchange_status(status));
        }
        let reply: TokenReply = resp.json().await.map_err(|_| CloudAuthError::Unavailable)?;
        parse_google_token_reply(reply, now)
    }

    async fn fetch_gce_metadata_token(
        &self,
        now: SystemTime,
    ) -> Result<CachedToken, CloudAuthError> {
        let base = self.endpoints.google_metadata_base.trim_end_matches('/');
        let encoded_scope: String =
            url::form_urlencoded::byte_serialize(GOOGLE_CLOUD_SCOPE.as_bytes()).collect();
        let url = format!("{base}/instance/service-accounts/default/token?scopes={encoded_scope}");
        let req = self
            .metadata_client
            .reqwest_client()
            .get(url)
            .header("Metadata-Flavor", "Google")
            .build()
            .map_err(|_| CloudAuthError::Unavailable)?;
        let resp = self
            .metadata_client
            .execute(req)
            .await
            .map_err(|_| CloudAuthError::Unavailable)?;
        let status = resp.status().as_u16();
        if status != 200 {
            return Err(classify_exchange_status(status));
        }
        let reply: TokenReply = resp.json().await.map_err(|_| CloudAuthError::Unavailable)?;
        parse_google_token_reply(reply, now)
    }
}

fn parse_google_token_reply(
    reply: TokenReply,
    now: SystemTime,
) -> Result<CachedToken, CloudAuthError> {
    if !printable(&reply.access_token, 1, 16_384) || reply.expires_in == 0 {
        return Err(CloudAuthError::Unavailable);
    }
    let ttl = Duration::from_secs(reply.expires_in);
    let refresh_at = now + ttl.saturating_sub(EARLY_REFRESH);
    Ok(CachedToken {
        value: reply.access_token,
        refresh_at,
    })
}

fn well_known_adc_path(env: &super::EnvLookup) -> Option<PathBuf> {
    let home = env("HOME")?;
    if home.is_empty() {
        return None;
    }
    Some(
        PathBuf::from(home)
            .join(".config")
            .join("gcloud")
            .join("application_default_credentials.json"),
    )
}
