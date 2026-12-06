use std::collections::BTreeMap;

use chrono::{DateTime, Duration, Utc};
use roxmltree::Node;

use super::c14n::{bounded_xml, parse_xml_document};
use super::dsig::{collect_text, strong_signatures, verify_xmldsig};
use super::metadata::Metadata;
use super::types::{
    ASSERTION_NS, BEARER_CONFIRMATION_METHOD, PROTOCOL_NS, RawSamlAttribute, RawSamlAttributeValue,
    SIGNATURE_NS, SKEW_SECS, STATUS_SUCCESS, SamlAttributes, SamlConditions, SamlError, SamlNameId,
    ServiceProviderConfig, TRANSIENT_NAME_ID_FORMAT, VerifiedAssertion,
};

const MAX_ASSERTION_ID_LEN: usize = 256;
const MAX_NAME_ID_LEN: usize = 1024;
const MAX_ASSERTION_LIFETIME_SECS: i64 = 600;
const MAX_ATTRIBUTES: usize = 128;
const MAX_ATTRIBUTE_NAME_LEN: usize = 256;
const MAX_ATTRIBUTE_VALUES: usize = 256;
const MAX_ATTRIBUTE_VALUE_LEN: usize = 2048;

pub fn verify_response(
    sp: &ServiceProviderConfig,
    metadata: &Metadata,
    raw: &[u8],
    request_id: &str,
    now: DateTime<Utc>,
) -> Result<VerifiedAssertion, SamlError> {
    bounded_xml(raw)?;
    let text = std::str::from_utf8(raw).map_err(|_| SamlError::document("XML is not UTF-8"))?;
    let doc = parse_xml_document(text)?;
    let root = doc.root_element();

    let (response_sig, assertion_el) = validate_response_envelope(root, &sp.acs_url)?;
    let assertion_sig = validate_assertion_shape(assertion_el)?;
    validate_response_header(root, sp, metadata, request_id, now)?;

    if let Some(sig) = response_sig {
        verify_xmldsig(root, sig, &metadata.certificates, now)?;
    }
    verify_xmldsig(assertion_el, assertion_sig, &metadata.certificates, now)?;

    let (id, issuer, issue_instant, authn_instant, session_not_on_or_after) =
        validate_assertion_core(assertion_el, metadata, now)?;
    let (name_id, subject_confirmation_not_on_or_after) =
        validate_subject(assertion_el, sp, metadata, request_id, now)?;
    let conditions = validate_conditions(assertion_el, sp, issue_instant, now)?;
    let raw_attributes = collect_raw_attributes(assertion_el);

    Ok(VerifiedAssertion {
        id,
        issuer,
        issue_instant,
        authn_instant,
        session_not_on_or_after,
        subject_confirmation_not_on_or_after,
        name_id,
        conditions,
        raw_attributes,
    })
}

pub fn extract_attributes(assertion: &VerifiedAssertion) -> Result<SamlAttributes, SamlError> {
    let mut out = BTreeMap::new();
    for attr in &assertion.raw_attributes {
        if attr.name.is_empty()
            || attr.name.len() > MAX_ATTRIBUTE_NAME_LEN
            || out.len() >= MAX_ATTRIBUTES
            || attr.values.len() > MAX_ATTRIBUTE_VALUES
        {
            return Err(SamlError::document("invalid SAML attribute bounds"));
        }
        if out.contains_key(&attr.name) {
            return Err(SamlError::document("duplicate SAML attribute"));
        }
        let mut values = Vec::with_capacity(attr.values.len());
        for val in &attr.values {
            if val.has_name_id
                || val.value.len() > MAX_ATTRIBUTE_VALUE_LEN
                || val.value.contains('\0')
            {
                return Err(SamlError::document("invalid SAML attribute value"));
            }
            values.push(val.value.clone());
        }
        out.insert(attr.name.clone(), values);
    }
    Ok(out)
}

