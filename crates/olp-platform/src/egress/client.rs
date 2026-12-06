use std::collections::HashMap;
use std::sync::Arc;
use std::time::Duration;

use reqwest::redirect;
use serde::{Deserialize, Serialize};
use url::Url;

use super::ordered::OrderedHttp1Client;
use super::policy::{DnsLookup, EgressError, PinnedResolver, Policy, SystemDnsLookup};
use super::tls::{TlsProfile, build_rustls_config, validate_trust_roots_pem};
use crate::httpwire::{JsonLimits, RequestHeaderOrder, validate_unique_json};

const DEFAULT_CONNECT_TIMEOUT: Duration = Duration::from_secs(5);
const DEFAULT_IDLE_TIMEOUT: Duration = Duration::from_secs(90);
const DEFAULT_MAX_IDLE_PER_HOST: usize = 128;

#[derive(Debug, Clone, Default, PartialEq, Eq, Serialize, Deserialize)]
pub struct ConnectionOptions {
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub proxy_url: String,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub trust_roots_pem: String,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub credential_id: String,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub connect_timeout_ms: Option<i64>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub tls_handshake_timeout_ms: Option<i64>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub response_header_timeout_ms: Option<i64>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub idle_conn_timeout_ms: Option<i64>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub max_idle_conns: Option<usize>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub max_idle_conns_per_host: Option<usize>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub max_conns_per_host: Option<usize>,
}

#[derive(Debug, Clone, Default, PartialEq, Eq)]
pub struct ConnectionSecret {
    pub proxy_username: String,
    pub proxy_password: String,
    pub client_certificate_pem: String,
    pub client_key_pem: String,
}

#[derive(Clone, Default)]
pub struct FingerprintConfig {
    pub profile: TlsProfile,
    pub header_order: Option<Arc<dyn RequestHeaderOrder>>,
    pub header_order_key: String,
    pub disable_compression: bool,
    pub raw_redirects: bool,
}

pub fn validate_connection_secret(secret: &[u8]) -> Result<ConnectionSecret, EgressError> {
    if secret.is_empty() {
        return Err(EgressError::Credential(
            "network credential must not be empty".to_owned(),
        ));
    }
    parse_connection_secret(secret)
}

pub(crate) fn parse_connection_secret(secret: &[u8]) -> Result<ConnectionSecret, EgressError> {
    if secret.is_empty() {
        return Ok(ConnectionSecret::default());
    }
    if secret.len() > (256 << 10) || std::str::from_utf8(secret).is_err() {
        return Err(EgressError::Credential(
            "network credential must be a UTF-8 JSON object of at most 256 KiB".to_owned(),
        ));
    }
    validate_unique_json(secret, JsonLimits::with_max_bytes(256 << 10)).map_err(|_| {
        EgressError::Credential("duplicate or invalid network credential JSON".to_owned())
    })?;
    let map: HashMap<String, serde_json::Value> = serde_json::from_slice(secret).map_err(|_| {
        EgressError::Credential("network credential must be a JSON object".to_owned())
    })?;

    let mut proxy_username = String::new();
    let mut proxy_password = String::new();
    let mut client_certificate_pem = String::new();
    let mut client_key_pem = String::new();
    for (key, val) in map {
        let Some(text) = val.as_str() else {
            return Err(EgressError::Credential(
                "network credential fields must be strings".to_owned(),
            ));
        };
        match key.as_str() {
            "proxy_username" => text.clone_into(&mut proxy_username),
            "proxy_password" => text.clone_into(&mut proxy_password),
            "client_certificate_pem" => text.clone_into(&mut client_certificate_pem),
            "client_key_pem" => text.clone_into(&mut client_key_pem),
            _ => {
                return Err(EgressError::Credential(
                    "unknown network credential field".to_owned(),
                ));
            }
        }
    }
    let out = ConnectionSecret {
        proxy_username,
        proxy_password,
        client_certificate_pem,
        client_key_pem,
    };
    validate_parsed_secret(&out)?;
    Ok(out)
}

