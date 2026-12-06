use std::borrow::Cow;
use std::collections::HashMap;

use serde::de::DeserializeOwned;
use serde::{Deserialize, Serialize};
use thiserror::Error;

use crate::problem::ContractIncompatibility;

use super::change::Change;
use super::document::OifDocument;
use super::envelope::{
    Descriptor, Identity, IdentityRule, OifError, OifResult, Outcome, Prepared, Request,
    prepare_identity_with_rules,
};

#[derive(Debug, Clone, PartialEq, Eq, Default)]
pub struct BlobReference {
    id: String,
    digest: String,
    media_type: String,
    size: u64,
}

impl BlobReference {
    pub fn new(
        id: impl Into<String>,
        digest: impl Into<String>,
        media_type: impl Into<String>,
        size: u64,
    ) -> Result<Self, OifError> {
        let id = id.into();
        let digest = digest.into();
        let media_type = media_type.into();
        let decoded = hex::decode(&digest)
            .map_err(|_| OifError::InvalidContract("blob reference requires valid SHA-256 hex"))?;
        if id.is_empty() || media_type.is_empty() || decoded.len() != 32 {
            return Err(OifError::InvalidContract(
                "blob reference requires identity, SHA-256, media type and nonnegative size",
            ));
        }
        Ok(Self {
            id,
            digest,
            media_type,
            size,
        })
    }

    pub fn id(&self) -> &str {
        &self.id
    }

    pub fn digest(&self) -> &str {
        &self.digest
    }

    pub fn media_type(&self) -> &str {
        &self.media_type
    }

    pub const fn size(&self) -> u64 {
        self.size
    }

    pub fn is_valid(&self) -> bool {
        !self.id.is_empty()
    }
}

#[derive(Debug, Clone, PartialEq, Eq, Error)]
#[error("{message}")]
pub struct Incompatibility {
    pub code: String,
    pub field: String,
    pub requirement: Cow<'static, str>,
    pub message: String,
}

impl Incompatibility {
    pub fn new(
        code: impl Into<String>,
        field: impl Into<String>,
        requirement: impl Into<Cow<'static, str>>,
        message: impl Into<String>,
    ) -> Self {
        Self {
            code: code.into(),
            field: field.into(),
            requirement: requirement.into(),
            message: message.into(),
        }
    }
}

impl ContractIncompatibility for Incompatibility {
    fn incompatibility(&self) -> (String, String, &'static str, String) {
        let req = match self.requirement.as_ref() {
            "explicit_profile" => "explicit_profile",
            "strict_profile" => "strict_profile",
            "operation_contract" => "operation_contract",
            "native_media_contract" => "native_media_contract",
            "native_batch_contract" => "native_batch_contract",
            "native_realtime_contract" => "native_realtime_contract",
            _ => "",
        };
        (
            self.code.clone(),
            self.field.clone(),
            req,
            self.message.clone(),
        )
    }
}

#[derive(Debug, Clone, PartialEq, Eq, Default, Serialize, Deserialize)]
pub struct ServingIdentity {
    pub provider_id: String,
    pub revision_id: String,
    pub model: String,
    pub profile_id: String,
    pub profile_revision: String,
    pub principal_id: String,
    pub snapshot: String,
    pub region: String,
    pub resource_scope: String,
}

#[derive(Debug, Clone, PartialEq, Eq, Default, Serialize, Deserialize)]
pub struct Disposition {
    pub field: String,
    pub disposition: String,
    pub rule: String,
    pub evidence: String,
}

#[derive(Debug, Clone, PartialEq, Eq, Default, Serialize, Deserialize)]
pub struct Obligations {
    pub delivery: String,
    pub lifetime: String,
    pub submission: String,
    pub continuation: String,
    pub retry: String,
    pub effects: Vec<String>,
    pub max_body_bytes: usize,
    pub max_event_bytes: usize,
    pub max_continuation_bytes: usize,
    pub actionability: String,
    pub reject_ambiguous_failover: bool,
    pub guard_results: bool,
}

#[derive(Debug, Clone, PartialEq, Eq, Default, Serialize, Deserialize)]
pub struct Receipt {
    pub class: String,
    pub operation: String,
    pub source_dialect: String,
    pub target_dialect: String,
    pub profile_id: String,
    pub profile_revision: String,
    pub serving: ServingIdentity,
    pub dispositions: Vec<Disposition>,
    pub obligations: Obligations,
    pub evidence: Vec<String>,
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct Operation {
    pub identity: Identity,
}

#[derive(Debug, Clone)]
pub struct Binding {
    pub dialect: Identity,
    pub operation: Identity,
    pub identity_rules: Vec<IdentityRule>,
}

#[derive(Debug, Clone)]
pub struct Registry {
    operations: HashMap<Identity, Operation>,
    bindings: HashMap<(Identity, Identity), Binding>,
}

impl Registry {
    pub fn new(operations: Vec<Operation>, bindings: Vec<Binding>) -> Result<Self, OifError> {
        let mut op_map = HashMap::with_capacity(operations.len());
        for op in operations {
            if op.identity.id.is_empty() || op.identity.revision.is_empty() {
                return Err(OifError::InvalidContract(
                    "operation identity requires a revision",
                ));
            }
            if op_map.insert(op.identity.clone(), op).is_some() {
                return Err(OifError::InvalidContract(
                    "duplicate operation registration",
                ));
            }
        }
        let mut bind_map = HashMap::with_capacity(bindings.len());
        for binding in bindings {
            if binding.dialect.id.is_empty() || binding.dialect.revision.is_empty() {
                return Err(OifError::InvalidContract(
                    "dialect identity requires a revision",
                ));
            }
            if !op_map.contains_key(&binding.operation) {
                return Err(OifError::InvalidContract("unregistered operation"));
            }
            for rule in &binding.identity_rules {
                if !rule.origin.is_identity_eligible() {
                    return Err(OifError::InvalidContract(
                        "identity rule cannot authorize semantic transformation",
                    ));
                }
            }
            let key = (binding.dialect.clone(), binding.operation.clone());
            if bind_map.insert(key, binding).is_some() {
                return Err(OifError::InvalidContract(
                    "duplicate dialect/operation binding",
                ));
            }
        }
        Ok(Self {
            operations: op_map,
            bindings: bind_map,
        })
    }

    pub fn binding(&self, dialect: &Identity, operation: &Identity) -> Result<&Binding, OifError> {
        self.bindings
            .get(&(dialect.clone(), operation.clone()))
            .ok_or(OifError::InvalidContract(
                "unregistered dialect/operation contract",
            ))
    }

    pub fn has_operation(&self, operation: &Identity) -> bool {
        self.operations.contains_key(operation)
    }

    pub fn prepare_identity(
        &self,
        request: &Request,
        destination: Descriptor,
        changes: &[Change],
    ) -> Result<Prepared, OifError> {
        let binding = self.binding(&destination.dialect, &destination.operation)?;
        prepare_identity_with_rules(request, destination, changes, &binding.identity_rules)
    }

    pub fn result(
        &self,
        descriptor: Descriptor,
        source: OifDocument,
        outcome: Outcome,
    ) -> Result<OifResult, OifError> {
        self.binding(&descriptor.dialect, &descriptor.operation)?;
        OifResult::new(descriptor, source, outcome)
    }
}

pub fn decode_strict<T: DeserializeOwned>(raw: &[u8]) -> Result<T, OifError> {
    let mut de = serde_json::Deserializer::from_slice(raw);
    let value = T::deserialize(&mut de)?;
    de.end().map_err(|_| OifError::TrailingData)?;
    Ok(value)
}
