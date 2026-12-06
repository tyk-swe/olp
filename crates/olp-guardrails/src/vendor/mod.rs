mod catalog;
mod eval_litellm;
mod eval_masking;
mod eval_scoring;
mod eval_special;
mod eval_text;
mod http;
mod params;
mod schema;

use std::sync::Arc;

use olp_platform::egress::{ConnectionOptions, EgressClient};
use serde::{Deserialize, Serialize};

use crate::types::GuardrailError;

pub use catalog::{PhaseSupport, VENDOR_TABLE, VendorInfo, VendorType, lookup};
pub(crate) use http::{
    Exchange, allow_block, compressed_text, direction, has_non_null, message_json, messages_json,
    pick, post_json_raw, replace_text,
};
pub use params::VendorConfig;

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum VendorRole {
    System,
    User,
    Assistant,
}

impl VendorRole {
    pub const fn as_str(self) -> &'static str {
        match self {
            Self::System => "system",
            Self::User => "user",
            Self::Assistant => "assistant",
        }
    }
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct VendorRequest {
    pub output: bool,
    pub document: bool,
    pub role: VendorRole,
    pub text: String,
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct Span {
    pub start: usize,
    pub end: usize,
    pub replacement: String,
}

#[derive(Debug, Clone, Default, PartialEq, Eq)]
pub struct Decision {
    pub(crate) categories: Vec<String>,
    pub(crate) spans: Vec<Span>,
}

impl Decision {
    pub fn pass() -> Self {
        Self::default()
    }

    pub fn flag<I, S>(categories: I) -> Self
    where
        I: IntoIterator<Item = S>,
        S: Into<String>,
    {
        Self {
            categories: categories.into_iter().map(Into::into).collect(),
            spans: Vec::new(),
        }
    }

    pub fn flag_category(category: impl Into<String>) -> Self {
        Self::flag([category.into()])
    }

    pub fn flag_if(flagged: bool, category: impl Into<String>) -> Self {
        if flagged {
            Self::flag_category(category)
        } else {
            Self::pass()
        }
    }

    pub fn flagged(&self) -> bool {
        !self.categories.is_empty()
    }

    pub fn categories(&self) -> &[String] {
        &self.categories
    }

    pub fn spans(&self) -> &[Span] {
        &self.spans
    }
}

#[derive(Debug, Clone, Default, PartialEq, Eq, Serialize, Deserialize)]
pub struct Credential {
    #[serde(default)]
    pub api_key: String,
    #[serde(default)]
    pub client_id: String,
    #[serde(default)]
    pub client_secret: String,
    #[serde(default)]
    pub access_key_id: String,
    #[serde(default)]
    pub secret_access_key: String,
    #[serde(default)]
    pub session_token: String,
}

#[derive(Debug, Clone, Default, PartialEq, Eq, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct Connection {
    pub endpoint: String,
    pub credential_ref: String,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub network: Option<ConnectionOptions>,
    #[serde(default)]
    pub content_egress: bool,
}

#[derive(Debug, Clone, Default, PartialEq, Eq)]
pub struct References {
    pub credential: String,
    pub network: String,
}

impl References {
    pub fn ids(&self) -> Vec<String> {
        let mut out = Vec::with_capacity(2);
        if !self.credential.is_empty() {
            out.push(self.credential.clone());
        }
        if !self.network.is_empty() {
            out.push(self.network.clone());
        }
        out
    }
}

impl Connection {
    pub fn validate(&self) -> Result<(), GuardrailError> {
        if !self.content_egress || !params::valid_url(&self.endpoint) {
            return Err(GuardrailError::invalid_config(
                "external guardrails require an endpoint and explicit content egress acknowledgement",
            ));
        }
        if self.credential_ref.is_empty() || !params::bounded(&self.credential_ref, 100) {
            return Err(GuardrailError::invalid_config(
                "external guardrails require a credential reference",
            ));
        }
        Ok(())
    }

    pub fn references(&self) -> References {
        References {
            credential: self.credential_ref.clone(),
            network: self
                .network
                .as_ref()
                .map_or_else(String::new, |net| net.credential_id.clone()),
        }
    }
}

pub fn parse_connection(raw: &serde_json::Value) -> Result<Connection, GuardrailError> {
    let conn: Connection = crate::verdict::decode_config_value(raw)?;
    conn.validate()?;
    Ok(conn)
}

#[derive(Debug, Clone)]
pub struct VendorSpec {
    pub info: VendorInfo,
    pub connection: Connection,
    pub endpoints: Vec<String>,
    pub config: VendorConfig,
}

impl VendorSpec {
    pub fn endpoints(&self) -> &[String] {
        &self.endpoints
    }

    pub fn references(&self) -> References {
        self.connection.references()
    }

    pub async fn call(
        &self,
        client: &Arc<EgressClient>,
        credential: &Credential,
        request: &VendorRequest,
    ) -> Result<Decision, GuardrailError> {
        let exchange = Exchange {
            client: Arc::clone(client),
            endpoint: self.connection.endpoint.clone(),
            credential: credential.clone(),
        };
        eval_text::dispatch(self, &exchange, request).await
    }
}

pub fn parse(name: &str, raw: &serde_json::Value) -> Result<VendorSpec, GuardrailError> {
    let Some(info) = lookup(name) else {
        return Err(GuardrailError::invalid_config("unknown guardrail type"));
    };
    let (connection, endpoints, config) = params::parse_vendor_config(info.kind, raw)?;
    Ok(VendorSpec {
        info,
        connection,
        endpoints,
        config,
    })
}
