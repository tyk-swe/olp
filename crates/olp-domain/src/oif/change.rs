use serde::{Deserialize, Serialize};

#[derive(Debug, Clone, Copy, PartialEq, Eq, Hash, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum Origin {
    Caller,
    ProviderDefault,
    ModelDefault,
    OperationDefault,
    IdentityBinding,
    ResourceBinding,
    TransportOption,
    QualifiedMapping,
    ExplicitTransform,
    TransformedMapping,
}

impl Origin {
    pub const fn as_str(self) -> &'static str {
        match self {
            Self::Caller => "caller",
            Self::ProviderDefault => "provider_default",
            Self::ModelDefault => "model_default",
            Self::OperationDefault => "operation_default",
            Self::IdentityBinding => "identity_binding",
            Self::ResourceBinding => "resource_binding",
            Self::TransportOption => "transport_option",
            Self::QualifiedMapping => "qualified_mapping",
            Self::ExplicitTransform => "explicit_transform",
            Self::TransformedMapping => "transformed_mapping",
        }
    }

    pub const fn is_identity_eligible(self) -> bool {
        matches!(
            self,
            Self::IdentityBinding | Self::ResourceBinding | Self::TransportOption
        )
    }
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct Change {
    pub pointer: String,
    pub value: String,
    pub remove: bool,
    pub origin: Origin,
    pub reason: String,
}

impl Change {
    pub fn set(
        pointer: impl Into<String>,
        value: impl Into<String>,
        origin: Origin,
        reason: impl Into<String>,
    ) -> Self {
        Self {
            pointer: pointer.into(),
            value: value.into(),
            remove: false,
            origin,
            reason: reason.into(),
        }
    }

    pub fn remove(pointer: impl Into<String>, origin: Origin, reason: impl Into<String>) -> Self {
        Self {
            pointer: pointer.into(),
            value: String::new(),
            remove: true,
            origin,
            reason: reason.into(),
        }
    }
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct Provenance {
    pub pointer: String,
    pub origin: Origin,
    pub reason: String,
}
