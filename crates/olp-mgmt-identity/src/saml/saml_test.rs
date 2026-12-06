use std::collections::BTreeMap;
use std::io::Read as _;
use std::sync::Arc;

use base64::Engine;
use base64::engine::general_purpose::STANDARD;
use chrono::{DateTime, Duration, SecondsFormat, TimeZone, Utc};
use flate2::read::DeflateDecoder;
use p256::ecdsa::signature::Signer as _;
use p256::ecdsa::{Signature as P256Signature, SigningKey as P256SigningKey};
use rand::Rng;
use sha2::{Digest, Sha256};
use url::Url;

use super::c14n::{C14nMode, bounded_xml, canonicalize_node, exclusive_c14n, parse_xml_document};
use super::config::{validate_saml, validate_saml_definition};
use super::dsig::{
    ALG_DIGEST_SHA256, ALG_ECDSA_SHA256, ALG_ENVELOPED_SIGNATURE, ALG_EXC_C14N, ALG_RSA_SHA256,
    ALG_RSA_SHA384, ALG_RSA_SHA512,
};
use super::identities::saml_sign_in_role;
use super::metadata::{
    Metadata, build_authn_request, build_redirect_url, build_sp_metadata_xml, parse_metadata,
};
use super::protocol::{extract_attributes, verify_response};
use super::types::{
    ASSERTION_NS, BEARER_CONFIRMATION_METHOD, HTTP_POST_BINDING, HTTP_REDIRECT_BINDING, MAX_XML,
    METADATA_NS, PERSISTENT_NAME_ID_FORMAT, PROTOCOL_NS, RawSamlAttribute, RawSamlAttributeValue,
    SIGNATURE_NS, SKEW_SECS, STATUS_SUCCESS, SamlConditions, SamlConfiguration, SamlDefinition,
    SamlFacts, SamlNameId, ServiceProviderConfig, TRANSIENT_NAME_ID_FORMAT, VerifiedAssertion,
};
use super::x509::{
    build_self_signed_p256_cert, build_self_signed_rsa_cert, encode_pem_certificate,
    generate_sp_signing_key, parse_sp_rsa_private_key, parse_x509_der,
};
use crate::federated::RoleMapping;

const PROVIDER_ENTITY: &str = "https://idp.example/metadata";
const PROVIDER_SIGN_ON: &str = "https://idp.example/sso";
const SERVICE_ENTITY: &str = "https://olp.example/api/v1/saml/metadata";
const SERVICE_CONSUME: &str = "https://olp.example/api/v1/saml/acs";
const REQUEST_ID: &str = "id-request-1";
const SUBJECT: &str = "ada@example.com";

fn must<T, E: std::fmt::Debug>(res: Result<T, E>) -> T {
    match res {
        Ok(v) => v,
        Err(err) => panic!("unexpected error: {err:?}"),
    }
}

fn some<T>(opt: Option<T>) -> T {
    match opt {
        Some(v) => v,
        None => panic!("expected Some value"),
    }
}

fn fixed_instant() -> DateTime<Utc> {
    some(Utc.with_ymd_and_hms(2026, 3, 4, 5, 6, 7).single())
}

enum TestSignerKey {
    P256(P256SigningKey),
    Rsa(rsa::PrivateKey),
}

struct TestSigner {
    key: TestSignerKey,
    cert_der: Vec<u8>,
}

impl TestSigner {
    fn new_p256(from: DateTime<Utc>, until: DateTime<Utc>) -> Self {
        let mut secret = [0_u8; 32];
        rand::rng().fill_bytes(&mut secret);
        let key = must(P256SigningKey::from_bytes(&secret.into()));
        let cert_der = must(build_self_signed_p256_cert(
            &key,
            "identity provider",
            from,
            until,
        ));
        Self {
            key: TestSignerKey::P256(key),
            cert_der,
        }
    }

    fn new_rsa(bits: usize, from: DateTime<Utc>, until: DateTime<Utc>) -> Self {
        let key = must(rsa::PrivateKey::new(&mut rand::rng(), bits));
        let cert_der = must(build_self_signed_rsa_cert(
            &key,
            "identity provider",
            from,
            until,
        ));
        Self {
            key: TestSignerKey::Rsa(key),
            cert_der,
        }
    }