fn validate_response_envelope<'a>(
    root: Node<'a, 'a>,
    acs_url: &str,
) -> Result<(Option<Node<'a, 'a>>, Node<'a, 'a>), SamlError> {
    if root.tag_name().namespace() != Some(PROTOCOL_NS) || root.tag_name().name() != "Response" {
        return Err(SamlError::document(
            "root element must be a SAML 2.0 Response",
        ));
    }
    if root.attribute("Version") != Some("2.0") {
        return Err(SamlError::document("unsupported response version"));
    }
    if root.attribute("Destination") != Some(acs_url) {
        return Err(SamlError::document("response destination mismatch"));
    }
    if !strong_signatures(root) {
        return Err(SamlError::document("weak signature or digest algorithm"));
    }
    let resp_sigs = child_elements(root, SIGNATURE_NS, "Signature");
    if resp_sigs.len() > 1 {
        return Err(SamlError::document("multiple response signatures"));
    }
    if !child_elements(root, ASSERTION_NS, "EncryptedAssertion").is_empty() {
        return Err(SamlError::document(
            "encrypted assertions are not supported",
        ));
    }
    let assertions = child_elements(root, ASSERTION_NS, "Assertion");
    if assertions.len() != 1 {
        return Err(SamlError::document(
            "response must carry exactly one assertion",
        ));
    }
    Ok((resp_sigs.first().copied(), assertions[0]))
}

fn validate_assertion_shape<'a>(assertion: Node<'a, 'a>) -> Result<Node<'a, 'a>, SamlError> {
    let sigs = child_elements(assertion, SIGNATURE_NS, "Signature");
    if sigs.len() != 1 {
        return Err(SamlError::document(
            "assertion must carry exactly one signature",
        ));
    }
    for name in ["Issuer", "Subject", "Conditions", "AuthnStatement"] {
        if child_elements(assertion, ASSERTION_NS, name).len() != 1 {
            return Err(SamlError::document(format!(
                "assertion missing singleton {name}"
            )));
        }
    }
    let subject = child_elements(assertion, ASSERTION_NS, "Subject")[0];
    let name_ids: Vec<Node<'_, '_>> = subject
        .children()
        .filter(|n| n.is_element() && n.tag_name().name() == "NameID")
        .collect();
    if name_ids.len() != 1 || name_ids[0].tag_name().namespace() != Some(ASSERTION_NS) {
        return Err(SamlError::document("subject must carry one SAML NameID"));
    }
    Ok(sigs[0])
}

fn validate_response_header(
    root: Node<'_, '_>,
    sp: &ServiceProviderConfig,
    metadata: &Metadata,
    request_id: &str,
    now: DateTime<Utc>,
) -> Result<(), SamlError> {
    if root.attribute("Version") != Some("2.0")
        || root.attribute("Destination") != Some(&sp.acs_url)
    {
        return Err(SamlError::document(
            "response version or destination mismatch",
        ));
    }
    if root.attribute("InResponseTo") != Some(request_id) {
        return Err(SamlError::document("response InResponseTo mismatch"));
    }
    let skew = Duration::seconds(SKEW_SECS);
    let issue_instant = parse_required_timestamp(root, "IssueInstant")?;
    if issue_instant > now + skew || now > issue_instant + skew {
        return Err(SamlError::document(
            "response IssueInstant outside allowed skew",
        ));
    }
    let issuers = child_elements(root, ASSERTION_NS, "Issuer");
    if issuers.len() > 1 {
        return Err(SamlError::document("multiple response issuers"));
    }
    if let Some(&issuer) = issuers.first()
        && collect_text(issuer) != metadata.entity_id
    {
        return Err(SamlError::document("response issuer mismatch"));
    }
    let statuses = child_elements(root, PROTOCOL_NS, "Status");
    if statuses.len() != 1 {
        return Err(SamlError::document("missing response status"));
    }
    let codes = child_elements(statuses[0], PROTOCOL_NS, "StatusCode");
    if codes.len() != 1 || codes[0].attribute("Value") != Some(STATUS_SUCCESS) {
        return Err(SamlError::document("response status is not success"));
    }
    Ok(())
}

type AssertionCore = (
    String,
    String,
    DateTime<Utc>,
    DateTime<Utc>,
    Option<DateTime<Utc>>,
);

