use serde_json::{Value, json};
use uuid::Uuid;

use crate::types::GuardrailError;
use crate::vendor::eval_litellm::{replace_only_contents, replace_role_message};
use crate::vendor::params::VendorConfig;
use crate::vendor::{
    Decision, Exchange, VendorRequest, VendorSpec, VendorType, allow_block, has_non_null,
    message_json, messages_json, pick, replace_text,
};

pub(crate) async fn dispatch_masking(
    spec: &VendorSpec,
    x: &Exchange,
    r: &VendorRequest,
) -> Result<Decision, GuardrailError> {
    let c = &spec.config;
    let cat = spec.info.category;
    match spec.info.kind {
        VendorType::PanwPrismaAirs => eval_panw(x, c, r, cat).await,
        VendorType::CiscoAiDefense => eval_cisco(x, c, r, cat).await,
        VendorType::Ovalix => eval_ovalix(x, c, r, cat).await,
        VendorType::PromptGuard => eval_promptguard(x, r, cat).await,
        VendorType::PromptSecurity => eval_prompt_security(x, c, r, cat).await,
        VendorType::Pangea => eval_pangea(x, c, r, cat).await,
        VendorType::CrowdstrikeAidr => eval_crowdstrike(x, c, r, cat).await,
        VendorType::Lasso => eval_lasso(x, c, r, cat).await,
        VendorType::Pillar => eval_pillar(x, c, r, cat).await,
        VendorType::Noma => eval_noma_v1(x, c, r, cat).await,
        _ => Err(GuardrailError::VendorUnavailable),
    }
}

async fn eval_panw(
    x: &Exchange,
    c: &VendorConfig,
    r: &VendorRequest,
    cat: &str,
) -> Result<Decision, GuardrailError> {
    let key = pick(r, "prompt", "response");
    let mut body = json!({"contents": [{key: r.text}], "metadata": {"is_response": r.output}});
    let mut profile = serde_json::Map::new();
    if !c.str_param("profile_id").is_empty() {
        profile.insert("profile_id".to_owned(), json!(c.str_param("profile_id")));
    }
    if !c.str_param("profile_name").is_empty() {
        profile.insert(
            "profile_name".to_owned(),
            json!(c.str_param("profile_name")),
        );
    }
    if !profile.is_empty()
        && let Some(obj) = body.as_object_mut()
    {
        obj.insert("ai_profile".to_owned(), Value::Object(profile));
    }
    let raw = x.keyed(&body, "x-pan-token", "").await?;
    let val: Value = serde_json::from_slice(&raw).map_err(|_| GuardrailError::VendorUnavailable)?;
    if has_non_null(val.get("error")) {
        return Err(GuardrailError::VendorUnavailable);
    }
    let decision = allow_block(val.get("action").and_then(Value::as_str).unwrap_or(""), cat)?;
    let masked_key = if r.output {
        "response_masked_data"
    } else {
        "prompt_masked_data"
    };
    let Some(masked) = val.get(masked_key).filter(|v| !v.is_null()) else {
        return Ok(decision);
    };
    let data = masked
        .get("data")
        .and_then(Value::as_str)
        .ok_or(GuardrailError::VendorUnavailable)?;
    if data == r.text {
        return Ok(decision);
    }
    replace_text(r, data, cat)
}

async fn eval_cisco(
    x: &Exchange,
    c: &VendorConfig,
    r: &VendorRequest,
    cat: &str,
) -> Result<Decision, GuardrailError> {
    let config_obj: serde_json::Map<String, Value> = c
        .params
        .iter()
        .map(|(k, v)| (k.clone(), v.clone()))
        .collect();
    let body =
        json!({"messages": messages_json(r), "metadata": {}, "config": Value::Object(config_obj)});
    let raw = x.keyed(&body, "X-Cisco-AI-Defense-API-Key", "").await?;
    let val: Value = serde_json::from_slice(&raw).map_err(|_| GuardrailError::VendorUnavailable)?;
    if has_non_null(val.get("error")) {
        return Err(GuardrailError::VendorUnavailable);
    }
    let action = val
        .get("action")
        .and_then(Value::as_str)
        .unwrap_or("")
        .trim()
        .to_ascii_lowercase();
    match action.as_str() {
        "deny" | "denied" | "block" | "blocked" | "reject" | "rejected" | "unsafe"
        | "malicious" => Ok(Decision::flag_category(cat)),
        "allow" | "allowed" | "safe" | "ok" => Ok(Decision::pass()),
        "redact" | "redacted" | "sanitize" | "sanitized" | "mask" => {
            let text = val
                .get("sanitized_text")
                .and_then(Value::as_str)
                .or_else(|| val.get("sanitizedText").and_then(Value::as_str))
                .ok_or(GuardrailError::VendorUnavailable)?;
            replace_text(r, text, cat)
        }
        "" => {
            let safe = val
                .get("is_safe")
                .and_then(Value::as_bool)
                .ok_or(GuardrailError::VendorUnavailable)?;
            Ok(Decision::flag_if(!safe, cat))
        }
        _ => Err(GuardrailError::VendorUnavailable),
    }
}

