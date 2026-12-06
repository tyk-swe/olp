use std::future::Future;
use std::net::{IpAddr, Ipv4Addr, Ipv6Addr, SocketAddr};
use std::pin::Pin;
use std::sync::{Arc, LazyLock};

use ipnet::{IpNet, Ipv4Net, Ipv6Net};
use reqwest::dns::{Addrs, Name, Resolve, Resolving};
use thiserror::Error;
use url::Url;

#[derive(Debug, Error)]
pub enum EgressError {
    #[error("destination address is not allowed for provider egress")]
    UnsafeDestination,
    #[error("upstream redirects are refused")]
    RedirectRefused,
    #[error("invalid endpoint: {0}")]
    InvalidEndpoint(String),
    #[error("dns resolution failed for {host}: {message}")]
    DnsFailed { host: String, message: String },
    #[error("invalid connection configuration: {0}")]
    ConnectionConfig(String),
    #[error("tls configuration error: {0}")]
    TlsConfig(String),
    #[error("proxy error: {0}")]
    Proxy(String),
    #[error("credential error: {0}")]
    Credential(String),
    #[error("http transport error: {0}")]
    Http(String),
}

static BLOCKED_V4: LazyLock<Vec<Ipv4Net>> = LazyLock::new(|| {
    [
        "0.0.0.0/8",
        "10.0.0.0/8",
        "100.64.0.0/10",
        "127.0.0.0/8",
        "169.254.0.0/16",
        "172.16.0.0/12",
        "192.0.0.0/24",
        "192.0.2.0/24",
        "192.88.99.0/24",
        "192.168.0.0/16",
        "198.18.0.0/15",
        "198.51.100.0/24",
        "203.0.113.0/24",
        "224.0.0.0/4",
        "240.0.0.0/4",
        "255.255.255.255/32",
    ]
    .into_iter()
    .filter_map(|cidr| cidr.parse::<Ipv4Net>().ok())
    .collect()
});

static BLOCKED_V6: LazyLock<Vec<Ipv6Net>> = LazyLock::new(|| {
    [
        "64:ff9b::/96",
        "64:ff9b:1::/48",
        "100::/64",
        "2001::/23",
        "2001:db8::/32",
        "2002::/16",
        "fc00::/7",
        "fe80::/10",
        "ff00::/8",
    ]
    .into_iter()
    .filter_map(|cidr| cidr.parse::<Ipv6Net>().ok())
    .collect()
});

static GLOBAL_UNICAST_V6: LazyLock<Option<Ipv6Net>> =
    LazyLock::new(|| "2000::/3".parse::<Ipv6Net>().ok());

pub fn unmap_ip(ip: IpAddr) -> IpAddr {
    match ip {
        IpAddr::V4(v4) => IpAddr::V4(v4),
        IpAddr::V6(v6) => v6.to_ipv4_mapped().map_or(IpAddr::V6(v6), IpAddr::V4),
    }
}

pub fn is_blocked(ip: IpAddr) -> bool {
    match unmap_ip(ip) {
        IpAddr::V4(v4) => is_blocked_v4(v4),
        IpAddr::V6(v6) => is_blocked_v6(v6),
    }
}

fn is_blocked_v4(addr: Ipv4Addr) -> bool {
    BLOCKED_V4.iter().any(|net| net.contains(&addr))
}

fn is_blocked_v6(addr: Ipv6Addr) -> bool {
    if addr.is_loopback()
        || addr.is_unspecified()
        || addr.is_multicast()
        || addr.is_unicast_link_local()
        || addr.is_unique_local()
        || addr.to_ipv4_mapped().is_some()
    {
        return true;
    }
    if BLOCKED_V6.iter().any(|net| net.contains(&addr)) {
        return true;
    }
    GLOBAL_UNICAST_V6
        .as_ref()
        .is_none_or(|global| !global.contains(&addr))
}

#[derive(Debug, Clone, Default, PartialEq, Eq)]
pub struct Policy {
    pub allowed_networks: Vec<IpNet>,
    pub plain_http_hosts: Vec<String>,
}

