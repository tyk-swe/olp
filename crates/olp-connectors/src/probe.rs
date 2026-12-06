use std::sync::Arc;
use std::time::{Duration, Instant};

use bytes::Bytes;
use http::Method;
use http::header::{ACCEPT, CONTENT_TYPE, HeaderMap, HeaderName, HeaderValue, USER_AGENT};
use olp_platform::egress::{EgressError, FingerprintConfig, Policy, Sensitive};
use serde::{Deserialize, Serialize};
use thiserror::Error;
use tokio::sync::Semaphore;
use url::Url;

use crate::auth::Authenticator;
use crate::cloud::CloudAuthError;
use crate::config::ConnectorConfig;
use crate::hosting::bedrock_endpoint;
use crate::kind::ConnectorKind;
use crate::profile::ANTHROPIC_MESSAGES_REVISION;

pub const PROBE_TIMEOUT: Duration = Duration::from_secs(15);
pub const PROBE_BODY_LIMIT: usize = 1 << 20;
pub const PROBE_CONCURRENCY: usize = 4;

#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum ProbeReason {
    InvalidEndpoint,
    UnsafeDestination,
    RedirectRefused,
    CredentialInvalid,
    NetworkCredentialInvalid,
    UpstreamUnavailable,
    UpstreamRateLimited,
    UpstreamRejected,
    UpstreamResponseTooLarge,
    Timeout,
}

#[derive(Debug, Error, Clone, PartialEq, Eq)]
#[error("{reason:?}: {detail}")]
pub struct ProbeFailure {
    pub reason: ProbeReason,
    pub status: Option<u16>,
    pub detail: String,
}

#[derive(Debug, Clone)]
pub struct ProbeTarget {
    pub provider_id: String,
    pub config: ConnectorConfig,
    pub credential: Vec<u8>,
    pub network_secret: Vec<u8>,
    pub probe_model: Option<String>,
    pub custom_path: Option<String>,
}

#[derive(Debug, Clone)]
pub struct ProbeOutcome {
    pub status: u16,
    pub latency: Duration,
    pub url: String,
    pub body: Bytes,
    pub discovered_models: Vec<String>,
}

pub struct Prober {
    policy: Policy,
    auth: Arc<Authenticator>,
    slots: Arc<Semaphore>,
    timeout: Duration,
}

impl Prober {
    pub fn new(policy: Policy, auth: Arc<Authenticator>) -> Self {
        Self {
            policy,
            auth,
            slots: Arc::new(Semaphore::new(PROBE_CONCURRENCY)),
            timeout: PROBE_TIMEOUT,
        }
    }

    pub fn with_timeout(mut self, timeout: Duration) -> Self {
        self.timeout = timeout;
        self
    }

    pub async fn probe(&self, target: &ProbeTarget) -> Result<ProbeOutcome, ProbeFailure> {
        if target.provider_id.is_empty() {
            return Err(ProbeFailure {
                reason: ProbeReason::InvalidEndpoint,
                status: None,
                detail: "provider identity is required for probing".to_owned(),
            });
        }
        let base = self
            .policy
            .validate_endpoint(&target.config.endpoint)
            .map_err(|err| map_egress_failure(&err))?;
        let (method, endpoint, mut headers, signing_service) = resolve_probe_spec(target, &base)?;
        let parsed = Url::parse(&endpoint).map_err(|_| ProbeFailure {
            reason: ProbeReason::InvalidEndpoint,
            status: None,
            detail: "invalid probe URL".to_owned(),
        })?;
        self.policy
            .validate_request_url(&parsed)
            .map_err(|err| map_egress_failure(&err))?;

        let _permit = tokio::time::timeout(self.timeout, self.slots.acquire())
            .await
            .map_err(|_| ProbeFailure {
                reason: ProbeReason::Timeout,
                status: None,
                detail: "timed out waiting for probe concurrency slot".to_owned(),
            })?
            .map_err(|_| ProbeFailure {
                reason: ProbeReason::UpstreamUnavailable,
                status: None,
                detail: "prober is closed".to_owned(),
            })?;

        headers.insert(
            ACCEPT,
            HeaderValue::from_static("application/json, text/event-stream"),
        );
        headers.insert(USER_AGENT, HeaderValue::from_static("olp/probe"));

        let mut auth_cfg = target.config.clone();
        if let Some(svc) = signing_service {
            auth_cfg.signing_service = svc.to_owned();
        }
        let sensitive = self
            .auth
            .apply(
                &method,
                &parsed,
                &mut headers,
                &auth_cfg,
                &target.credential,
                &[],
            )
            .await
            .map_err(|err| map_cloud_auth_failure(&err))?;

        self.send_probe(target, method, parsed, headers, &sensitive)
            .await
    }

