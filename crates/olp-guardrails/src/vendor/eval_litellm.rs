use serde_json::{Value, json};
use uuid::Uuid;

use crate::types::GuardrailError;
use crate::vendor::params::VendorConfig;
use crate::vendor::{
    Decision, Exchange, VendorRequest, VendorSpec, VendorType, compressed_text, direction,
    messages_json, pick, replace_text,
};

pub(crate) async fn dispatch_litellm(
    spec: &VendorSpec,
    x: &Exchange,
    r: &VendorRequest,
) -> Result<Decision, GuardrailError> {
    let c = &spec.config;
    let cat = spec.info.category;
    match spec.info.kind {
        VendorType::Aim => eval_litellm_hook(x, r, "aim", cat).await,
        VendorType::CatoNetworks => eval_litellm_hook(x, r, "cato", cat).await,
        VendorType::GenericGuardrailApi => eval_generic(x, r, cat).await,
        VendorType::Deepkeep => eval_deepkeep(x, c, r, cat).await,
        VendorType::QostodianNexus => eval_qostodian(x, c, r, cat).await,
        VendorType::NomaV2 => eval_noma_v2(x, c, r, cat).await,
        VendorType::Straiker => eval_straiker(x, c, r, cat).await,
        VendorType::Alice => eval_alice(x, r, cat).await,
        VendorType::Compresr => eval_compresr(x, c, r, cat).await,
        VendorType::Headroom => eval_headroom(x, c, r, cat).await,
        VendorType::GuardrailsAi => eval_guardrails_ai(x, r, cat).await,
        VendorType::VigilGuard => eval_vigil(x, r, cat).await,
        _ => Err(GuardrailError::VendorUnavailable),
    }
}

pub(crate) fn replace_only_contents(
    messages: Option<&Value>,
    r: &VendorRequest,
    cat: &str,
) -> Result<Decision, GuardrailError> {
    let items = messages
        .and_then(Value::as_array)
        .filter(|a| a.len() == 1)
        .ok_or(GuardrailError::VendorUnavailable)?;
    let text = items[0]
        .get("content")
        .and_then(Value::as_str)
        .ok_or(GuardrailError::VendorUnavailable)?;
    replace_text(r, text, cat)
}

pub(crate) fn replace_role_message(
    messages: Option<&Value>,
    r: &VendorRequest,
    cat: &str,
) -> Result<Decision, GuardrailError> {
    let items = messages
        .and_then(Value::as_array)
        .filter(|a| a.len() == 1)
        .ok_or(GuardrailError::VendorUnavailable)?;
    let role = items[0].get("role").and_then(Value::as_str);
    let content = items[0].get("content").and_then(Value::as_str);
    match (role, content) {
        (Some(got), Some(text)) if got == r.role.as_str() => replace_text(r, text, cat),
        _ => Err(GuardrailError::VendorUnavailable),
    }
}

fn parse_litellm_action_texts(
    raw: &[u8],
    r: &VendorRequest,
    cat: &str,
    allow_none_texts: bool,
) -> Result<Decision, GuardrailError> {
    let val: Value = serde_json::from_slice(raw).map_err(|_| GuardrailError::VendorUnavailable)?;
    let action = val
        .get("action")
        .and_then(Value::as_str)
        .ok_or(GuardrailError::VendorUnavailable)?;
    let texts = val.get("texts").filter(|v| !v.is_null());
    match action {
        "BLOCKED" => Ok(Decision::flag_category(cat)),
        "NONE" if !allow_none_texts => Ok(Decision::pass()),
        "NONE" => match texts {
            None => Ok(Decision::pass()),
            Some(arr) => {
                let items = arr.as_array().ok_or(GuardrailError::VendorUnavailable)?;
                if items.is_empty() {
                    return Ok(Decision::pass());
                }
                if items.len() != 1 {
                    return Err(GuardrailError::VendorUnavailable);
                }
                let text = items[0].as_str().ok_or(GuardrailError::VendorUnavailable)?;
                if text == r.text {
                    Ok(Decision::pass())
                } else {
                    replace_text(r, text, cat)
                }
            }
        },
        "GUARDRAIL_INTERVENED" => {
            let items = texts
                .and_then(Value::as_array)
                .filter(|a| a.len() == 1)
                .ok_or(GuardrailError::VendorUnavailable)?;
            let text = items[0].as_str().ok_or(GuardrailError::VendorUnavailable)?;
            replace_text(r, text, cat)
        }
        _ => Err(GuardrailError::VendorUnavailable),
    }
}