async fn eval_ovalix(
    x: &Exchange,
    c: &VendorConfig,
    r: &VendorRequest,
    cat: &str,
) -> Result<Decision, GuardrailError> {
    let body = json!({
        "application_id": c.str_param("application_id"),
        "checkpoint_id": c.str_param("checkpoint_id"),
        "actor": c.str_param("actor"),
        "session_id": Uuid::new_v4().to_string(),
        "data_type": "TEXT",
        "data": {"content": r.text}
    });
    let raw = x.bearer(&body).await?;
    let val: Value = serde_json::from_slice(&raw).map_err(|_| GuardrailError::VendorUnavailable)?;
    let action = val.get("action_type").and_then(Value::as_str).unwrap_or("");
    let modified = val
        .pointer("/modified_data/content")
        .and_then(Value::as_str);
    match action {
        "block" => Ok(Decision::flag_category(cat)),
        "anonymize" => match modified {
            Some(text) => replace_text(r, text, cat),
            None => Err(GuardrailError::VendorUnavailable),
        },
        "allow" => match modified {
            Some(text) if text != r.text => replace_text(r, text, cat),
            _ => Ok(Decision::pass()),
        },
        _ => Err(GuardrailError::VendorUnavailable),
    }
}

async fn eval_promptguard(
    x: &Exchange,
    r: &VendorRequest,
    cat: &str,
) -> Result<Decision, GuardrailError> {
    let body = json!({"messages": messages_json(r), "direction": pick(r, "input", "output")});
    let raw = x.keyed(&body, "X-API-Key", "").await?;
    let val: Value = serde_json::from_slice(&raw).map_err(|_| GuardrailError::VendorUnavailable)?;
    let decision = val.get("decision").and_then(Value::as_str).unwrap_or("");
    if decision == "redact" {
        return replace_role_message(val.get("redacted_messages"), r, cat);
    }
    allow_block(decision, cat)
}

async fn eval_prompt_security(
    x: &Exchange,
    c: &VendorConfig,
    r: &VendorRequest,
    cat: &str,
) -> Result<Decision, GuardrailError> {
    let body = if r.output {
        json!({"user": c.str_param("user"), "system_prompt": c.str_param("system_prompt"), "response": r.text})
    } else {
        json!({"user": c.str_param("user"), "system_prompt": c.str_param("system_prompt"), "messages": messages_json(r)})
    };
    let raw = x.keyed(&body, "APP-ID", "").await?;
    let val: Value = serde_json::from_slice(&raw).map_err(|_| GuardrailError::VendorUnavailable)?;
    let side = if r.output { "response" } else { "prompt" };
    let res = val
        .get("result")
        .and_then(|v| v.get(side))
        .and_then(Value::as_object)
        .ok_or(GuardrailError::VendorUnavailable)?;
    let action = res.get("action").and_then(Value::as_str).unwrap_or("");
    if action != "modify" {
        return allow_block(action, cat);
    }
    if !r.output {
        return replace_role_message(res.get("modified_messages"), r, cat);
    }
    let text = res
        .get("modified_text")
        .and_then(Value::as_str)
        .ok_or(GuardrailError::VendorUnavailable)?;
    replace_text(r, text, cat)
}

