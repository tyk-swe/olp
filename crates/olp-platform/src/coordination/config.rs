use std::fs;
use std::path::Path;
use std::time::Duration;

use redis::{ConnectionInfo, IntoConnectionInfo, TlsCertificates};
use thiserror::Error;
use url::Url;

#[derive(Debug, Error, PartialEq, Eq)]
pub enum ConfigError {
    #[error("OLP_VALKEY_URL must be a redis:// or rediss:// URL without query or fragment")]
    InvalidUrl,
    #[error("invalid OLP_VALKEY_URL port")]
    InvalidPort,
    #[error("invalid OLP_VALKEY_URL database")]
    InvalidDatabase,
    #[error("OLP_VALKEY_TLS_CA_FILE requires rediss://")]
    TlsCaRequiresRediss,
    #[error("OLP_VALKEY_TLS_CA_FILE must contain PEM trust roots")]
    InvalidTlsCa,
}

#[derive(Debug, Clone)]
pub struct Config {
    client: redis::Client,
    db: i64,
    timeout: Duration,
}

impl Config {
    pub fn parse(
        raw_url: &str,
        ca_file: Option<&Path>,
        timeout: Duration,
    ) -> Result<Self, ConfigError> {
        let parsed = Url::parse(raw_url).map_err(|_| ConfigError::InvalidUrl)?;
        let scheme = parsed.scheme();
        if (scheme != "redis" && scheme != "rediss")
            || parsed.host_str().is_none_or(str::is_empty)
            || parsed.query().is_some()
            || parsed.fragment().is_some()
            || raw_url.contains('?')
            || raw_url.contains('#')
        {
            return Err(ConfigError::InvalidUrl);
        }
        if let Some(port) = parsed.port()
            && port == 0
        {
            return Err(ConfigError::InvalidPort);
        }
        let db = parse_database_path(parsed.path())?;
        let normalized = normalize_url(raw_url, &parsed);
        let mut conn_info: ConnectionInfo = normalized
            .into_connection_info()
            .map_err(|_| ConfigError::InvalidDatabase)?;
        let redis_settings = conn_info
            .redis_settings()
            .clone()
            .set_db(db)
            .set_lib_name("olp", env!("CARGO_PKG_VERSION"));
        conn_info = conn_info.set_redis_settings(redis_settings);

        let client = build_client(conn_info, scheme, ca_file)?;
        Ok(Self {
            client,
            db,
            timeout,
        })
    }

    pub fn client(&self) -> &redis::Client {
        &self.client
    }

    pub const fn db(&self) -> i64 {
        self.db
    }

    pub const fn timeout(&self) -> Duration {
        self.timeout
    }
}

fn parse_database_path(path: &str) -> Result<i64, ConfigError> {
    if path.is_empty() || path == "/" {
        return Ok(0);
    }
    let Some(rest) = path.strip_prefix('/') else {
        return Err(ConfigError::InvalidDatabase);
    };
    if rest.is_empty() || !rest.bytes().all(|b| b.is_ascii_digit()) {
        return Err(ConfigError::InvalidDatabase);
    }
    rest.parse::<i64>()
        .map_err(|_| ConfigError::InvalidDatabase)
}

fn normalize_url(raw_url: &str, parsed: &Url) -> String {
    if parsed.path() == "/" {
        raw_url.trim_end_matches('/').to_owned()
    } else {
        raw_url.to_owned()
    }
}

fn build_client(
    conn_info: ConnectionInfo,
    scheme: &str,
    ca_file: Option<&Path>,
) -> Result<redis::Client, ConfigError> {
    let Some(path) = ca_file.filter(|p| !p.as_os_str().is_empty()) else {
        return redis::Client::open(conn_info).map_err(|_| ConfigError::InvalidDatabase);
    };
    if scheme != "rediss" {
        return Err(ConfigError::TlsCaRequiresRediss);
    }
    let pem = fs::read(path).map_err(|_| ConfigError::InvalidTlsCa)?;
    if !contains_pem_certificate(&pem) {
        return Err(ConfigError::InvalidTlsCa);
    }
    let certs = TlsCertificates {
        client_tls: None,
        root_cert: Some(pem),
    };
    redis::Client::build_with_tls(conn_info, certs).map_err(|_| ConfigError::InvalidTlsCa)
}

fn contains_pem_certificate(pem: &[u8]) -> bool {
    std::str::from_utf8(pem).is_ok_and(|text| {
        text.contains("-----BEGIN CERTIFICATE-----") && text.contains("-----END CERTIFICATE-----")
    })
}

pub fn namespace(installation: &str) -> String {
    format!("olp:{installation}:")
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct Namespace {
    prefix: String,
}

impl Namespace {
    pub fn new(installation: &str) -> Self {
        Self {
            prefix: namespace(installation),
        }
    }

    pub fn prefix(&self) -> &str {
        &self.prefix
    }

    pub fn key(&self, suffix: &str) -> String {
        format!("{}{suffix}", self.prefix)
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn configuration_accepts_and_rejects_database_paths() {
        for (path, want) in [("", 0), ("/", 0), ("/0", 0), ("/3", 3)] {
            let url = format!("redis://localhost:6379{path}");
            let parsed = Config::parse(&url, None, Duration::from_secs(1));
            assert!(parsed.is_ok(), "expected {url} to succeed");
            if let Ok(cfg) = parsed {
                assert_eq!(cfg.db(), want);
            }
        }
        for path in ["/abc", "/-1", "/3/", "//"] {
            let url = format!("redis://localhost:6379{path}");
            assert_eq!(
                Config::parse(&url, None, Duration::from_secs(1)).err(),
                Some(ConfigError::InvalidDatabase)
            );
        }
    }

    #[test]
    fn configuration_rejects_query_fragment_and_plain_http_ca() {
        assert_eq!(
            Config::parse("http://localhost:6379", None, Duration::from_secs(1)).err(),
            Some(ConfigError::InvalidUrl)
        );
        assert_eq!(
            Config::parse("redis://localhost:6379?db=1", None, Duration::from_secs(1)).err(),
            Some(ConfigError::InvalidUrl)
        );
        assert_eq!(
            Config::parse("redis://localhost:6379#frag", None, Duration::from_secs(1)).err(),
            Some(ConfigError::InvalidUrl)
        );
        assert_eq!(
            Config::parse(
                "redis://localhost:6379",
                Some(Path::new("/tmp/ca.pem")),
                Duration::from_secs(1)
            )
            .err(),
            Some(ConfigError::TlsCaRequiresRediss)
        );
    }

    #[test]
    fn namespace_prefixes_keys_with_installation_id() {
        assert_eq!(namespace("inst-42"), "olp:inst-42:");
        let ns = Namespace::new("inst-42");
        assert_eq!(ns.prefix(), "olp:inst-42:");
        assert_eq!(ns.key("limits:rpm"), "olp:inst-42:limits:rpm");
    }
}
