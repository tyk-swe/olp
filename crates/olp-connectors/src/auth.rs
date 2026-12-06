use std::collections::BTreeMap;
use std::sync::Arc;

use chrono::Utc;
use http::header::{AUTHORIZATION, HeaderName, HeaderValue};
use http::{HeaderMap, Method};
use olp_domain::vendors;
use olp_platform::egress::{EgressClient, Policy, Sensitive, apply_credential_headers};
use olp_plugins::{
    HttpFuture, HttpRequest, HttpResponse, HttpTransport, MAX_HTTP_BODY, PluginHost, SignRequest,
};
use url::Url;

use crate::addressing::default_profile_endpoint;
use crate::cloud::sigv4::{
    SigV4Options, SigV4Params, sagemaker_bearer_token, sha256_hex, sign_http,
    sigv4_signature_from_header,
};
use crate::cloud::{CacheKey, CloudAuthError, CloudCredential, CloudSource, cache_key};
use crate::config::ConnectorConfig;
use crate::hosting::is_valid_vertex_destination;
use crate::kind::{AuthMode, ConnectorKind};

pub struct Authenticator {
    cloud: Arc<CloudSource>,
    plugin_host: Option<Arc<PluginHost>>,
}

impl Authenticator {
    pub fn new(cloud: Arc<CloudSource>, plugin_host: Option<Arc<PluginHost>>) -> Self {
        Self { cloud, plugin_host }
    }

    pub fn standard(policy: &Policy) -> Result<Self, CloudAuthError> {
        Ok(Self {
            cloud: Arc::new(CloudSource::standard(policy)?),
            plugin_host: None,
        })
    }

    pub fn cloud_source(&self) -> &CloudSource {
        &self.cloud
    }

    pub async fn apply(
        &self,
        method: &Method,
        url: &Url,
        headers: &mut HeaderMap,
        config: &ConnectorConfig,
        secret: &[u8],
        body: &[u8],
    ) -> Result<Sensitive, CloudAuthError> {
        check_auth_preconditions(url, config)?;
        let mut sensitive = Sensitive::default();
        if let Ok(secret_text) = std::str::from_utf8(secret) {
            sensitive.add(secret_text);
        }
        for (name, value) in &config.semantic_headers {
            insert_dynamic_header(headers, name, value)?;
        }
        self.apply_mode(method, url, headers, config, secret, body, &mut sensitive)
            .await?;
        if let Some(plugin) = &config.plugin
            && plugin.signing
        {
            self.apply_plugin_signature(
                method,
                url,
                headers,
                config,
                &plugin.digest,
                secret,
                body,
                &mut sensitive,
            )
            .await?;
        }
        Ok(sensitive)
    }

