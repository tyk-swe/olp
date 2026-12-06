use base64::Engine;
use base64::engine::general_purpose::STANDARD;
use chrono::{DateTime, Utc};
use p256::ecdsa::signature::Verifier as _;
use p256::ecdsa::signature::hazmat::PrehashVerifier as _;
use roxmltree::Node;
use sha2::{Digest, Sha256, Sha384, Sha512};
use subtle::ConstantTimeEq;

use super::c14n::{C14nMode, canonicalize_node};
use super::types::{EXC_C14N_NS, SIGNATURE_NS, SamlError};
use super::x509::{SigningPublicKey, X509Cert};

pub const ALG_RSA_SHA256: &str = "http://www.w3.org/2001/04/xmldsig-more#rsa-sha256";
pub const ALG_RSA_SHA384: &str = "http://www.w3.org/2001/04/xmldsig-more#rsa-sha384";
pub const ALG_RSA_SHA512: &str = "http://www.w3.org/2001/04/xmldsig-more#rsa-sha512";
pub const ALG_ECDSA_SHA256: &str = "http://www.w3.org/2001/04/xmldsig-more#ecdsa-sha256";
pub const ALG_ECDSA_SHA384: &str = "http://www.w3.org/2001/04/xmldsig-more#ecdsa-sha384";
pub const ALG_ECDSA_SHA512: &str = "http://www.w3.org/2001/04/xmldsig-more#ecdsa-sha512";

pub const ALG_DIGEST_SHA256: &str = "http://www.w3.org/2001/04/xmlenc#sha256";
pub const ALG_DIGEST_SHA384: &str = "http://www.w3.org/2001/04/xmldsig-more#sha384";
pub const ALG_DIGEST_SHA512: &str = "http://www.w3.org/2001/04/xmlenc#sha512";

pub const ALG_ENVELOPED_SIGNATURE: &str = "http://www.w3.org/2000/09/xmldsig#enveloped-signature";
pub const ALG_EXC_C14N: &str = EXC_C14N_NS;
pub const ALG_C14N_10: &str = "http://www.w3.org/TR/2001/REC-xml-c14n-20010315";

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
enum SignatureAlgorithm {
    RsaSha256,
    RsaSha384,
    RsaSha512,
    EcdsaSha256,
    EcdsaSha384,
    EcdsaSha512,
}

impl SignatureAlgorithm {
    fn parse(uri: &str) -> Option<Self> {
        match uri {
            ALG_RSA_SHA256 => Some(Self::RsaSha256),
            ALG_RSA_SHA384 => Some(Self::RsaSha384),
            ALG_RSA_SHA512 => Some(Self::RsaSha512),
            ALG_ECDSA_SHA256 => Some(Self::EcdsaSha256),
            ALG_ECDSA_SHA384 => Some(Self::EcdsaSha384),
            ALG_ECDSA_SHA512 => Some(Self::EcdsaSha512),
            _ => None,
        }
    }
}

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
enum DigestAlgorithm {
    Sha256,
    Sha384,
    Sha512,
}

impl DigestAlgorithm {
    fn parse(uri: &str) -> Option<Self> {
        match uri {
            ALG_DIGEST_SHA256 => Some(Self::Sha256),
            ALG_DIGEST_SHA384 => Some(Self::Sha384),
            ALG_DIGEST_SHA512 => Some(Self::Sha512),
            _ => None,
        }
    }

    fn hash(self, data: &[u8]) -> Vec<u8> {
        match self {
            Self::Sha256 => Sha256::digest(data).to_vec(),
            Self::Sha384 => Sha384::digest(data).to_vec(),
            Self::Sha512 => Sha512::digest(data).to_vec(),
        }
    }
}

pub fn strong_signatures(node: Node<'_, '_>) -> bool {
    let in_sig = node.tag_name().namespace() == Some(SIGNATURE_NS);
    for child in node.children().filter(Node::is_element) {
        if in_sig && child.tag_name().namespace() == Some(SIGNATURE_NS) {
            match child.tag_name().name() {
                "SignatureMethod" => {
                    let alg = child.attribute("Algorithm").unwrap_or_default();
                    if SignatureAlgorithm::parse(alg).is_none() {
                        return false;
                    }
                }
                "DigestMethod" => {
                    let alg = child.attribute("Algorithm").unwrap_or_default();
                    if DigestAlgorithm::parse(alg).is_none() {
                        return false;
                    }
                }
                _ => {}
            }
        }
        if !strong_signatures(child) {
            return false;
        }
    }
    true
}

