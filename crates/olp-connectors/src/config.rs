use std::collections::BTreeMap;

use olp_domain::ids::{self, RETRIEVAL_AZURE, RETRIEVAL_BEDROCK, RETRIEVAL_VERTEX};
use olp_domain::oif::ServingIdentity;
use olp_platform::egress::ConnectionOptions;
use olp_protocols::wire::WireFormat;
use serde::{Deserialize, Serialize};

use crate::hosting::{
    COGNITIVE_SERVICES_SCOPE, HostingTraits, default_endpoint, envelops_messages, hosting_traits,
};
use crate::kind::{AuthMode, ConnectorKind};
use crate::profile::{PROFILE_REVISION, Profile, lookup_profile};
use crate::validate::{model_valid, valid_vertex_openai_model};

#[derive(Debug, Clone, Default, PartialEq, Eq, Serialize, Deserialize)]
pub struct DefaultSet {
    pub dialect: String,
    #[serde(default, skip_serializing_if = "BTreeMap::is_empty")]
    pub values: BTreeMap<String, serde_json::Value>,
    #[serde(default, skip_serializing_if = "BTreeMap::is_empty")]
    pub native_options: BTreeMap<String, serde_json::Value>,
}

#[derive(Debug, Clone, Default, PartialEq, Eq, Serialize, Deserialize)]
pub struct ModelBinding {
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub model: String,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub deployment: String,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub principal_id: String,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub snapshot: String,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub region: String,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub resource_scope: String,
    #[serde(default, skip_serializing_if = "BTreeMap::is_empty")]
    pub defaults: BTreeMap<String, DefaultSet>,
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct DefaultProvenance {
    pub pointer: String,
    pub source: String,
    pub dialect: String,
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct PluginBinding {
    pub digest: String,
    pub profile: Profile,
    pub address: String,
    #[serde(default)]
    pub signing: bool,
    #[serde(default)]
    pub headers: BTreeMap<String, String>,
    #[serde(default)]
    pub query: BTreeMap<String, String>,
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct ConnectorConfig {
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub credential_source: String,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub network: Option<ConnectionOptions>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub plugin: Option<PluginBinding>,
    #[serde(default, skip_serializing_if = "BTreeMap::is_empty")]
    pub plugin_options: BTreeMap<String, String>,
    pub profile_id: String,
    pub profile_revision: String,
    #[serde(default, skip_serializing_if = "BTreeMap::is_empty")]
    pub semantic_headers: BTreeMap<String, String>,
    #[serde(default, skip_serializing_if = "BTreeMap::is_empty")]
    pub query_settings: BTreeMap<String, String>,
    #[serde(default, skip_serializing_if = "BTreeMap::is_empty")]
    pub operation_defaults: BTreeMap<String, DefaultSet>,
    #[serde(default, skip_serializing_if = "BTreeMap::is_empty")]
    pub bindings: BTreeMap<String, ModelBinding>,
    pub kind: ConnectorKind,
    pub auth_mode: AuthMode,
    pub endpoint: String,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub cloud_region: String,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub cloud_project: String,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub deployment: String,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub api_version: String,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub vendor_id: String,
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub document_uri_prefixes: Vec<String>,
    #[serde(skip)]
    pub signing_service: String,
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub credential_headers: Vec<String>,
    #[serde(default, skip_serializing_if = "BTreeMap::is_empty")]
    pub models: BTreeMap<String, serde_json::Value>,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub observed_principal: String,
}

impl Default for ConnectorConfig {
    fn default() -> Self {
        Self {
            credential_source: String::new(),
            network: None,
            plugin: None,
            plugin_options: BTreeMap::new(),
            profile_id: "openai-chat".to_owned(),
            profile_revision: PROFILE_REVISION.to_owned(),
            semantic_headers: BTreeMap::new(),
            query_settings: BTreeMap::new(),
            operation_defaults: BTreeMap::new(),
            bindings: BTreeMap::new(),
            kind: ConnectorKind::OpenAi,
            auth_mode: AuthMode::ApiKey,
            endpoint: default_endpoint(ConnectorKind::OpenAi, "", ""),
            cloud_region: String::new(),
            cloud_project: String::new(),
            deployment: String::new(),
            api_version: String::new(),
            vendor_id: "openai".to_owned(),
            document_uri_prefixes: Vec::new(),
            signing_service: String::new(),
            credential_headers: Vec::new(),
            models: BTreeMap::new(),
            observed_principal: String::new(),
        }
    }
}

impl ConnectorConfig {
    pub fn profile(&self) -> Result<Profile, String> {
        if let Some(plugin) = &self.plugin {
            if plugin.profile.id == self.profile_id
                && plugin.profile.revision == self.profile_revision
            {
                return Ok(plugin.profile.clone());
            }
            return Err("the plugin profile is not the configured profile revision".to_owned());
        }
        lookup_profile(&self.profile_id, &self.profile_revision).cloned()
    }

    pub fn hosting(&self) -> String {
        self.profile().map_or_else(|_| String::new(), |p| p.hosting)
    }

    pub fn traits(&self) -> HostingTraits {
        hosting_traits(&self.hosting())
    }

    pub fn envelops_messages(&self) -> bool {
        envelops_messages(&self.hosting())
    }

    pub fn profile_base(&self) -> String {
        let base = self.endpoint.trim_end_matches('/');
        let suffix = self.traits().base_suffix;
        if !suffix.is_empty() && !base.ends_with(suffix) {
            format!("{base}{suffix}")
        } else {
            base.to_owned()
        }
    }

    pub fn azure_scope(&self) -> &'static str {
        let scope = self.traits().azure_scope;
        if scope.is_empty() {
            COGNITIVE_SERVICES_SCOPE
        } else {
            scope
        }
    }

    pub fn aws_service(&self) -> &str {
        if !self.signing_service.is_empty() {
            return &self.signing_service;
        }
        let service = self.traits().aws_service;
        if service.is_empty() {
            "bedrock"
        } else {
            service
        }
    }

    pub fn retrieval_backend(&self) -> &'static str {
        if self.profile_revision != PROFILE_REVISION {
            return "";
        }
        match (self.profile_id.as_str(), self.kind) {
            ("bedrock-knowledge-bases", ConnectorKind::Bedrock) => RETRIEVAL_BEDROCK,
            ("vertex-rag-engine", ConnectorKind::VertexAi) => RETRIEVAL_VERTEX,
            ("azure-ai-search", ConnectorKind::AzureAiSearch) => RETRIEVAL_AZURE,
            _ => "",
        }
    }

    pub fn model(&self, requested: &str) -> String {
        let bound = self.bound_model(requested);
        if matches!(
            self.kind,
            ConnectorKind::Gemini | ConnectorKind::VertexAi | ConnectorKind::AzureOpenAi
        ) {
            bound.strip_prefix("models/").unwrap_or(&bound).to_owned()
        } else {
            bound
        }
    }

    fn bound_model(&self, requested: &str) -> String {
        if let Some(binding) = self.bindings.get(requested) {
            if !binding.deployment.is_empty() {
                return binding.deployment.clone();
            }
            if !binding.model.is_empty() {
                return binding.model.clone();
            }
        }
        if let Some(deployment) = self
            .models
            .get(requested)
            .and_then(|v| v.get("deployment"))
            .and_then(serde_json::Value::as_str)
            && !deployment.is_empty()
        {
            return deployment.to_owned();
        }
        requested.to_owned()
    }

    pub fn valid_model(&self, model: &str) -> bool {
        let retrieval = self.retrieval_backend();
        if !retrieval.is_empty() {
            if !ids::valid_retrieval_resource(retrieval, model) {
                return false;
            }
            if retrieval == RETRIEVAL_VERTEX {
                let expected = format!(
                    "projects/{}/locations/{}/ragCorpora/",
                    self.cloud_project, self.cloud_region
                );
                return model.starts_with(&expected);
            }
            return true;
        }
        if self.traits().vertex_openai_model {
            return valid_vertex_openai_model(model);
        }
        model_valid(self.kind, model)
    }

    pub fn serving_principal(&self, model: &str) -> String {
        if !self.observed_principal.is_empty() {
            return self.observed_principal.clone();
        }
        self.bindings
            .get(model)
            .map(|b| b.principal_id.clone())
            .unwrap_or_default()
    }

    pub fn serving_identity(
        &self,
        provider_id: &str,
        revision_id: &str,
        model: &str,
    ) -> ServingIdentity {
        let binding = self.bindings.get(model);
        ServingIdentity {
            provider_id: provider_id.to_owned(),
            revision_id: revision_id.to_owned(),
            model: self.model(model),
            profile_id: self.profile_id.clone(),
            profile_revision: self.profile_revision.clone(),
            principal_id: self.serving_principal(model),
            snapshot: binding.map(|b| b.snapshot.clone()).unwrap_or_default(),
            region: binding
                .filter(|b| !b.region.is_empty())
                .map_or_else(|| self.cloud_region.clone(), |b| b.region.clone()),
            resource_scope: binding
                .map(|b| b.resource_scope.clone())
                .unwrap_or_default(),
        }
    }

    pub fn allows_document_uri(&self, uri: &str) -> bool {
        self.document_uri_prefixes
            .iter()
            .any(|prefix| !prefix.is_empty() && uri.starts_with(prefix))
    }

    pub fn defaults_for(
        &self,
        operation: &str,
        model: &str,
    ) -> Result<(BTreeMap<String, serde_json::Value>, Vec<DefaultProvenance>), String> {
        let profile = self.profile()?;
        let dialect = profile.operation_dialect(operation);
        let mut values = BTreeMap::new();
        let mut origins: BTreeMap<String, &'static str> = BTreeMap::new();

        let provider_set = self.operation_defaults.get(operation);
        let binding_set = self
            .bindings
            .get(model)
            .and_then(|b| b.defaults.get(operation));

        for (source, set_opt) in [
            ("provider_default", provider_set),
            ("binding_default", binding_set),
        ] {
            let Some(set) = set_opt else { continue };
            for (k, v) in &set.values {
                values.insert(k.clone(), v.clone());
                origins.insert(k.clone(), source);
            }
            for (k, v) in &set.native_options {
                if provider_set.is_some_and(|s| s.values.contains_key(k))
                    || binding_set.is_some_and(|s| s.values.contains_key(k))
                {
                    return Err(format!(
                        "native option {k} collides with a configured control"
                    ));
                }
                values.insert(k.clone(), v.clone());
                let native_source = if source == "provider_default" {
                    "provider_default_native_option"
                } else {
                    "binding_default_native_option"
                };
                origins.insert(k.clone(), native_source);
            }
        }

        let provenance = values
            .keys()
            .map(|name| {
                let escaped = name.replace('~', "~0").replace('/', "~1");
                DefaultProvenance {
                    pointer: format!("/{escaped}"),
                    source: origins
                        .get(name)
                        .copied()
                        .unwrap_or("provider_default")
                        .to_owned(),
                    dialect: dialect.clone(),
                }
            })
            .collect();
        Ok((values, provenance))
    }

    pub fn target_family(&self, source: WireFormat) -> Result<WireFormat, String> {
        let profile = self.profile()?;
        let operation = source.operation();
        if !profile.serves_operation(operation) {
            return Err("operation is outside the selected provider profile".to_owned());
        }
        match operation {
            "decision" => match profile.operation_dialect(operation).as_str() {
                "systemone" => Ok(WireFormat::SystemOne),
                "gemini-decisions" => Ok(WireFormat::GeminiDecisions),
                "openai-decisions" => Ok(WireFormat::Decisions),
                _ => Err("operation has no codec in the selected profile".to_owned()),
            },
            "generation" => generation_family(&profile.operation_dialect("generation"))
                .ok_or_else(|| "operation has no codec in the selected profile".to_owned()),
            "token_count" => Ok(match profile.dialect.as_str() {
                "anthropic-messages" => WireFormat::AnthropicCount,
                "gemini-generate-content" => WireFormat::GeminiCount,
                "bedrock-converse" => WireFormat::BedrockCount,
                _ => WireFormat::InputTokens,
            }),
            "embeddings" => Ok(match profile.hosting.as_str() {
                "direct-gemini" => WireFormat::GeminiEmbeddings,
                "vertex-google" => WireFormat::VertexEmbeddings,
                "bedrock-converse" => WireFormat::BedrockEmbeddings,
                _ => WireFormat::Embeddings,
            }),
            "moderation" => Ok(WireFormat::Moderation),
            "ocr" => Ok(if profile.hosting == "google-document-ai" {
                WireFormat::DocumentAiProcess
            } else {
                WireFormat::Ocr
            }),
            "search" => Ok(WireFormat::Search),
            "rerank" => Ok(WireFormat::Rerank),
            "bedrock_invoke" => Ok(WireFormat::BedrockInvoke),
            _ => Err("operation has no codec in the selected profile".to_owned()),
        }
    }

    pub fn wrap_body(&self, body: &[u8], encoded_wire: WireFormat) -> Result<Vec<u8>, String> {
        let hosting = self.hosting();
        if !envelops_messages(&hosting) {
            return Ok(match self.kind {
                ConnectorKind::SageMaker => rewrite_sagemaker_body(body),
                ConnectorKind::Watsonx => rewrite_watsonx_body(body, &self.cloud_project),
                _ => body.to_vec(),
            });
        }
        if encoded_wire != WireFormat::Anthropic {
            return Err("Anthropic cloud profile requires the Messages dialect".to_owned());
        }
        let mut object: serde_json::Map<String, serde_json::Value> =
            serde_json::from_slice(body)
                .map_err(|_| "cloud request must be a JSON object".to_owned())?;
        let profile = self.profile()?;
        let version_val = serde_json::Value::String(profile.dialect_revision);
        if let Some(existing) = object.get("anthropic_version")
            && existing != &version_val
        {
            return Err("native cloud version collides with the configured profile".to_owned());
        }
        object.insert("anthropic_version".to_owned(), version_val);
        object.remove("model");
        if hosting == "bedrock-anthropic-invoke" {
            object.remove("stream");
        }
        serde_json::to_vec(&object).map_err(|err| err.to_string())
    }
}

pub fn generation_family(dialect: &str) -> Option<WireFormat> {
    match dialect {
        "openai-completions" => Some(WireFormat::Completions),
        "openai-chat" => Some(WireFormat::Chat),
        "openai-responses" => Some(WireFormat::Responses),
        "anthropic-messages" => Some(WireFormat::Anthropic),
        "gemini-generate-content" => Some(WireFormat::Gemini),
        "bedrock-converse" => Some(WireFormat::Bedrock),
        "mistral-fim" => Some(WireFormat::MistralFim),
        "cohere-chat-v2" => Some(WireFormat::CohereChat),
        _ => None,
    }
}

fn rewrite_sagemaker_body(body: &[u8]) -> Vec<u8> {
    let Ok(mut obj) = serde_json::from_slice::<serde_json::Map<String, serde_json::Value>>(body)
    else {
        return body.to_vec();
    };
    obj.insert("model".to_owned(), serde_json::Value::String(String::new()));
    serde_json::to_vec(&obj).unwrap_or_else(|_| body.to_vec())
}

fn rewrite_watsonx_body(body: &[u8], project_id: &str) -> Vec<u8> {
    let Ok(mut obj) = serde_json::from_slice::<serde_json::Map<String, serde_json::Value>>(body)
    else {
        return body.to_vec();
    };
    if let Some(model) = obj.remove("model") {
        obj.insert("model_id".to_owned(), model);
    }
    obj.insert(
        "project_id".to_owned(),
        serde_json::Value::String(project_id.to_owned()),
    );
    obj.remove("stream");
    obj.remove("stream_options");
    if let Some(choice) = obj.get("tool_choice")
        && choice.is_string()
        && let Some(val) = obj.remove("tool_choice")
    {
        obj.insert("tool_choice_option".to_owned(), val);
    }
    serde_json::to_vec(&obj).unwrap_or_else(|_| body.to_vec())
}
