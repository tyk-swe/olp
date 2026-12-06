use std::time::{Duration, SystemTime, UNIX_EPOCH};

use serde::Deserialize;

use super::{
    CacheKey, CachedToken, CloudAuthError, CloudSource, classify_exchange_status, printable,
};

pub const IBM_IAM_ENDPOINT: &str = "https://iam.cloud.ibm.com/identity/token";

#[derive(Debug, Deserialize)]
struct IbmTokenReply {
    access_token: String,
    expires_in: i64,
    #[serde(default)]
    expiration: i64,
}

impl CloudSource {
    pub async fn ibm_token(&self, key: CacheKey, api_key: &[u8]) -> Result<String, CloudAuthError> {
        let Ok(api_key_str) = std::str::from_utf8(api_key) else {
            return Err(CloudAuthError::Rejected);
        };
        if !printable(api_key_str, 16, 1024) {
            return Err(CloudAuthError::Rejected);
        }
        let now = SystemTime::now();
        if let Some(cached) = self.ibm_tokens.get(&key)
            && cached.is_fresh(now)
        {
            return Ok(cached.value);
        }
        let form = [
            ("grant_type", "urn:ibm:params:oauth:grant-type:apikey"),
            ("apikey", api_key_str),
        ];
        let req = self
            .public_client
            .reqwest_client()
            .post(&self.endpoints.ibm_iam)
            .header("Accept", "application/json")
            .form(&form)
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
        let reply: IbmTokenReply = resp.json().await.map_err(|_| CloudAuthError::Unavailable)?;
        if !printable(&reply.access_token, 1, 16_384) || reply.expires_in <= 0 {
            return Err(CloudAuthError::Unavailable);
        }
        let lifetime = Duration::from_secs(u64::try_from(reply.expires_in).unwrap_or(0));
        let expiry = if reply.expiration > 0 {
            UNIX_EPOCH + Duration::from_secs(u64::try_from(reply.expiration).unwrap_or(0))
        } else {
            now + lifetime
        };
        let early = lifetime / 5;
        let refresh_at = expiry.checked_sub(early).unwrap_or(now);
        let value = reply.access_token.clone();
        self.ibm_tokens.put(
            key,
            CachedToken {
                value: reply.access_token,
                refresh_at,
            },
        );
        Ok(value)
    }
}
