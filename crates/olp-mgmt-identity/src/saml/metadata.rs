use std::io::Write as _;

use base64::Engine;
use base64::engine::general_purpose::STANDARD;
use chrono::{DateTime, SecondsFormat, Utc};
use flate2::Compression;
use flate2::write::DeflateEncoder;
use rand::Rng;
use roxmltree::Node;
use sha2::Sha256;
use url::Url;

use super::c14n::{bounded_xml, parse_xml_document};
use super::dsig::{ALG_RSA_SHA256, collect_text, decode_base64_ws};
use super::protocol::{child_elements, parse_xml_timestamp};
use super::types::{
    ASSERTION_NS, AuthnRequest, HTTP_POST_BINDING, HTTP_REDIRECT_BINDING, METADATA_NS,
    PERSISTENT_NAME_ID_FORMAT, PROTOCOL_NS, SIGNATURE_NS, SamlError, ServiceProviderConfig,
};
use super::x509::{X509Cert, parse_x509_der};
use crate::federated::encode_query_component;

const MAX_ENTITY_ID_LEN: usize = 2048;
const MAX_SIGNING_CERTS: usize = 8;

#[derive(Debug, Clone)]
pub struct Metadata {
    pub entity_id: String,
    pub valid_until: Option<DateTime<Utc>>,
    pub certificates: Vec<X509Cert>,
    pub redirect_url: String,
}

pub fn parse_metadata(raw: &[u8]) -> Result<Metadata, SamlError> {
    bounded_xml(raw)?;
    let text = std::str::from_utf8(raw).map_err(|_| SamlError::document("XML is not UTF-8"))?;
    let doc = parse_xml_document(text)?;
    let root = doc.root_element();
    if root.tag_name().namespace() != Some(METADATA_NS)
        || root.tag_name().name() != "EntityDescriptor"
    {
        return Err(SamlError::document("root must be EntityDescriptor"));
    }
    let entity_id = root.attribute("entityID").unwrap_or("");
    if entity_id.is_empty() || entity_id.len() > MAX_ENTITY_ID_LEN {
        return Err(SamlError::document("invalid entityID"));
    }
    let valid_until = match root.attribute("validUntil") {
        Some(raw_ts) if !raw_ts.is_empty() => Some(parse_xml_timestamp(raw_ts)?),
        _ => None,
    };
    let descriptors = child_elements(root, METADATA_NS, "IDPSSODescriptor");
    if descriptors.len() != 1 {
        return Err(SamlError::document("expected single IDPSSODescriptor"));
    }
    let role = descriptors[0];
    let protocols = role.attribute("protocolSupportEnumeration").unwrap_or("");
    if !protocols
        .split_ascii_whitespace()
        .any(|item| item == PROTOCOL_NS)
    {
        return Err(SamlError::document(
            "IDPSSODescriptor lacks SAML 2.0 protocol",
        ));
    }
    let redirect_url = parse_redirect_sso_url(role)?;
    let certificates = parse_signing_certificates(role)?;
    Ok(Metadata {
        entity_id: entity_id.to_owned(),
        valid_until,
        certificates,
        redirect_url,
    })
}

fn parse_redirect_sso_url(role: Node<'_, '_>) -> Result<String, SamlError> {
    let mut redirect_url = String::new();
    for ep in child_elements(role, METADATA_NS, "SingleSignOnService") {
        if ep.attribute("Binding") != Some(HTTP_REDIRECT_BINDING) {
            continue;
        }
        let location = ep.attribute("Location").unwrap_or("");
        if location.is_empty() {
            return Err(SamlError::document("empty SingleSignOnService Location"));
        }
        if !redirect_url.is_empty() && redirect_url != location {
            return Err(SamlError::document("ambiguous HTTP-Redirect SSO endpoints"));
        }
        location.clone_into(&mut redirect_url);
    }
    if redirect_url.is_empty() {
        return Err(SamlError::document("missing HTTP-Redirect SSO endpoint"));
    }
    Ok(redirect_url)
}

fn parse_signing_certificates(role: Node<'_, '_>) -> Result<Vec<X509Cert>, SamlError> {
    let mut certs = Vec::new();
    for kd in child_elements(role, METADATA_NS, "KeyDescriptor") {
        let use_attr = kd.attribute("use").unwrap_or("");
        if !use_attr.is_empty() && use_attr != "signing" {
            continue;
        }
        for key_info in child_elements(kd, SIGNATURE_NS, "KeyInfo") {
            for x509_data in child_elements(key_info, SIGNATURE_NS, "X509Data") {
                for cert_node in child_elements(x509_data, SIGNATURE_NS, "X509Certificate") {
                    let der = decode_base64_ws(&collect_text(cert_node))?;
                    certs.push(parse_x509_der(&der)?);
                }
            }
        }
    }
    if certs.is_empty() || certs.len() > MAX_SIGNING_CERTS {
        return Err(SamlError::document(
            "invalid number of signing certificates",
        ));
    }
    Ok(certs)
}