async fn eval_pangea(
    x: &Exchange,
    c: &VendorConfig,
    r: &VendorRequest,
    cat: &str,
) -> Result<Decision, GuardrailError> {
    let input = if r.output {
        json!({"messages": [], "choices": [{"index": 0, "message": message_json(r)}]})
    } else {
        json!({"messages": messages_json(r)})
    };
    let mut body =
        json!({"debug": false, "input": input, "event_type": pick(r, "input", "output")});
    let recipe = pick(r, c.str_param("input_recipe"), c.str_param("output_recipe"));
    if !recipe.is_empty()
        && let Some(obj) = body.as_object_mut()
    {
        obj.insert("recipe".to_owned(), json!(recipe));
    }
    let raw = x.bearer(&body).await?;
    let val: Value = serde_json::from_slice(&raw).map_err(|_| GuardrailError::VendorUnavailable)?;
    let status = val.get("status").and_then(Value::as_str).unwrap_or("");
    if !status.is_empty() && status != "Success" {
        return Err(GuardrailError::VendorUnavailable);
    }
    let res = val
        .get("result")
        .and_then(Value::as_object)
        .ok_or(GuardrailError::VendorUnavailable)?;
    let blocked = res
        .get("blocked")
        .and_then(Value::as_bool)
        .ok_or(GuardrailError::VendorUnavailable)?;
    if blocked {
        return Ok(Decision::flag_category(cat));
    }
    if res.get("transformed").and_then(Value::as_bool) != Some(true) {
        return Ok(Decision::pass());
    }
    if !r.output {
        return replace_only_contents(res.get("output").and_then(|o| o.get("messages")), r, cat);
    }
    let choices = res
        .get("output")
        .and_then(|o| o.get("choices"))
        .and_then(Value::as_array)
        .filter(|a| a.len() == 1)
        .ok_or(GuardrailError::VendorUnavailable)?;
    let text = choices[0]
        .pointer("/message/content")
        .and_then(Value::as_str)
        .ok_or(GuardrailError::VendorUnavailable)?;
    replace_text(r, text, cat)
}

async fn eval_crowdstrike(
    x: &Exchange,
    c: &VendorConfig,
    r: &VendorRequest,
    cat: &str,
) -> Result<Decision, GuardrailError> {
    let mut body = json!({
        "guard_input": {"messages": messages_json(r), "tools": []},
        "event_type": pick(r, "input", "output")
    });
    let model = c.str_param("model");
    if !model.is_empty()
        && let Some(obj) = body.as_object_mut()
    {
        obj.insert("model".to_owned(), json!(model));
    }
    let raw = x.bearer(&body).await?;
    let val: Value = serde_json::from_slice(&raw).map_err(|_| GuardrailError::VendorUnavailable)?;
    let res = val
        .get("result")
        .and_then(Value::as_object)
        .ok_or(GuardrailError::VendorUnavailable)?;
    let blocked = res
        .get("blocked")
        .and_then(Value::as_bool)
        .ok_or(GuardrailError::VendorUnavailable)?;
    if blocked {
        return Ok(Decision::flag_category(cat));
    }
    if res.get("transformed").and_then(Value::as_bool) != Some(true) {
        return Ok(Decision::pass());
    }
    replace_only_contents(
        res.get("guard_output").and_then(|o| o.get("messages")),
        r,
        cat,
    )
}

async fn eval_lasso(
    x: &Exchange,
    c: &VendorConfig,
    r: &VendorRequest,
    cat: &str,
) -> Result<Decision, GuardrailError> {
    let session = Uuid::new_v4().to_string();
    let user_id = c.str_param("user_id");
    let mut body = json!({
        "messages": messages_json(r),
        "messageType": pick(r, "PROMPT", "COMPLETION"),
        "source": {"type": "olp"},
        "sessionId": session
    });
    if !user_id.is_empty()
        && let Some(obj) = body.as_object_mut()
    {
        obj.insert("userId".to_owned(), json!(user_id));
    }
    let key = x.api_key()?;
    let mut headers = vec![
        ("lasso-api-key", key.to_owned()),
        ("lasso-conversation-id", session),
    ];
    if !user_id.is_empty() {
        headers.push(("lasso-user-id", user_id.to_owned()));
    }
    let raw = x.post_json(&body, &headers).await?;
    let val: Value = serde_json::from_slice(&raw).map_err(|_| GuardrailError::VendorUnavailable)?;
    let violations = val
        .get("violations_detected")
        .and_then(Value::as_bool)
        .ok_or(GuardrailError::VendorUnavailable)?;
    if !violations {
        return Ok(Decision::pass());
    }
    let findings = val
        .get("findings")
        .and_then(Value::as_object)
        .filter(|m| !m.is_empty())
        .ok_or(GuardrailError::VendorUnavailable)?;
    let mut masked = false;
    let mut warned = false;
    for group in findings.values() {
        let items = group.as_array().ok_or(GuardrailError::VendorUnavailable)?;
        for item in items {
            match item.get("action").and_then(Value::as_str) {
                Some("BLOCK") => return Ok(Decision::flag_category(cat)),
                Some("AUTO_MASKING") => masked = true,
                Some("WARN") => warned = true,
                _ => return Err(GuardrailError::VendorUnavailable),
            }
        }
    }
    if masked && c.bool_param("mask") && !warned {
        return replace_only_contents(val.get("messages"), r, cat);
    }
    Ok(Decision::flag_category(cat))
}

