use std::sync::Arc;
use std::time::Duration;

use futures_util::StreamExt;
use reqwest::redirect;
use url::Url;

use super::client::map_reqwest_error;
use super::policy::{DnsLookup, EgressError, PinnedResolver, Policy, SystemDnsLookup};
use super::tls::{TlsProfile, build_rustls_config};

pub const IDENTITY_MAX_RESPONSE_BYTES: usize = 1 << 20;
pub const IDENTITY_TOTAL_TIMEOUT: Duration = Duration::from_secs(8);
const IDENTITY_CONNECT_TIMEOUT: Duration = Duration::from_secs(3);

pub fn check_identity_url(raw: &str) -> Result<Url, EgressError> {
    if raw.len() > 2048 {
        return Err(EgressError::InvalidEndpoint("invalid OIDC URL".to_owned()));
    }
    let parsed =
        Url::parse(raw).map_err(|_| EgressError::InvalidEndpoint("invalid OIDC URL".to_owned()))?;
    if parsed.host_str().is_none()
        || !parsed.username().is_empty()
        || parsed.password().is_some()
        || parsed.fragment().is_some()
    {
        return Err(EgressError::InvalidEndpoint("invalid OIDC URL".to_owned()));
    }
    if parsed.scheme() != "https" {
        return Err(EgressError::InvalidEndpoint(
            "OIDC endpoints must use HTTPS".to_owned(),
        ));
    }
    let host = parsed.host_str().unwrap_or_default();
    Policy::default().validate_host(host, parsed.port())?;
    Ok(parsed)
}

#[derive(Clone)]
pub struct IdentityHttpClient {
    inner: reqwest::Client,
    max_response_bytes: usize,
}

impl IdentityHttpClient {
    pub fn new() -> Result<Self, EgressError> {
        Self::with_lookup(Arc::new(SystemDnsLookup))
    }

    pub fn with_lookup(lookup: Arc<dyn DnsLookup>) -> Result<Self, EgressError> {
        let tls_config = build_rustls_config(TlsProfile::Default, None, None)?;
        let resolver = PinnedResolver::with_lookup(Policy::default(), lookup);
        let inner = reqwest::Client::builder()
            .no_proxy()
            .dns_resolver(Arc::new(resolver))
            .redirect(redirect::Policy::custom(|attempt| {
                attempt.error(EgressError::RedirectRefused)
            }))
            .connect_timeout(IDENTITY_CONNECT_TIMEOUT)
            .timeout(IDENTITY_TOTAL_TIMEOUT)
            .pool_idle_timeout(Duration::from_secs(60))
            .pool_max_idle_per_host(8)
            .use_preconfigured_tls(tls_config)
            .build()
            .map_err(|err| EgressError::Http(err.to_string()))?;
        Ok(Self {
            inner,
            max_response_bytes: IDENTITY_MAX_RESPONSE_BYTES,
        })
    }

    pub const fn max_response_bytes(&self) -> usize {
        self.max_response_bytes
    }

    pub async fn get_bounded(
        &self,
        raw_url: &str,
    ) -> Result<(http::StatusCode, Vec<u8>), EgressError> {
        let url = check_identity_url(raw_url)?;
        let resp = self
            .inner
            .get(url)
            .send()
            .await
            .map_err(|err| map_reqwest_error(&err))?;
        read_bounded_response(resp, self.max_response_bytes).await
    }

    pub async fn execute_bounded(
        &self,
        request: reqwest::Request,
    ) -> Result<(http::StatusCode, Vec<u8>), EgressError> {
        check_identity_url(request.url().as_str())?;
        let resp = self
            .inner
            .execute(request)
            .await
            .map_err(|err| map_reqwest_error(&err))?;
        read_bounded_response(resp, self.max_response_bytes).await
    }
}

async fn read_bounded_response(
    resp: reqwest::Response,
    max_bytes: usize,
) -> Result<(http::StatusCode, Vec<u8>), EgressError> {
    if let Some(len) = resp.content_length()
        && len > max_bytes as u64
    {
        return Err(EgressError::Http("OIDC response is too large".to_owned()));
    }
    let status = resp.status();
    let mut body = Vec::new();
    let mut stream = resp.bytes_stream();
    while let Some(chunk_res) = stream.next().await {
        let chunk = chunk_res.map_err(|err| map_reqwest_error(&err))?;
        if body.len().saturating_add(chunk.len()) > max_bytes {
            return Err(EgressError::Http("OIDC response is too large".to_owned()));
        }
        body.extend_from_slice(&chunk);
    }
    Ok((status, body))
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn identity_url_requires_https_and_rejects_private_or_malformed_targets() {
        assert!(
            check_identity_url("https://accounts.example.com/.well-known/openid-configuration")
                .is_ok()
        );
        assert!(
            check_identity_url("http://accounts.example.com/.well-known/openid-configuration")
                .is_err()
        );
        assert!(check_identity_url("https://user:pass@accounts.example.com/jwks").is_err());
        assert!(check_identity_url("https://accounts.example.com/jwks#frag").is_err());
        assert!(matches!(
            check_identity_url("https://127.0.0.1/jwks"),
            Err(EgressError::UnsafeDestination)
        ));
        assert!(matches!(
            check_identity_url("https://169.254.169.254/latest"),
            Err(EgressError::UnsafeDestination)
        ));
    }

    #[test]
    fn identity_http_client_constructs_with_1mib_cap() {
        let Ok(client) = IdentityHttpClient::new() else {
            panic!("identity client should construct");
        };
        assert_eq!(client.max_response_bytes(), 1 << 20);
    }
}