    fn default_sig_alg(&self) -> &'static str {
        match self.key {
            TestSignerKey::P256(_) => ALG_ECDSA_SHA256,
            TestSignerKey::Rsa(_) => ALG_RSA_SHA256,
        }
    }

    fn sign_enveloped(
        &self,
        element_xml: &str,
        target_id: &str,
        sig_alg: Option<&str>,
        include_key_info: bool,
    ) -> String {
        let alg = sig_alg.unwrap_or_else(|| self.default_sig_alg());
        let doc = must(parse_xml_document(element_xml));
        let canonical_target = must(exclusive_c14n(doc.root_element(), None, &[]));
        let digest_b64 = STANDARD.encode(Sha256::digest(&canonical_target));

        let signed_info = format!(
            "<ds:SignedInfo xmlns:ds=\"{SIGNATURE_NS}\">\
             <ds:CanonicalizationMethod Algorithm=\"{ALG_EXC_C14N}\"></ds:CanonicalizationMethod>\
             <ds:SignatureMethod Algorithm=\"{alg}\"></ds:SignatureMethod>\
             <ds:Reference URI=\"#{target_id}\">\
             <ds:Transforms>\
             <ds:Transform Algorithm=\"{ALG_ENVELOPED_SIGNATURE}\"></ds:Transform>\
             <ds:Transform Algorithm=\"{ALG_EXC_C14N}\"></ds:Transform>\
             </ds:Transforms>\
             <ds:DigestMethod Algorithm=\"{ALG_DIGEST_SHA256}\"></ds:DigestMethod>\
             <ds:DigestValue>{digest_b64}</ds:DigestValue>\
             </ds:Reference>\
             </ds:SignedInfo>"
        );
        let si_doc = must(parse_xml_document(&signed_info));
        let si_c14n = must(exclusive_c14n(si_doc.root_element(), None, &[]));

        let sig_bytes = match (&self.key, alg) {
            (TestSignerKey::P256(k), _) => {
                let sig: P256Signature = k.sign(&si_c14n);
                sig.to_bytes().to_vec()
            }
            (TestSignerKey::Rsa(k), ALG_RSA_SHA384) => {
                must(k.pkcs1v15_sign::<sha2::Sha384>(&si_c14n))
            }
            (TestSignerKey::Rsa(k), ALG_RSA_SHA512) => {
                must(k.pkcs1v15_sign::<sha2::Sha512>(&si_c14n))
            }
            (TestSignerKey::Rsa(k), _) => must(k.pkcs1v15_sign::<Sha256>(&si_c14n)),
        };
        let sig_b64 = STANDARD.encode(sig_bytes);
        let key_info = if include_key_info {
            format!(
                "<ds:KeyInfo><ds:X509Data><ds:X509Certificate>{}</ds:X509Certificate></ds:X509Data></ds:KeyInfo>",
                STANDARD.encode(&self.cert_der)
            )
        } else {
            String::new()
        };
        let sig_xml = format!(
            "<ds:Signature xmlns:ds=\"{SIGNATURE_NS}\">{signed_info}\
             <ds:SignatureValue>{sig_b64}</ds:SignatureValue>{key_info}</ds:Signature>"
        );
        let idx = some(element_xml.rfind("</"));
        format!("{}{sig_xml}{}", &element_xml[..idx], &element_xml[idx..])
    }
}

fn key_descriptor(use_attr: &str, cert_der: &[u8]) -> String {
    let use_part = if use_attr.is_empty() {
        String::new()
    } else {
        format!(" use=\"{use_attr}\"")
    };
    format!(
        "<KeyDescriptor{use_part}><KeyInfo xmlns=\"{SIGNATURE_NS}\">\
         <X509Data><X509Certificate>{}</X509Certificate></X509Data>\
         </KeyInfo></KeyDescriptor>",
        STANDARD.encode(cert_der)
    )
}

fn sign_on(binding: &str, location: &str) -> String {
    format!("<SingleSignOnService Binding=\"{binding}\" Location=\"{location}\"/>")
}

fn descriptor(children: &[String]) -> String {
    format!(
        "<EntityDescriptor xmlns=\"{METADATA_NS}\" entityID=\"{PROVIDER_ENTITY}\">\
         <IDPSSODescriptor protocolSupportEnumeration=\"{PROTOCOL_NS}\">{}</IDPSSODescriptor>\
         </EntityDescriptor>",
        children.concat()
    )
}

fn trust(keys: &[String]) -> (ServiceProviderConfig, Metadata) {
    let mut parts = keys.to_vec();
    parts.push(sign_on(HTTP_REDIRECT_BINDING, PROVIDER_SIGN_ON));
    let metadata = must(parse_metadata(descriptor(&parts).as_bytes()));
    let sp = ServiceProviderConfig {
        entity_id: SERVICE_ENTITY.to_owned(),
        acs_url: SERVICE_CONSUME.to_owned(),
    };
    (sp, metadata)
}

#[derive(Default)]
enum AssertionShape {
    #[default]
    Standard,
    OmitSubject,
    OmitConditions,
    ForeignNameId,
    ExtraForeignNameId,
}

#[derive(Default)]
struct ResponseIssue<'a> {
    assertion_id: Option<&'a str>,
    destination: Option<&'a str>,
    audience: Option<&'a str>,
    recipient: Option<&'a str>,
    in_response_to: Option<&'a str>,
    name_id_format: Option<&'a str>,
    sig_alg: Option<&'a str>,
    age: Option<Duration>,
    lifetime: Option<Duration>,
    shape: AssertionShape,
    omit_response_cert: bool,
    status_code: Option<&'a str>,
    attributes_xml: Option<&'a str>,
}

