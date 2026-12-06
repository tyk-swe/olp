use chrono::Utc;
use serde_json::{Value, json};
use uuid::Uuid;

use crate::crypto::aws_uri_encode;
use crate::types::GuardrailError;
use crate::vendor::params::VendorConfig;
use crate::vendor::{
    Decision, Exchange, VendorRequest, VendorSpec, VendorType, direction, eval_litellm,
    eval_masking, eval_scoring, eval_special, message_json, messages_json, pick,
};

const XECGUARD_DEFAULTS: &[&str] = &[
    "Default_Policy_SystemPromptEnforcement",
    "Default_Policy_HarmfulContentProtection",
    "Default_Policy_GeneralPromptAttackProtection",
];

pub(crate) async fn dispatch(
    spec: &VendorSpec,
    x: &Exchange,
    r: &VendorRequest,
) -> Result<Decision, GuardrailError> {
    let c = &spec.config;
    let cat = spec.info.category;
    match spec.info.kind {
        VendorType::Aporia => eval_aporia(x, r, cat).await,
        VendorType::DynamoAi => eval_dynamo(x, c, r, cat).await,
        VendorType::ZscalerAiGuard => eval_zscaler(x, c, r, cat).await,
        VendorType::Xecguard => eval_xecguard(x, c, r, cat).await,
        VendorType::RepelloAi => eval_repello(x, c, r, cat).await,
        VendorType::ModelArmor => eval_model_armor(x, c, r, cat).await,
        VendorType::Lakera => eval_lakera(x, r, cat).await,
        VendorType::OpenAiModeration => eval_openai_moderation(x, c, r, cat).await,
        VendorType::Onyx => eval_onyx(x, r, cat).await,
        VendorType::Singulr => eval_singulr(x, c, r, cat).await,
        VendorType::Akto => eval_akto(x, c, r, cat).await,
        VendorType::LakeraV1
        | VendorType::Grayswan
        | VendorType::Javelin
        | VendorType::EnkryptAi
        | VendorType::IbmGuardrails
        | VendorType::Qualifire
        | VendorType::Rubrik
        | VendorType::MicrosoftPurview
        | VendorType::AzurePromptShields
        | VendorType::AzureContentSafety => eval_scoring::dispatch_scoring(spec, x, r).await,
        VendorType::Bedrock
        | VendorType::Presidio
        | VendorType::Hiddenlayer
        | VendorType::Conduct => eval_special::dispatch_special(spec, x, r).await,
        VendorType::Aim
        | VendorType::CatoNetworks
        | VendorType::GenericGuardrailApi
        | VendorType::Deepkeep
        | VendorType::QostodianNexus
        | VendorType::NomaV2
        | VendorType::Straiker
        | VendorType::Alice
        | VendorType::Compresr
        | VendorType::Headroom
        | VendorType::GuardrailsAi
        | VendorType::VigilGuard => eval_litellm::dispatch_litellm(spec, x, r).await,
        _ => eval_masking::dispatch_masking(spec, x, r).await,
    }
}

fn parse_action_field(
    raw: &[u8],
    field: &str,
    allow: &[&str],
    flag: &[&str],
    category: &str,
) -> Result<Decision, GuardrailError> {
    let val: Value = serde_json::from_slice(raw).map_err(|_| GuardrailError::VendorUnavailable)?;
    let action = val
        .get(field)
        .and_then(Value::as_str)
        .ok_or(GuardrailError::VendorUnavailable)?;
    if allow.contains(&action) {
        Ok(Decision::pass())
    } else if flag.contains(&action) {
        Ok(Decision::flag_category(category))
    } else {
        Err(GuardrailError::VendorUnavailable)
    }
}

fn parse_bool_pointer(
    raw: &[u8],
    pointer: &str,
    invert: bool,
    category: &str,
) -> Result<Decision, GuardrailError> {
    let val: Value = serde_json::from_slice(raw).map_err(|_| GuardrailError::VendorUnavailable)?;
    let flag = val
        .pointer(pointer)
        .and_then(Value::as_bool)
        .ok_or(GuardrailError::VendorUnavailable)?;
    Ok(Decision::flag_if(
        if invert { !flag } else { flag },
        category,
    ))
}

async fn eval_aporia(
    x: &Exchange,
    r: &VendorRequest,
    cat: &str,
) -> Result<Decision, GuardrailError> {
    let body = if r.output {
        json!({"response": r.text, "validation_target": "response"})
    } else {
        json!({"messages": messages_json(r), "validation_target": "prompt"})
    };
    let raw = x.keyed(&body, "X-APORIA-API-KEY", "").await?;
    parse_action_field(&raw, "action", &["passthrough"], &["block"], cat)
}