pub fn verify_xmldsig(
    target: Node<'_, '_>,
    sig_node: Node<'_, '_>,
    trusted_certs: &[X509Cert],
    now: DateTime<Utc>,
) -> Result<(), SamlError> {
    if sig_node.tag_name().namespace() != Some(SIGNATURE_NS)
        || sig_node.tag_name().name() != "Signature"
    {
        return Err(SamlError::document("expected XMLDSig Signature element"));
    }

    let signed_info = single_sig_child(sig_node, "SignedInfo")?;
    let sig_value_node = single_sig_child(sig_node, "SignatureValue")?;

    let c14n_method = single_sig_child(signed_info, "CanonicalizationMethod")?;
    let (si_c14n_mode, si_prefixes) = parse_c14n_method(c14n_method)?;

    let sig_method_node = single_sig_child(signed_info, "SignatureMethod")?;
    let sig_alg = SignatureAlgorithm::parse(sig_method_node.attribute("Algorithm").unwrap_or(""))
        .ok_or_else(|| SamlError::document("unsupported SignatureMethod"))?;

    let reference = single_sig_child(signed_info, "Reference")?;
    verify_reference(target, sig_node, reference)?;

    let signed_info_bytes = canonicalize_node(signed_info, si_c14n_mode, None, &si_prefixes)?;
    let sig_bytes = decode_base64_ws(collect_text(sig_value_node).as_str())?;

    let candidates = select_candidate_certs(sig_node, trusted_certs, now)?;
    for cert in candidates {
        if verify_crypto_signature(&cert.public_key, sig_alg, &signed_info_bytes, &sig_bytes) {
            return Ok(());
        }
    }
    Err(SamlError::document("XML signature verification failed"))
}

fn verify_reference(
    target: Node<'_, '_>,
    sig_node: Node<'_, '_>,
    reference: Node<'_, '_>,
) -> Result<(), SamlError> {
    let uri = reference.attribute("URI").unwrap_or("");
    if let Some(fragment) = uri.strip_prefix('#') {
        let target_id = target.attribute("ID").unwrap_or("");
        if target_id.is_empty() || fragment != target_id {
            return Err(SamlError::document("signature Reference URI mismatch"));
        }
    } else if uri.is_empty() {
        if !target.parent().is_some_and(|p| p.is_root()) {
            return Err(SamlError::document("empty Reference URI on non-root"));
        }
    } else {
        return Err(SamlError::document("unsupported signature Reference URI"));
    }

    let transforms = single_sig_child(reference, "Transforms")?;
    let (ref_c14n_mode, ref_prefixes) = parse_reference_transforms(transforms)?;

    let digest_method = single_sig_child(reference, "DigestMethod")?;
    let digest_alg = DigestAlgorithm::parse(digest_method.attribute("Algorithm").unwrap_or(""))
        .ok_or_else(|| SamlError::document("unsupported DigestMethod"))?;

    let digest_val_node = single_sig_child(reference, "DigestValue")?;
    let expected_digest = decode_base64_ws(collect_text(digest_val_node).as_str())?;

    let canonical_target =
        canonicalize_node(target, ref_c14n_mode, Some(sig_node.id()), &ref_prefixes)?;
    let actual_digest = digest_alg.hash(&canonical_target);

    if actual_digest.len() != expected_digest.len()
        || !bool::from(actual_digest.as_slice().ct_eq(expected_digest.as_slice()))
    {
        return Err(SamlError::document("signature Reference digest mismatch"));
    }
    Ok(())
}

fn parse_reference_transforms<'a>(
    transforms: Node<'a, 'a>,
) -> Result<(C14nMode, Vec<&'a str>), SamlError> {
    let mut saw_enveloped = false;
    let mut c14n_mode = C14nMode::Inclusive;
    let mut prefixes = Vec::new();
    let mut count = 0_usize;

    for child in transforms.children().filter(Node::is_element) {
        if child.tag_name().namespace() != Some(SIGNATURE_NS)
            || child.tag_name().name() != "Transform"
        {
            return Err(SamlError::document("unexpected element in Transforms"));
        }
        count += 1;
        let alg = child.attribute("Algorithm").unwrap_or("");
        match alg {
            ALG_ENVELOPED_SIGNATURE => {
                if saw_enveloped {
                    return Err(SamlError::document(
                        "duplicate enveloped-signature transform",
                    ));
                }
                saw_enveloped = true;
            }
            ALG_EXC_C14N => {
                c14n_mode = C14nMode::Exclusive;
                prefixes = extract_inclusive_prefixes(child);
            }
            ALG_C14N_10 => {
                c14n_mode = C14nMode::Inclusive;
                prefixes.clear();
            }
            _ => return Err(SamlError::document("unsupported XMLDSig transform")),
        }
    }
    if count == 0 || !saw_enveloped {
        return Err(SamlError::document("missing enveloped-signature transform"));
    }
    Ok((c14n_mode, prefixes))
}

fn parse_c14n_method<'a>(node: Node<'a, 'a>) -> Result<(C14nMode, Vec<&'a str>), SamlError> {
    let alg = node.attribute("Algorithm").unwrap_or("");
    match alg {
        ALG_EXC_C14N => Ok((C14nMode::Exclusive, extract_inclusive_prefixes(node))),
        ALG_C14N_10 => Ok((C14nMode::Inclusive, Vec::new())),
        _ => Err(SamlError::document("unsupported CanonicalizationMethod")),
    }
}