fn build_response(
    assertion_signer: Option<&TestSigner>,
    response_signer: Option<&TestSigner>,
    issue: &ResponseIssue<'_>,
) -> Vec<u8> {
    let now = fixed_instant();
    let issued = now - issue.age.unwrap_or(Duration::zero());
    let expires = issued + issue.lifetime.unwrap_or(Duration::minutes(5));
    let issued_s = issued.to_rfc3339_opts(SecondsFormat::Secs, true);
    let expires_s = expires.to_rfc3339_opts(SecondsFormat::Secs, true);
    let now_s = now.to_rfc3339_opts(SecondsFormat::Secs, true);

    let assertion_id = issue.assertion_id.unwrap_or("id-assertion-1");
    let in_response_to = issue.in_response_to.unwrap_or(REQUEST_ID);
    let recipient = issue.recipient.unwrap_or(SERVICE_CONSUME);
    let audience = issue.audience.unwrap_or(SERVICE_ENTITY);
    let destination = issue.destination.unwrap_or(SERVICE_CONSUME);
    let name_id_format = issue.name_id_format.unwrap_or(PERSISTENT_NAME_ID_FORMAT);
    let status = issue.status_code.unwrap_or(STATUS_SUCCESS);

    let name_id_xml = match issue.shape {
        AssertionShape::ForeignNameId => format!(
            "<other:NameID xmlns:other=\"urn:example:other\" Format=\"{name_id_format}\">{SUBJECT}</other:NameID>"
        ),
        AssertionShape::ExtraForeignNameId => format!(
            "<saml:NameID Format=\"{name_id_format}\">{SUBJECT}</saml:NameID>\
             <foreign:NameID xmlns:foreign=\"urn:example:foreign\">eve@example.com</foreign:NameID>"
        ),
        _ => format!("<saml:NameID Format=\"{name_id_format}\">{SUBJECT}</saml:NameID>"),
    };

    let subject_xml = if matches!(issue.shape, AssertionShape::OmitSubject) {
        String::new()
    } else {
        format!(
            "<saml:Subject>{name_id_xml}\
             <saml:SubjectConfirmation Method=\"{BEARER_CONFIRMATION_METHOD}\">\
             <saml:SubjectConfirmationData InResponseTo=\"{in_response_to}\" NotOnOrAfter=\"{expires_s}\" Recipient=\"{recipient}\"/>\
             </saml:SubjectConfirmation></saml:Subject>"
        )
    };

    let conditions_xml = if matches!(issue.shape, AssertionShape::OmitConditions) {
        String::new()
    } else {
        format!(
            "<saml:Conditions NotBefore=\"{issued_s}\" NotOnOrAfter=\"{expires_s}\">\
             <saml:AudienceRestriction><saml:Audience>{audience}</saml:Audience></saml:AudienceRestriction>\
             </saml:Conditions>"
        )
    };

    let attrs_xml = issue.attributes_xml.unwrap_or("");
    let unsigned_assertion = format!(
        "<saml:Assertion xmlns:saml=\"{ASSERTION_NS}\" ID=\"{assertion_id}\" IssueInstant=\"{issued_s}\" Version=\"2.0\">\
         <saml:Issuer>{PROVIDER_ENTITY}</saml:Issuer>\
         {subject_xml}{conditions_xml}\
         <saml:AuthnStatement AuthnInstant=\"{issued_s}\" SessionIndex=\"session-1\">\
         <saml:AuthnContext><saml:AuthnContextClassRef>urn:oasis:names:tc:SAML:2.0:ac:classes:PasswordProtectedTransport</saml:AuthnContextClassRef></saml:AuthnContext>\
         </saml:AuthnStatement>{attrs_xml}</saml:Assertion>"
    );

    let assertion_xml = match assertion_signer {
        Some(signer) => {
            signer.sign_enveloped(&unsigned_assertion, assertion_id, issue.sig_alg, true)
        }
        None => unsigned_assertion,
    };

    let unsigned_response = format!(
        "<samlp:Response xmlns:samlp=\"{PROTOCOL_NS}\" xmlns:saml=\"{ASSERTION_NS}\" \
         ID=\"id-response-1\" InResponseTo=\"{in_response_to}\" Version=\"2.0\" \
         IssueInstant=\"{now_s}\" Destination=\"{destination}\">\
         <saml:Issuer>{PROVIDER_ENTITY}</saml:Issuer>\
         <samlp:Status><samlp:StatusCode Value=\"{status}\"/></samlp:Status>\
         {assertion_xml}</samlp:Response>"
    );

    let final_xml = match response_signer {
        Some(signer) => signer.sign_enveloped(
            &unsigned_response,
            "id-response-1",
            issue.sig_alg,
            !issue.omit_response_cert,
        ),
        None => unsigned_response,
    };
    final_xml.into_bytes()
}

