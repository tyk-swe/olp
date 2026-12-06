use std::sync::Arc;

use olp_platform::egress::EgressClient;
use reqwest::Url;
use reqwest::header::{ACCEPT, CONTENT_TYPE, HeaderMap, HeaderName, HeaderValue};

use crate::types::GuardrailError;
use crate::vendor::{Credential, Decision, Span, VendorRequest};

pub const MAX_REQUEST_BYTES: usize = 8 << 20;
pub const MAX_RESPONSE_BYTES: usize = 1 << 20;

#[derive(Clone)]
pub(crate) struct Exchange {
    pub(crate) client: Arc<EgressClient>,
    pub(crate) endpoint: String,
    pub(crate) credential: Credential,
}

impl Exchange {
    pub(crate) fn at(&self, endpoint: String) -> Self {
        Self {
            client: Arc::clone(&self.client),
            endpoint,
            credential: self.credential.clone(),
        }
    }

    pub(crate) fn path(&self, suffix: &str) -> Self {
        let base = self.endpoint.trim_end_matches('/');
        self.at(format!("{base}{suffix}"))
    }

    pub(crate) fn api_key(&self) -> Result<&str, GuardrailError> {
        let key = self.credential.api_key.as_str();
        if key.is_empty() || key.contains(['\r', '\n', '\0']) {
            return Err(GuardrailError::VendorUnavailable);
        }
        Ok(key)
    }

    pub(crate) async fn post_json(
        &self,
        body: &serde_json::Value,
        extra_headers: &[(&str, String)],
    ) -> Result<Vec<u8>, GuardrailError> {
        let mut headers = HeaderMap::new();
        for (name, value) in extra_headers {
            let header_name = HeaderName::from_bytes(name.as_bytes())
                .map_err(|_| GuardrailError::VendorUnavailable)?;
            let header_val =
                HeaderValue::from_str(value).map_err(|_| GuardrailError::VendorUnavailable)?;
            headers.insert(header_name, header_val);
        }
        post_json_raw(&self.client, &self.endpoint, body, headers).await
    }

    pub(crate) async fn bearer(&self, body: &serde_json::Value) -> Result<Vec<u8>, GuardrailError> {
        self.keyed(body, "Authorization", "Bearer ").await
    }

    pub(crate) async fn azure(&self, body: &serde_json::Value) -> Result<Vec<u8>, GuardrailError> {
        self.keyed(body, "Ocp-Apim-Subscription-Key", "").await
    }

    pub(crate) async fn keyed(
        &self,
        body: &serde_json::Value,
        header: &str,
        prefix: &str,
    ) -> Result<Vec<u8>, GuardrailError> {
        let key = self.api_key()?;
        self.post_json(body, &[(header, format!("{prefix}{key}"))])
            .await
    }
}

pub(crate) async fn post_json_raw(
    client: &EgressClient,
    endpoint: &str,
    body: &serde_json::Value,
    mut headers: HeaderMap,
) -> Result<Vec<u8>, GuardrailError> {
    let encoded = serde_json::to_vec(body).map_err(|_| GuardrailError::VendorUnavailable)?;
    if encoded.len() > MAX_REQUEST_BYTES {
        return Err(GuardrailError::VendorUnavailable);
    }
    let url = Url::parse(endpoint).map_err(|_| GuardrailError::VendorUnavailable)?;
    headers.insert(CONTENT_TYPE, HeaderValue::from_static("application/json"));
    headers.insert(ACCEPT, HeaderValue::from_static("application/json"));
    let req = client
        .reqwest_client()
        .post(url)
        .headers(headers)
        .body(encoded)
        .build()
        .map_err(|_| GuardrailError::VendorUnavailable)?;
    let resp = client
        .execute(req)
        .await
        .map_err(|_| GuardrailError::VendorUnavailable)?;
    if !resp.status().is_success() {
        return Err(GuardrailError::VendorUnavailable);
    }
    read_json_response(resp).await
}

pub(crate) async fn read_json_response(
    mut resp: reqwest::Response,
) -> Result<Vec<u8>, GuardrailError> {
    let mut raw = Vec::new();
    while let Some(chunk) = resp
        .chunk()
        .await
        .map_err(|_| GuardrailError::VendorUnavailable)?
    {
        if raw.len().saturating_add(chunk.len()) > MAX_RESPONSE_BYTES {
            return Err(GuardrailError::VendorUnavailable);
        }
        raw.extend_from_slice(&chunk);
    }
    if serde_json::from_slice::<serde_json::Value>(&raw).is_err() {
        return Err(GuardrailError::VendorUnavailable);
    }
    Ok(raw)
}

pub(crate) fn pick<'a>(r: &VendorRequest, input: &'a str, output: &'a str) -> &'a str {
    if r.output { output } else { input }
}

pub(crate) fn direction(r: &VendorRequest) -> &'static str {
    pick(r, "request", "response")
}

pub(crate) fn message_json(r: &VendorRequest) -> serde_json::Value {
    serde_json::json!({"role": r.role.as_str(), "content": r.text})
}

pub(crate) fn messages_json(r: &VendorRequest) -> serde_json::Value {
    serde_json::json!([message_json(r)])
}

pub(crate) fn replace_text(
    r: &VendorRequest,
    text: &str,
    category: &str,
) -> Result<Decision, GuardrailError> {
    if text.len() > 4096 || r.text.is_empty() {
        return Err(GuardrailError::VendorUnavailable);
    }
    if text == r.text {
        return Ok(Decision::flag_category(category));
    }
    Ok(Decision {
        categories: vec![category.to_owned()],
        spans: vec![Span {
            start: 0,
            end: r.text.len(),
            replacement: text.to_owned(),
        }],
    })
}

pub(crate) fn compressed_text(
    r: &VendorRequest,
    text: Option<&str>,
    category: &str,
) -> Result<Decision, GuardrailError> {
    let Some(updated) = text else {
        return Err(GuardrailError::VendorUnavailable);
    };
    if updated == r.text {
        return Ok(Decision::pass());
    }
    replace_text(r, updated, category)
}

pub(crate) fn allow_block(action: &str, category: &str) -> Result<Decision, GuardrailError> {
    match action {
        "allow" => Ok(Decision::pass()),
        "block" => Ok(Decision::flag_category(category)),
        _ => Err(GuardrailError::VendorUnavailable),
    }
}

pub(crate) fn has_non_null(value: Option<&serde_json::Value>) -> bool {
    value.is_some_and(|v| !v.is_null())
}
