use std::time::{Duration, SystemTime, UNIX_EPOCH};

use olp_domain::oif::decode_strict;
use serde::Deserialize;

use super::{
    CacheKey, CachedToken, CloudAuthError, CloudCredential, CloudSource, EARLY_REFRESH,
    STORED_CREDENTIAL_LIMIT, classify_exchange_status, printable,
};

pub const AZURE_PUBLIC_AUTHORITY: &str = "https://login.microsoftonline.com";
pub const AZURE_IMDS_BASE: &str = "http://169.254.169.254/metadata/identity/oauth2/token";

#[derive(Debug, Clone, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct AzureClientSecret {
    pub tenant_id: String,
    pub client_id: String,
    pub client_secret: String,
}

#[derive(Debug, Deserialize)]
struct EntraTokenReply {
    access_token: String,
    #[serde(default)]
    expires_in: Option<serde_json::Value>,
    #[serde(default)]
    expires_on: Option<serde_json::Value>,
}

pub fn parse_azure_client_secret(secret: &[u8]) -> Result<AzureClientSecret, CloudAuthError> {
    if secret.len() > STORED_CREDENTIAL_LIMIT {
        return Err(CloudAuthError::Rejected);
    }
    let parsed: AzureClientSecret = decode_strict(secret).map_err(|_| CloudAuthError::Rejected)?;
    if !printable(&parsed.tenant_id, 1, 128)
        || !printable(&parsed.client_id, 1, 128)
        || !printable(&parsed.client_secret, 1, 1024)
    {
        return Err(CloudAuthError::Rejected);
    }
    Ok(parsed)
}

impl CloudSource {
    pub async fn azure_token(
        &self,
        key: CacheKey,
        credential: CloudCredential<'_>,
        scope: &str,
    ) -> Result<String, CloudAuthError> {
        let now = SystemTime::now();
        if let Some(cached) = self.azure_tokens.get(&key)
            && cached.is_fresh(now)
        {
            return Ok(cached.value);
        }
        let token = match credential {
            CloudCredential::Stored(secret) => {
                let creds = parse_azure_client_secret(secret)?;
                self.exchange_azure_client_secret(&creds, scope, now)
                    .await?
            }
            CloudCredential::Ambient => self.resolve_azure_default(scope, now).await?,
        };
        let value = token.value.clone();
        self.azure_tokens.put(key, token);
        Ok(value)
    }

    async fn exchange_azure_client_secret(
        &self,
        creds: &AzureClientSecret,
        scope: &str,
        now: SystemTime,
    ) -> Result<CachedToken, CloudAuthError> {
        let authority = self.endpoints.azure_authority.trim_end_matches('/');
        let token_url = format!("{authority}/{}/oauth2/v2.0/token", creds.tenant_id);
        let form = [
            ("grant_type", "client_credentials"),
            ("client_id", creds.client_id.as_str()),
            ("client_secret", creds.client_secret.as_str()),
            ("scope", scope),
        ];
        self.post_entra_form(&token_url, &form, now).await
    }

    async fn resolve_azure_default(
        &self,
        scope: &str,
        now: SystemTime,
    ) -> Result<CachedToken, CloudAuthError> {
        if let (Some(tenant_id), Some(client_id), Some(client_secret)) = (
            self.env_var("AZURE_TENANT_ID"),
            self.env_var("AZURE_CLIENT_ID"),
            self.env_var("AZURE_CLIENT_SECRET"),
        ) {
            let creds = AzureClientSecret {
                tenant_id,
                client_id,
                client_secret,
            };
            return self.exchange_azure_client_secret(&creds, scope, now).await;
        }
        if let (Some(tenant_id), Some(client_id), Some(token_file)) = (
            self.env_var("AZURE_TENANT_ID"),
            self.env_var("AZURE_CLIENT_ID"),
            self.env_var("AZURE_FEDERATED_TOKEN_FILE"),
        ) {
            let assertion = tokio::fs::read_to_string(&token_file)
                .await
                .map_err(|_| CloudAuthError::Rejected)?;
            let authority = self.endpoints.azure_authority.trim_end_matches('/');
            let token_url = format!("{authority}/{tenant_id}/oauth2/v2.0/token");
            let form = [
                ("grant_type", "client_credentials"),
                ("client_id", client_id.as_str()),
                (
                    "client_assertion_type",
                    "urn:ietf:params:oauth:client-assertion-type:jwt-bearer",
                ),
                ("client_assertion", assertion.trim()),
                ("scope", scope),
            ];
            return self.post_entra_form(&token_url, &form, now).await;
        }
        self.fetch_azure_imds_token(scope, now).await
    }

    async fn post_entra_form(
        &self,
        token_url: &str,
        form: &[(&str, &str)],
        now: SystemTime,
    ) -> Result<CachedToken, CloudAuthError> {
        let req = self
            .public_client
            .reqwest_client()
            .post(token_url)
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
        let reply: EntraTokenReply = resp.json().await.map_err(|_| CloudAuthError::Unavailable)?;
        parse_entra_token(reply, now)
    }

    async fn fetch_azure_imds_token(
        &self,
        scope: &str,
        now: SystemTime,
    ) -> Result<CachedToken, CloudAuthError> {
        let resource = scope.strip_suffix("/.default").unwrap_or(scope);
        let encoded_resource: String =
            url::form_urlencoded::byte_serialize(resource.as_bytes()).collect();
        let base = self.endpoints.azure_imds_base.trim_end_matches('?');
        let mut url = format!("{base}?api-version=2018-02-01&resource={encoded_resource}");
        if let Some(client_id) = self.env_var("AZURE_CLIENT_ID") {
            let encoded_cid: String =
                url::form_urlencoded::byte_serialize(client_id.as_bytes()).collect();
            url.push_str("&client_id=");
            url.push_str(&encoded_cid);
        }
        let req = self
            .metadata_client
            .reqwest_client()
            .get(url)
            .header("Metadata", "true")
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
        let reply: EntraTokenReply = resp.json().await.map_err(|_| CloudAuthError::Unavailable)?;
        parse_entra_token(reply, now)
    }
}

fn parse_entra_token(
    reply: EntraTokenReply,
    now: SystemTime,
) -> Result<CachedToken, CloudAuthError> {
    if !printable(&reply.access_token, 1, 16_384) {
        return Err(CloudAuthError::Unavailable);
    }
    let refresh_at = if let Some(secs) = reply.expires_in.as_ref().and_then(parse_u64_json)
        && secs > 0
    {
        now + Duration::from_secs(secs).saturating_sub(EARLY_REFRESH)
    } else if let Some(epoch) = reply.expires_on.as_ref().and_then(parse_u64_json)
        && epoch > 0
    {
        let expiry = UNIX_EPOCH + Duration::from_secs(epoch);
        expiry.checked_sub(EARLY_REFRESH).unwrap_or(now)
    } else {
        return Err(CloudAuthError::Unavailable);
    };
    Ok(CachedToken {
        value: reply.access_token,
        refresh_at,
    })
}

fn parse_u64_json(val: &serde_json::Value) -> Option<u64> {
    val.as_u64()
        .or_else(|| val.as_str().and_then(|s| s.parse::<u64>().ok()))
}