fn validate_assertion_core(
    assertion: Node<'_, '_>,
    metadata: &Metadata,
    now: DateTime<Utc>,
) -> Result<AssertionCore, SamlError> {
    let id = assertion.attribute("ID").unwrap_or("");
    if id.is_empty()
        || id.len() > MAX_ASSERTION_ID_LEN
        || assertion.attribute("Version") != Some("2.0")
    {
        return Err(SamlError::document("invalid assertion ID or version"));
    }
    let issuer_node = child_elements(assertion, ASSERTION_NS, "Issuer")[0];
    let issuer = collect_text(issuer_node);
    if issuer != metadata.entity_id {
        return Err(SamlError::document("assertion issuer mismatch"));
    }
    let skew = Duration::seconds(SKEW_SECS);
    let issue_instant = parse_required_timestamp(assertion, "IssueInstant")?;
    if issue_instant > now + skew || now > issue_instant + skew {
        return Err(SamlError::document("invalid assertion IssueInstant"));
    }
    let stmt = child_elements(assertion, ASSERTION_NS, "AuthnStatement")[0];
    let authn_instant = parse_required_timestamp(stmt, "AuthnInstant")?;
    if authn_instant > now + skew {
        return Err(SamlError::document("invalid AuthnInstant"));
    }
    let session_not_on_or_after = match stmt.attribute("SessionNotOnOrAfter") {
        Some(raw_ts) if !raw_ts.is_empty() => {
            let ts = parse_xml_timestamp(raw_ts)?;
            if now >= ts + skew {
                return Err(SamlError::document("session expired"));
            }
            Some(ts)
        }
        _ => None,
    };
    Ok((
        id.to_owned(),
        issuer,
        issue_instant,
        authn_instant,
        session_not_on_or_after,
    ))
}

fn validate_subject(
    assertion: Node<'_, '_>,
    sp: &ServiceProviderConfig,
    metadata: &Metadata,
    request_id: &str,
    now: DateTime<Utc>,
) -> Result<(SamlNameId, DateTime<Utc>), SamlError> {
    let subject = child_elements(assertion, ASSERTION_NS, "Subject")[0];
    let name_id_node = child_elements(subject, ASSERTION_NS, "NameID")[0];
    let name_id = validate_name_id(name_id_node, &sp.entity_id, &metadata.entity_id)?;
    let confirmation_expiry = validate_subject_confirmation(subject, &sp.acs_url, request_id, now)?;
    Ok((name_id, confirmation_expiry))
}

fn validate_name_id(
    node: Node<'_, '_>,
    sp_entity_id: &str,
    idp_entity_id: &str,
) -> Result<SamlNameId, SamlError> {
    let value = collect_text(node);
    let format = node.attribute("Format").map(str::to_owned);
    if value.is_empty()
        || value.len() > MAX_NAME_ID_LEN
        || value.contains(['\0', '\r', '\n'])
        || format.as_deref() == Some(TRANSIENT_NAME_ID_FORMAT)
    {
        return Err(SamlError::document("invalid NameID"));
    }
    let name_qualifier = node.attribute("NameQualifier").map(str::to_owned);
    if let Some(ref q) = name_qualifier
        && !q.is_empty()
        && q != idp_entity_id
    {
        return Err(SamlError::document("NameQualifier mismatch"));
    }
    let sp_name_qualifier = node.attribute("SPNameQualifier").map(str::to_owned);
    if let Some(ref q) = sp_name_qualifier
        && !q.is_empty()
        && q != sp_entity_id
    {
        return Err(SamlError::document("SPNameQualifier mismatch"));
    }
    Ok(SamlNameId {
        value,
        format,
        name_qualifier,
        sp_name_qualifier,
    })
}

fn validate_subject_confirmation(
    subject: Node<'_, '_>,
    acs_url: &str,
    request_id: &str,
    now: DateTime<Utc>,
) -> Result<DateTime<Utc>, SamlError> {
    let confirmations = child_elements(subject, ASSERTION_NS, "SubjectConfirmation");
    if confirmations.len() != 1 {
        return Err(SamlError::document(
            "subject must carry one SubjectConfirmation",
        ));
    }
    let confirmation = confirmations[0];
    let data_nodes = child_elements(confirmation, ASSERTION_NS, "SubjectConfirmationData");
    if confirmation.attribute("Method") != Some(BEARER_CONFIRMATION_METHOD) || data_nodes.len() != 1
    {
        return Err(SamlError::document(
            "missing bearer SubjectConfirmationData",
        ));
    }
    let data = data_nodes[0];
    if data.attribute("InResponseTo") != Some(request_id)
        || data.attribute("Recipient") != Some(acs_url)
    {
        return Err(SamlError::document(
            "SubjectConfirmationData InResponseTo or Recipient mismatch",
        ));
    }
    let skew = Duration::seconds(SKEW_SECS);
    let not_on_or_after = parse_required_timestamp(data, "NotOnOrAfter")?;
    if now >= not_on_or_after + skew {
        return Err(SamlError::document("SubjectConfirmationData expired"));
    }
    if let Some(raw_nb) = data.attribute("NotBefore")
        && !raw_nb.is_empty()
    {
        let not_before = parse_xml_timestamp(raw_nb)?;
        if now < not_before - skew {
            return Err(SamlError::document("SubjectConfirmationData not yet valid"));
        }
    }
    Ok(not_on_or_after)
}

