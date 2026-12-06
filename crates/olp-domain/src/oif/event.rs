use super::document::OifDocument;
use super::envelope::{Descriptor, Identity, OifError};

#[derive(Debug, Clone, PartialEq, Eq, Default)]
pub struct Framing {
    pub id: Option<String>,
    pub retry_millis: Option<u64>,
}

#[derive(Debug, Clone)]
pub struct Event {
    descriptor: Descriptor,
    source: OifDocument,
    name: String,
    control: String,
    sequence: u64,
    framing: Framing,
}

impl Event {
    pub fn new(
        descriptor: Descriptor,
        source: OifDocument,
        name: impl Into<String>,
        sequence: u64,
    ) -> Result<Self, OifError> {
        if !source.is_valid() {
            return Err(OifError::InvalidContract("event requires source"));
        }
        Ok(Self {
            descriptor,
            source,
            name: name.into(),
            control: String::new(),
            sequence,
            framing: Framing::default(),
        })
    }

    pub fn control(
        descriptor: Descriptor,
        name: impl Into<String>,
        control: impl Into<String>,
        sequence: u64,
    ) -> Self {
        Self {
            descriptor,
            source: OifDocument::default(),
            name: name.into(),
            control: control.into(),
            sequence,
            framing: Framing::default(),
        }
    }

    pub fn with_framing(&self, framing: Framing) -> Self {
        let mut out = self.clone();
        out.framing = framing;
        out
    }

    pub fn with_profile(&self, profile: Identity) -> Self {
        let mut out = self.clone();
        out.descriptor.profile = profile;
        out
    }

    pub fn descriptor(&self) -> &Descriptor {
        &self.descriptor
    }

    pub fn source(&self) -> &OifDocument {
        &self.source
    }

    pub fn name(&self) -> &str {
        &self.name
    }

    pub fn control_marker(&self) -> &str {
        &self.control
    }

    pub const fn sequence(&self) -> u64 {
        self.sequence
    }

    pub fn framing(&self) -> &Framing {
        &self.framing
    }
}