    async fn send_probe(
        &self,
        target: &ProbeTarget,
        method: Method,
        parsed: Url,
        headers: HeaderMap,
        sensitive: &Sensitive,
    ) -> Result<ProbeOutcome, ProbeFailure> {
        let client = self
            .policy
            .build_client(
                &FingerprintConfig::default(),
                target.config.network.as_ref(),
                &target.network_secret,
                Some(self.timeout),
            )
            .map_err(|err| ProbeFailure {
                reason: ProbeReason::NetworkCredentialInvalid,
                status: None,
                detail: sensitive.redact(&err.to_string()),
            })?;

        let started = Instant::now();
        let mut builder = client.reqwest_client().request(method, parsed.clone());
        for (name, value) in &headers {
            builder = builder.header(name, value);
        }
        let req = builder.build().map_err(|err| ProbeFailure {
            reason: ProbeReason::InvalidEndpoint,
            status: None,
            detail: sensitive.redact(&err.to_string()),
        })?;
        let resp = client
            .execute(req)
            .await
            .map_err(|err| map_transport_failure(&err, sensitive))?;

        let status = resp.status().as_u16();
        let body = read_probe_body(resp, sensitive).await?;
        let latency = started.elapsed();

        if status >= 400 {
            return Err(classify_probe_status(status, &body, sensitive));
        }

        let discovered_models = extract_model_ids(&body);
        Ok(ProbeOutcome {
            status,
            latency,
            url: parsed.to_string(),
            body,
            discovered_models,
        })
    }
}

fn map_cloud_auth_failure(err: &CloudAuthError) -> ProbeFailure {
    match err {
        CloudAuthError::Rejected => ProbeFailure {
            reason: ProbeReason::CredentialInvalid,
            status: None,
            detail: "provider credentials were rejected".to_owned(),
        },
        CloudAuthError::Unavailable => ProbeFailure {
            reason: ProbeReason::UpstreamUnavailable,
            status: None,
            detail: "provider authentication service unavailable".to_owned(),
        },
    }
}

fn resolve_probe_spec(
    target: &ProbeTarget,
    base: &Url,
) -> Result<(Method, String, HeaderMap, Option<&'static str>), ProbeFailure> {
    let mut headers = HeaderMap::new();
    if let Some(custom) = &target.custom_path {
        let url = if custom.starts_with("http://") || custom.starts_with("https://") {
            custom.clone()
        } else {
            format!(
                "{}/{}",
                base.as_str().trim_end_matches('/'),
                custom.trim_start_matches('/')
            )
        };
        return Ok((Method::GET, url, headers, None));
    }

    if !target.config.retrieval_backend().is_empty() {
        let resource = target.probe_model.as_deref().unwrap_or("");
        let url = target
            .config
            .retrieval_probe_url(resource)
            .map_err(|detail| ProbeFailure {
                reason: ProbeReason::InvalidEndpoint,
                status: None,
                detail,
            })?;
        return Ok((Method::GET, url, headers, None));
    }

    let base_str = target.config.profile_base();
    match target.config.kind {
        ConnectorKind::Anthropic => {
            headers.insert(
                HeaderName::from_static("anthropic-version"),
                HeaderValue::from_static(ANTHROPIC_MESSAGES_REVISION),
            );
            Ok((Method::GET, format!("{base_str}/models"), headers, None))
        }
        ConnectorKind::Bedrock => {
            let discovery =
                bedrock_endpoint(&target.config.cloud_region, true).map_err(|detail| {
                    ProbeFailure {
                        reason: ProbeReason::InvalidEndpoint,
                        status: None,
                        detail,
                    }
                })?;
            Ok((
                Method::GET,
                format!("{discovery}/foundation-models"),
                headers,
                Some("bedrock"),
            ))
        }
        ConnectorKind::AzureOpenAi => {
            if target.config.hosting() == "azure-v1" {
                Ok((Method::GET, format!("{base_str}/models"), headers, None))
            } else {
                let ver = &target.config.api_version;
                Ok((
                    Method::GET,
                    format!("{base_str}/openai/models?api-version={ver}"),
                    headers,
                    None,
                ))
            }
        }
        ConnectorKind::Watsonx => {
            let ver = crate::hosting::watsonx_version(&target.config.api_version);
            Ok((
                Method::GET,
                format!("{base_str}/ml/v1/foundation_model_specs?version={ver}"),
                headers,
                None,
            ))
        }
        ConnectorKind::SageMaker => {
            headers.insert(CONTENT_TYPE, HeaderValue::from_static("application/json"));
            Ok((
                Method::GET,
                format!("{base_str}/models"),
                headers,
                Some("sagemaker"),
            ))
        }
        _ => Ok((Method::GET, format!("{base_str}/models"), headers, None)),
    }
}