impl Policy {
    pub fn permits(&self, ip: IpAddr) -> bool {
        let addr = unmap_ip(ip);
        for net in &self.allowed_networks {
            match (net, addr) {
                (IpNet::V4(v4_net), IpAddr::V4(v4)) if v4_net.contains(&v4) => return true,
                (IpNet::V6(v6_net), IpAddr::V6(v6)) if v6_net.contains(&v6) => return true,
                _ => {}
            }
        }
        !is_blocked(addr)
    }

    pub fn permits_plain_http(&self, host: &str) -> bool {
        let normalized = host.trim_matches(['[', ']']);
        self.plain_http_hosts
            .iter()
            .any(|allowed| allowed.eq_ignore_ascii_case(normalized))
    }

    pub fn validate_endpoint(&self, raw: &str) -> Result<Url, EgressError> {
        if raw.is_empty() || raw.len() > 2048 || raw.trim() != raw {
            return Err(EgressError::InvalidEndpoint(
                "endpoint must be an absolute URL of at most 2048 characters without surrounding whitespace"
                    .to_owned(),
            ));
        }
        if raw.contains('?') || raw.contains('#') {
            return Err(EgressError::InvalidEndpoint(
                "endpoint must not carry a query or fragment".to_owned(),
            ));
        }
        let parsed = Url::parse(raw).map_err(|_| {
            EgressError::InvalidEndpoint("endpoint must be an absolute http(s) URL".to_owned())
        })?;
        let Some(host_str) = parsed.host_str() else {
            return Err(EgressError::InvalidEndpoint(
                "endpoint must be an absolute http(s) URL".to_owned(),
            ));
        };
        let host_lower = host_str.to_ascii_lowercase();
        match parsed.scheme() {
            "https" => {}
            "http" => {
                if !self.permits_plain_http(&host_lower) {
                    return Err(EgressError::InvalidEndpoint(
                        "endpoint must use https unless the host is listed in OLP_PROVIDER_EGRESS_ALLOW_HTTP_HOSTS"
                            .to_owned(),
                    ));
                }
            }
            _ => {
                return Err(EgressError::InvalidEndpoint(
                    "endpoint must use https".to_owned(),
                ));
            }
        }
        if !parsed.username().is_empty() || parsed.password().is_some() {
            return Err(EgressError::InvalidEndpoint(
                "endpoint must not embed credentials".to_owned(),
            ));
        }
        if parsed.path().contains("..") {
            return Err(EgressError::InvalidEndpoint(
                "endpoint host or path is malformed".to_owned(),
            ));
        }
        self.validate_host(&host_lower, parsed.port())?;

        let mut normalized = parsed;
        let trimmed_path = normalized.path().trim_end_matches('/').to_owned();
        normalized.set_path(&trimmed_path);
        Ok(normalized)
    }

    pub fn validate_request_url(&self, url: &Url) -> Result<(), EgressError> {
        if url.cannot_be_a_base() || url.fragment().is_some() {
            return Err(EgressError::InvalidEndpoint(
                "provider request URL is invalid".to_owned(),
            ));
        }
        let mut endpoint = url.clone();
        endpoint.set_query(None);
        endpoint.set_fragment(None);
        self.validate_endpoint(endpoint.as_str()).map(|_| ())
    }

    pub fn validate_host(&self, host: &str, _port: Option<u16>) -> Result<(), EgressError> {
        let trimmed = host.trim_matches(['[', ']']).to_ascii_lowercase();
        if trimmed
            .chars()
            .any(|c| matches!(c, ' ' | '\t' | '\r' | '\n'))
        {
            return Err(EgressError::InvalidEndpoint(
                "endpoint host or path is malformed".to_owned(),
            ));
        }
        if let Ok(addr) = trimmed.parse::<IpAddr>() {
            if !self.permits(addr) {
                return Err(EgressError::UnsafeDestination);
            }
            return Ok(());
        }
        if !valid_hostname(&trimmed) {
            return Err(EgressError::InvalidEndpoint(
                "endpoint host is not a valid DNS name".to_owned(),
            ));
        }
        Ok(())
    }