    #[allow(
        clippy::too_many_arguments,
        reason = "Dispatches auth mode with request envelope, config, credential, and redaction sink"
    )]
    async fn apply_mode(
        &self,
        method: &Method,
        url: &Url,
        headers: &mut HeaderMap,
        config: &ConnectorConfig,
        secret: &[u8],
        body: &[u8],
        sensitive: &mut Sensitive,
    ) -> Result<(), CloudAuthError> {
        match config.auth_mode {
            AuthMode::None => Ok(()),
            AuthMode::ApiKey => apply_api_key(headers, config, secret),
            AuthMode::Headers => apply_headers_auth(headers, config, secret, sensitive),
            AuthMode::Adc | AuthMode::ServiceAccount => {
                let cred = if config.auth_mode == AuthMode::ServiceAccount {
                    CloudCredential::Stored(secret)
                } else {
                    CloudCredential::Ambient
                };
                let token = self
                    .cloud
                    .google_token(config_cache_key(config, secret), cred)
                    .await?;
                set_bearer(headers, &token)?;
                sensitive.add(&token);
                Ok(())
            }
            AuthMode::AzureDefault | AuthMode::AzureClientSecret => {
                let cred = if config.auth_mode == AuthMode::AzureClientSecret {
                    CloudCredential::Stored(secret)
                } else {
                    CloudCredential::Ambient
                };
                let token = self
                    .cloud
                    .azure_token(config_cache_key(config, secret), cred, config.azure_scope())
                    .await?;
                set_bearer(headers, &token)?;
                sensitive.add(&token);
                Ok(())
            }
            AuthMode::DefaultChain | AuthMode::Static => {
                self.apply_aws(method, url, headers, config, secret, body, sensitive)
                    .await
            }
            AuthMode::IbmIam => {
                let token = self
                    .cloud
                    .ibm_token(config_cache_key(config, secret), secret)
                    .await?;
                set_bearer(headers, &token)?;
                sensitive.add(&token);
                Ok(())
            }
            AuthMode::StaticCredential | AuthMode::Grant => {
                apply_plugin_placement(headers, config, secret, sensitive)
            }
        }
    }

    #[allow(
        clippy::too_many_arguments,
        reason = "AWS signing requires request parts, config, credential, body, and redaction sink"
    )]
    async fn apply_aws(
        &self,
        method: &Method,
        url: &Url,
        headers: &mut HeaderMap,
        config: &ConnectorConfig,
        secret: &[u8],
        body: &[u8],
        sensitive: &mut Sensitive,
    ) -> Result<(), CloudAuthError> {
        let cred = if config.auth_mode == AuthMode::Static {
            CloudCredential::Stored(secret)
        } else {
            CloudCredential::Ambient
        };
        let aws = self
            .cloud
            .aws_credentials(config_cache_key(config, secret), cred)
            .await?;
        sensitive.add(&aws.access_key_id);
        sensitive.add(&aws.secret_access_key);
        if let Some(token) = &aws.session_token {
            sensitive.add(token);
        }
        let now = Utc::now();
        if config.traits().aws_bearer {
            let token = sagemaker_bearer_token(&aws, &config.cloud_region, now)?;
            set_bearer(headers, &token)?;
            sensitive.add(&token);
            return Ok(());
        }
        let service = config.aws_service();
        let signed = sign_http(
            method,
            url,
            headers,
            &sha256_hex(body),
            SigV4Params {
                creds: &aws,
                region: &config.cloud_region,
                service,
                now,
                options: SigV4Options {
                    disable_uri_path_escaping: service == "s3",
                    include_content_sha256: service == "s3",
                },
            },
        )?;
        sensitive.add(&signed.authorization);
        sensitive.add(sigv4_signature_from_header(&signed.authorization));
        Ok(())
    }

    #[allow(
        clippy::too_many_arguments,
        reason = "Plugin signing requires request envelope, config, credential, and redaction sink"
    )]
    async fn apply_plugin_signature(
        &self,
        method: &Method,
        url: &Url,
        headers: &mut HeaderMap,
        config: &ConnectorConfig,
        digest: &str,
        secret: &[u8],
        body: &[u8],
        sensitive: &mut Sensitive,
    ) -> Result<(), CloudAuthError> {
        let Some(host) = &self.plugin_host else {
            return Err(CloudAuthError::Unavailable);
        };
        let mut header_map: BTreeMap<String, Vec<String>> = BTreeMap::new();
        for (k, v) in headers.iter() {
            if let Ok(val) = v.to_str() {
                header_map
                    .entry(k.as_str().to_owned())
                    .or_default()
                    .push(val.to_owned());
            }
        }
        let request = SignRequest {
            profile: config.profile_id.clone(),
            options: config.plugin_options.clone(),
            method: method.as_str().to_owned(),
            url: url.to_string(),
            header: header_map,
            body: body.to_vec(),
            credential: String::from_utf8_lossy(secret).into_owned(),
        };
        let signed = host
            .sign(digest, &request, sensitive.values())
            .await
            .map_err(|_| CloudAuthError::Unavailable)?;
        for (name, value) in signed.headers {
            insert_dynamic_header(headers, &name, &value)?;
            sensitive.add(&value);
        }
        Ok(())
    }
}

fn check_auth_preconditions(url: &Url, config: &ConnectorConfig) -> Result<(), CloudAuthError> {
    if config.kind == ConnectorKind::VertexAi {
        let expected = default_profile_endpoint(
            config.kind,
            &config.profile_id,
            &config.cloud_region,
            &config.cloud_project,
        );
        let custom_roots = config
            .network
            .as_ref()
            .is_some_and(|n| !n.trust_roots_pem.is_empty());
        if !is_valid_vertex_destination(url, &expected, &config.cloud_region, custom_roots) {
            return Err(CloudAuthError::Unavailable);
        }
    }
    if config.credential_source == "caller" && !config.auth_mode.supports_caller_source(config.kind)
    {
        return Err(CloudAuthError::Rejected);
    }
    Ok(())
}

fn apply_api_key(
    headers: &mut HeaderMap,
    config: &ConnectorConfig,
    secret: &[u8],
) -> Result<(), CloudAuthError> {
    let Ok(key) = std::str::from_utf8(secret) else {
        return Err(CloudAuthError::Rejected);
    };
    if key.is_empty() || key.contains(['\r', '\n', '\0']) {
        return Err(CloudAuthError::Rejected);
    }
    match config.kind {
        ConnectorKind::Anthropic => insert_dynamic_header(headers, "x-api-key", key),
        ConnectorKind::Gemini => insert_dynamic_header(headers, "x-goog-api-key", key),
        ConnectorKind::AzureOpenAi | ConnectorKind::AzureAiSearch => {
            insert_dynamic_header(headers, "api-key", key)
        }
        _ => {
            if let Some(placement) = vendors::credential_for(&config.vendor_id) {
                let value = format!("{}{key}", placement.scheme);
                insert_dynamic_header(headers, &placement.header, &value)
            } else {
                set_bearer(headers, key)
            }
        }
    }
}

