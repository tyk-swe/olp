use std::collections::BTreeMap;

use olp_domain::ids::{RETRIEVAL_AZURE, RETRIEVAL_BEDROCK, RETRIEVAL_VERTEX};
use olp_domain::vendors;
use olp_protocols::operations::Dialect as OperationDialect;
use olp_protocols::wire::WireFormat;
use url::Url;

use crate::config::ConnectorConfig;
use crate::hosting::{
    BEDROCK_INVOKE_PATH, DOCUMENT_AI_SERVICE, UpstreamPath, bedrock_agent_runtime_origin,
    bedrock_endpoint, default_endpoint, encode_path_segment, google_location, hosting_traits,
    valid_cloud_identifier, watsonx_version,
};
use crate::kind::ConnectorKind;
use crate::profile::profile_hosting;

pub fn default_profile_endpoint(
    kind: ConnectorKind,
    profile_id: &str,
    region: &str,
    project: &str,
) -> String {
    let hosting = profile_hosting(profile_id);
    let traits = hosting_traits(hosting);
    if traits.google_service == DOCUMENT_AI_SERVICE {
        if !valid_cloud_identifier(region) || !valid_cloud_identifier(project) {
            return String::new();
        }
        return google_location(DOCUMENT_AI_SERVICE, region, project);
    }
    if kind == ConnectorKind::VertexAi && !traits.google_service.is_empty() {
        if !valid_cloud_identifier(region) || !valid_cloud_identifier(project) {
            return String::new();
        }
        return format!(
            "{}{}",
            google_location(traits.google_service, region, project),
            traits.vertex_path
        );
    }
    if hosting == "bedrock-knowledge-bases" {
        return bedrock_agent_runtime_origin(&default_endpoint(kind, region, project));
    }
    default_endpoint(kind, region, project)
}

fn wire_path(wire: WireFormat) -> UpstreamPath {
    match wire {
        WireFormat::Decisions | WireFormat::GeminiDecisions => UpstreamPath::unary("/decisions"),
        WireFormat::SystemOne => UpstreamPath::unary("/systemone"),
        WireFormat::Completions => UpstreamPath::unary("/completions"),
        WireFormat::Responses => UpstreamPath::unary("/responses"),
        WireFormat::InputTokens => UpstreamPath::unary("/responses/input_tokens"),
        WireFormat::Embeddings => UpstreamPath::unary("/embeddings"),
        WireFormat::Moderation => UpstreamPath::unary("/moderations"),
        WireFormat::Anthropic => UpstreamPath::unary("/messages"),
        WireFormat::AnthropicCount => UpstreamPath::unary("/messages/count_tokens"),
        WireFormat::MistralFim => UpstreamPath::unary("/fim/completions"),
        WireFormat::CohereChat => UpstreamPath::unary("/chat"),
        WireFormat::Rerank => UpstreamPath::unary("/rerank"),
        WireFormat::Gemini | WireFormat::GeminiStream => UpstreamPath::both(
            "/models/{model}:generateContent",
            "/models/{model}:streamGenerateContent?alt=sse",
        ),
        WireFormat::GeminiCount => UpstreamPath::both(
            "/models/{model}:countTokens",
            "/models/{model}:countTokens?alt=sse",
        ),
        WireFormat::GeminiEmbeddings => UpstreamPath::unary("/models/{model}:embedContent"),
        WireFormat::GeminiEmbeddingsBatch => {
            UpstreamPath::unary("/models/{model}:batchEmbedContents")
        }
        WireFormat::VertexEmbeddings => UpstreamPath::unary("/models/{model}:predict"),
        WireFormat::DocumentAiProcess => UpstreamPath::unary("/processors/{model}:process"),
        WireFormat::Bedrock => {
            UpstreamPath::both("/model/{model}/converse", "/model/{model}/converse-stream")
        }
        WireFormat::BedrockCount => UpstreamPath::unary("/model/{model}/count-tokens"),
        WireFormat::BedrockInvoke => BEDROCK_INVOKE_PATH,
        WireFormat::BedrockEmbeddings => UpstreamPath::unary(BEDROCK_INVOKE_PATH.unary),
        _ => UpstreamPath::unary("/chat/completions"),
    }
}