fn extract_inclusive_prefixes<'a>(parent: Node<'a, 'a>) -> Vec<&'a str> {
    for child in parent.children().filter(Node::is_element) {
        if child.tag_name().namespace() == Some(EXC_C14N_NS)
            && child.tag_name().name() == "InclusiveNamespaces"
            && let Some(list) = child.attribute("PrefixList")
        {
            return list.split_ascii_whitespace().collect();
        }
    }
    Vec::new()
}

fn select_candidate_certs<'a>(
    sig_node: Node<'_, '_>,
    trusted_certs: &'a [X509Cert],
    now: DateTime<Utc>,
) -> Result<Vec<&'a X509Cert>, SamlError> {
    let valid_certs: Vec<&X509Cert> = trusted_certs
        .iter()
        .filter(|cert| cert.is_valid_at(now))
        .collect();
    if valid_certs.is_empty() {
        return Err(SamlError::document(
            "no currently valid IdP signing certificates",
        ));
    }

    let embedded_ders = extract_embedded_certs(sig_node)?;
    if embedded_ders.is_empty() {
        return Ok(valid_certs);
    }

    let matched: Vec<&X509Cert> = valid_certs
        .into_iter()
        .filter(|trusted| embedded_ders.iter().any(|der| der == &trusted.raw_der))
        .collect();
    if matched.is_empty() {
        return Err(SamlError::document(
            "signature certificate is not trusted or has expired",
        ));
    }
    Ok(matched)
}

fn extract_embedded_certs(sig_node: Node<'_, '_>) -> Result<Vec<Vec<u8>>, SamlError> {
    let mut ders = Vec::new();
    for key_info in sig_children(sig_node, "KeyInfo") {
        for x509_data in sig_children(key_info, "X509Data") {
            for cert_node in sig_children(x509_data, "X509Certificate") {
                let der = decode_base64_ws(collect_text(cert_node).as_str())?;
                ders.push(der);
            }
        }
    }
    Ok(ders)
}

fn verify_crypto_signature(
    key: &SigningPublicKey,
    alg: SignatureAlgorithm,
    payload: &[u8],
    sig_bytes: &[u8],
) -> bool {
    match (key, alg) {
        (SigningPublicKey::Rsa(rsa_key), SignatureAlgorithm::RsaSha256) => rsa_key
            .pkcs1v15_verify::<Sha256>(payload, sig_bytes)
            .is_ok(),
        (SigningPublicKey::Rsa(rsa_key), SignatureAlgorithm::RsaSha384) => rsa_key
            .pkcs1v15_verify::<Sha384>(payload, sig_bytes)
            .is_ok(),
        (SigningPublicKey::Rsa(rsa_key), SignatureAlgorithm::RsaSha512) => rsa_key
            .pkcs1v15_verify::<Sha512>(payload, sig_bytes)
            .is_ok(),
        (SigningPublicKey::P256(ec_key), SignatureAlgorithm::EcdsaSha256) => {
            p256::ecdsa::Signature::from_slice(sig_bytes)
                .is_ok_and(|sig| ec_key.verify(payload, &sig).is_ok())
        }
        (SigningPublicKey::P256(ec_key), SignatureAlgorithm::EcdsaSha384) => {
            let digest = Sha384::digest(payload);
            p256::ecdsa::Signature::from_slice(sig_bytes)
                .is_ok_and(|sig| ec_key.verify_prehash(&digest, &sig).is_ok())
        }
        (SigningPublicKey::P256(ec_key), SignatureAlgorithm::EcdsaSha512) => {
            let digest = Sha512::digest(payload);
            p256::ecdsa::Signature::from_slice(sig_bytes)
                .is_ok_and(|sig| ec_key.verify_prehash(&digest, &sig).is_ok())
        }
        _ => false,
    }
}

fn sig_children<'a>(parent: Node<'a, 'a>, local_name: &str) -> Vec<Node<'a, 'a>> {
    parent
        .children()
        .filter(|n| {
            n.is_element()
                && n.tag_name().namespace() == Some(SIGNATURE_NS)
                && n.tag_name().name() == local_name
        })
        .collect()
}

fn single_sig_child<'a>(parent: Node<'a, 'a>, local_name: &str) -> Result<Node<'a, 'a>, SamlError> {
    let matches = sig_children(parent, local_name);
    if matches.len() != 1 {
        return Err(SamlError::document(format!(
            "expected single XMLDSig {local_name}"
        )));
    }
    Ok(matches[0])
}

pub(crate) fn collect_text(node: Node<'_, '_>) -> String {
    let mut out = String::new();
    for child in node.children() {
        if child.is_text()
            && let Some(text) = child.text()
        {
            out.push_str(text);
        }
    }
    out
}

pub(crate) fn decode_base64_ws(encoded: &str) -> Result<Vec<u8>, SamlError> {
    let compact: String = encoded
        .chars()
        .filter(|c| !c.is_ascii_whitespace())
        .collect();
    STANDARD
        .decode(compact.as_bytes())
        .map_err(|_| SamlError::document("invalid base64 encoding"))
}
