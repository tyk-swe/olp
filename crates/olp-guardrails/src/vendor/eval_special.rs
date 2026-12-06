use chrono::Utc;
use reqwest::header::{ACCEPT, CONTENT_TYPE, HeaderMap, HeaderName, HeaderValue};
use reqwest::{StatusCode, Url};
use serde::{Deserialize, Serialize};
use serde_json::{Value, json};
use uuid::Uuid;

use crate::crypto::{SigV4Input, aws_uri_encode, sign_aws_sigv4};
use crate::types::GuardrailError;
use crate::vendor::eval_litellm::replace_only_contents;
use crate::vendor::http::{MAX_REQUEST_BYTES, read_json_response};
use crate::vendor::params::VendorConfig;
use crate::vendor::{
    Decision, Exchange, Span, VendorRequest, VendorSpec, VendorType, has_non_null, messages_json,
    pick, post_json_raw,
};

pub(crate) async fn dispatch_special(
    spec: &VendorSpec,
    x: &Exchange,
    r: &VendorRequest,
) -> Result<Decision, GuardrailError> {
    let c = &spec.config;
    match spec.info.kind {
        VendorType::Bedrock => eval_bedrock(x, c, r).await,
        VendorType::Presidio => eval_presidio(x, c, r).await,
        VendorType::Hiddenlayer => eval_hiddenlayer(x, c, r).await,
        VendorType::Conduct => eval_conduct(x, c, r).await,
        _ => Err(GuardrailError::VendorUnavailable),
    }
}

async fn eval_bedrock(
    x: &Exchange,
    c: &VendorConfig,
    r: &VendorRequest,
) -> Result<Decision, GuardrailError> {
    if x.credential.access_key_id.is_empty() || x.credential.secret_access_key.is_empty() {
        return Err(GuardrailError::VendorUnavailable);
    }
    let body = json!({
        "source": pick(r, "INPUT", "OUTPUT"),
        "content": [{"text": {"text": r.text}}]
    });
    let encoded = serde_json::to_vec(&body).map_err(|_| GuardrailError::VendorUnavailable)?;
    if encoded.len() > MAX_REQUEST_BYTES {
        return Err(GuardrailError::VendorUnavailable);
    }
    let endpoint = format!(
        "{}/guardrail/{}/version/{}/apply",
        x.endpoint.trim_end_matches('/'),
        aws_uri_encode(&c.guardrail),
        aws_uri_encode(&c.version)
    );
    let url = Url::parse(&endpoint).map_err(|_| GuardrailError::VendorUnavailable)?;
    let mut headers = HeaderMap::new();
    headers.insert(CONTENT_TYPE, HeaderValue::from_static("application/json"));
    headers.insert(ACCEPT, HeaderValue::from_static("application/json"));
    let session =
        (!x.credential.session_token.is_empty()).then_some(x.credential.session_token.as_str());
    sign_aws_sigv4(
        &mut headers,
        &SigV4Input {
            method: "POST",
            url: &url,
            payload: &encoded,
            access_key_id: &x.credential.access_key_id,
            secret_access_key: &x.credential.secret_access_key,
            session_token: session,
            region: &c.region,
            service: "bedrock",
            now: Utc::now(),
        },
    )
    .map_err(|()| GuardrailError::VendorUnavailable)?;
    let raw = post_json_raw(&x.client, &endpoint, &body, headers).await?;
    let val: Value = serde_json::from_slice(&raw).map_err(|_| GuardrailError::VendorUnavailable)?;
    match val.get("action").and_then(Value::as_str) {
        Some("NONE") => Ok(Decision::pass()),
        Some("GUARDRAIL_INTERVENED") => {
            let outputs = val.get("outputs").and_then(Value::as_array);
            let Some(out) = outputs.filter(|a| a.len() == 1 && !r.text.is_empty()) else {
                return Ok(Decision::flag_category("vendor.bedrock"));
            };
            let replacement = out[0].get("text").and_then(Value::as_str).unwrap_or("");
            Ok(Decision {
                categories: vec!["vendor.bedrock".to_owned()],
                spans: vec![Span {
                    start: 0,
                    end: r.text.len(),
                    replacement: replacement.to_owned(),
                }],
            })
        }
        _ => Err(GuardrailError::VendorUnavailable),
    }
}