fn validate_parsed_secret(secret: &ConnectionSecret) -> Result<(), EgressError> {
    for field in [&secret.proxy_username, &secret.proxy_password] {
        if field.len() > 4096 || field.contains(['\r', '\n', '\0']) {
            return Err(EgressError::Credential(
                "proxy credentials must be at most 4096 bytes without line breaks or NUL"
                    .to_owned(),
            ));
        }
    }
    if secret.proxy_username.contains(':') {
        return Err(EgressError::Credential(
            "proxy username must not contain a colon".to_owned(),
        ));
    }
    if !secret.proxy_password.is_empty() && secret.proxy_username.is_empty() {
        return Err(EgressError::Credential(
            "proxy password requires a username".to_owned(),
        ));
    }
    if secret.client_certificate_pem.is_empty() != secret.client_key_pem.is_empty() {
        return Err(EgressError::Credential(
            "client certificate and private key must be supplied together".to_owned(),
        ));
    }
    if !secret.client_certificate_pem.is_empty() {
        build_rustls_config(
            TlsProfile::Default,
            None,
            Some((&secret.client_certificate_pem, &secret.client_key_pem)),
        )?;
        return Ok(());
    }
    if secret.proxy_username.is_empty() {
        return Err(EgressError::Credential(
            "network credential must provide proxy authentication or a client certificate"
                .to_owned(),
        ));
    }
    Ok(())
}

impl Policy {
    pub fn validate_connection(
        &self,
        options: Option<&ConnectionOptions>,
    ) -> Result<(), EgressError> {
        let Some(opts) = options else {
            return Ok(());
        };
        validate_timeout_bound("connect_timeout_ms", opts.connect_timeout_ms, 120_000)?;
        validate_timeout_bound(
            "tls_handshake_timeout_ms",
            opts.tls_handshake_timeout_ms,
            120_000,
        )?;
        validate_timeout_bound(
            "response_header_timeout_ms",
            opts.response_header_timeout_ms,
            600_000,
        )?;
        validate_timeout_bound("idle_conn_timeout_ms", opts.idle_conn_timeout_ms, 3_600_000)?;

        validate_pool_bound("max_idle_conns", opts.max_idle_conns)?;
        validate_pool_bound("max_idle_conns_per_host", opts.max_idle_conns_per_host)?;
        validate_pool_bound("max_conns_per_host", opts.max_conns_per_host)?;

        if let (Some(max_idle), Some(per_host)) =
            (opts.max_idle_conns, opts.max_idle_conns_per_host)
            && per_host > max_idle
        {
            return Err(EgressError::ConnectionConfig(
                "max_idle_conns_per_host must not exceed max_idle_conns".to_owned(),
            ));
        }
        if let (Some(max_conns), Some(per_host)) =
            (opts.max_conns_per_host, opts.max_idle_conns_per_host)
            && per_host > max_conns
        {
            return Err(EgressError::ConnectionConfig(
                "max_idle_conns_per_host must not exceed max_conns_per_host".to_owned(),
            ));
        }
        if opts.credential_id.len() > 128
            || opts.credential_id.trim() != opts.credential_id
            || opts.credential_id.contains(['\r', '\n', '\0'])
        {
            return Err(EgressError::ConnectionConfig(
                "network credential reference is invalid".to_owned(),
            ));
        }
        if !opts.proxy_url.is_empty() {
            self.validate_proxy_url(&opts.proxy_url)?;
        }
        if !opts.trust_roots_pem.is_empty() {
            validate_trust_roots_pem(&opts.trust_roots_pem)?;
        }
        Ok(())
    }