pub fn build_sp_metadata_xml(sp_entity_id: &str, acs_url: &str, signing_cert_der: &[u8]) -> String {
    let cert_b64 = STANDARD.encode(signing_cert_der);
    let entity = escape_xml(sp_entity_id);
    let acs = escape_xml(acs_url);
    format!(
        "<EntityDescriptor xmlns=\"{METADATA_NS}\" entityID=\"{entity}\">\
         <SPSSODescriptor AuthnRequestsSigned=\"false\" WantAssertionsSigned=\"true\" \
         protocolSupportEnumeration=\"{PROTOCOL_NS}\">\
         <KeyDescriptor use=\"signing\">\
         <KeyInfo xmlns=\"{SIGNATURE_NS}\"><X509Data><X509Certificate>{cert_b64}</X509Certificate></X509Data></KeyInfo>\
         </KeyDescriptor>\
         <NameIDFormat>{PERSISTENT_NAME_ID_FORMAT}</NameIDFormat>\
         <AssertionConsumerService Binding=\"{HTTP_POST_BINDING}\" Location=\"{acs}\" index=\"1\" isDefault=\"true\"/>\
         </SPSSODescriptor>\
         </EntityDescriptor>"
    )
}

pub fn build_authn_request(
    sp: &ServiceProviderConfig,
    destination: &str,
    force_authn: bool,
    now: DateTime<Utc>,
) -> AuthnRequest {
    let mut id_bytes = [0_u8; 20];
    rand::rng().fill_bytes(&mut id_bytes);
    let id = format!("id-{}", hex::encode(id_bytes));
    let instant = now.to_rfc3339_opts(SecondsFormat::Secs, true);
    let force_attr = if force_authn {
        " ForceAuthn=\"true\""
    } else {
        ""
    };
    let xml = format!(
        "<samlp:AuthnRequest xmlns:samlp=\"{PROTOCOL_NS}\" xmlns:saml=\"{ASSERTION_NS}\" \
         ID=\"{id}\" Version=\"2.0\" IssueInstant=\"{instant}\" \
         Destination=\"{}\" ProtocolBinding=\"{HTTP_POST_BINDING}\" \
         AssertionConsumerServiceURL=\"{}\"{force_attr}>\
         <saml:Issuer>{}</saml:Issuer>\
         <samlp:NameIDPolicy AllowCreate=\"true\" Format=\"{PERSISTENT_NAME_ID_FORMAT}\"/>\
         </samlp:AuthnRequest>",
        escape_xml(destination),
        escape_xml(&sp.acs_url),
        escape_xml(&sp.entity_id),
    );
    AuthnRequest { id, xml }
}

pub fn build_redirect_url(
    request: &AuthnRequest,
    destination: &str,
    relay_state: &str,
    sp_signing_key: Option<&rsa::PrivateKey>,
) -> Result<String, SamlError> {
    let parsed =
        Url::parse(destination).map_err(|_| SamlError::document("invalid IdP redirect URL"))?;
    let mut encoder = DeflateEncoder::new(Vec::new(), Compression::default());
    encoder
        .write_all(request.xml.as_bytes())
        .map_err(|_| SamlError::document("failed to compress AuthnRequest"))?;
    let deflated = encoder
        .finish()
        .map_err(|_| SamlError::document("failed to finalize compressed AuthnRequest"))?;
    let encoded_req = STANDARD.encode(deflated);

    let mut query = format!(
        "SAMLRequest={}&RelayState={}",
        encode_query_component(&encoded_req),
        encode_query_component(relay_state)
    );
    if let Some(key) = sp_signing_key {
        query.push_str("&SigAlg=");
        query.push_str(&encode_query_component(ALG_RSA_SHA256));
        let sig = key
            .pkcs1v15_sign::<Sha256>(query.as_bytes())
            .map_err(|_| SamlError::document("failed to sign AuthnRequest"))?;
        let sig_b64 = STANDARD.encode(sig);
        query.push_str("&Signature=");
        query.push_str(&encode_query_component(&sig_b64));
    }

    let separator = if parsed.query().is_some() { "&" } else { "?" };
    Ok(format!("{destination}{separator}{query}"))
}

fn escape_xml(input: &str) -> String {
    let mut out = String::with_capacity(input.len());
    for ch in input.chars() {
        match ch {
            '&' => out.push_str("&amp;"),
            '<' => out.push_str("&lt;"),
            '>' => out.push_str("&gt;"),
            '"' => out.push_str("&quot;"),
            '\'' => out.push_str("&apos;"),
            _ => out.push(ch),
        }
    }
    out
}