async fn eval_litellm_hook(
    x: &Exchange,
    r: &VendorRequest,
    name: &str,
    cat: &str,
) -> Result<Decision, GuardrailError> {
    let key = x.api_key()?;
    let hook_header = format!("x-{name}-litellm-hook");
    let raw = x
        .post_json(
            &json!({"messages": messages_json(r)}),
            &[
                ("Authorization", format!("Bearer {key}")),
                (&hook_header, pick(r, "pre_call", "post_call").to_owned()),
            ],
        )
        .await?;
    let val: Value = serde_json::from_slice(&raw).map_err(|_| GuardrailError::VendorUnavailable)?;
    let action = val
        .pointer("/required_action/action_type")
        .and_then(Value::as_str);
    let Some(action_str) = action else {
        if val
            .get("analysis_result")
            .and_then(Value::as_object)
            .is_some()
        {
            return Ok(Decision::pass());
        }
        return Err(GuardrailError::VendorUnavailable);
    };
    match action_str {
        "monitor_action" | "block_action" => Ok(Decision::flag_category(cat)),
        "anonymize_action" => {
            replace_only_contents(val.pointer("/redacted_chat/all_redacted_messages"), r, cat)
        }
        _ => Err(GuardrailError::VendorUnavailable),
    }
}

async fn eval_generic(
    x: &Exchange,
    r: &VendorRequest,
    cat: &str,
) -> Result<Decision, GuardrailError> {
    let body = json!({
        "texts": [r.text],
        "input_type": direction(r),
        "additional_provider_specific_params": {}
    });
    let raw = x.keyed(&body, "x-api-key", "").await?;
    parse_litellm_action_texts(&raw, r, cat, true)
}

async fn eval_deepkeep(
    x: &Exchange,
    c: &VendorConfig,
    r: &VendorRequest,
    cat: &str,
) -> Result<Decision, GuardrailError> {
    eval_litellm_texts(
        x,
        r,
        cat,
        json!({"firewall_id": c.str_param("firewall_id")}),
        &[],
    )
    .await
}

async fn eval_qostodian(
    x: &Exchange,
    c: &VendorConfig,
    r: &VendorRequest,
    cat: &str,
) -> Result<Decision, GuardrailError> {
    let mut headers = vec![(
        "x-qostodian-nexus-identifiers-trace",
        Uuid::new_v4().to_string(),
    )];
    for (param, header) in [
        ("source", "x-qostodian-nexus-identifiers-source"),
        ("container", "x-qostodian-nexus-identifiers-container"),
        ("identity", "x-qostodian-nexus-identifiers-identity"),
    ] {
        let val = c.str_param(param);
        if !val.is_empty() {
            headers.push((header, val.to_owned()));
        }
    }
    eval_litellm_texts(x, r, cat, json!({}), &headers).await
}

async fn eval_litellm_texts(
    x: &Exchange,
    r: &VendorRequest,
    cat: &str,
    params: Value,
    extra: &[(&str, String)],
) -> Result<Decision, GuardrailError> {
    let body = json!({
        "texts": [r.text],
        "input_type": direction(r),
        "request_data": {},
        "litellm_call_id": Value::Null,
        "litellm_trace_id": Value::Null,
        "litellm_version": "1.105.0",
        "images": Value::Null,
        "tools": Value::Null,
        "structured_messages": Value::Null,
        "tool_calls": Value::Null,
        "model": Value::Null,
        "additional_provider_specific_params": params
    });
    let key = x.api_key()?;
    let mut headers = Vec::with_capacity(1 + extra.len());
    headers.push(("X-API-Key", key.to_owned()));
    headers.extend(extra.iter().cloned());
    let raw = x.post_json(&body, &headers).await?;
    parse_litellm_action_texts(&raw, r, cat, true)
}

async fn eval_noma_v2(
    x: &Exchange,
    c: &VendorConfig,
    r: &VendorRequest,
    cat: &str,
) -> Result<Decision, GuardrailError> {
    let mut body = json!({
        "inputs": {"texts": [r.text]},
        "request_data": {},
        "input_type": direction(r),
        "monitor_mode": false
    });
    if let Some(obj) = body.as_object_mut() {
        if !c.str_param("application_id").is_empty() {
            obj.insert(
                "application_id".to_owned(),
                json!(c.str_param("application_id")),
            );
        }
        if !c.str_param("gateway_name").is_empty() {
            obj.insert(
                "gateway_name".to_owned(),
                json!(c.str_param("gateway_name")),
            );
        }
    }
    let raw = x.bearer(&body).await?;
    parse_litellm_action_texts(&raw, r, cat, false)
}

async fn eval_straiker(
    x: &Exchange,
    c: &VendorConfig,
    r: &VendorRequest,
    cat: &str,
) -> Result<Decision, GuardrailError> {
    let texts = json!({"texts": [r.text], "images": []});
    let source = match c.str_param("source") {
        "" => "olp",
        other => other,
    };
    let mut body = json!({
        "schema_version": "1",
        "event": {"type": pick(r, "pre_call", "post_call"), "id": Uuid::new_v4().to_string()},
        "request": texts,
        "context": {"call_surface": "completion"},
        "identity": {},
        "application": {"source": source}
    });
    if r.output
        && let Some(obj) = body.as_object_mut()
    {
        obj.insert("response".to_owned(), obj["request"].clone());
        obj.insert("request".to_owned(), json!({"texts": []}));
    }
    let key = x.api_key()?;
    let raw = x
        .post_json(
            &body,
            &[
                ("Authorization", format!("Bearer {key}")),
                ("X-Straiker-Webhook-Format", "litellm".to_owned()),
            ],
        )
        .await?;
    parse_litellm_action_texts(&raw, r, cat, false)
}

