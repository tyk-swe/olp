use url::Url;

use crate::kind::ConnectorKind;

pub const COGNITIVE_SERVICES_SCOPE: &str = "https://cognitiveservices.azure.com/.default";
pub const AZURE_AI_SCOPE: &str = "https://ai.azure.com/.default";
pub const AZURE_SEARCH_SCOPE: &str = "https://search.azure.com/.default";
pub const AZURE_STORAGE_SCOPE: &str = "https://storage.azure.com/.default";
pub const GOOGLE_CLOUD_SCOPE: &str = "https://www.googleapis.com/auth/cloud-platform";
pub const VERTEX_AI_SERVICE: &str = "aiplatform";
pub const DOCUMENT_AI_SERVICE: &str = "documentai";
pub const WATSONX_DEFAULT_VERSION: &str = "2025-10-25";

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub struct UpstreamPath {
    pub unary: &'static str,
    pub streaming: &'static str,
}

impl UpstreamPath {
    pub const fn unary(path: &'static str) -> Self {
        Self {
            unary: path,
            streaming: "",
        }
    }

    pub const fn both(unary: &'static str, streaming: &'static str) -> Self {
        Self { unary, streaming }
    }

    pub fn render(self, model: &str, stream: bool) -> String {
        let template = if stream && !self.streaming.is_empty() {
            self.streaming
        } else {
            self.unary
        };
        let encoded = encode_path_segment(model);
        template.replacen("{model}", &encoded, 1)
    }
}

pub const BEDROCK_INVOKE_PATH: UpstreamPath = UpstreamPath::both(
    "/model/{model}/invoke",
    "/model/{model}/invoke-with-response-stream",
);

#[allow(
    clippy::struct_excessive_bools,
    reason = "HostingTraits holds orthogonal cloud hosting capability flags"
)]
#[derive(Debug, Clone, Copy, Default, PartialEq, Eq)]
pub struct HostingTraits {
    pub base_suffix: &'static str,
    pub deployment: bool,
    pub api_version: bool,
    pub resource_responses: bool,
    pub azure_scope: &'static str,
    pub aws_service: &'static str,
    pub event_stream: bool,
    pub aws_bearer: bool,
    pub vertex_openai_model: bool,
    pub google_service: &'static str,
    pub vertex_path: &'static str,
    pub misplaced_error: &'static str,
    pub messages: Option<UpstreamPath>,
}

const VERTEX_MISPLACED: &str =
    "Vertex endpoint path must match the profile's publisher or endpoint, project and location";

pub fn hosting_traits(hosting: &str) -> HostingTraits {
    match hosting {
        "azure-ai-search" => HostingTraits {
            azure_scope: AZURE_SEARCH_SCOPE,
            ..HostingTraits::default()
        },
        "vertex-rag-engine" => HostingTraits {
            google_service: VERTEX_AI_SERVICE,
            misplaced_error: "Vertex RAG endpoint must match its configured project and location",
            ..HostingTraits::default()
        },
        "google-document-ai" => HostingTraits {
            google_service: DOCUMENT_AI_SERVICE,
            misplaced_error: "Document AI endpoint must match its configured project and location",
            ..HostingTraits::default()
        },
        "bedrock-knowledge-bases" | "bedrock-invoke" | "bedrock-batch-inference" => HostingTraits {
            aws_service: "bedrock",
            ..HostingTraits::default()
        },
        "azure-deployment" => HostingTraits {
            deployment: true,
            api_version: true,
            azure_scope: COGNITIVE_SERVICES_SCOPE,
            ..HostingTraits::default()
        },
        "azure-responses-legacy" => HostingTraits {
            deployment: true,
            api_version: true,
            resource_responses: true,
            azure_scope: COGNITIVE_SERVICES_SCOPE,
            ..HostingTraits::default()
        },
        "azure-v1" => HostingTraits {
            base_suffix: "/openai/v1",
            azure_scope: AZURE_AI_SCOPE,
            ..HostingTraits::default()
        },
        "bedrock-converse" | "bedrock-nova-sonic" => HostingTraits {
            aws_service: "bedrock",
            event_stream: true,
            ..HostingTraits::default()
        },
        "bedrock-anthropic-invoke" => HostingTraits {
            aws_service: "bedrock",
            event_stream: true,
            messages: Some(BEDROCK_INVOKE_PATH),
            ..HostingTraits::default()
        },
        "sagemaker-openai" => HostingTraits {
            aws_service: "sagemaker",
            aws_bearer: true,
            ..HostingTraits::default()
        },
        "vertex-google" => HostingTraits {
            google_service: VERTEX_AI_SERVICE,
            vertex_path: "/publishers/google",
            misplaced_error: VERTEX_MISPLACED,
            ..HostingTraits::default()
        },
        "vertex-anthropic" => HostingTraits {
            google_service: VERTEX_AI_SERVICE,
            vertex_path: "/publishers/anthropic",
            misplaced_error: VERTEX_MISPLACED,
            messages: Some(UpstreamPath::both(
                "/models/{model}:rawPredict",
                "/models/{model}:streamRawPredict",
            )),
            ..HostingTraits::default()
        },
        "vertex-openai" => HostingTraits {
            google_service: VERTEX_AI_SERVICE,
            vertex_path: "/endpoints/openapi",
            misplaced_error: VERTEX_MISPLACED,
            vertex_openai_model: true,
            ..HostingTraits::default()
        },
        _ => HostingTraits::default(),
    }
}

pub fn envelops_messages(hosting: &str) -> bool {
    hosting_traits(hosting).messages.is_some()
}