#[derive(Serialize, Deserialize)]
struct PresidioEntity {
    entity_type: String,
    start: i64,
    end: i64,
    score: f64,
}

async fn eval_presidio(
    x: &Exchange,
    c: &VendorConfig,
    r: &VendorRequest,
) -> Result<Decision, GuardrailError> {
    let language = if c.language.is_empty() {
        "en"
    } else {
        c.language.as_str()
    };
    let raw = x
        .path("/analyze")
        .bearer(&json!({"text": r.text, "language": language}))
        .await?;
    if raw.iter().all(u8::is_ascii_whitespace)
        || raw
            .iter()
            .skip_while(|b| b.is_ascii_whitespace())
            .copied()
            .collect::<Vec<_>>()
            .starts_with(b"null")
    {
        return Err(GuardrailError::VendorUnavailable);
    }
    let entities: Vec<PresidioEntity> =
        serde_json::from_slice(&raw).map_err(|_| GuardrailError::VendorUnavailable)?;
    if entities.is_empty() {
        return Ok(Decision::pass());
    }
    let mut spans = Vec::with_capacity(entities.len());
    for entity in &entities {
        let Some(start) = char_byte_offset(&r.text, entity.start) else {
            return Err(GuardrailError::VendorUnavailable);
        };
        let Some(end) = char_byte_offset(&r.text, entity.end) else {
            return Err(GuardrailError::VendorUnavailable);
        };
        if end <= start
            || entity.entity_type.is_empty()
            || entity.score.is_nan()
            || !(0.0..=1.0).contains(&entity.score)
        {
            return Err(GuardrailError::VendorUnavailable);
        }
        spans.push(Span {
            start,
            end,
            replacement: "[REDACTED]".to_owned(),
        });
    }
    if c.anonymizer_endpoint.is_empty() {
        return Ok(Decision {
            categories: vec!["vendor.presidio".to_owned()],
            spans,
        });
    }
    let endpoint = format!("{}/anonymize", c.anonymizer_endpoint.trim_end_matches('/'));
    let anon_body = json!({
        "text": r.text,
        "analyzer_results": entities,
        "anonymizers": {"DEFAULT": {"type": "replace", "new_value": "[REDACTED]"}}
    });
    let anon_raw = x.at(endpoint).bearer(&anon_body).await?;
    let val: Value =
        serde_json::from_slice(&anon_raw).map_err(|_| GuardrailError::VendorUnavailable)?;
    let text = val
        .get("text")
        .and_then(Value::as_str)
        .ok_or(GuardrailError::VendorUnavailable)?;
    Ok(Decision {
        categories: vec!["vendor.presidio".to_owned()],
        spans: vec![Span {
            start: 0,
            end: r.text.len(),
            replacement: text.to_owned(),
        }],
    })
}

fn char_byte_offset(text: &str, index: i64) -> Option<usize> {
    let target = usize::try_from(index).ok()?;
    let mut offset = 0usize;
    let mut chars = text.chars();
    for _ in 0..target {
        let ch = chars.next()?;
        offset += ch.len_utf8();
    }
    Some(offset)
}

