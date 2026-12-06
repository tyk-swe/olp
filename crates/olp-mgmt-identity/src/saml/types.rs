use std::collections::BTreeMap;

use base64::Engine;
use base64::engine::general_purpose::STANDARD;
use chrono::{DateTime, Utc};
use serde::{Deserialize, Deserializer, Serialize, Serializer};
use thiserror::Error;

use crate::federated::RoleMapping;

pub const MAX_XML: usize = 1 << 20;
pub const SKEW_SECS: i64 = 90;
pub const ASSERTION_NS: &str = "urn:oasis:names:tc:SAML:2.0:assertion";
pub const PROTOCOL_NS: &str = "urn:oasis:names:tc:SAML:2.0:protocol";
pub const METADATA_NS: &str = "urn:oasis:names:tc:SAML:2.0:metadata";
pub const SIGNATURE_NS: &str = "http://www.w3.org/2000/09/xmldsig#";
pub const EXC_C14N_NS: &str = "http://www.w3.org/2001/10/xml-exc-c14n#";
pub const HTTP_REDIRECT_BINDING: &str = "urn:oasis:names:tc:SAML:2.0:bindings:HTTP-Redirect";
pub const HTTP_POST_BINDING: &str = "urn:oasis:names:tc:SAML:2.0:bindings:HTTP-POST";
pub const PERSISTENT_NAME_ID_FORMAT: &str = "urn:oasis:names:tc:SAML:2.0:nameid-format:persistent";
pub const TRANSIENT_NAME_ID_FORMAT: &str = "urn:oasis:names:tc:SAML:2.0:nameid-format:transient";
pub const BEARER_CONFIRMATION_METHOD: &str = "urn:oasis:names:tc:SAML:2.0:cm:bearer";
pub const STATUS_SUCCESS: &str = "urn:oasis:names:tc:SAML:2.0:status:Success";

#[derive(Debug, Error, Clone, PartialEq, Eq)]
#[error("invalid SAML document: {reason}")]
pub struct SamlError {
    pub reason: String,
}

impl SamlError {
    pub fn document(reason: impl Into<String>) -> Self {
        Self {
            reason: reason.into(),
        }
    }
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct SamlDefinition {
    pub enabled: bool,
    pub metadata_xml: String,
    pub email_attribute: String,
    pub groups_attribute: String,
    pub name_attribute: String,
    pub default_role: Option<String>,
    pub email_role_mappings: Vec<RoleMapping>,
    pub group_role_mappings: Vec<RoleMapping>,
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct SamlConfiguration {
    pub enabled: bool,
    pub metadata_xml: String,
    pub email_attribute: String,
    pub groups_attribute: String,
    pub name_attribute: String,
    pub default_role: Option<String>,
    pub email_role_mappings: Vec<RoleMapping>,
    pub group_role_mappings: Vec<RoleMapping>,
    pub id: String,
    pub etag: String,
    pub idp_entity_id: String,
    pub service_provider_id: String,
    pub signing_certificate: String,
}

impl SamlConfiguration {
    pub fn from_definition(definition: SamlDefinition, service_provider_id: String) -> Self {
        Self {
            enabled: definition.enabled,
            metadata_xml: definition.metadata_xml,
            email_attribute: definition.email_attribute,
            groups_attribute: definition.groups_attribute,
            name_attribute: definition.name_attribute,
            default_role: definition.default_role,
            email_role_mappings: definition.email_role_mappings,
            group_role_mappings: definition.group_role_mappings,
            id: String::new(),
            etag: String::new(),
            idp_entity_id: String::new(),
            service_provider_id,
            signing_certificate: String::new(),
        }
    }
}

#[derive(Debug, Clone, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct SamlConfigurationWrite {
    #[serde(default)]
    pub enabled: bool,
    #[serde(default)]
    pub metadata_xml: String,
    #[serde(default)]
    pub email_attribute: String,
    #[serde(default)]
    pub groups_attribute: String,
    #[serde(default)]
    pub name_attribute: String,
    #[serde(default)]
    pub default_role: Option<String>,
    #[serde(default)]
    pub email_role_mappings: Vec<RoleMapping>,
    #[serde(default)]
    pub group_role_mappings: Vec<RoleMapping>,
    #[serde(default)]
    pub rotate_signing_key: bool,
}

impl SamlConfigurationWrite {
    pub fn into_parts(self) -> (SamlDefinition, bool) {
        let rotate = self.rotate_signing_key;
        let definition = SamlDefinition {
            enabled: self.enabled,
            metadata_xml: self.metadata_xml,
            email_attribute: self.email_attribute,
            groups_attribute: self.groups_attribute,
            name_attribute: self.name_attribute,
            default_role: self.default_role,
            email_role_mappings: self.email_role_mappings,
            group_role_mappings: self.group_role_mappings,
        };
        (definition, rotate)
    }
}

#[derive(Debug, Clone, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct SamlMetadataImport {
    #[serde(default)]
    pub url: String,
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct SamlImportedMetadata {
    pub metadata_xml: String,
    pub idp_entity_id: String,
}

#[derive(Clone, Serialize, Deserialize)]
pub struct SamlSigningKey {
    #[serde(with = "base64_bytes")]
    pub private: Vec<u8>,
    #[serde(with = "base64_bytes")]
    pub certificate: Vec<u8>,
}

impl Drop for SamlSigningKey {
    fn drop(&mut self) {
        self.private.fill(0);
    }
}

mod base64_bytes {
    use super::{Deserializer, Engine, STANDARD, Serialize, Serializer};

