use std::sync::Arc;
use std::time::Duration;

use bytes::Bytes;
use http::Method;
use http::header::{ACCEPT, CONTENT_TYPE, HeaderMap, HeaderValue, USER_AGENT};
use olp_platform::egress::{EgressError, FingerprintConfig, Policy, Sensitive};
use olp_platform::upstream::{Classifier, Evidence, Interruption, Outcome, TransportErrorKind};
use olp_protocols::wire::WireFormat;
use thiserror::Error;
use url::Url;

use crate::auth::Authenticator;
use crate::cloud::CloudAuthError;
use crate::config::ConnectorConfig;

pub const DEFAULT_INVOKE_TIMEOUT: Duration = Duration::from_secs(60);
pub const DEFAULT_MAX_RESPONSE_BYTES: usize = 64 << 20;

#[derive(Debug, Error)]
pub enum InvokeError {
    #[error("invalid connector configuration: {0}")]
    InvalidConfig(String),
    #[error("unsafe or invalid destination: {0}")]
    Egress(#[from] EgressError),
    #[error("provider authentication failed: {0}")]
    Auth(#[from] CloudAuthError),
    #[error("upstream response exceeded limit of {0} bytes")]
    ResponseTooLarge(usize),
    #[error("upstream transport error: {message}")]
    Transport { message: String, outcome: Outcome },
}

#[derive(Debug, Clone)]
pub struct InvokeRequest {
    pub config: ConnectorConfig,
    pub wire: WireFormat,
    pub model: String,
    pub stream: bool,
    pub method: Method,
    pub override_url: Option<String>,
    pub headers: HeaderMap,
    pub body: Bytes,
    pub secret: Vec<u8>,
    pub network_secret: Vec<u8>,
    pub timeout: Option<Duration>,
    pub max_response_bytes: Option<usize>,
}

#[derive(Debug, Clone)]
pub struct InvokeResponse {
    pub status: u16,
    pub headers: HeaderMap,
    pub body: Bytes,
    pub url: String,
    pub sensitive: Sensitive,
    pub outcome: Option<Outcome>,
}

pub struct Invoker {
    policy: Policy,
    auth: Arc<Authenticator>,
    classifier: Classifier,
}

impl Invoker {
    pub fn new(policy: Policy, auth: Arc<Authenticator>) -> Self {
        Self {
            policy,
            auth,
            classifier: Classifier::default(),
        }
    }

    pub fn policy(&self) -> &Policy {
        &self.policy
    }

    pub async fn invoke(&self, req: InvokeRequest) -> Result<InvokeResponse, InvokeError> {
        let parsed = self.resolve_target_url(&req)?;
        let outbound_body = if req.body.is_empty() {
            Vec::new()
        } else {
            req.config
                .wrap_body(&req.body, req.wire)
                .map_err(InvokeError::InvalidConfig)?
        };
        let mut headers = req.headers;
        ensure_default_headers(&mut headers, !outbound_body.is_empty());

        let sensitive = self
            .auth
            .apply(
                &req.method,
                &parsed,
                &mut headers,
                &req.config,
                &req.secret,
                &outbound_body,
            )
            .await?;

        let timeout = req.timeout.unwrap_or(DEFAULT_INVOKE_TIMEOUT);
        let max_bytes = req.max_response_bytes.unwrap_or(DEFAULT_MAX_RESPONSE_BYTES);
        self.dispatch_request(
            &req.method,
            parsed,
            headers,
            outbound_body,
            req.config.network.as_ref(),
            &req.network_secret,
            timeout,
            max_bytes,
            sensitive,
        )
        .await
    }

    fn resolve_target_url(&self, req: &InvokeRequest) -> Result<Url, InvokeError> {
        let target_url_str = match &req.override_url {
            Some(url) => url.clone(),
            None => req
                .config
                .url(req.wire, &req.model, req.stream)
                .map_err(InvokeError::InvalidConfig)?,
        };
        let mut parsed = Url::parse(&target_url_str)
            .map_err(|_| EgressError::InvalidEndpoint("invalid target URL".to_owned()))?;
        if !req.config.query_settings.is_empty() {
            let mut pairs = parsed.query_pairs_mut();
            for (k, v) in &req.config.query_settings {
                pairs.append_pair(k, v);
            }
        }
        self.policy.validate_request_url(&parsed)?;
        Ok(parsed)
    }

    #[allow(
        clippy::too_many_arguments,
        reason = "HTTP dispatch requires request parts, network config, bounds, and redaction sink"
    )]
    async fn dispatch_request(
        &self,
        method: &Method,
        parsed: Url,
        headers: HeaderMap,
        outbound_body: Vec<u8>,
        network: Option<&olp_platform::egress::ConnectionOptions>,
        network_secret: &[u8],
        timeout: Duration,
        max_bytes: usize,
        sensitive: Sensitive,
    ) -> Result<InvokeResponse, InvokeError> {
        let client = self.policy.build_client(
            &FingerprintConfig::default(),
            network,
            network_secret,
            Some(timeout),
        )?;
        let mut builder = client
            .reqwest_client()
            .request(method.clone(), parsed.clone());
        for (name, val) in &headers {
            builder = builder.header(name, val);
        }
        if !outbound_body.is_empty() {
            builder = builder.body(outbound_body);
        }
        let http_req = builder.build().map_err(|err| InvokeError::Transport {
            message: sensitive.redact(&err.to_string()),
            outcome: self.classifier.classify(&Evidence::default()),
        })?;
        let resp = match client.execute(http_req).await {
            Ok(r) => r,
            Err(err @ (EgressError::UnsafeDestination | EgressError::RedirectRefused)) => {
                return Err(InvokeError::Egress(err));
            }
            Err(err) => {
                let message = sensitive.redact(&err.to_string());
                let interrupted = if message.to_ascii_lowercase().contains("timed out") {
                    Interruption::DeadlineExceeded
                } else {
                    Interruption::None
                };
                let outcome = self.classifier.classify(&Evidence {
                    reached: false,
                    interrupted,
                    transport_error: TransportErrorKind::Connect,
                    ..Evidence::default()
                });
                return Err(InvokeError::Transport { message, outcome });
            }
        };
        let status = resp.status().as_u16();
        let resp_headers = resp.headers().clone();
        let body = read_bounded(resp, max_bytes, &sensitive, &self.classifier).await?;
        let outcome = (status >= 400).then(|| {
            self.classifier.classify(&Evidence {
                reached: true,
                status: Some(status),
                ..Evidence::default()
            })
        });
        Ok(InvokeResponse {
            status,
            headers: resp_headers,
            body,
            url: parsed.to_string(),
            sensitive,
            outcome,
        })
    }
}