impl ConnectorConfig {
    pub fn url(
        &self,
        encoded_wire: WireFormat,
        model: &str,
        stream: bool,
    ) -> Result<String, String> {
        self.validate_profile()?;
        let expected = self.target_family(encoded_wire)?;
        let batch_embed = encoded_wire == WireFormat::GeminiEmbeddingsBatch
            && expected == WireFormat::GeminiEmbeddings;
        if encoded_wire != expected && !batch_embed {
            return Err("wire dialect does not match the selected provider profile".to_owned());
        }
        let upstream_model = self.model(model);
        if !self.valid_model(&upstream_model) {
            return Err("invalid upstream model identifier".to_owned());
        }
        let base = self.profile_base();
        let traits = self.traits();
        if self.kind == ConnectorKind::SageMaker {
            return sagemaker_url(&base, encoded_wire, &upstream_model);
        }
        if self.kind == ConnectorKind::Watsonx {
            return watsonx_url(&base, encoded_wire, stream, &self.api_version);
        }
        if encoded_wire == WireFormat::BedrockRerank {
            let runtime = bedrock_endpoint(&self.cloud_region, false)?;
            if base != runtime {
                return Err(
                    "Bedrock rerank needs the region's default Bedrock Runtime endpoint".to_owned(),
                );
            }
            return Ok(format!("{}/rerank", bedrock_agent_runtime_origin(&runtime)));
        }
        if encoded_wire == WireFormat::Anthropic
            && let Some(msg_path) = traits.messages
        {
            return Ok(format!(
                "{base}{}",
                msg_path.render(&upstream_model, stream)
            ));
        }
        if encoded_wire == WireFormat::Rerank
            && let Some(op_ep) = self.vendor_operation_endpoint("rerank", &base)
        {
            return Ok(op_ep);
        }
        let path = wire_path(encoded_wire).render(&upstream_model, stream);
        if traits.resource_responses
            && matches!(
                encoded_wire,
                WireFormat::Responses | WireFormat::InputTokens
            )
        {
            return Ok(format!(
                "{base}/openai{path}?api-version={}",
                encode_query_value(&self.api_version)
            ));
        }
        let deployed = self.deployment_base(&base, &upstream_model)?;
        if traits.api_version {
            return Ok(format!(
                "{deployed}{path}?api-version={}",
                encode_query_value(&self.api_version)
            ));
        }
        Ok(format!("{deployed}{path}"))
    }

    pub fn operation_url(&self, codec: &OperationDialect, model: &str) -> Result<String, String> {
        if !codec.address.family_path.is_empty() {
            let wire: WireFormat = codec
                .address
                .family_path
                .parse()
                .map_err(|_| "unknown wire format for operation address".to_owned())?;
            return self.url(wire, model, false);
        }
        let base = self.profile_base();
        let rel = codec.address.relative_path.trim_start_matches('/');
        if rel.contains("..") {
            return Err("invalid operation relative path".to_owned());
        }
        let model_val = self.model(model);
        let rendered = rel.replace("{model}", &encode_path_segment(&model_val));
        Ok(format!("{base}/{rendered}"))
    }

    pub fn media_url(
        &self,
        path: &str,
        model: &str,
        query: &BTreeMap<String, String>,
    ) -> Result<String, String> {
        if path.starts_with('/') || path.contains("..") || path.contains(['\\', '?', '#']) {
            return Err("invalid upstream resource path".to_owned());
        }
        let deployed = self.deployment_base(&self.profile_base(), &self.model(model))?;
        let mut merged = self.hosting_query();
        for (k, v) in query {
            merged.insert(k.clone(), v.clone());
        }
        Ok(append_query(&format!("{deployed}/{path}"), &merged))
    }