#[test]
fn bounded_xml_refuses_ambiguous_documents() {
    let nested = |depth: usize| "<a>".repeat(depth) + &"</a>".repeat(depth);
    let exact_max_xml = format!("<a>{}</a>", "b".repeat(MAX_XML - 7));
    let over_max_xml = format!("<a>{}</a>", "b".repeat(MAX_XML));
    let max_nodes = format!("<a>{}</a>", "<b/>".repeat(16_383));
    let too_many_nodes = format!("<a>{}</a>", "<b/>".repeat(16_384));

    let cases: [(&str, bool); 22] = [
        (
            r#"<?xml version="1.0"?><a ID="one"><b ID="two"/></a>"#,
            true,
        ),
        (&nested(48), true),
        (&nested(49), false),
        (r#"<a ID="one"><b ID="one"/></a>"#, false),
        (r#"<a ID="one"><b Id="one"/></a>"#, false),
        (r#"<a ID="one"><b id="one"/></a>"#, false),
        (r#"<a ID=""/>"#, false),
        (r#"<a id=""/>"#, false),
        (r#"<a b="1" b="2"/>"#, false),
        ("<a/><b/>", false),
        ("<a/>trailing", false),
        ("leading<a/>", false),
        (r#"<a/><?xml-stylesheet href="x"?>"#, false),
        (r#"<a><?xml version="1.0"?></a>"#, false),
        (r#"<!DOCTYPE a [<!ENTITY b "c">]><a>&b;</a>"#, false),
        (&exact_max_xml, true),
        (&over_max_xml, false),
        (&max_nodes, true),
        (&too_many_nodes, false),
        ("<a>", false),
        ("", false),
        ("<a>&custom;</a>", false),
    ];

    for (raw, accepted) in cases {
        let got = bounded_xml(raw.as_bytes()).is_ok();
        assert_eq!(
            got,
            accepted,
            "input {:?}: accepted={got}, want {accepted}",
            &raw[..raw.len().min(48)]
        );
    }
}

#[test]
fn parse_metadata_accepts_valid_signing_keys_and_boundaries() {
    let now = fixed_instant();
    let provider = TestSigner::new_p256(now - Duration::hours(1), now + Duration::hours(1));
    let signing = key_descriptor("signing", &provider.cert_der);
    let encryption = key_descriptor("encryption", &provider.cert_der);
    let redirect = sign_on(HTTP_REDIRECT_BINDING, PROVIDER_SIGN_ON);
    let post = sign_on(HTTP_POST_BINDING, "https://idp.example/post");

    let doc = descriptor(&[signing.clone(), encryption, post, redirect.clone()]);
    let meta = must(parse_metadata(doc.as_bytes()));
    assert_eq!(meta.redirect_url, PROVIDER_SIGN_ON);
    assert_eq!(meta.entity_id, PROVIDER_ENTITY);
    assert_eq!(meta.certificates.len(), 1);
    assert_eq!(meta.certificates[0].raw_der, provider.cert_der);

    let unspecified = key_descriptor("", &provider.cert_der);
    let m = must(parse_metadata(
        descriptor(&[unspecified, redirect.clone(), redirect.clone()]).as_bytes(),
    ));
    assert_eq!(m.certificates.len(), 1);

    let eight_keys: Vec<String> = std::iter::repeat_n(signing.clone(), 8)
        .chain(std::iter::once(redirect.clone()))
        .collect();
    assert_eq!(
        must(parse_metadata(descriptor(&eight_keys).as_bytes()))
            .certificates
            .len(),
        8
    );

    let max_entity_id = format!(
        "https://idp.example/{}",
        "a".repeat(2048 - "https://idp.example/".len())
    );
    let max_entity_doc = descriptor(&[signing, redirect]).replace(PROVIDER_ENTITY, &max_entity_id);
    assert!(parse_metadata(max_entity_doc.as_bytes()).is_ok());
}

#[test]
fn parse_metadata_refuses_weak_or_malformed_descriptors() {
    let now = fixed_instant();
    let provider = TestSigner::new_p256(now - Duration::hours(1), now + Duration::hours(1));
    let weak_rsa = TestSigner::new_rsa(1024, now - Duration::hours(1), now + Duration::hours(1));
    let signing = key_descriptor("signing", &provider.cert_der);
    let encryption = key_descriptor("encryption", &provider.cert_der);
    let redirect = sign_on(HTTP_REDIRECT_BINDING, PROVIDER_SIGN_ON);
    let post = sign_on(HTTP_POST_BINDING, "https://idp.example/post");
    let nine_keys: Vec<String> = std::iter::repeat_n(signing.clone(), 9)
        .chain(std::iter::once(redirect.clone()))
        .collect();
    let max_entity_id = format!(
        "https://idp.example/{}",
        "a".repeat(2048 - "https://idp.example/".len())
    );
    let two_descriptors = format!(
        "<EntityDescriptor xmlns=\"{METADATA_NS}\" entityID=\"{PROVIDER_ENTITY}\">\
         <IDPSSODescriptor protocolSupportEnumeration=\"{PROTOCOL_NS}\">{signing}{redirect}</IDPSSODescriptor>\
         <IDPSSODescriptor protocolSupportEnumeration=\"{PROTOCOL_NS}\">{signing}{redirect}</IDPSSODescriptor>\
         </EntityDescriptor>"
    );

    let bad_cases = [
        (
            "no signing key",
            descriptor(&[encryption, redirect.clone()]),
        ),
        (
            "1024-bit RSA key",
            descriptor(&[
                key_descriptor("signing", &weak_rsa.cert_der),
                redirect.clone(),
            ]),
        ),
        ("more than eight keys", descriptor(&nine_keys)),
        (
            "unreadable cert",
            descriptor(&[
                signing.replace("<X509Certificate>", "<X509Certificate>AAAA"),
                redirect.clone(),
            ]),
        ),
        ("no redirect endpoint", descriptor(&[signing.clone(), post])),
        (
            "two redirect endpoints",
            descriptor(&[
                signing.clone(),
                redirect.clone(),
                sign_on(HTTP_REDIRECT_BINDING, "https://other.example/sso"),
            ]),
        ),
        (
            "wrong protocol",
            descriptor(&[signing.clone(), redirect.clone()])
                .replace(PROTOCOL_NS, "urn:oasis:names:tc:SAML:1.1:protocol"),
        ),
        (
            "federation document",
            format!(
                "<EntitiesDescriptor xmlns=\"{METADATA_NS}\">{}</EntitiesDescriptor>",
                descriptor(&[signing.clone(), redirect.clone()])
            ),
        ),
        (
            "doctype",
            format!(
                "<!DOCTYPE EntityDescriptor>{}",
                descriptor(&[signing.clone(), redirect.clone()])
            ),
        ),
        (
            "empty entityID",
            descriptor(&[signing.clone(), redirect.clone()]).replace(PROVIDER_ENTITY, ""),
        ),
        (
            "oversized entityID",
            descriptor(&[signing, redirect]).replace(PROVIDER_ENTITY, &format!("{max_entity_id}x")),
        ),
        ("two IdP descriptors", two_descriptors),
    ];

    for (name, raw) in bad_cases {
        assert!(
            parse_metadata(raw.as_bytes()).is_err(),
            "{name} should have been rejected"
        );
    }
}

#[test]
fn verify_accepts_solicited_signed_assertion_and_rejects_signature_attacks() {
    let now = fixed_instant();
    let provider = TestSigner::new_p256(now - Duration::hours(1), now + Duration::hours(1));
    let retired = TestSigner::new_p256(now - Duration::hours(48), now - Duration::hours(24));
    let stranger = TestSigner::new_p256(now - Duration::hours(1), now + Duration::hours(1));
    let (sp, metadata) = trust(&[
        key_descriptor("signing", &retired.cert_der),
        key_descriptor("signing", &provider.cert_der),
    ]);

    let solicited = build_response(Some(&provider), None, &ResponseIssue::default());
    let assertion = must(verify_response(&sp, &metadata, &solicited, REQUEST_ID, now));
    assert_eq!(assertion.name_id.value, SUBJECT);

    let both_signed = build_response(Some(&provider), Some(&provider), &ResponseIssue::default());
    assert!(verify_response(&sp, &metadata, &both_signed, REQUEST_ID, now).is_ok());

    let forged_doc = must(String::from_utf8(build_response(
        None,
        None,
        &ResponseIssue {
            assertion_id: Some("id-assertion-2"),
            ..Default::default()
        },
    )));
    let start = some(forged_doc.find("<saml:Assertion"));
    let end = some(forged_doc.rfind("</saml:Assertion>")) + "</saml:Assertion>".len();
    let forged_assertion = &forged_doc[start..end];
    let solicited_str = must(String::from_utf8(solicited));
    let xsw_wrapped = solicited_str.replacen(
        "<saml:Assertion",
        &format!("{forged_assertion}<saml:Assertion"),
        1,
    );

    let cases: [(&str, Vec<u8>); 9] = [
        (
            "unsigned",
            build_response(None, None, &ResponseIssue::default()),
        ),
        (
            "response-only sig",
            build_response(None, Some(&provider), &ResponseIssue::default()),
        ),
        (
            "unregistered key",
            build_response(Some(&stranger), None, &ResponseIssue::default()),
        ),
        (
            "retired cert",
            build_response(Some(&retired), None, &ResponseIssue::default()),
        ),
        (
            "SHA-1 signature",
            build_response(
                Some(&provider),
                None,
                &ResponseIssue {
                    sig_alg: Some("http://www.w3.org/2001/04/xmldsig-more#ecdsa-sha1"),
                    ..Default::default()
                },
            ),
        ),
        (
            "tampered subject",
            solicited_str
                .replacen(SUBJECT, "eve@example.com", 1)
                .into_bytes(),
        ),
        ("forged assertion beside signed", xsw_wrapped.into_bytes()),
        (
            "response signed by stranger",
            build_response(Some(&provider), Some(&stranger), &ResponseIssue::default()),
        ),
        (
            "non-success status",
            build_response(
                Some(&provider),
                None,
                &ResponseIssue {
                    status_code: Some("urn:oasis:names:tc:SAML:2.0:status:AuthnFailed"),
                    ..Default::default()
                },
            ),
        ),
    ];

    for (name, raw) in cases {
        assert!(
            verify_response(&sp, &metadata, &raw, REQUEST_ID, now).is_err(),
            "{name} should have been rejected"
        );
    }
}

#[test]
fn verify_rejects_binding_and_window_violations() {
    let now = fixed_instant();
    let provider = TestSigner::new_p256(now - Duration::hours(1), now + Duration::hours(1));
    let (sp, metadata) = trust(&[key_descriptor("signing", &provider.cert_der)]);

    let issues: [(&str, ResponseIssue<'_>); 9] = [
        (
            "wrong destination",
            ResponseIssue {
                destination: Some("https://other.example/acs"),
                ..Default::default()
            },
        ),
        (
            "wrong audience",
            ResponseIssue {
                audience: Some("https://other.example/metadata"),
                ..Default::default()
            },
        ),
        (
            "wrong recipient",
            ResponseIssue {
                recipient: Some("https://other.example/acs"),
                ..Default::default()
            },
        ),
        (
            "wrong InResponseTo",
            ResponseIssue {
                in_response_to: Some("id-request-2"),
                ..Default::default()
            },
        ),
        (
            "transient NameID",
            ResponseIssue {
                name_id_format: Some(TRANSIENT_NAME_ID_FORMAT),
                ..Default::default()
            },
        ),
        (
            "expired assertion",
            ResponseIssue {
                age: Some(Duration::minutes(10)),
                ..Default::default()
            },
        ),
        (
            "old assertion with open window",
            ResponseIssue {
                age: Some(Duration::seconds(SKEW_SECS + 1)),
                ..Default::default()
            },
        ),
        (
            "future assertion",
            ResponseIssue {
                age: Some(Duration::minutes(-10)),
                ..Default::default()
            },
        ),
        (
            "lifetime > 10 minutes",
            ResponseIssue {
                lifetime: Some(Duration::minutes(11)),
                ..Default::default()
            },
        ),
    ];

    for (name, issue) in issues {
        let raw = build_response(Some(&provider), None, &issue);
        assert!(
            verify_response(&sp, &metadata, &raw, REQUEST_ID, now).is_err(),
            "{name} should have been rejected"
        );
    }
}

#[test]
fn verify_rejects_assertion_shape_violations() {
    let now = fixed_instant();
    let provider = TestSigner::new_p256(now - Duration::hours(1), now + Duration::hours(1));
    let (sp, metadata) = trust(&[key_descriptor("signing", &provider.cert_der)]);

    let shapes = [
        ("missing Subject", AssertionShape::OmitSubject),
        ("missing Conditions", AssertionShape::OmitConditions),
        ("foreign NameID", AssertionShape::ForeignNameId),
        ("extra foreign NameID", AssertionShape::ExtraForeignNameId),
    ];
    for (name, shape) in shapes {
        let issue = ResponseIssue {
            shape,
            ..Default::default()
        };
        let raw = build_response(Some(&provider), None, &issue);
        assert!(
            verify_response(&sp, &metadata, &raw, REQUEST_ID, now).is_err(),
            "{name} should have been rejected"
        );
    }
}

#[test]
fn verify_response_without_certificate_during_rollover_and_rsa_algorithms() {
    let now = fixed_instant();
    let provider = TestSigner::new_p256(now - Duration::hours(1), now + Duration::hours(1));
    let rollover = TestSigner::new_p256(now - Duration::hours(1), now + Duration::hours(1));
    let stranger = TestSigner::new_p256(now - Duration::hours(1), now + Duration::hours(1));
    let (sp, metadata) = trust(&[
        key_descriptor("signing", &provider.cert_der),
        key_descriptor("signing", &rollover.cert_der),
    ]);

    let ok_resp = build_response(
        Some(&provider),
        Some(&rollover),
        &ResponseIssue {
            omit_response_cert: true,
            ..Default::default()
        },
    );
    assert!(verify_response(&sp, &metadata, &ok_resp, REQUEST_ID, now).is_ok());

    let bad_resp = build_response(
        Some(&provider),
        Some(&stranger),
        &ResponseIssue {
            omit_response_cert: true,
            ..Default::default()
        },
    );
    assert!(verify_response(&sp, &metadata, &bad_resp, REQUEST_ID, now).is_err());

    let rsa_idp = TestSigner::new_rsa(2048, now - Duration::hours(1), now + Duration::hours(1));
    let (rsa_sp, rsa_meta) = trust(&[key_descriptor("signing", &rsa_idp.cert_der)]);
    for alg in [ALG_RSA_SHA256, ALG_RSA_SHA384, ALG_RSA_SHA512] {
        let raw = build_response(
            Some(&rsa_idp),
            None,
            &ResponseIssue {
                sig_alg: Some(alg),
                attributes_xml: Some(
                    "<saml:AttributeStatement><saml:Attribute Name=\"email\">\
                     <saml:AttributeValue>ada@example.com</saml:AttributeValue>\
                     </saml:Attribute></saml:AttributeStatement>",
                ),
                ..Default::default()
            },
        );
        let assertion = must(verify_response(&rsa_sp, &rsa_meta, &raw, REQUEST_ID, now));
        let attrs = must(extract_attributes(&assertion));
        assert_eq!(
            attrs.get("email").map(Vec::as_slice),
            Some(&["ada@example.com".to_owned()][..])
        );
    }
}

#[test]
fn exclusive_c14n_handles_namespaces_attributes_escaping_and_exclusions() {
    let xml = "<root xmlns:a=\"urn:a\" xmlns:b=\"urn:b\" xmlns=\"urn:def\">\
               <a:child z=\"1\" a=\"2\" b:x=\"3\" a:y=\"&lt;&amp;&quot;&#xA;&#xD;&#x9;\">\
               <inner xmlns=\"\">text &amp; &gt; <![CDATA[<ok>]]></inner>\
               <skip xmlns:c=\"urn:c\">ignored</skip>\
               </a:child></root>";
    let doc = must(parse_xml_document(xml));
    let child = some(doc.root_element().first_element_child());
    let skip_id = some(child.last_element_child()).id();

    let exc = must(String::from_utf8(must(exclusive_c14n(
        child,
        Some(skip_id),
        &[],
    ))));
    assert_eq!(
        exc,
        "<a:child xmlns:a=\"urn:a\" xmlns:b=\"urn:b\" a=\"2\" z=\"1\" a:y=\"&lt;&amp;&quot;&#xA;&#xD;&#x9;\" b:x=\"3\">\
         <inner>text &amp; &gt; &lt;ok&gt;</inner></a:child>"
    );

    let inc = must(String::from_utf8(must(canonicalize_node(
        child,
        C14nMode::Inclusive,
        Some(skip_id),
        &[],
    ))));
    assert!(inc.starts_with("<a:child xmlns=\"urn:def\" xmlns:a=\"urn:a\" xmlns:b=\"urn:b\""));
    assert!(inc.contains("<inner xmlns=\"\">"));
}

#[test]
fn sp_key_metadata_and_authn_request_round_trip() {
    let key = must(generate_sp_signing_key());
    let parsed_cert = must(parse_x509_der(&key.certificate));
    assert!(parsed_cert.is_valid_at(Utc::now()));
    let pem = encode_pem_certificate(&key.certificate);
    assert!(pem.starts_with("-----BEGIN CERTIFICATE-----\n"));
    assert!(pem.ends_with("-----END CERTIFICATE-----\n"));

    let sp_meta_xml = build_sp_metadata_xml(SERVICE_ENTITY, SERVICE_CONSUME, &key.certificate);
    assert!(bounded_xml(sp_meta_xml.as_bytes()).is_ok());
    assert!(sp_meta_xml.contains("WantAssertionsSigned=\"true\""));
    assert!(!sp_meta_xml.contains("encryption"));
    assert!(!sp_meta_xml.contains("SingleLogoutService"));

    let sp = ServiceProviderConfig {
        entity_id: SERVICE_ENTITY.to_owned(),
        acs_url: SERVICE_CONSUME.to_owned(),
    };
    let req = build_authn_request(&sp, PROVIDER_SIGN_ON, true, fixed_instant());
    assert!(req.id.starts_with("id-"));
    assert!(req.xml.contains("ForceAuthn=\"true\""));
    let priv_key = must(parse_sp_rsa_private_key(&key.private));
    let redirect = must(build_redirect_url(
        &req,
        PROVIDER_SIGN_ON,
        "state-xyz",
        Some(&priv_key),
    ));

    let parsed = must(Url::parse(&redirect));
    let params: BTreeMap<String, String> = parsed.query_pairs().into_owned().collect();
    assert_eq!(
        params.get("RelayState").map(String::as_str),
        Some("state-xyz")
    );
    assert_eq!(
        params.get("SigAlg").map(String::as_str),
        Some(ALG_RSA_SHA256)
    );
    let compressed = must(STANDARD.decode(params["SAMLRequest"].as_bytes()));
    let mut inflated = String::new();
    must(DeflateDecoder::new(compressed.as_slice()).read_to_string(&mut inflated));
    assert_eq!(inflated, req.xml);

    let sig_bytes = must(STANDARD.decode(params["Signature"].as_bytes()));
    let raw_query = some(parsed.query());
    let signed_part = some(raw_query.split_once("&Signature=")).0;
    let pub_key = priv_key.to_public_key();
    assert!(
        pub_key
            .pkcs1v15_verify::<Sha256>(signed_part.as_bytes(), &sig_bytes)
            .is_ok()
    );
}

#[test]
fn extract_attributes_refuses_ambiguous_statements() {
    let make_assertion = |raw_attributes: Vec<RawSamlAttribute>| VerifiedAssertion {
        id: "id-1".to_owned(),
        issuer: PROVIDER_ENTITY.to_owned(),
        issue_instant: fixed_instant(),
        authn_instant: fixed_instant(),
        session_not_on_or_after: None,
        subject_confirmation_not_on_or_after: fixed_instant() + Duration::minutes(5),
        name_id: SamlNameId {
            value: SUBJECT.to_owned(),
            format: Some(PERSISTENT_NAME_ID_FORMAT.to_owned()),
            name_qualifier: None,
            sp_name_qualifier: None,
        },
        conditions: SamlConditions {
            not_before: fixed_instant(),
            not_on_or_after: fixed_instant() + Duration::minutes(5),
            audiences: vec![SERVICE_ENTITY.to_owned()],
        },
        raw_attributes,
    };

    let good = make_assertion(vec![
        RawSamlAttribute {
            name: "groups".to_owned(),
            values: vec![
                RawSamlAttributeValue {
                    value: "admins".to_owned(),
                    has_name_id: false,
                },
                RawSamlAttributeValue {
                    value: "billing".to_owned(),
                    has_name_id: false,
                },
            ],
        },
        RawSamlAttribute {
            name: "empty".to_owned(),
            values: vec![],
        },
    ]);
    let got = must(extract_attributes(&good));
    assert_eq!(
        got,
        BTreeMap::from([
            ("empty".to_owned(), vec![]),
            (
                "groups".to_owned(),
                vec!["admins".to_owned(), "billing".to_owned()]
            ),
        ])
    );

    let bad_sets = [
        vec![
            RawSamlAttribute {
                name: "groups".to_owned(),
                values: vec![RawSamlAttributeValue {
                    value: "viewers".to_owned(),
                    has_name_id: false,
                }],
            },
            RawSamlAttribute {
                name: "groups".to_owned(),
                values: vec![RawSamlAttributeValue {
                    value: "admins".to_owned(),
                    has_name_id: false,
                }],
            },
        ],
        vec![RawSamlAttribute {
            name: String::new(),
            values: vec![RawSamlAttributeValue {
                value: "admins".to_owned(),
                has_name_id: false,
            }],
        }],
        vec![RawSamlAttribute {
            name: "groups".to_owned(),
            values: vec![RawSamlAttributeValue {
                value: "admins\0".to_owned(),
                has_name_id: false,
            }],
        }],
        vec![RawSamlAttribute {
            name: "groups".to_owned(),
            values: vec![RawSamlAttributeValue {
                value: "admins".to_owned(),
                has_name_id: true,
            }],
        }],
    ];
    for attrs in bad_sets {
        assert!(extract_attributes(&make_assertion(attrs)).is_err());
    }
}

#[test]
fn saml_sign_in_role_and_definition_validation() {
    let now = Utc::now();
    let provider = TestSigner::new_p256(now - Duration::hours(1), now + Duration::hours(1));
    let metadata_xml = descriptor(&[
        key_descriptor("signing", &provider.cert_der),
        sign_on(HTTP_REDIRECT_BINDING, PROVIDER_SIGN_ON),
    ]);

    let def = SamlDefinition {
        enabled: true,
        metadata_xml: metadata_xml.clone(),
        email_attribute: "mail".to_owned(),
        groups_attribute: "memberOf".to_owned(),
        name_attribute: String::new(),
        default_role: None,
        email_role_mappings: vec![],
        group_role_mappings: vec![RoleMapping {
            claim_value: "owners".to_owned(),
            role: "owner".to_owned(),
        }],
    };
    assert!(validate_saml_definition(&def).is_ok());

    let cfg = SamlConfiguration::from_definition(def, SERVICE_ENTITY.to_owned());
    let valid_facts = must(serde_json::to_vec(&SamlFacts {
        email: "ada@example.com".to_owned(),
        groups: vec!["owners".to_owned()],
        email_attribute: "mail".to_owned(),
        groups_attribute: "memberOf".to_owned(),
    }));
    assert_eq!(
        saml_sign_in_role(&cfg, "saml", "viewer", Some(&valid_facts)),
        "owner"
    );
    assert_eq!(
        saml_sign_in_role(&cfg, "local", "operator", Some(&valid_facts)),
        "operator"
    );

    let mut disabled = cfg.clone();
    disabled.enabled = false;
    assert_eq!(
        saml_sign_in_role(&disabled, "local", "owner", Some(&valid_facts)),
        ""
    );
    assert_eq!(saml_sign_in_role(&cfg, "saml", "owner", None), "");
    assert_eq!(
        saml_sign_in_role(&cfg, "saml", "owner", Some(b"not-json")),
        ""
    );

    let retired = TestSigner::new_p256(now - Duration::hours(48), now - Duration::hours(24));
    let retired_cfg = SamlConfiguration {
        metadata_xml: descriptor(&[
            key_descriptor("signing", &retired.cert_der),
            sign_on(HTTP_REDIRECT_BINDING, PROVIDER_SIGN_ON),
        ]),
        ..cfg.clone()
    };
    assert!(validate_saml(&retired_cfg, now).is_err());

    let http_cfg = SamlConfiguration {
        metadata_xml: metadata_xml.replace("https://idp.example/sso", "http://idp.example/sso"),
        ..cfg
    };
    assert!(validate_saml(&http_cfg, now).is_err());
}

#[tokio::test]
async fn saml_routes_match_openapi_contract() {
    use olp_access::{AccessConfig, AccessServer, ManagementRouter};
    use olp_platform::egress::IdentityHttpClient;
    use olp_platform::secrets::{AuthKey, KeyRing};
    use sqlx::postgres::PgPoolOptions;

    use crate::state::{IdentityConfig, IdentityState};

    let pool = must(PgPoolOptions::new().connect_lazy("postgres://localhost/olp_unused"));
    let access = Arc::new(AccessServer::new(AccessConfig {
        pool,
        installation: "test-install".to_owned(),
        origin: "https://olp.example".to_owned(),
        auth: Arc::new(AuthKey::new(&[0x11; 32], "test-install")),
        keys: Arc::new(must(KeyRing::from_raw_keys(1, &[(1, [0x22; 32])]))),
        egress: None,
        client_ip: None,
        consume_recent: None,
        limits_enforced: false,
        local_login_disabled: false,
    }));
    let identity_http = must(IdentityHttpClient::new());
    let state = Arc::new(IdentityState::new(IdentityConfig::new(
        Arc::clone(&access),
        identity_http,
    )));

    let router = must(ManagementRouter::new(access));
    let router = must(super::register(router, &state));
    for pattern in [
        "GET /api/v1/saml/configuration",
        "PUT /api/v1/saml/configuration",
        "POST /api/v1/saml/import",
        "GET /api/v1/saml/metadata",
        "POST /api/v1/saml/login",
        "POST /api/v1/saml/acs",
        "GET /api/v1/saml/complete",
        "POST /api/v1/profile/saml/link",
        "POST /api/v1/profile/saml/reauthenticate",
        "GET /api/v1/profile/saml-identities",
        "DELETE /api/v1/profile/saml-identities/{identity_id}",
    ] {
        assert!(
            router.registered_patterns().contains(pattern),
            "missing registered route {pattern}"
        );
    }
}
