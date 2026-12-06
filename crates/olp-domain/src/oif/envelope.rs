use std::fmt;
use std::sync::Arc;

use serde::{Deserialize, Serialize};
use thiserror::Error;

use super::change::{Change, Origin, Provenance};
use super::document::{Kind, OifDocument, SourceError, parse_array_index, parse_json_str};
use super::patch::apply;
use super::value::Value;

#[derive(Debug, Error)]
pub enum OifError {
    #[error(transparent)]
    Source(#[from] SourceError),
    #[error("{0}")]
    InvalidOverlay(&'static str),
    #[error("{0}")]
    InvalidContract(&'static str),
    #[error("trailing data after JSON value")]
    TrailingData,
    #[error("json decode error: {0}")]
    Json(#[from] serde_json::Error),
}

#[derive(Debug, Clone, PartialEq, Eq, Hash, Default, Serialize, Deserialize)]
pub struct Identity {
    pub id: String,
    pub revision: String,
}

impl Identity {
    pub fn new(id: impl Into<String>, revision: impl Into<String>) -> Self {
        Self {
            id: id.into(),
            revision: revision.into(),
        }
    }
}

#[derive(Debug, Clone, PartialEq, Eq, Default, Serialize, Deserialize)]
pub struct Execution {
    pub delivery: String,
    pub lifetime: String,
    pub submission: String,
    pub effects: Vec<String>,
}

#[derive(Debug, Clone, PartialEq, Eq, Default, Serialize, Deserialize)]
pub struct Resource {
    pub id: String,
    pub kind: String,
    pub relation: String,
}

#[derive(Debug, Clone, PartialEq, Eq, Default, Serialize, Deserialize)]
pub struct Descriptor {
    pub operation: Identity,
    pub dialect: Identity,
    pub profile: Identity,
    pub client: Identity,
    pub execution: Execution,
    pub resources: Vec<Resource>,
}

#[derive(Debug, Clone)]
pub struct Request {
    descriptor: Descriptor,
    source: OifDocument,
    effective: OifDocument,
    provenance: Vec<Provenance>,
}

impl Request {
    pub fn new(descriptor: Descriptor, source: OifDocument) -> Result<Self, OifError> {
        if !source.is_valid()
            || descriptor.operation.id.is_empty()
            || descriptor.dialect.id.is_empty()
        {
            return Err(OifError::InvalidContract(
                "request requires source, operation and dialect identities",
            ));
        }
        Ok(Self {
            descriptor,
            effective: source.clone(),
            source,
            provenance: Vec::new(),
        })
    }

    pub fn descriptor(&self) -> &Descriptor {
        &self.descriptor
    }

    pub fn source(&self) -> &OifDocument {
        &self.source
    }

    pub fn document(&self) -> &OifDocument {
        &self.effective
    }

    pub fn provenance(&self) -> &[Provenance] {
        &self.provenance
    }

    pub fn with_descriptor(&self, descriptor: Descriptor) -> Self {
        Self {
            descriptor,
            source: self.source.clone(),
            effective: self.effective.clone(),
            provenance: self.provenance.clone(),
        }
    }

    pub fn with_changes(&self, changes: &[Change]) -> Result<Self, OifError> {
        let effective = apply(&self.effective, changes)?;
        let mut provenance = Vec::with_capacity(self.provenance.len() + changes.len());
        provenance.extend(self.provenance.iter().cloned());
        for c in changes {
            provenance.push(Provenance {
                pointer: c.pointer.clone(),
                origin: c.origin,
                reason: c.reason.clone(),
            });
        }
        Ok(Self {
            descriptor: self.descriptor.clone(),
            source: self.source.clone(),
            effective,
            provenance,
        })
    }
}

pub type IdentityValidator = Arc<dyn Fn(&Value, &Value) -> bool + Send + Sync>;

#[derive(Clone)]
pub struct IdentityRule {
    pub pointer: String,
    pub origin: Origin,
    pub kind: Kind,
    pub validate: Option<IdentityValidator>,
}

impl fmt::Debug for IdentityRule {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        f.debug_struct("IdentityRule")
            .field("pointer", &self.pointer)
            .field("origin", &self.origin)
            .field("kind", &self.kind)
            .field("has_validator", &self.validate.is_some())
            .finish()
    }
}

impl IdentityRule {
    pub fn new(pointer: impl Into<String>, origin: Origin, kind: Kind) -> Self {
        Self {
            pointer: pointer.into(),
            origin,
            kind,
            validate: None,
        }
    }

    pub fn with_validator<F>(mut self, f: F) -> Self
    where
        F: Fn(&Value, &Value) -> bool + Send + Sync + 'static,
    {
        self.validate = Some(Arc::new(f));
        self
    }
}

#[derive(Debug, Clone)]
pub struct Prepared {
    request: Request,
    destination: Descriptor,
    document: OifDocument,
    provenance: Vec<Provenance>,
    identity: bool,
}

impl Prepared {
    pub fn request(&self) -> &Request {
        &self.request
    }

    pub fn descriptor(&self) -> &Descriptor {
        &self.destination
    }

    pub fn with_profile(&self, profile: Identity) -> Self {
        let mut destination = self.destination.clone();
        destination.profile = profile;
        Self {
            request: self.request.clone(),
            destination,
            document: self.document.clone(),
            provenance: self.provenance.clone(),
            identity: self.identity,
        }
    }

    pub fn document(&self) -> &OifDocument {
        &self.document
    }

    pub const fn is_identity(&self) -> bool {
        self.identity
    }

    pub fn provenance(&self) -> &[Provenance] {
        &self.provenance
    }

    pub fn with_provenance(&self, entries: &[Provenance]) -> Self {
        let mut provenance = Vec::with_capacity(self.provenance.len() + entries.len());
        provenance.extend(self.provenance.iter().cloned());
        provenance.extend(entries.iter().cloned());
        Self {
            request: self.request.clone(),
            destination: self.destination.clone(),
            document: self.document.clone(),
            provenance,
            identity: self.identity,
        }
    }
}

pub fn prepare_identity(
    request: &Request,
    destination: Descriptor,
    changes: &[Change],
) -> Result<Prepared, OifError> {
    prepare_identity_with_rules(request, destination, changes, &[])
}

pub fn prepare_identity_with_rules(
    request: &Request,
    destination: Descriptor,
    changes: &[Change],
    rules: &[IdentityRule],
) -> Result<Prepared, OifError> {
    if request.descriptor().operation != destination.operation
        || request.descriptor().dialect != destination.dialect
    {
        return Err(OifError::InvalidContract(
            "identity preparation requires identical operation and dialect revisions",
        ));
    }
    let allowed = |path: &str, origin: Origin, before: &Value, after: &Value| {
        rules.iter().any(|rule| {
            identity_pointer_matches(&rule.pointer, path, request.document())
                && rule.origin == origin
                && rule.kind == after.kind()
                && rule
                    .validate
                    .as_ref()
                    .is_none_or(|validate| validate(before, after))
        })
    };
    for p in request.provenance() {
        let after = request.document().lookup(&p.pointer).unwrap_or_default();
        let before = request.source().lookup(&p.pointer).unwrap_or_default();
        if !allowed(&p.pointer, p.origin, &before, &after) {
            return Err(OifError::InvalidContract(
                "request contains an overlay outside the dialect identity contract",
            ));
        }
    }
    for c in changes {
        if c.remove {
            return Err(OifError::InvalidContract(
                "overlay is outside the dialect identity contract",
            ));
        }
        let parsed = parse_json_str(&c.value, request.document().limits())?;
        let before = request.document().lookup(&c.pointer).unwrap_or_default();
        if !allowed(&c.pointer, c.origin, &before, &parsed.root()) {
            return Err(OifError::InvalidContract(
                "overlay is outside the dialect identity contract",
            ));
        }
    }
    let doc = apply(request.document(), changes)?;
    let mut provenance = Vec::with_capacity(request.provenance().len() + changes.len());
    provenance.extend(request.provenance().iter().cloned());
    for c in changes {
        provenance.push(Provenance {
            pointer: c.pointer.clone(),
            origin: c.origin,
            reason: c.reason.clone(),
        });
    }
    Ok(Prepared {
        request: request.clone(),
        destination,
        document: doc,
        provenance,
        identity: true,
    })
}

fn identity_pointer_matches(pattern: &str, pointer: &str, document: &OifDocument) -> bool {
    if pattern == pointer && !pattern.contains('*') {
        return true;
    }
    let want: Vec<&str> = pattern.split('/').collect();
    let got: Vec<&str> = pointer.split('/').collect();
    if want.len() != got.len() {
        return false;
    }
    for (idx, (&w, &g)) in want.iter().zip(got.iter()).enumerate() {
        if w != "*" {
            if w != g {
                return false;
            }
            continue;
        }
        let Some(elem_idx) = parse_array_index(g) else {
            return false;
        };
        let parent_ptr = got[..idx].join("/");
        let Some(parent) = document.lookup(&parent_ptr) else {
            return false;
        };
        if parent.kind() != Kind::Array || elem_idx >= parent.len() {
            return false;
        }
    }
    true
}

pub fn prepare_destination(
    request: &Request,
    destination: Descriptor,
    document: OifDocument,
    origin: Origin,
    reason: impl Into<String>,
) -> Result<Prepared, OifError> {
    let reason = reason.into();
    if !document.is_valid() || reason.is_empty() {
        return Err(OifError::InvalidContract(
            "destination requires source and provenance",
        ));
    }
    let mut provenance = Vec::with_capacity(request.provenance().len() + 1);
    provenance.extend(request.provenance().iter().cloned());
    provenance.push(Provenance {
        pointer: String::new(),
        origin,
        reason,
    });
    Ok(Prepared {
        request: request.clone(),
        destination,
        document,
        provenance,
        identity: false,
    })
}

#[derive(Debug, Clone, Copy, PartialEq, Eq, Hash, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum Outcome {
    Complete,
    Failed,
    Pending,
}

#[derive(Debug, Clone)]
pub struct OifResult {
    descriptor: Descriptor,
    source: OifDocument,
    outcome: Outcome,
}

impl OifResult {
    pub fn new(
        descriptor: Descriptor,
        source: OifDocument,
        outcome: Outcome,
    ) -> Result<Self, OifError> {
        if !source.is_valid() {
            return Err(OifError::InvalidContract("result requires source"));
        }
        Ok(Self {
            descriptor,
            source,
            outcome,
        })
    }

    pub fn descriptor(&self) -> &Descriptor {
        &self.descriptor
    }

    pub fn source(&self) -> &OifDocument {
        &self.source
    }

    pub const fn outcome(&self) -> Outcome {
        self.outcome
    }

    pub fn with_profile(&self, profile: Identity) -> Self {
        let mut descriptor = self.descriptor.clone();
        descriptor.profile = profile;
        Self {
            descriptor,
            source: self.source.clone(),
            outcome: self.outcome,
        }
    }
}