    pub fn validate_proxy_url(&self, raw: &str) -> Result<Url, EgressError> {
        let parsed = Url::parse(raw).map_err(|_| {
            EgressError::Proxy("proxy_url must be an absolute HTTP, HTTPS or SOCKS5 URL".to_owned())
        })?;
        if !matches!(parsed.scheme(), "http" | "https" | "socks5") {
            return Err(EgressError::Proxy(
                "proxy_url must use http, https or socks5 with local DNS; remote proxy DNS is unsupported"
                    .to_owned(),
            ));
        }
        if !matches!(parsed.path(), "" | "/") || parsed.cannot_be_a_base() {
            return Err(EgressError::Proxy(
                "proxy_url must not contain a path".to_owned(),
            ));
        }
        let check_raw = if parsed.scheme() == "socks5" {
            raw.replacen("socks5://", "https://", 1)
        } else {
            raw.to_owned()
        };
        self.validate_endpoint(&check_raw)
            .map_err(|err| EgressError::Proxy(format!("invalid proxy endpoint: {err}")))?;
        Ok(parsed)
    }

    pub fn build_client(
        &self,
        cfg: &FingerprintConfig,
        options: Option<&ConnectionOptions>,
        secret: &[u8],
        response_timeout: Option<Duration>,
    ) -> Result<EgressClient, EgressError> {
        self.build_client_with_lookup(
            cfg,
            options,
            secret,
            response_timeout,
            Arc::new(SystemDnsLookup),
        )
    }

    pub fn build_client_with_lookup(
        &self,
        cfg: &FingerprintConfig,
        options: Option<&ConnectionOptions>,
        secret: &[u8],
        response_timeout: Option<Duration>,
        lookup: Arc<dyn DnsLookup>,
    ) -> Result<EgressClient, EgressError> {
        self.validate_connection(options)?;
        let default_opts = ConnectionOptions::default();
        let opts = options.unwrap_or(&default_opts);
        if !opts.credential_id.is_empty() && secret.is_empty() {
            return Err(EgressError::Credential(
                "network credential could not be resolved".to_owned(),
            ));
        }
        let parsed_secret = parse_connection_secret(secret)?;
        if !parsed_secret.proxy_username.is_empty() && opts.proxy_url.is_empty() {
            return Err(EgressError::ConnectionConfig(
                "proxy credentials require a configured proxy".to_owned(),
            ));
        }

        let client_identity = (!parsed_secret.client_certificate_pem.is_empty()).then_some((
            parsed_secret.client_certificate_pem.as_str(),
            parsed_secret.client_key_pem.as_str(),
        ));
        let roots = (!opts.trust_roots_pem.is_empty()).then_some(opts.trust_roots_pem.as_str());
        let tls_config = build_rustls_config(cfg.profile, roots, client_identity)?;

        let redirect_policy = if cfg.raw_redirects {
            redirect::Policy::none()
        } else {
            redirect::Policy::custom(|attempt| attempt.error(EgressError::RedirectRefused))
        };

        let connect_timeout = opts
            .connect_timeout_ms
            .and_then(|ms| u64::try_from(ms).ok())
            .map_or(DEFAULT_CONNECT_TIMEOUT, Duration::from_millis);
        let idle_timeout = opts
            .idle_conn_timeout_ms
            .and_then(|ms| u64::try_from(ms).ok())
            .map_or(DEFAULT_IDLE_TIMEOUT, Duration::from_millis);
        let max_idle_per_host = opts
            .max_idle_conns_per_host
            .unwrap_or(DEFAULT_MAX_IDLE_PER_HOST);

        let resolver = PinnedResolver::with_lookup(self.clone(), Arc::clone(&lookup));
        let mut builder = reqwest::Client::builder()
            .no_proxy()
            .dns_resolver(Arc::new(resolver))
            .redirect(redirect_policy)
            .connect_timeout(connect_timeout)
            .pool_idle_timeout(idle_timeout)
            .pool_max_idle_per_host(max_idle_per_host)
            .use_preconfigured_tls(tls_config.clone());

        if cfg.profile.forces_http1() {
            builder = builder.http1_only();
        }
        if let Some(timeout) = opts
            .response_header_timeout_ms
            .and_then(|ms| u64::try_from(ms).ok())
            .map(Duration::from_millis)
            .or(response_timeout)
            && !timeout.is_zero()
        {
            builder = builder.timeout(timeout);
        }
        if !opts.proxy_url.is_empty() {
            let mut proxy = reqwest::Proxy::all(&opts.proxy_url)
                .map_err(|err| EgressError::Proxy(err.to_string()))?;
            if !parsed_secret.proxy_username.is_empty() {
                proxy =
                    proxy.basic_auth(&parsed_secret.proxy_username, &parsed_secret.proxy_password);
            }
            builder = builder.proxy(proxy);
        }

        let inner = builder
            .build()
            .map_err(|err| EgressError::Http(err.to_string()))?;
        Ok(EgressClient {
            policy: self.clone(),
            inner,
            tls_config: Arc::new(tls_config),
            lookup,
            header_order: cfg.header_order.clone(),
            connect_timeout,
        })
    }
}