async fn eval_dynamo(
    x: &Exchange,
    c: &VendorConfig,
    r: &VendorRequest,
    cat: &str,
) -> Result<Decision, GuardrailError> {
    let mut body = json!({"messages": messages_json(r)});
    if let Some(obj) = body.as_object_mut() {
        let model_id = c.str_param("model_id");
        if !model_id.is_empty() {
            obj.insert("modelId".to_owned(), json!(model_id));
        }
        let policy_ids = c.str_list_param("policy_ids");
        if !policy_ids.is_empty() {
            obj.insert("policyIds".to_owned(), json!(policy_ids));
        }
    }
    let raw = x.bearer(&body).await?;
    parse_action_field(&raw, "finalAction", &["NONE"], &["BLOCK", "WARN"], cat)
}

async fn eval_zscaler(
    x: &Exchange,
    c: &VendorConfig,
    r: &VendorRequest,
    cat: &str,
) -> Result<Decision, GuardrailError> {
    let mut body = json!({"direction": pick(r, "IN", "OUT"), "content": r.text});
    let policy_id = c.i64_param("policy_id");
    if policy_id > 0
        && let Some(obj) = body.as_object_mut()
    {
        obj.insert("policyId".to_owned(), json!(policy_id));
    }
    let raw = x.bearer(&body).await?;
    let val: Value = serde_json::from_slice(&raw).map_err(|_| GuardrailError::VendorUnavailable)?;
    if val.get("statusCode").and_then(Value::as_i64) != Some(200) {
        return Err(GuardrailError::VendorUnavailable);
    }
    parse_action_field(&raw, "action", &["ALLOW"], &["DETECT", "BLOCK"], cat)
}

async fn eval_xecguard(
    x: &Exchange,
    c: &VendorConfig,
    r: &VendorRequest,
    cat: &str,
) -> Result<Decision, GuardrailError> {
    let configured = c.str_list_param("policy_names");
    let policies: Vec<String> = if configured.is_empty() {
        XECGUARD_DEFAULTS.iter().map(|s| (*s).to_owned()).collect()
    } else {
        configured
    };
    let model = match c.str_param("model") {
        "" => "xecguard_v2",
        other => other,
    };
    let body = json!({
        "model": model,
        "scan_type": pick(r, "input", "response"),
        "messages": messages_json(r),
        "policy_names": policies
    });
    let raw = x.bearer(&body).await?;
    parse_action_field(&raw, "decision", &["SAFE"], &["UNSAFE"], cat)
}

async fn eval_repello(
    x: &Exchange,
    c: &VendorConfig,
    r: &VendorRequest,
    cat: &str,
) -> Result<Decision, GuardrailError> {
    let key = pick(r, "prompt", "response");
    let body = json!({"asset_id": c.str_param("asset_id"), "scan_data": {key: r.text}});
    let raw = x.keyed(&body, "X-API-Key", "").await?;
    parse_action_field(&raw, "verdict", &["passed"], &["blocked", "flagged"], cat)
}

async fn eval_model_armor(
    x: &Exchange,
    c: &VendorConfig,
    r: &VendorRequest,
    cat: &str,
) -> Result<Decision, GuardrailError> {
    let field = pick(r, "userPromptData", "modelResponseData");
    let suffix = format!(
        "/v1/{}:{}",
        c.template,
        pick(r, "sanitizeUserPrompt", "sanitizeModelResponse")
    );
    let raw = x
        .path(&suffix)
        .bearer(&json!({field: {"text": r.text}}))
        .await?;
    let val: Value = serde_json::from_slice(&raw).map_err(|_| GuardrailError::VendorUnavailable)?;
    let Some(res) = val.get("sanitizationResult").and_then(Value::as_object) else {
        return Err(GuardrailError::VendorUnavailable);
    };
    let invocation = res
        .get("invocationResult")
        .and_then(Value::as_str)
        .unwrap_or("");
    if !invocation.is_empty() && invocation != "SUCCESS" {
        return Err(GuardrailError::VendorUnavailable);
    }
    match res.get("filterMatchState").and_then(Value::as_str) {
        Some("MATCH_FOUND") => Ok(Decision::flag_category(cat)),
        Some("NO_MATCH_FOUND") => Ok(Decision::pass()),
        _ => Err(GuardrailError::VendorUnavailable),
    }
}

async fn eval_lakera(
    x: &Exchange,
    r: &VendorRequest,
    cat: &str,
) -> Result<Decision, GuardrailError> {
    let raw = x
        .path("/v2/guard")
        .bearer(&json!({"messages": messages_json(r)}))
        .await?;
    parse_bool_pointer(&raw, "/flagged", false, cat)
}