async fn eval_pillar(
    x: &Exchange,
    c: &VendorConfig,
    r: &VendorRequest,
    cat: &str,
) -> Result<Decision, GuardrailError> {
    let body = json!({
        "messages": messages_json(r),
        "tools": [],
        "metadata": {"source": "olp"},
        "model": c.str_param("model"),
        "provider": c.str_param("provider")
    });
    let raw = x.bearer(&body).await?;
    let val: Value = serde_json::from_slice(&raw).map_err(|_| GuardrailError::VendorUnavailable)?;
    let flagged = val
        .get("flagged")
        .and_then(Value::as_bool)
        .ok_or(GuardrailError::VendorUnavailable)?;
    if flagged
        && val
            .get("masked_session_messages")
            .and_then(Value::as_array)
            .is_some_and(|a| !a.is_empty())
    {
        return replace_only_contents(val.get("masked_session_messages"), r, cat);
    }
    Ok(Decision::flag_if(flagged, cat))
}

async fn eval_noma_v1(
    x: &Exchange,
    c: &VendorConfig,
    r: &VendorRequest,
    cat: &str,
) -> Result<Decision, GuardrailError> {
    let role = r.role.as_str();
    let body = json!({
        "input": [{"type": "message", "role": role, "content": [{"type": "input_text", "text": r.text}]}],
        "x-noma-context": {"applicationId": c.str_param("application_id")}
    });
    let raw = x.bearer(&body).await?;
    let val: Value = serde_json::from_slice(&raw).map_err(|_| GuardrailError::VendorUnavailable)?;
    let blocked = val
        .get("aggregatedScanResult")
        .and_then(Value::as_bool)
        .ok_or(GuardrailError::VendorUnavailable)?;
    if let Some(results) = val.get("scanResult").and_then(Value::as_array) {
        for item in results {
            if item.get("role").and_then(Value::as_str) != Some(role) {
                continue;
            }
            let Some(res_map) = item.get("results").and_then(Value::as_object) else {
                continue;
            };
            let Some(anon) = res_map.get("anonymizedContent") else {
                continue;
            };
            let text = anon
                .get("anonymized")
                .and_then(Value::as_str)
                .ok_or(GuardrailError::VendorUnavailable)?;
            if results.len() != 1 {
                return if blocked {
                    Ok(Decision::flag_category(cat))
                } else {
                    Err(GuardrailError::VendorUnavailable)
                };
            }
            if blocked && !noma_sensitive_only(res_map)? {
                continue;
            }
            if text != r.text {
                return replace_text(r, text, cat);
            }
        }
    }
    Ok(Decision::flag_if(blocked, cat))
}

fn noma_sensitive_only(results: &serde_json::Map<String, Value>) -> Result<bool, GuardrailError> {
    let mut sensitive = false;
    let mut other = false;
    for (key, raw) in results {
        if key == "anonymizedContent" {
            continue;
        }
        let group = raw.as_object().ok_or(GuardrailError::VendorUnavailable)?;
        let entries: Vec<&Value> = if group.contains_key("result") {
            vec![raw]
        } else {
            group.values().collect()
        };
        for entry in entries {
            let flagged = match entry.get("result") {
                None => false,
                Some(Value::Bool(b)) => *b,
                Some(Value::String(s)) if s == "true" => true,
                Some(Value::String(s)) if s == "false" => false,
                _ => return Err(GuardrailError::VendorUnavailable),
            };
            let is_sensitive = matches!(key.as_str(), "sensitiveData" | "dataDetector");
            sensitive = sensitive || (flagged && is_sensitive);
            other = other || (flagged && !is_sensitive);
        }
    }
    Ok(sensitive && !other)
}
