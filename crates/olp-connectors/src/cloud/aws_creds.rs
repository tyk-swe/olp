use std::time::{Duration, SystemTime};

use chrono::{DateTime, Utc};
use olp_domain::oif::decode_strict;
use serde::Deserialize;

use super::sigv4::AwsCredentials;
use super::{
    CacheKey, CloudAuthError, CloudCredential, CloudSource, EARLY_REFRESH, STORED_CREDENTIAL_LIMIT,
    printable,
};

pub fn parse_static_aws_credentials(secret: &[u8]) -> Result<AwsCredentials, CloudAuthError> {
    #[derive(Deserialize)]
    #[serde(deny_unknown_fields)]
    struct StaticAws {
        access_key_id: String,
        secret_access_key: String,
        #[serde(default)]
        session_token: String,
    }
    if secret.len() > STORED_CREDENTIAL_LIMIT {
        return Err(CloudAuthError::Rejected);
    }
    let parsed: StaticAws = decode_strict(secret).map_err(|_| CloudAuthError::Rejected)?;
    if !printable(&parsed.access_key_id, 16, 256)
        || !printable(&parsed.secret_access_key, 16, 1024)
        || (!parsed.session_token.is_empty() && !printable(&parsed.session_token, 1, 8192))
    {
        return Err(CloudAuthError::Rejected);
    }
    Ok(AwsCredentials {
        access_key_id: parsed.access_key_id,
        secret_access_key: parsed.secret_access_key,
        session_token: (!parsed.session_token.is_empty()).then_some(parsed.session_token),
    })
}

#[derive(Deserialize)]
#[serde(rename_all = "PascalCase")]
struct ImdsCreds {
    access_key_id: String,
    secret_access_key: String,
    token: Option<String>,
    expiration: Option<String>,
}

impl CloudSource {
    pub async fn aws_credentials(
        &self,
        key: CacheKey,
        credential: CloudCredential<'_>,
    ) -> Result<AwsCredentials, CloudAuthError> {
        if let CloudCredential::Stored(secret) = credential {
            return parse_static_aws_credentials(secret);
        }
        let now = SystemTime::now();
        if let Some((cached, refresh_at)) = self.aws_creds.get(&key)
            && now < refresh_at
        {
            return Ok(cached);
        }
        if let (Some(access), Some(secret)) = (
            self.env_var("AWS_ACCESS_KEY_ID"),
            self.env_var("AWS_SECRET_ACCESS_KEY"),
        ) {
            let creds = AwsCredentials {
                access_key_id: access,
                secret_access_key: secret,
                session_token: self.env_var("AWS_SESSION_TOKEN"),
            };
            self.aws_creds
                .put(key, (creds.clone(), now + Duration::from_secs(300)));
            return Ok(creds);
        }
        let (creds, expiry) = self.fetch_imds_credentials().await?;
        let refresh_at = expiry
            .checked_sub(EARLY_REFRESH)
            .unwrap_or(now + Duration::from_secs(60));
        self.aws_creds.put(key, (creds.clone(), refresh_at));
        Ok(creds)
    }

    async fn fetch_imds_credentials(&self) -> Result<(AwsCredentials, SystemTime), CloudAuthError> {
        let base = self.endpoints.aws_imds_base.trim_end_matches('/');
        let imds_token = self.fetch_imds_token(base).await?;
        let role = self.fetch_imds_role(base, &imds_token).await?;
        let creds_req = self
            .metadata_client
            .reqwest_client()
            .get(format!(
                "{base}/latest/meta-data/iam/security-credentials/{role}"
            ))
            .header("X-aws-ec2-metadata-token", &imds_token)
            .build()
            .map_err(|_| CloudAuthError::Unavailable)?;
        let creds_resp = self
            .metadata_client
            .execute(creds_req)
            .await
            .map_err(|_| CloudAuthError::Unavailable)?;
        if !creds_resp.status().is_success() {
            return Err(CloudAuthError::Unavailable);
        }

        let parsed: ImdsCreds = creds_resp
            .json()
            .await
            .map_err(|_| CloudAuthError::Unavailable)?;
        let expiry = parsed
            .expiration
            .as_deref()
            .and_then(|ts| DateTime::parse_from_rfc3339(ts).ok())
            .map_or_else(
                || SystemTime::now() + Duration::from_secs(300),
                |dt| SystemTime::from(dt.with_timezone(&Utc)),
            );
        Ok((
            AwsCredentials {
                access_key_id: parsed.access_key_id,
                secret_access_key: parsed.secret_access_key,
                session_token: parsed.token,
            },
            expiry,
        ))
    }

    async fn fetch_imds_token(&self, base: &str) -> Result<String, CloudAuthError> {
        let token_req = self
            .metadata_client
            .reqwest_client()
            .put(format!("{base}/latest/api/token"))
            .header("X-aws-ec2-metadata-token-ttl-seconds", "21600")
            .build()
            .map_err(|_| CloudAuthError::Unavailable)?;
        let token_resp = self
            .metadata_client
            .execute(token_req)
            .await
            .map_err(|_| CloudAuthError::Unavailable)?;
        if !token_resp.status().is_success() {
            return Err(CloudAuthError::Unavailable);
        }
        token_resp
            .text()
            .await
            .map_err(|_| CloudAuthError::Unavailable)
    }

    async fn fetch_imds_role(&self, base: &str, token: &str) -> Result<String, CloudAuthError> {
        let role_req = self
            .metadata_client
            .reqwest_client()
            .get(format!("{base}/latest/meta-data/iam/security-credentials/"))
            .header("X-aws-ec2-metadata-token", token)
            .build()
            .map_err(|_| CloudAuthError::Unavailable)?;
        let role_resp = self
            .metadata_client
            .execute(role_req)
            .await
            .map_err(|_| CloudAuthError::Unavailable)?;
        if !role_resp.status().is_success() {
            return Err(CloudAuthError::Unavailable);
        }
        let role_list = role_resp
            .text()
            .await
            .map_err(|_| CloudAuthError::Unavailable)?;
        role_list
            .lines()
            .next()
            .map(str::trim)
            .filter(|line| !line.is_empty())
            .map(str::to_owned)
            .ok_or(CloudAuthError::Rejected)
    }
}