    pub fn resource_url(
        &self,
        model: &str,
        path: &str,
        query: &BTreeMap<String, String>,
    ) -> Result<String, String> {
        if path.contains("..") || path.contains(['\\', '?', '#']) {
            return Err("invalid upstream resource path".to_owned());
        }
        let (root, resource) = self.resource_root(model, path)?;
        let mut merged = self.hosting_query();
        for (k, v) in query {
            if let Some(existing) = merged.get(k)
                && existing != v
            {
                return Err("query collides with hosting API revision".to_owned());
            }
            merged.insert(k.clone(), v.clone());
        }
        Ok(append_query(
            &format!("{root}/{}", resource.trim_start_matches('/')),
            &merged,
        ))
    }

    pub fn realtime_url(&self, model: &str) -> Result<String, String> {
        if !self.supports("realtime", "openai", "realtime") {
            return Err("profile does not support realtime".to_owned());
        }
        let mut query = BTreeMap::new();
        if self.traits().deployment {
            query.insert("deployment".to_owned(), self.model(model));
        } else {
            query.insert("model".to_owned(), self.model(model));
        }
        let http_url = self.resource_url(model, "realtime", &query)?;
        to_websocket_url(&http_url)
    }

    pub fn duplex_url(&self, model: &str) -> Result<String, String> {
        let base = self.profile_base();
        match self.hosting().as_str() {
            "xai-realtime" => to_websocket_url(&format!("{base}/realtime")),
            "vertex-live" => to_websocket_url(&format!("{base}/BidiGenerateContent")),
            "direct-gemini-live" => to_websocket_url(&format!(
                "{base}/models/{}:BidiGenerateContent",
                encode_path_segment(&self.model(model))
            )),
            _ => Err("profile does not declare a websocket duplex address".to_owned()),
        }
    }

    pub fn retrieval_url(&self, resource: &str) -> Result<String, String> {
        if !self.valid_model(resource) {
            return Err("invalid bound retrieval resource".to_owned());
        }
        let base = self.endpoint.trim_end_matches('/');
        match self.retrieval_backend() {
            RETRIEVAL_BEDROCK => Ok(format!(
                "{base}/knowledgebases/{}/retrieve",
                encode_path_segment(resource)
            )),
            RETRIEVAL_VERTEX => Ok(format!("{base}:retrieveContexts")),
            RETRIEVAL_AZURE => Ok(format!(
                "{base}/indexes/{}/docs/search?api-version={}",
                encode_path_segment(resource),
                encode_query_value(&self.api_version)
            )),
            _ => Err("no retrieval profile".to_owned()),
        }
    }

    pub fn retrieval_probe_url(&self, resource: &str) -> Result<String, String> {
        if !self.valid_model(resource) {
            return Err("invalid retrieval resource".to_owned());
        }
        let base = self.endpoint.trim_end_matches('/');
        match self.retrieval_backend() {
            RETRIEVAL_BEDROCK => {
                let runtime = bedrock_endpoint(&self.cloud_region, false)?;
                if base != bedrock_agent_runtime_origin(&runtime) {
                    return Err(
                        "metadata certification requires the default regional Knowledge Bases endpoint"
                            .to_owned(),
                    );
                }
                let agent = base.replacen("://bedrock-agent-runtime.", "://bedrock-agent.", 1);
                Ok(format!(
                    "{agent}/knowledgebases/{}",
                    encode_path_segment(resource)
                ))
            }
            RETRIEVAL_VERTEX => {
                let corpus_id = resource.rsplit('/').next().unwrap_or(resource);
                Ok(format!(
                    "{base}/ragCorpora/{}",
                    encode_path_segment(corpus_id)
                ))
            }
            RETRIEVAL_AZURE => Ok(format!(
                "{base}/indexes/{}?api-version={}",
                encode_path_segment(resource),
                encode_query_value(&self.api_version)
            )),
            _ => Err("no retrieval profile".to_owned()),
        }
    }

    fn vendor_operation_endpoint(&self, operation: &str, base: &str) -> Option<String> {
        let contract = vendors::lookup(&self.vendor_id)?;
        if base != contract.endpoint.trim_end_matches('/') {
            return None;
        }
        contract.operation_endpoints.get(operation).cloned()
    }