fn ensure_default_headers(headers: &mut HeaderMap, has_body: bool) {
    if !headers.contains_key(ACCEPT) {
        headers.insert(
            ACCEPT,
            HeaderValue::from_static("application/json, text/event-stream"),
        );
    }
    if has_body && !headers.contains_key(CONTENT_TYPE) {
        headers.insert(CONTENT_TYPE, HeaderValue::from_static("application/json"));
    }
    if !headers.contains_key(USER_AGENT) {
        headers.insert(USER_AGENT, HeaderValue::from_static("olp/connector"));
    }
}

async fn read_bounded(
    mut resp: reqwest::Response,
    max_bytes: usize,
    sensitive: &Sensitive,
    classifier: &Classifier,
) -> Result<Bytes, InvokeError> {
    let mut buf = Vec::new();
    while let Some(chunk) = resp.chunk().await.map_err(|err| InvokeError::Transport {
        message: sensitive.redact(&err.to_string()),
        outcome: classifier.classify(&Evidence {
            reached: true,
            committed: !buf.is_empty(),
            transport_error: TransportErrorKind::Protocol,
            ..Evidence::default()
        }),
    })? {
        if buf.len().saturating_add(chunk.len()) > max_bytes {
            return Err(InvokeError::ResponseTooLarge(max_bytes));
        }
        buf.extend_from_slice(&chunk);
    }
    Ok(Bytes::from(buf))
}