async fn eval_alice(
    x: &Exchange,
    r: &VendorRequest,
    cat: &str,
) -> Result<Decision, GuardrailError> {
    let body = json!({
        "input_type": direction(r),
        "inputs": {"texts": [r.text]},
        "request_data": {}
    });
    let raw = x.keyed(&body, "af-api-key", "").await?;
    let val: Value = serde_json::from_slice(&raw).map_err(|_| GuardrailError::VendorUnavailable)?;
    match val.get("verdict").and_then(Value::as_str) {
        Some("ALLOW") => Ok(Decision::pass()),
        Some("DETECT" | "BLOCK") => Ok(Decision::flag_category(cat)),
        Some("MASK") => {
            let rep = val
                .get("replacements")
                .and_then(Value::as_array)
                .filter(|a| a.len() == 1)
                .ok_or(GuardrailError::VendorUnavailable)?;
            if rep[0].get("index").and_then(Value::as_i64) != Some(0) {
                return Err(GuardrailError::VendorUnavailable);
            }
            let text = rep[0]
                .get("text")
                .and_then(Value::as_str)
                .ok_or(GuardrailError::VendorUnavailable)?;
            replace_text(r, text, cat)
        }
        _ => Err(GuardrailError::VendorUnavailable),
    }
}

async fn eval_compresr(
    x: &Exchange,
    c: &VendorConfig,
    r: &VendorRequest,
    cat: &str,
) -> Result<Decision, GuardrailError> {
    let ratio = match c.f64_param("target_compression_ratio") {
        Some(v) if v != 0.0 => v,
        _ => 0.5,
    };
    let model = match c.str_param("compression_model_name") {
        "" => "latte_v2",
        other => other,
    };
    let body = json!({
        "context": r.text,
        "query": c.str_param("query"),
        "compression_model_name": model,
        "target_compression_ratio": ratio,
        "coarse": c.bool_param("coarse"),
        "dynamic": c.bool_param("dynamic"),
        "source": "integration:olp"
    });
    let raw = x.keyed(&body, "X-API-Key", "").await?;
    let val: Value = serde_json::from_slice(&raw).map_err(|_| GuardrailError::VendorUnavailable)?;
    let text = val
        .pointer("/data/compressed_context")
        .and_then(Value::as_str);
    compressed_text(r, text, cat)
}

async fn eval_headroom(
    x: &Exchange,
    c: &VendorConfig,
    r: &VendorRequest,
    cat: &str,
) -> Result<Decision, GuardrailError> {
    let mut body = json!({"messages": messages_json(r)});
    let model = c.str_param("model");
    if !model.is_empty()
        && let Some(obj) = body.as_object_mut()
    {
        obj.insert("model".to_owned(), json!(model));
    }
    let raw = x.bearer(&body).await?;
    let val: Value = serde_json::from_slice(&raw).map_err(|_| GuardrailError::VendorUnavailable)?;
    let messages = val
        .get("messages")
        .and_then(Value::as_array)
        .filter(|a| a.len() == 1)
        .ok_or(GuardrailError::VendorUnavailable)?;
    if messages[0].get("role").and_then(Value::as_str) != Some(r.role.as_str()) {
        return Err(GuardrailError::VendorUnavailable);
    }
    compressed_text(r, messages[0].get("content").and_then(Value::as_str), cat)
}

async fn eval_guardrails_ai(
    x: &Exchange,
    r: &VendorRequest,
    cat: &str,
) -> Result<Decision, GuardrailError> {
    let raw = x.bearer(&json!({"llmOutput": r.text})).await?;
    let val: Value = serde_json::from_slice(&raw).map_err(|_| GuardrailError::VendorUnavailable)?;
    let passed = val
        .get("validationPassed")
        .and_then(Value::as_bool)
        .ok_or(GuardrailError::VendorUnavailable)?;
    if !passed {
        return Ok(Decision::flag_category(cat));
    }
    match val.get("validatedOutput").and_then(Value::as_str) {
        Some(output) if output != r.text => replace_text(r, output, cat),
        _ => Ok(Decision::pass()),
    }
}

async fn eval_vigil(
    x: &Exchange,
    r: &VendorRequest,
    cat: &str,
) -> Result<Decision, GuardrailError> {
    let body = json!({
        "text": r.text,
        "source": pick(r, "user_input", "model_output"),
        "mode": "full",
        "metadata": {}
    });
    let raw = x.bearer(&body).await?;
    let val: Value = serde_json::from_slice(&raw).map_err(|_| GuardrailError::VendorUnavailable)?;
    match val.get("decision").and_then(Value::as_str) {
        Some("ALLOWED") => Ok(Decision::pass()),
        Some("BLOCKED") => Ok(Decision::flag_category(cat)),
        Some("SANITIZED") => {
            let text = val
                .get("sanitizedText")
                .and_then(Value::as_str)
                .or_else(|| val.get("outputText").and_then(Value::as_str))
                .ok_or(GuardrailError::VendorUnavailable)?;
            replace_text(r, text, cat)
        }
        _ => Err(GuardrailError::VendorUnavailable),
    }
}