async fn eval_hiddenlayer(
    x: &Exchange,
    c: &VendorConfig,
    r: &VendorRequest,
) -> Result<Decision, GuardrailError> {
    let token = hiddenlayer_token(x, &c.auth_endpoint).await?;
    let side = pick(r, "input", "output");
    let body = json!({
        side: {"messages": messages_json(r)},
        "metadata": {"model": c.str_param("model"), "requester_id": "OLP"}
    });
    let mut headers = vec![
        ("Authorization", format!("Bearer {token}")),
        ("hl-runtime-edge-provider", "olp".to_owned()),
        ("hl-runtime-edge-provider-version", "1".to_owned()),
    ];
    let project_id = c.str_param("project_id");
    if !project_id.is_empty() {
        headers.push(("HL-Project-Id", project_id.to_owned()));
    }
    let raw = x.post_json(&body, &headers).await?;
    let val: Value = serde_json::from_slice(&raw).map_err(|_| GuardrailError::VendorUnavailable)?;
    match val.pointer("/evaluation/action").and_then(Value::as_str) {
        Some("Allow") => Ok(Decision::pass()),
        Some("Block") => Ok(Decision::flag_category("hiddenlayer.policy")),
        Some("Redact") => replace_only_contents(
            val.get("modified_data")
                .and_then(|m| m.get(side))
                .and_then(|s| s.get("messages")),
            r,
            "hiddenlayer.policy",
        ),
        _ => Err(GuardrailError::VendorUnavailable),
    }
}

async fn hiddenlayer_token(x: &Exchange, auth_endpoint: &str) -> Result<String, GuardrailError> {
    if auth_endpoint.is_empty() {
        return x.api_key().map(str::to_owned);
    }
    if x.credential.client_id.is_empty() || x.credential.client_secret.is_empty() {
        return Err(GuardrailError::VendorUnavailable);
    }
    let mut url = Url::parse(auth_endpoint).map_err(|_| GuardrailError::VendorUnavailable)?;
    url.set_query(Some("grant_type=client_credentials"));
    let req = x
        .client
        .reqwest_client()
        .post(url)
        .basic_auth(&x.credential.client_id, Some(&x.credential.client_secret))
        .header(ACCEPT, "application/json")
        .build()
        .map_err(|_| GuardrailError::VendorUnavailable)?;
    let resp = x
        .client
        .execute(req)
        .await
        .map_err(|_| GuardrailError::VendorUnavailable)?;
    if !resp.status().is_success() {
        return Err(GuardrailError::VendorUnavailable);
    }
    let raw = read_json_response(resp).await?;
    let val: Value = serde_json::from_slice(&raw).map_err(|_| GuardrailError::VendorUnavailable)?;
    let token = val
        .get("access_token")
        .and_then(Value::as_str)
        .filter(|t| !t.is_empty() && t.len() <= (64 << 10))
        .ok_or(GuardrailError::VendorUnavailable)?;
    Ok(token.to_owned())
}

async fn eval_conduct(
    x: &Exchange,
    c: &VendorConfig,
    r: &VendorRequest,
) -> Result<Decision, GuardrailError> {
    let id = Uuid::new_v4().to_string();
    let mut arguments = serde_json::Map::new();
    arguments.insert("prompt".to_owned(), json!(r.text));
    if !c.str_param("model").is_empty() {
        arguments.insert("model".to_owned(), json!(c.str_param("model")));
    }
    if !c.str_param("provider").is_empty() {
        arguments.insert("provider".to_owned(), json!(c.str_param("provider")));
    }
    let body = json!({
        "jsonrpc": "2.0",
        "id": id,
        "method": "tools/call",
        "params": {"name": "guard_check_prompt", "arguments": Value::Object(arguments)}
    });
    let (raw, status) = conduct_call(x, &body, c.str_param("workspace_id")).await?;
    if matches!(status, StatusCode::UNAUTHORIZED | StatusCode::FORBIDDEN) {
        return Ok(Decision::flag_category("conduct.identity_required"));
    }
    let val: Value = serde_json::from_slice(&raw).map_err(|_| GuardrailError::VendorUnavailable)?;
    if val.get("jsonrpc").and_then(Value::as_str) != Some("2.0")
        || val.get("id").and_then(Value::as_str) != Some(id.as_str())
    {
        return Err(GuardrailError::VendorUnavailable);
    }
    if has_non_null(val.get("error")) {
        if val
            .pointer("/error/data/identity_required")
            .and_then(Value::as_bool)
            == Some(true)
        {
            return Ok(Decision::flag_category("conduct.identity_required"));
        }
        return Err(GuardrailError::VendorUnavailable);
    }
    if val
        .pointer("/result/structuredContent/identity_required")
        .and_then(Value::as_bool)
        == Some(true)
    {
        return Ok(Decision::flag_category("conduct.identity_required"));
    }
    let Some(res) = val.get("result").and_then(Value::as_object) else {
        return Err(GuardrailError::VendorUnavailable);
    };
    if !status.is_success() || res.get("isError").and_then(Value::as_bool) == Some(true) {
        return Err(GuardrailError::VendorUnavailable);
    }
    let Some(parts) = res.get("content").and_then(Value::as_array) else {
        return Err(GuardrailError::VendorUnavailable);
    };
    for part in parts {
        if part.get("type").and_then(Value::as_str) != Some("text") {
            continue;
        }
        let text = part.get("text").and_then(Value::as_str).unwrap_or("");
        if let Some(decision) = conduct_verdict(text)? {
            return Ok(decision);
        }
    }
    Err(GuardrailError::VendorUnavailable)
}