    pub fn serialize<S>(bytes: &[u8], serializer: S) -> Result<S::Ok, S::Error>
    where
        S: Serializer,
    {
        STANDARD.encode(bytes).serialize(serializer)
    }

    pub fn deserialize<'de, D>(deserializer: D) -> Result<Vec<u8>, D::Error>
    where
        D: Deserializer<'de>,
    {
        let encoded = <String as serde::Deserialize>::deserialize(deserializer)?;
        STANDARD
            .decode(encoded.as_bytes())
            .map_err(serde::de::Error::custom)
    }
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct SamlFacts {
    pub email: String,
    pub groups: Vec<String>,
    pub email_attribute: String,
    pub groups_attribute: String,
}

#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct SamlFlow {
    pub id: String,
    pub kind: String,
    pub return_to: String,
    pub purpose: String,
    pub resource: String,
    pub user_id: String,
    pub session_id: String,
    pub request_id: String,
    pub configuration_etag: String,
    pub expires_at: DateTime<Utc>,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub subject: String,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub name: String,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub facts: Option<SamlFacts>,
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct SamlIdentityItem {
    pub id: String,
    pub issuer: String,
    pub subject: String,
    pub email_at_link: String,
    pub created_at: DateTime<Utc>,
    pub last_login_at: Option<DateTime<Utc>>,
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct SamlIdentitiesResponse {
    pub items: Vec<SamlIdentityItem>,
    pub linking_available: bool,
    pub reauthentication_available: bool,
}

#[derive(Debug, Clone)]
pub struct ServiceProviderConfig {
    pub entity_id: String,
    pub acs_url: String,
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct AuthnRequest {
    pub id: String,
    pub xml: String,
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct SamlNameId {
    pub value: String,
    pub format: Option<String>,
    pub name_qualifier: Option<String>,
    pub sp_name_qualifier: Option<String>,
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct SamlConditions {
    pub not_before: DateTime<Utc>,
    pub not_on_or_after: DateTime<Utc>,
    pub audiences: Vec<String>,
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct RawSamlAttributeValue {
    pub value: String,
    pub has_name_id: bool,
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct RawSamlAttribute {
    pub name: String,
    pub values: Vec<RawSamlAttributeValue>,
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct VerifiedAssertion {
    pub id: String,
    pub issuer: String,
    pub issue_instant: DateTime<Utc>,
    pub authn_instant: DateTime<Utc>,
    pub session_not_on_or_after: Option<DateTime<Utc>>,
    pub subject_confirmation_not_on_or_after: DateTime<Utc>,
    pub name_id: SamlNameId,
    pub conditions: SamlConditions,
    pub raw_attributes: Vec<RawSamlAttribute>,
}

pub type SamlAttributes = BTreeMap<String, Vec<String>>;