async fn eval_openai_moderation(
    x: &Exchange,
    c: &VendorConfig,
    r: &VendorRequest,
    cat: &str,
) -> Result<Decision, GuardrailError> {
    let mut body = json!({"input": r.text});
    let model = c.str_param("model");
    if !model.is_empty()
        && let Some(obj) = body.as_object_mut()
    {
        obj.insert("model".to_owned(), json!(model));
    }
    let raw = x.bearer(&body).await?;
    let val: Value = serde_json::from_slice(&raw).map_err(|_| GuardrailError::VendorUnavailable)?;
    let results = val
        .get("results")
        .and_then(Value::as_array)
        .filter(|arr| arr.len() == 1)
        .ok_or(GuardrailError::VendorUnavailable)?;
    let flagged = results[0]
        .get("flagged")
        .and_then(Value::as_bool)
        .ok_or(GuardrailError::VendorUnavailable)?;
    Ok(Decision::flag_if(flagged, cat))
}

async fn eval_onyx(x: &Exchange, r: &VendorRequest, cat: &str) -> Result<Decision, GuardrailError> {
    let key = x.api_key()?;
    let payload = if r.output {
        json!({
            "object": "chat.completion",
            "choices": [{"index": 0, "message": {"role": "assistant", "content": r.text}, "finish_reason": "stop"}]
        })
    } else {
        json!({"messages": messages_json(r)})
    };
    let body = json!({
        "payload": payload,
        "input_type": direction(r),
        "conversation_id": Uuid::new_v4().to_string()
    });
    let suffix = format!("/guard/evaluate/v1/{}/litellm", aws_uri_encode(key));
    let raw = x.path(&suffix).post_json(&body, &[]).await?;
    parse_bool_pointer(&raw, "/allowed", true, cat)
}

async fn eval_singulr(
    x: &Exchange,
    c: &VendorConfig,
    r: &VendorRequest,
    cat: &str,
) -> Result<Decision, GuardrailError> {
    let body = if r.output {
        json!({"guardrail_scope": direction(r), "response": message_json(r)})
    } else {
        json!({"guardrail_scope": direction(r), "messages": messages_json(r)})
    };
    let key = x.api_key()?;
    let mut headers = vec![("X-Singulr-Gateway-Token", key.to_owned())];
    let app = c.str_param("application_id");
    if !app.is_empty() {
        headers.push(("X-Singulr-Enforcement-Entity-Id", app.to_owned()));
    }
    let gid = c.str_param("guardrail_id");
    if !gid.is_empty() {
        headers.push(("X-Singulr-Guardrail-Id", gid.to_owned()));
    }
    let raw = x.post_json(&body, &headers).await?;
    parse_bool_pointer(&raw, "/should_block", false, cat)
}

async fn eval_akto(
    x: &Exchange,
    c: &VendorConfig,
    r: &VendorRequest,
    cat: &str,
) -> Result<Decision, GuardrailError> {
    let inner_req = if r.output {
        "{}".to_owned()
    } else {
        let inner = serde_json::to_string(&json!({"messages": messages_json(r)}))
            .map_err(|_| GuardrailError::VendorUnavailable)?;
        serde_json::to_string(&json!({"body": inner}))
            .map_err(|_| GuardrailError::VendorUnavailable)?
    };
    let inner_resp = if r.output {
        let inner = serde_json::to_string(&json!({"choices": [{"message": message_json(r)}]}))
            .map_err(|_| GuardrailError::VendorUnavailable)?;
        serde_json::to_string(&json!({"body": inner}))
            .map_err(|_| GuardrailError::VendorUnavailable)?
    } else {
        "{}".to_owned()
    };
    let body = json!({
        "path": "/v1/chat/completions",
        "requestHeaders": r#"{"content-type":"application/json"}"#,
        "responseHeaders": r#"{"content-type":"application/json"}"#,
        "method": "POST",
        "requestPayload": inner_req,
        "responsePayload": inner_resp,
        "ip": "",
        "destIp": "127.0.0.1",
        "time": Utc::now().timestamp_millis().to_string(),
        "statusCode": "200",
        "type": "HTTP/1.1",
        "status": "200",
        "akto_account_id": c.str_param("account_id"),
        "akto_vxlan_id": c.str_param("vxlan_id"),
        "is_pending": "false",
        "source": "MIRRORING",
        "direction": Value::Null,
        "process_id": Value::Null,
        "socket_id": Value::Null,
        "daemonset_id": Value::Null,
        "enabled_graph": Value::Null,
        "tag": "{}",
        "metadata": "{}",
        "contextSource": "AGENTIC"
    });
    let endpoint = format!("{}?akto_connector=litellm&guardrails=true", x.endpoint);
    let raw = x.at(endpoint).keyed(&body, "Authorization", "").await?;
    parse_bool_pointer(&raw, "/data/guardrailsResult/Allowed", true, cat)
}