    pub async fn resolve_with(
        &self,
        host: &str,
        lookup: &dyn DnsLookup,
    ) -> Result<Vec<IpAddr>, EgressError> {
        let normalized = host.trim_matches(['[', ']']).to_ascii_lowercase();
        if let Ok(addr) = normalized.parse::<IpAddr>() {
            if !self.permits(addr) {
                return Err(EgressError::UnsafeDestination);
            }
            return Ok(vec![unmap_ip(addr)]);
        }
        let answers =
            lookup
                .lookup_ips(&normalized)
                .await
                .map_err(|message| EgressError::DnsFailed {
                    host: normalized.clone(),
                    message,
                })?;
        if answers.is_empty() {
            return Err(EgressError::DnsFailed {
                host: normalized,
                message: "no addresses".to_owned(),
            });
        }
        let mut validated = Vec::with_capacity(answers.len());
        for ip in answers {
            let unmapped = unmap_ip(ip);
            if !self.permits(unmapped) {
                return Err(EgressError::UnsafeDestination);
            }
            validated.push(unmapped);
        }
        Ok(validated)
    }

    pub async fn resolve(&self, host: &str) -> Result<Vec<IpAddr>, EgressError> {
        self.resolve_with(host, &SystemDnsLookup).await
    }
}

fn valid_hostname(host: &str) -> bool {
    if host.is_empty() || host.len() > 253 {
        return false;
    }
    let stripped = host.strip_suffix('.').unwrap_or(host);
    if stripped.is_empty() {
        return false;
    }
    stripped.split('.').all(|label| {
        !label.is_empty()
            && label.len() <= 63
            && !label.starts_with('-')
            && !label.ends_with('-')
            && label
                .bytes()
                .all(|b| b.is_ascii_lowercase() || b.is_ascii_digit() || b == b'-')
    })
}

pub type DnsFuture<'a> = Pin<Box<dyn Future<Output = Result<Vec<IpAddr>, String>> + Send + 'a>>;

pub trait DnsLookup: Send + Sync {
    fn lookup_ips<'a>(&'a self, host: &'a str) -> DnsFuture<'a>;
}

#[derive(Debug, Default, Clone, Copy)]
pub struct SystemDnsLookup;

impl DnsLookup for SystemDnsLookup {
    fn lookup_ips<'a>(&'a self, host: &'a str) -> DnsFuture<'a> {
        Box::pin(async move {
            let addrs = tokio::net::lookup_host((host, 0))
                .await
                .map_err(|err| err.to_string())?;
            Ok(addrs.map(|sa| sa.ip()).collect())
        })
    }
}

#[derive(Clone)]
pub struct PinnedResolver {
    policy: Policy,
    lookup: Arc<dyn DnsLookup>,
}

impl PinnedResolver {
    pub fn new(policy: Policy) -> Self {
        Self {
            policy,
            lookup: Arc::new(SystemDnsLookup),
        }
    }

    pub fn with_lookup(policy: Policy, lookup: Arc<dyn DnsLookup>) -> Self {
        Self { policy, lookup }
    }

    pub const fn policy(&self) -> &Policy {
        &self.policy
    }
}

