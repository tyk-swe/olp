use std::sync::Arc;

use rustls::pki_types::pem::PemObject;
use rustls::pki_types::{CertificateDer, PrivateKeyDer};
use rustls::{ClientConfig, RootCertStore};
use serde::{Deserialize, Serialize};

use super::policy::EgressError;

const MAX_PEM_BYTES: usize = 256 << 10;

#[derive(Debug, Clone, Copy, Default, PartialEq, Eq, Hash, Serialize, Deserialize)]
pub enum TlsProfile {
    #[default]
    #[serde(rename = "")]
    Default,
    #[serde(rename = "claude-code-node-tls")]
    ClaudeCodeNodeTls,
    #[serde(rename = "chrome-auto")]
    ChromeAuto,
    #[serde(rename = "http1-strict")]
    Http1Strict,
}

impl TlsProfile {
    pub fn parse(raw: &str) -> Result<Self, EgressError> {
        match raw {
            "" => Ok(Self::Default),
            "claude-code-node-tls" => Ok(Self::ClaudeCodeNodeTls),
            "chrome-auto" => Ok(Self::ChromeAuto),
            "http1-strict" => Ok(Self::Http1Strict),
            other => Err(EgressError::TlsConfig(format!(
                "unknown fingerprint profile {other:?}"
            ))),
        }
    }

    pub const fn as_str(self) -> &'static str {
        match self {
            Self::Default => "",
            Self::ClaudeCodeNodeTls => "claude-code-node-tls",
            Self::ChromeAuto => "chrome-auto",
            Self::Http1Strict => "http1-strict",
        }
    }

    pub const fn forces_http1(self) -> bool {
        matches!(self, Self::Http1Strict | Self::ClaudeCodeNodeTls)
    }

    pub fn alpn_protocols(self) -> Vec<Vec<u8>> {
        if self.forces_http1() {
            vec![b"http/1.1".to_vec()]
        } else {
            vec![b"h2".to_vec(), b"http/1.1".to_vec()]
        }
    }
}

pub fn build_rustls_config(
    profile: TlsProfile,
    trust_roots_pem: Option<&str>,
    client_identity_pem: Option<(&str, &str)>,
) -> Result<ClientConfig, EgressError> {
    let mut roots = RootCertStore::empty();
    roots.extend(webpki_roots::TLS_SERVER_ROOTS.iter().cloned());

    if let Some(pem) = trust_roots_pem
        && !pem.is_empty()
    {
        add_custom_trust_roots(&mut roots, pem)?;
    }

    #[allow(
        deprecated,
        reason = "ring provider is required by workspace policy to avoid aws-lc-rs/cmake native builds"
    )]
    let provider = Arc::new(rustls::crypto::ring::default_provider());
    let builder = ClientConfig::builder_with_provider(provider)
        .with_protocol_versions(&[&rustls::version::TLS13, &rustls::version::TLS12])
        .map_err(|err| EgressError::TlsConfig(err.to_string()))?
        .with_root_certificates(roots);

    let mut config = if let Some((cert_pem, key_pem)) = client_identity_pem {
        let certs = parse_pem_certificates(cert_pem)?;
        let key = PrivateKeyDer::from_pem_slice(key_pem.as_bytes())
            .map_err(|_| EgressError::TlsConfig("invalid client private key PEM".to_owned()))?;
        builder.with_client_auth_cert(certs, key).map_err(|_| {
            EgressError::TlsConfig(
                "client certificate and private key are invalid or do not match".to_owned(),
            )
        })?
    } else {
        builder.with_no_client_auth()
    };

    config.alpn_protocols = profile.alpn_protocols();
    Ok(config)
}

pub(crate) fn validate_trust_roots_pem(
    pem: &str,
) -> Result<Vec<CertificateDer<'static>>, EgressError> {
    if pem.len() > MAX_PEM_BYTES {
        return Err(EgressError::ConnectionConfig(
            "trust_roots_pem must not exceed 256 KiB".to_owned(),
        ));
    }
    let trimmed = pem.trim();
    if trimmed.is_empty() || !trimmed.starts_with("-----BEGIN CERTIFICATE-----") {
        return Err(EgressError::ConnectionConfig(
            "trust_roots_pem must contain only PEM certificates".to_owned(),
        ));
    }
    parse_pem_certificates(trimmed)
}

fn add_custom_trust_roots(store: &mut RootCertStore, pem: &str) -> Result<(), EgressError> {
    let certs = validate_trust_roots_pem(pem)?;
    for cert in certs {
        store.add(cert).map_err(|_| {
            EgressError::ConnectionConfig(
                "trust_roots_pem contains an invalid certificate".to_owned(),
            )
        })?;
    }
    Ok(())
}

fn parse_pem_certificates(pem: &str) -> Result<Vec<CertificateDer<'static>>, EgressError> {
    let mut certs = Vec::new();
    for item in CertificateDer::pem_slice_iter(pem.as_bytes()) {
        let cert = item.map_err(|_| {
            EgressError::ConnectionConfig(
                "trust_roots_pem must contain only PEM certificates".to_owned(),
            )
        })?;
        certs.push(cert);
    }
    if certs.is_empty() {
        return Err(EgressError::ConnectionConfig(
            "trust_roots_pem must contain a certificate".to_owned(),
        ));
    }
    Ok(certs)
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn builds_ring_backed_tls_configs_for_all_profiles() {
        for profile in [
            TlsProfile::Default,
            TlsProfile::ClaudeCodeNodeTls,
            TlsProfile::ChromeAuto,
            TlsProfile::Http1Strict,
        ] {
            let Ok(cfg) = build_rustls_config(profile, None, None) else {
                panic!("TLS config build failed for {profile:?}");
            };
            assert_eq!(cfg.alpn_protocols, profile.alpn_protocols());
        }
        assert!(TlsProfile::parse("http1-strict").is_ok());
        assert!(TlsProfile::parse("invalid-profile").is_err());
        assert!(build_rustls_config(TlsProfile::Default, Some("not a cert"), None).is_err());
    }
}