fn conduct_verdict(raw: &str) -> Result<Option<Decision>, GuardrailError> {
    let mut text = raw.trim();
    if text.starts_with("[ws:") {
        let Some(end) = text.find(']') else {
            return Err(GuardrailError::VendorUnavailable);
        };
        if end < 5 {
            return Err(GuardrailError::VendorUnavailable);
        }
        text = text[end + 1..].trim();
    }
    if text.starts_with("BLOCKED")
        || text.starts_with("PENDING approval")
        || text.starts_with("advisory")
        || text.starts_with("WARNING")
    {
        Ok(Some(Decision::flag_category("conduct.policy")))
    } else if text == "ok" || text.starts_with("ok ") {
        Ok(Some(Decision::pass()))
    } else {
        Ok(None)
    }
}

async fn conduct_call(
    x: &Exchange,
    body: &Value,
    workspace: &str,
) -> Result<(Vec<u8>, StatusCode), GuardrailError> {
    let key = x.api_key()?;
    let encoded = serde_json::to_vec(body).map_err(|_| GuardrailError::VendorUnavailable)?;
    if encoded.len() > MAX_REQUEST_BYTES {
        return Err(GuardrailError::VendorUnavailable);
    }
    let url = Url::parse(&x.endpoint).map_err(|_| GuardrailError::VendorUnavailable)?;
    let mut headers = HeaderMap::new();
    headers.insert(CONTENT_TYPE, HeaderValue::from_static("application/json"));
    headers.insert(ACCEPT, HeaderValue::from_static("application/json"));
    headers.insert(
        HeaderName::from_static("authorization"),
        HeaderValue::from_str(&format!("Bearer {key}"))
            .map_err(|_| GuardrailError::VendorUnavailable)?,
    );
    headers.insert(
        HeaderName::from_static("x-claude-surface"),
        HeaderValue::from_static("olp"),
    );
    if !workspace.is_empty() {
        headers.insert(
            HeaderName::from_static("x-workspace-id"),
            HeaderValue::from_str(workspace).map_err(|_| GuardrailError::VendorUnavailable)?,
        );
    }
    let req = x
        .client
        .reqwest_client()
        .post(url)
        .headers(headers)
        .body(encoded)
        .build()
        .map_err(|_| GuardrailError::VendorUnavailable)?;
    let resp = x
        .client
        .execute(req)
        .await
        .map_err(|_| GuardrailError::VendorUnavailable)?;
    let status = resp.status();
    if matches!(status, StatusCode::UNAUTHORIZED | StatusCode::FORBIDDEN) {
        return Ok((Vec::new(), status));
    }
    let raw = read_json_response(resp).await?;
    Ok((raw, status))
}