fn validate_timeout_bound(name: &str, value: Option<i64>, maximum: i64) -> Result<(), EgressError> {
    if let Some(v) = value
        && (v < 1 || v > maximum)
    {
        return Err(EgressError::ConnectionConfig(format!(
            "{name} must be between 1 and {maximum}"
        )));
    }
    Ok(())
}

fn validate_pool_bound(name: &str, value: Option<usize>) -> Result<(), EgressError> {
    if let Some(v) = value
        && !(1..=4096).contains(&v)
    {
        return Err(EgressError::ConnectionConfig(format!(
            "{name} must be between 1 and 4096"
        )));
    }
    Ok(())
}

#[derive(Clone)]
pub struct EgressClient {
    policy: Policy,
    inner: reqwest::Client,
    tls_config: Arc<rustls::ClientConfig>,
    lookup: Arc<dyn DnsLookup>,
    header_order: Option<Arc<dyn RequestHeaderOrder>>,
    connect_timeout: Duration,
}

impl EgressClient {
    pub const fn policy(&self) -> &Policy {
        &self.policy
    }

    pub const fn reqwest_client(&self) -> &reqwest::Client {
        &self.inner
    }

    pub async fn execute(
        &self,
        request: reqwest::Request,
    ) -> Result<reqwest::Response, EgressError> {
        self.policy.validate_request_url(request.url())?;
        self.inner
            .execute(request)
            .await
            .map_err(|err| map_reqwest_error(&err))
    }

    pub async fn get(&self, url: &str) -> Result<reqwest::Response, EgressError> {
        let parsed = Url::parse(url)
            .map_err(|_| EgressError::InvalidEndpoint("invalid request URL".to_owned()))?;
        self.policy.validate_request_url(&parsed)?;
        let req = self
            .inner
            .get(parsed)
            .build()
            .map_err(|err| EgressError::Http(err.to_string()))?;
        self.execute(req).await
    }

    pub fn ordered_http1(&self) -> OrderedHttp1Client {
        OrderedHttp1Client::from_parts(
            self.policy.clone(),
            Arc::clone(&self.tls_config),
            Arc::clone(&self.lookup),
            self.header_order.clone(),
            self.connect_timeout,
        )
    }
}