fn validate_conditions(
    assertion: Node<'_, '_>,
    sp: &ServiceProviderConfig,
    issue_instant: DateTime<Utc>,
    now: DateTime<Utc>,
) -> Result<SamlConditions, SamlError> {
    let conditions = child_elements(assertion, ASSERTION_NS, "Conditions")[0];
    let not_before = parse_required_timestamp(conditions, "NotBefore")?;
    let not_on_or_after = parse_required_timestamp(conditions, "NotOnOrAfter")?;
    if not_on_or_after <= not_before {
        return Err(SamlError::document("invalid assertion conditions interval"));
    }
    if not_on_or_after - issue_instant > Duration::seconds(MAX_ASSERTION_LIFETIME_SECS) {
        return Err(SamlError::document("assertion lifetime exceeds 10 minutes"));
    }
    let skew = Duration::seconds(SKEW_SECS);
    if now < not_before - skew || now >= not_on_or_after + skew {
        return Err(SamlError::document("assertion outside validity window"));
    }
    let restrictions = child_elements(conditions, ASSERTION_NS, "AudienceRestriction");
    if restrictions.is_empty() {
        return Err(SamlError::document("missing audience restriction"));
    }
    let mut audiences = Vec::new();
    for restriction in restrictions {
        let aud_nodes = child_elements(restriction, ASSERTION_NS, "Audience");
        if aud_nodes.is_empty() {
            return Err(SamlError::document("empty audience restriction"));
        }
        let mut matched = false;
        for aud_node in aud_nodes {
            let value = collect_text(aud_node);
            if value == sp.entity_id {
                matched = true;
            }
            audiences.push(value);
        }
        if !matched {
            return Err(SamlError::document("audience mismatch"));
        }
    }
    Ok(SamlConditions {
        not_before,
        not_on_or_after,
        audiences,
    })
}

fn collect_raw_attributes(assertion: Node<'_, '_>) -> Vec<RawSamlAttribute> {
    let mut attributes = Vec::new();
    for stmt in child_elements(assertion, ASSERTION_NS, "AttributeStatement") {
        for attr in child_elements(stmt, ASSERTION_NS, "Attribute") {
            let name = attr.attribute("Name").unwrap_or("").to_owned();
            let mut values = Vec::new();
            for val_node in child_elements(attr, ASSERTION_NS, "AttributeValue") {
                let has_name_id = val_node
                    .children()
                    .any(|c| c.is_element() && c.tag_name().name() == "NameID");
                values.push(RawSamlAttributeValue {
                    value: collect_text(val_node),
                    has_name_id,
                });
            }
            attributes.push(RawSamlAttribute { name, values });
        }
    }
    attributes
}

pub(crate) fn child_elements<'a>(parent: Node<'a, 'a>, ns: &str, name: &str) -> Vec<Node<'a, 'a>> {
    parent
        .children()
        .filter(|n| {
            n.is_element() && n.tag_name().namespace() == Some(ns) && n.tag_name().name() == name
        })
        .collect()
}

fn parse_required_timestamp(node: Node<'_, '_>, attr: &str) -> Result<DateTime<Utc>, SamlError> {
    let raw = node
        .attribute(attr)
        .filter(|s| !s.is_empty())
        .ok_or_else(|| SamlError::document(format!("missing {attr}")))?;
    parse_xml_timestamp(raw)
}

pub(crate) fn parse_xml_timestamp(raw: &str) -> Result<DateTime<Utc>, SamlError> {
    DateTime::parse_from_rfc3339(raw)
        .map(|dt| dt.with_timezone(&Utc))
        .map_err(|_| SamlError::document("invalid SAML timestamp"))
}