impl Resolve for PinnedResolver {
    fn resolve(&self, name: Name) -> Resolving {
        let policy = self.policy.clone();
        let lookup = Arc::clone(&self.lookup);
        let host = name.as_str().to_owned();
        Box::pin(async move {
            let ips = policy.resolve_with(&host, lookup.as_ref()).await?;
            let addrs: Addrs = Box::new(ips.into_iter().map(|ip| SocketAddr::new(ip, 0)));
            Ok(addrs)
        })
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    struct StaticLookup(Vec<IpAddr>);

    impl DnsLookup for StaticLookup {
        fn lookup_ips<'a>(&'a self, _host: &'a str) -> DnsFuture<'a> {
            let ips = self.0.clone();
            Box::pin(async move { Ok(ips) })
        }
    }

    #[test]
    fn rejects_all_non_public_ipv4_and_ipv6_ranges() {
        let listed = Policy {
            allowed_networks: Vec::new(),
            plain_http_hosts: vec!["127.0.0.1".to_owned()],
        };
        let cases = [
            (Policy::default(), "https://127.0.0.1/v1"),
            (Policy::default(), "https://10.0.0.8/v1"),
            (Policy::default(), "https://172.16.4.4"),
            (Policy::default(), "https://192.168.1.1"),
            (
                Policy::default(),
                "https://169.254.169.254/latest/meta-data",
            ),
            (Policy::default(), "https://100.64.0.1"),
            (Policy::default(), "https://0.0.0.0"),
            (Policy::default(), "https://[::1]/v1"),
            (Policy::default(), "https://[::ffff:10.0.0.1]/v1"),
            (Policy::default(), "https://[fd00::1]"),
            (Policy::default(), "https://[fe80::1]"),
            (Policy::default(), "https://[64:ff9b::7f00:1]"),
            (Policy::default(), "https://[2002:7f00:1::]"),
            (Policy::default(), "https://[2001::1]"),
            (Policy::default(), "https://[2001:db8::1]"),
            (listed, "http://127.0.0.1:8080/v1"),
        ];
        for (policy, endpoint) in cases {
            assert!(
                matches!(
                    policy.validate_endpoint(endpoint),
                    Err(EgressError::UnsafeDestination)
                ),
                "expected UnsafeDestination for {endpoint}"
            );
        }
    }

    #[test]
    fn normalizes_valid_endpoints_and_applies_family_scoped_allowlists() {
        let Ok(v4_allow) = "10.1.0.0/16".parse::<IpNet>() else {
            panic!("valid cidr");
        };
        let Ok(v6_allow) = "fd12::/16".parse::<IpNet>() else {
            panic!("valid cidr");
        };
        let policy = Policy {
            allowed_networks: vec![v4_allow, v6_allow],
            plain_http_hosts: vec!["Gateway.Internal".to_owned()],
        };
        assert_eq!(
            policy
                .validate_endpoint("https://API.Example.com/v1/")
                .ok()
                .map(|u| u.to_string())
                .as_deref(),
            Some("https://api.example.com/v1")
        );
        assert_eq!(
            policy
                .validate_endpoint("http://gateway.internal:8080/v1//")
                .ok()
                .map(|u| u.to_string())
                .as_deref(),
            Some("http://gateway.internal:8080/v1")
        );
        assert!(policy.validate_endpoint("https://10.1.2.3/v1").is_ok());
        assert!(matches!(
            policy.validate_endpoint("https://10.2.0.1/v1"),
            Err(EgressError::UnsafeDestination)
        ));
        assert!(policy.permits(IpAddr::V6(
            "::ffff:10.1.2.3".parse().unwrap_or(Ipv6Addr::LOCALHOST)
        )));
        assert!(!policy.permits(IpAddr::V6(Ipv6Addr::LOCALHOST)));
        assert!(policy.permits(IpAddr::V4(Ipv4Addr::new(8, 8, 8, 8))));
    }

    #[tokio::test]
    async fn multi_a_record_rejects_entire_host_if_any_ip_is_non_public() {
        let mixed = StaticLookup(vec![
            IpAddr::V4(Ipv4Addr::new(93, 184, 216, 34)),
            IpAddr::V4(Ipv4Addr::new(169, 254, 169, 254)),
        ]);
        let res = Policy::default()
            .resolve_with("dual.example.com", &mixed)
            .await;
        assert!(matches!(res, Err(EgressError::UnsafeDestination)));

        let all_public = StaticLookup(vec![
            IpAddr::V4(Ipv4Addr::new(93, 184, 216, 34)),
            IpAddr::V4(Ipv4Addr::new(1, 1, 1, 1)),
        ]);
        let ok = Policy::default()
            .resolve_with("public.example.com", &all_public)
            .await;
        assert_eq!(ok.ok().map(|v| v.len()), Some(2));

        let Ok(meta_allow) = "169.254.0.0/16".parse::<IpNet>() else {
            panic!("valid cidr");
        };
        let allowlisted = Policy {
            allowed_networks: vec![meta_allow],
            plain_http_hosts: Vec::new(),
        };
        assert!(
            allowlisted
                .resolve_with("dual.example.com", &mixed)
                .await
                .is_ok()
        );
    }
}