fn apply_headers_auth(
    headers: &mut HeaderMap,
    config: &ConnectorConfig,
    secret: &[u8],
    sensitive: &mut Sensitive,
) -> Result<(), CloudAuthError> {
    let names: Vec<&str> = config
        .credential_headers
        .iter()
        .map(String::as_str)
        .collect();
    apply_credential_headers(headers, &names, secret).map_err(|_| CloudAuthError::Rejected)?;
    for name in &names {
        if let Some(val) = headers.get(*name).and_then(|v| v.to_str().ok()) {
            sensitive.add(val);
        }
    }
    Ok(())
}

fn apply_plugin_placement(
    headers: &mut HeaderMap,
    config: &ConnectorConfig,
    secret: &[u8],
    sensitive: &mut Sensitive,
) -> Result<(), CloudAuthError> {
    let Ok(secret_str) = std::str::from_utf8(secret) else {
        return Err(CloudAuthError::Rejected);
    };
    if secret_str.is_empty() {
        return Err(CloudAuthError::Rejected);
    }
    let Some(plugin) = &config.plugin else {
        return Ok(());
    };
    for (name, template) in &plugin.headers {
        let mut rendered = template.replace("{credential}", secret_str);
        for (opt_name, opt_val) in &config.plugin_options {
            rendered = rendered.replace(&format!("{{options.{opt_name}}}"), opt_val);
        }
        insert_dynamic_header(headers, name, &rendered)?;
        if template.contains("{credential}") {
            sensitive.add(&rendered);
        }
    }
    Ok(())
}

fn set_bearer(headers: &mut HeaderMap, token: &str) -> Result<(), CloudAuthError> {
    let value =
        HeaderValue::from_str(&format!("Bearer {token}")).map_err(|_| CloudAuthError::Rejected)?;
    headers.insert(AUTHORIZATION, value);
    Ok(())
}

fn insert_dynamic_header(
    headers: &mut HeaderMap,
    name: &str,
    value: &str,
) -> Result<(), CloudAuthError> {
    let header_name =
        HeaderName::from_bytes(name.as_bytes()).map_err(|_| CloudAuthError::Rejected)?;
    let header_value = HeaderValue::from_str(value).map_err(|_| CloudAuthError::Rejected)?;
    headers.insert(header_name, header_value);
    Ok(())
}

fn config_cache_key(config: &ConnectorConfig, secret: &[u8]) -> CacheKey {
    cache_key(&[
        config.kind.as_str().as_bytes(),
        config.auth_mode.as_str().as_bytes(),
        config.cloud_region.as_bytes(),
        config.cloud_project.as_bytes(),
        config.profile_id.as_bytes(),
        config.profile_revision.as_bytes(),
        config.azure_scope().as_bytes(),
        secret,
    ])
}

pub struct EgressPluginTransport {
    client: EgressClient,
}

impl EgressPluginTransport {
    pub const fn new(client: EgressClient) -> Self {
        Self { client }
    }
}

impl HttpTransport for EgressPluginTransport {
    fn send(&self, request: HttpRequest) -> HttpFuture<'_> {
        let client = self.client.clone();
        Box::pin(async move {
            let method = Method::from_bytes(request.method.as_bytes())
                .map_err(|err| format!("invalid method: {err}"))?;
            let url = Url::parse(&request.url).map_err(|err| format!("invalid url: {err}"))?;
            let mut builder = client.reqwest_client().request(method, url);
            for (name, values) in request.header {
                for val in values {
                    builder = builder.header(&name, val);
                }
            }
            if !request.body.is_empty() {
                builder = builder.body(request.body);
            }
            let req = builder.build().map_err(|err| err.to_string())?;
            let resp = client.execute(req).await.map_err(|err| err.to_string())?;
            let status = resp.status().as_u16();
            let mut header: BTreeMap<String, Vec<String>> = BTreeMap::new();
            for (k, v) in resp.headers() {
                if let Ok(text) = v.to_str() {
                    header
                        .entry(k.as_str().to_owned())
                        .or_default()
                        .push(text.to_owned());
                }
            }
            let bytes = resp.bytes().await.map_err(|err| err.to_string())?;
            if bytes.len() > MAX_HTTP_BODY {
                return Err("The response body exceeds 512 KiB.".to_owned());
            }
            Ok(HttpResponse {
                status,
                header,
                body: bytes.to_vec(),
            })
        })
    }
}