    fn deployment_base(&self, base: &str, deployment: &str) -> Result<String, String> {
        if !self.traits().deployment {
            return Ok(base.to_owned());
        }
        if !self.serves_deployment(deployment) {
            return Err("model has no configured Azure deployment".to_owned());
        }
        Ok(format!(
            "{base}/openai/deployments/{}",
            encode_path_segment(deployment)
        ))
    }

    fn serves_deployment(&self, deployment: &str) -> bool {
        if deployment == self.deployment {
            return true;
        }
        if self.bindings.values().any(|b| b.deployment == deployment) {
            return true;
        }
        self.models.values().any(|meta| {
            meta.get("deployment")
                .and_then(serde_json::Value::as_str)
                .is_some_and(|d| d == deployment)
        })
    }

    fn hosting_query(&self) -> BTreeMap<String, String> {
        let mut map = BTreeMap::new();
        if self.traits().api_version && !self.api_version.is_empty() {
            map.insert("api-version".to_owned(), self.api_version.clone());
        }
        map
    }

    fn resource_root(&self, model: &str, path: &str) -> Result<(String, String), String> {
        let base = self.profile_base();
        if self.kind == ConnectorKind::VertexAi
            && (path == "tuningJobs" || path.starts_with("tuningJobs/"))
        {
            let mut parsed = Url::parse(&base).map_err(|err| err.to_string())?;
            let location = parsed
                .path()
                .split("/publishers/")
                .next()
                .unwrap_or(parsed.path())
                .to_owned();
            parsed.set_path(&location);
            return Ok((
                parsed.as_str().trim_end_matches('/').to_owned(),
                path.to_owned(),
            ));
        }
        if !self.traits().deployment {
            return Ok((base, path.to_owned()));
        }
        if let Some(rest) = path.strip_prefix("deployments/") {
            let dep = self.model(model);
            if dep.is_empty() {
                return Err("model has no configured Azure deployment".to_owned());
            }
            return Ok((
                format!("{base}/openai/deployments/{}", encode_path_segment(&dep)),
                rest.to_owned(),
            ));
        }
        Ok((format!("{base}/openai"), path.to_owned()))
    }
}

fn sagemaker_url(base: &str, encoded_wire: WireFormat, model: &str) -> Result<String, String> {
    if encoded_wire != WireFormat::Chat {
        return Err("SageMaker endpoints serve the Chat Completions schema only".to_owned());
    }
    let path = if let Some((endpoint, component)) = model.split_once('/') {
        format!("/endpoints/{endpoint}/inference-components/{component}")
    } else {
        format!("/endpoints/{model}")
    };
    Ok(format!("{base}{path}/openai/v1/chat/completions"))
}

fn watsonx_url(
    base: &str,
    encoded_wire: WireFormat,
    stream: bool,
    configured_version: &str,
) -> Result<String, String> {
    if encoded_wire != WireFormat::Chat {
        return Err("watsonx serves its chat API only".to_owned());
    }
    let path = if stream {
        "/ml/v1/text/chat_stream"
    } else {
        "/ml/v1/text/chat"
    };
    Ok(format!(
        "{base}{path}?version={}",
        encode_query_value(watsonx_version(configured_version))
    ))
}

fn to_websocket_url(endpoint: &str) -> Result<String, String> {
    if let Some(rest) = endpoint.strip_prefix("https://") {
        return Ok(format!("wss://{rest}"));
    }
    if let Some(rest) = endpoint.strip_prefix("http://") {
        return Ok(format!("ws://{rest}"));
    }
    Err("realtime endpoint requires HTTP(S) hosting".to_owned())
}

fn append_query(endpoint: &str, query: &BTreeMap<String, String>) -> String {
    if query.is_empty() {
        return endpoint.to_owned();
    }
    let encoded: String = url::form_urlencoded::Serializer::new(String::new())
        .extend_pairs(query.iter())
        .finish();
    format!("{endpoint}?{encoded}")
}

fn encode_query_value(value: &str) -> String {
    url::form_urlencoded::byte_serialize(value.as_bytes()).collect()
}