async fn read_probe_body(
    mut resp: reqwest::Response,
    sensitive: &Sensitive,
) -> Result<Bytes, ProbeFailure> {
    let mut buf = Vec::new();
    while let Some(chunk) = resp.chunk().await.map_err(|err| ProbeFailure {
        reason: ProbeReason::UpstreamUnavailable,
        status: None,
        detail: sensitive.redact(&err.to_string()),
    })? {
        if buf.len().saturating_add(chunk.len()) > PROBE_BODY_LIMIT {
            return Err(ProbeFailure {
                reason: ProbeReason::UpstreamResponseTooLarge,
                status: None,
                detail: "The upstream response exceeded the probe body limit.".to_owned(),
            });
        }
        buf.extend_from_slice(&chunk);
    }
    Ok(Bytes::from(buf))
}

fn map_egress_failure(err: &EgressError) -> ProbeFailure {
    let reason = match err {
        EgressError::UnsafeDestination => ProbeReason::UnsafeDestination,
        EgressError::RedirectRefused => ProbeReason::RedirectRefused,
        _ => ProbeReason::InvalidEndpoint,
    };
    ProbeFailure {
        reason,
        status: None,
        detail: err.to_string(),
    }
}

fn map_transport_failure(err: &EgressError, sensitive: &Sensitive) -> ProbeFailure {
    let detail = sensitive.redact(&err.to_string());
    let reason = match err {
        EgressError::UnsafeDestination => ProbeReason::UnsafeDestination,
        EgressError::RedirectRefused => ProbeReason::RedirectRefused,
        _ if detail.to_ascii_lowercase().contains("timed out") => ProbeReason::Timeout,
        _ => ProbeReason::UpstreamUnavailable,
    };
    ProbeFailure {
        reason,
        status: None,
        detail,
    }
}

fn classify_probe_status(status: u16, body: &[u8], sensitive: &Sensitive) -> ProbeFailure {
    let snippet = sensitive.redact(&String::from_utf8_lossy(&body[..body.len().min(512)]));
    let reason = match status {
        401 | 403 => ProbeReason::CredentialInvalid,
        429 => ProbeReason::UpstreamRateLimited,
        500..=599 => ProbeReason::UpstreamUnavailable,
        _ => ProbeReason::UpstreamRejected,
    };
    ProbeFailure {
        reason,
        status: Some(status),
        detail: if snippet.is_empty() {
            format!("upstream returned HTTP {status}")
        } else {
            snippet
        },
    }
}

fn extract_model_ids(body: &[u8]) -> Vec<String> {
    let Ok(val) = serde_json::from_slice::<serde_json::Value>(body) else {
        return Vec::new();
    };
    let mut out = Vec::new();
    for key in ["data", "models", "modelSummaries", "resources"] {
        let Some(items) = val.get(key).and_then(serde_json::Value::as_array) else {
            continue;
        };
        for item in items {
            let id = item
                .get("id")
                .or_else(|| item.get("modelId"))
                .or_else(|| item.get("model_id"))
                .or_else(|| item.get("name"))
                .and_then(serde_json::Value::as_str);
            if let Some(id) = id
                && !id.is_empty()
            {
                out.push(id.to_owned());
            }
        }
        if !out.is_empty() {
            break;
        }
    }
    out
}
