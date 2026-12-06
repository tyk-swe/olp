use std::fmt;
use std::str::FromStr;

use serde::{Deserialize, Serialize};
use thiserror::Error;

#[derive(Debug, Clone, Copy, PartialEq, Eq, Hash, PartialOrd, Ord, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum ConnectorKind {
    #[serde(rename = "openai")]
    OpenAi,
    #[serde(rename = "openai_compatible")]
    OpenAiCompatible,
    Anthropic,
    Gemini,
    #[serde(rename = "azure_openai")]
    AzureOpenAi,
    #[serde(rename = "vertex_ai")]
    VertexAi,
    Bedrock,
    #[serde(rename = "sagemaker")]
    SageMaker,
    Watsonx,
    #[serde(rename = "azure_ai_search")]
    AzureAiSearch,
    Plugin,
}

impl ConnectorKind {
    pub const ALL: [Self; 11] = [
        Self::OpenAi,
        Self::OpenAiCompatible,
        Self::Anthropic,
        Self::Gemini,
        Self::AzureOpenAi,
        Self::VertexAi,
        Self::Bedrock,
        Self::SageMaker,
        Self::Watsonx,
        Self::AzureAiSearch,
        Self::Plugin,
    ];

    pub const fn as_str(self) -> &'static str {
        match self {
            Self::OpenAi => "openai",
            Self::OpenAiCompatible => "openai_compatible",
            Self::Anthropic => "anthropic",
            Self::Gemini => "gemini",
            Self::AzureOpenAi => "azure_openai",
            Self::VertexAi => "vertex_ai",
            Self::Bedrock => "bedrock",
            Self::SageMaker => "sagemaker",
            Self::Watsonx => "watsonx",
            Self::AzureAiSearch => "azure_ai_search",
            Self::Plugin => "plugin",
        }
    }

    pub const fn is_native_openai(self) -> bool {
        matches!(self, Self::OpenAi | Self::AzureOpenAi)
    }

    pub const fn is_reviewed(self) -> bool {
        matches!(
            self,
            Self::OpenAi
                | Self::OpenAiCompatible
                | Self::Anthropic
                | Self::Gemini
                | Self::VertexAi
                | Self::AzureOpenAi
                | Self::Bedrock
        )
    }
}

impl fmt::Display for ConnectorKind {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        f.write_str(self.as_str())
    }
}

#[derive(Debug, Clone, PartialEq, Eq, Error)]
#[error("unknown connector kind: {0}")]
pub struct ParseConnectorKindError(pub String);

impl FromStr for ConnectorKind {
    type Err = ParseConnectorKindError;

    fn from_str(s: &str) -> Result<Self, Self::Err> {
        Self::ALL
            .into_iter()
            .find(|kind| kind.as_str() == s)
            .ok_or_else(|| ParseConnectorKindError(s.to_owned()))
    }
}

#[derive(Debug, Clone, Copy, PartialEq, Eq, Hash, PartialOrd, Ord, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum AuthMode {
    None,
    ApiKey,
    Headers,
    Adc,
    ServiceAccount,
    AzureDefault,
    AzureClientSecret,
    DefaultChain,
    Static,
    IbmIam,
    StaticCredential,
    Grant,
}

impl AuthMode {
    pub const ALL: [Self; 12] = [
        Self::None,
        Self::ApiKey,
        Self::Headers,
        Self::Adc,
        Self::ServiceAccount,
        Self::AzureDefault,
        Self::AzureClientSecret,
        Self::DefaultChain,
        Self::Static,
        Self::IbmIam,
        Self::StaticCredential,
        Self::Grant,
    ];

    pub const fn as_str(self) -> &'static str {
        match self {
            Self::None => "none",
            Self::ApiKey => "api_key",
            Self::Headers => "headers",
            Self::Adc => "adc",
            Self::ServiceAccount => "service_account",
            Self::AzureDefault => "azure_default",
            Self::AzureClientSecret => "azure_client_secret",
            Self::DefaultChain => "default_chain",
            Self::Static => "static",
            Self::IbmIam => "ibm_iam",
            Self::StaticCredential => "static_credential",
            Self::Grant => "grant",
        }
    }

    pub const fn secret_required(self) -> bool {
        !matches!(
            self,
            Self::None | Self::Adc | Self::AzureDefault | Self::DefaultChain
        )
    }

    pub const fn supports_caller_source(self, kind: ConnectorKind) -> bool {
        matches!(self, Self::ApiKey | Self::Headers)
            && matches!(
                kind,
                ConnectorKind::OpenAi
                    | ConnectorKind::OpenAiCompatible
                    | ConnectorKind::Anthropic
                    | ConnectorKind::Gemini
                    | ConnectorKind::AzureOpenAi
            )
    }
}

impl fmt::Display for AuthMode {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        f.write_str(self.as_str())
    }
}

#[derive(Debug, Clone, PartialEq, Eq, Error)]
#[error("unknown auth mode: {0}")]
pub struct ParseAuthModeError(pub String);

impl FromStr for AuthMode {
    type Err = ParseAuthModeError;

    fn from_str(s: &str) -> Result<Self, Self::Err> {
        Self::ALL
            .into_iter()
            .find(|mode| mode.as_str() == s)
            .ok_or_else(|| ParseAuthModeError(s.to_owned()))
    }
}