pub(crate) fn map_reqwest_error(err: &reqwest::Error) -> EgressError {
    let mut current: Option<&(dyn std::error::Error + 'static)> = Some(err);
    while let Some(source) = current {
        if let Some(egress_err) = source.downcast_ref::<EgressError>() {
            return match egress_err {
                EgressError::UnsafeDestination => EgressError::UnsafeDestination,
                EgressError::RedirectRefused => EgressError::RedirectRefused,
                other => EgressError::Http(other.to_string()),
            };
        }
        current = source.source();
    }
    EgressError::Http(err.to_string())
}

#[cfg(test)]
mod tests {
    use bytes::Bytes;
    use ipnet::IpNet;
    use tokio::io::{AsyncReadExt, AsyncWriteExt};
    use tokio::net::TcpListener;

    use super::*;

    #[tokio::test]
    async fn client_refuses_redirects_blocks_loopback_and_orders_http1_headers() {
        let Ok(listener) = TcpListener::bind("127.0.0.1:0").await else {
            panic!("bind loopback");
        };
        let Ok(addr) = listener.local_addr() else {
            panic!("local addr");
        };
        let (raw_tx, raw_rx) = tokio::sync::oneshot::channel::<String>();

        let server = tokio::spawn(async move {
            let mut raw_tx = Some(raw_tx);
            for _ in 0..3 {
                let Ok((mut socket, _)) = listener.accept().await else {
                    break;
                };
                let mut buf = vec![0u8; 4096];
                let Ok(n) = socket.read(&mut buf).await else {
                    break;
                };
                let req = String::from_utf8_lossy(&buf[..n]).into_owned();
                if req.starts_with("GET /redirect ") {
                    let _ = socket
                        .write_all(b"HTTP/1.1 302 Found\r\nLocation: http://127.0.0.1/ok\r\nContent-Length: 0\r\n\r\n")
                        .await;
                } else if req.starts_with("POST /ordered ") {
                    if let Some(tx) = raw_tx.take() {
                        let _ = tx.send(req);
                    }
                    let _ = socket
                        .write_all(b"HTTP/1.1 200 OK\r\nContent-Length: 2\r\n\r\nok")
                        .await;
                } else {
                    let _ = socket
                        .write_all(b"HTTP/1.1 200 OK\r\nContent-Length: 7\r\n\r\nreached")
                        .await;
                }
            }
        });

        let Ok(loopback_net) = "127.0.0.0/8".parse::<IpNet>() else {
            panic!("valid cidr");
        };
        let policy = Policy {
            allowed_networks: vec![loopback_net],
            plain_http_hosts: vec!["127.0.0.1".to_owned()],
        };
        let Ok(client) = policy.build_client(&FingerprintConfig::default(), None, &[], None) else {
            panic!("build client");
        };

        let Ok(ok_resp) = client.get(&format!("http://{addr}/ok")).await else {
            panic!("allowed loopback should succeed");
        };
        assert_eq!(ok_resp.text().await.ok().as_deref(), Some("reached"));

        let redir = client.get(&format!("http://{addr}/redirect")).await;
        assert!(matches!(redir, Err(EgressError::RedirectRefused)));

        let Ok(strict_client) =
            Policy::default().build_client(&FingerprintConfig::default(), None, &[], None)
        else {
            panic!("build strict client");
        };
        let blocked = strict_client.get(&format!("https://{addr}/ok")).await;
        assert!(matches!(blocked, Err(EgressError::UnsafeDestination)));

        let order: Arc<dyn RequestHeaderOrder> = Arc::new(|_: &str, _: &str| {
            vec![
                "Host".to_owned(),
                "X-Code-Session".to_owned(),
                "Content-Type".to_owned(),
            ]
        });
        let Ok(ordered) = OrderedHttp1Client::new(policy, TlsProfile::Http1Strict, Some(order))
        else {
            panic!("ordered client");
        };
        let mut headers = http::HeaderMap::new();
        headers.insert(
            http::header::CONTENT_TYPE,
            http::HeaderValue::from_static("application/json"),
        );
        headers.insert(
            http::header::HeaderName::from_static("x-code-session"),
            http::HeaderValue::from_static("sess-1"),
        );
        let Ok(url) = Url::parse(&format!("http://{addr}/ordered")) else {
            panic!("valid url");
        };
        let Ok(resp) = ordered
            .send(&url, http::Method::POST, headers, Bytes::from_static(b"{}"))
            .await
        else {
            panic!("ordered send failed");
        };
        assert_eq!(resp.body().as_ref(), b"ok");
        let Ok(captured) = raw_rx.await else {
            panic!("captured wire request");
        };
        let host_pos = captured.find("Host:").unwrap_or(usize::MAX);
        let sess_pos = captured.find("X-Code-Session:").unwrap_or(usize::MAX);
        let ct_pos = captured.find("Content-Type:").unwrap_or(usize::MAX);
        assert!(
            host_pos < sess_pos && sess_pos < ct_pos,
            "raw wire: {captured}"
        );

        server.abort();
    }
}