pub fn valid_cloud_identifier(value: &str) -> bool {
    let bytes = value.as_bytes();
    (1..=128).contains(&bytes.len())
        && (bytes[0].is_ascii_lowercase() || bytes[0].is_ascii_digit())
        && bytes
            .iter()
            .all(|&b| b.is_ascii_lowercase() || b.is_ascii_digit() || b == b'-')
}

pub fn aws_dns_suffix(region: &str) -> &'static str {
    if region.starts_with("cn-") {
        "amazonaws.com.cn"
    } else if region.starts_with("us-iso-east-") || region.starts_with("us-iso-west-") {
        "c2s.ic.gov"
    } else if region.starts_with("us-isob-") {
        "sc2s.sgov.gov"
    } else {
        "amazonaws.com"
    }
}

pub fn aws_partition(region: &str) -> &'static str {
    if region.starts_with("cn-") {
        "aws-cn"
    } else if region.starts_with("us-gov-") {
        "aws-us-gov"
    } else {
        "aws"
    }
}

pub fn bedrock_endpoint(region: &str, discovery: bool) -> Result<String, String> {
    if !valid_cloud_identifier(region) {
        return Err(format!("invalid AWS region: {region:?}"));
    }
    let host = if discovery {
        "bedrock"
    } else {
        "bedrock-runtime"
    };
    Ok(format!(
        "https://{host}.{region}.{}",
        aws_dns_suffix(region)
    ))
}

pub fn bedrock_agent_runtime_origin(runtime_endpoint: &str) -> String {
    runtime_endpoint.replacen("://bedrock-runtime.", "://bedrock-agent-runtime.", 1)
}

pub fn bedrock_model_arn(region: &str, model: &str) -> String {
    if model.starts_with("arn:") {
        return model.to_owned();
    }
    format!(
        "arn:{}:bedrock:{region}::foundation-model/{model}",
        aws_partition(region)
    )
}

pub fn sagemaker_endpoint(region: &str) -> Result<String, String> {
    if !valid_cloud_identifier(region) {
        return Err(format!("invalid AWS region: {region:?}"));
    }
    Ok(format!(
        "https://runtime.sagemaker.{region}.{}",
        aws_dns_suffix(region)
    ))
}

pub fn polly_endpoint(region: &str) -> Result<String, String> {
    if !valid_cloud_identifier(region) {
        return Err(format!("invalid AWS region: {region:?}"));
    }
    Ok(format!("https://polly.{region}.{}", aws_dns_suffix(region)))
}

pub fn google_host(service: &str, region: &str) -> String {
    if region == "global" {
        return format!("{service}.googleapis.com");
    }
    if service == VERTEX_AI_SERVICE && matches!(region, "us" | "eu") {
        return format!("{service}.{region}.rep.googleapis.com");
    }
    format!("{region}-{service}.googleapis.com")
}

pub fn vertex_resource(project: &str, region: &str) -> String {
    format!("projects/{project}/locations/{region}")
}

pub fn google_location(service: &str, region: &str, project: &str) -> String {
    format!(
        "https://{}/v1/{}",
        google_host(service, region),
        vertex_resource(project, region)
    )
}

pub fn watsonx_endpoint(region: &str) -> Option<String> {
    valid_cloud_identifier(region).then(|| format!("https://{region}.ml.cloud.ibm.com"))
}

pub fn watsonx_version(configured: &str) -> &str {
    if configured.is_empty() {
        WATSONX_DEFAULT_VERSION
    } else {
        configured
    }
}

pub fn default_endpoint(kind: ConnectorKind, region: &str, project: &str) -> String {
    match kind {
        ConnectorKind::VertexAi => {
            if !valid_cloud_identifier(region) || !valid_cloud_identifier(project) {
                return String::new();
            }
            format!(
                "{}{}",
                google_location(VERTEX_AI_SERVICE, region, project),
                hosting_traits("vertex-google").vertex_path
            )
        }
        ConnectorKind::Bedrock => bedrock_endpoint(region, false).unwrap_or_default(),
        ConnectorKind::SageMaker => sagemaker_endpoint(region).unwrap_or_default(),
        ConnectorKind::Watsonx => watsonx_endpoint(region).unwrap_or_default(),
        _ => olp_domain::vendors::lookup(olp_domain::vendors::default_for(kind.as_str()))
            .map(|c| c.endpoint.clone())
            .unwrap_or_default(),
    }
}

pub fn is_valid_vertex_destination(
    url: &Url,
    expected_endpoint: &str,
    region: &str,
    has_custom_roots: bool,
) -> bool {
    if has_custom_roots || !valid_cloud_identifier(region) {
        return false;
    }
    let Ok(expected) = Url::parse(expected_endpoint) else {
        return false;
    };
    let Some(expected_host) = expected.host_str() else {
        return false;
    };
    let Some(actual_host) = url.host_str() else {
        return false;
    };
    matches!(url.scheme(), "https" | "wss")
        && url.username().is_empty()
        && url.password().is_none()
        && actual_host.eq_ignore_ascii_case(expected_host)
        && matches!(url.port(), None | Some(443))
}

pub fn encode_path_segment(segment: &str) -> String {
    let mut out = String::with_capacity(segment.len());
    for byte in segment.bytes() {
        if byte.is_ascii_alphanumeric() || matches!(byte, b'-' | b'_' | b'.' | b'~') {
            out.push(char::from(byte));
        } else {
            use std::fmt::Write as _;
            let _ = write!(out, "%{byte:02X}");
        }
    }
    out
}
