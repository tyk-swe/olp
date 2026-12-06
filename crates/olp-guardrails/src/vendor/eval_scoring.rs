use chrono::Utc;
use serde::Deserialize;
use serde_json::{Value, json};
use uuid::Uuid;

use crate::types::GuardrailError;
use crate::vendor::params::{VendorConfig, unit};
use crate::vendor::{
    Decision, Exchange, VendorRequest, VendorSpec, VendorType, message_json, messages_json, pick,
};

const CONTENT_SAFETY_CATEGORIES: &[&str] = &["Hate", "SelfHarm", "Sexual", "Violence"];

pub(crate) async fn dispatch_scoring(
    spec: &VendorSpec,
    x: &Exchange,
    r: &VendorRequest,
) -> Result<Decision, GuardrailError> {
    let c = &spec.config;
    let cat = spec.info.category;
    match spec.info.kind {
        VendorType::LakeraV1 => eval_lakera_v1(x, c, r, cat).await,
        VendorType::Grayswan => eval_grayswan(x, c, r, cat).await,
        VendorType::Javelin => eval_javelin(x, c, r, cat).await,
        VendorType::EnkryptAi => eval_enkrypt(x, c, r, cat).await,
        VendorType::IbmGuardrails => eval_ibm(x, c, r, cat).await,
        VendorType::Qualifire => eval_qualifire(x, c, r, cat).await,
        VendorType::Rubrik => eval_rubrik(x, r, cat).await,
        VendorType::MicrosoftPurview => eval_purview(x, c, r, cat).await,
        VendorType::AzurePromptShields => eval_prompt_shields(x, r).await,
        VendorType::AzureContentSafety => eval_content_safety(x, c, r, cat).await,
        _ => Err(GuardrailError::VendorUnavailable),
    }
}

async fn eval_lakera_v1(
    x: &Exchange,
    c: &VendorConfig,
    r: &VendorRequest,
    cat: &str,
) -> Result<Decision, GuardrailError> {
    let raw = x.bearer(&json!({"input": r.text})).await?;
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
    let Some(thresholds) = c
        .params
        .get("category_thresholds")
        .and_then(Value::as_object)
    else {
        return Ok(Decision::flag_if(flagged, cat));
    };
    if thresholds.is_empty() {
        return Ok(Decision::flag_if(flagged, cat));
    }
    let scores = results[0].get("category_scores").and_then(Value::as_object);
    let mut exceeded = false;
    for (category, thresh_val) in thresholds {
        let threshold = thresh_val
            .as_f64()
            .ok_or(GuardrailError::VendorUnavailable)?;
        let score = scores
            .and_then(|s| s.get(category))
            .and_then(Value::as_f64)
            .filter(|&s| unit(s))
            .ok_or(GuardrailError::VendorUnavailable)?;
        exceeded = exceeded || score >= threshold;
    }
    Ok(Decision::flag_if(exceeded, cat))
}

async fn eval_grayswan(
    x: &Exchange,
    c: &VendorConfig,
    r: &VendorRequest,
    cat: &str,
) -> Result<Decision, GuardrailError> {
    let threshold = c.f64_param("violation_threshold").unwrap_or(0.5);
    let mut body = json!({"messages": messages_json(r)});
    if let Some(obj) = body.as_object_mut() {
        if !c.str_param("policy_id").is_empty() {
            obj.insert("policy_id".to_owned(), json!(c.str_param("policy_id")));
        }
        if !c.str_param("reasoning_mode").is_empty() {
            obj.insert(
                "reasoning_mode".to_owned(),
                json!(c.str_param("reasoning_mode")),
            );
        }
        if let Some(cats) = c.params.get("categories")
            && cats.as_object().is_some_and(|m| !m.is_empty())
        {
            obj.insert("categories".to_owned(), cats.clone());
        }
    }
    let key = x.api_key()?;
    let raw = x
        .post_json(
            &body,
            &[
                ("Authorization", format!("Bearer {key}")),
                ("grayswan-api-key", key.to_owned()),
            ],
        )
        .await?;
    let val: Value = serde_json::from_slice(&raw).map_err(|_| GuardrailError::VendorUnavailable)?;
    let violation = val
        .get("violation")
        .and_then(Value::as_f64)
        .filter(|&v| unit(v))
        .ok_or(GuardrailError::VendorUnavailable)?;
    Ok(Decision::flag_if(violation >= threshold, cat))
}

async fn eval_javelin(
    x: &Exchange,
    c: &VendorConfig,
    r: &VendorRequest,
    cat: &str,
) -> Result<Decision, GuardrailError> {
    let config = c.params.get("config").cloned().unwrap_or_else(|| json!({}));
    let body = json!({"input": {"text": r.text}, "metadata": {}, "config": config});
    let key = x.api_key()?;
    let mut headers = vec![("x-javelin-apikey", key.to_owned())];
    let app = c.str_param("application");
    if !app.is_empty() {
        headers.push(("x-javelin-application", app.to_owned()));
    }
    let raw = x.post_json(&body, &headers).await?;
    let val: Value = serde_json::from_slice(&raw).map_err(|_| GuardrailError::VendorUnavailable)?;
    let assessments = val
        .get("assessments")
        .and_then(Value::as_array)
        .ok_or(GuardrailError::VendorUnavailable)?;
    let mut rejected = false;
    for item in assessments {
        let map = item
            .as_object()
            .filter(|m| !m.is_empty())
            .ok_or(GuardrailError::VendorUnavailable)?;
        for entry in map.values() {
            let reject = entry
                .get("request_reject")
                .and_then(Value::as_bool)
                .ok_or(GuardrailError::VendorUnavailable)?;
            rejected = rejected || reject;
        }
    }
    Ok(Decision::flag_if(rejected, cat))
}

async fn eval_enkrypt(
    x: &Exchange,
    c: &VendorConfig,
    r: &VendorRequest,
    cat: &str,
) -> Result<Decision, GuardrailError> {
    let key = x.api_key()?;
    let mut headers = vec![("apikey", key.to_owned())];
    let policy = c.str_param("policy_name");
    if !policy.is_empty() {
        headers.push(("x-enkrypt-policy", policy.to_owned()));
    }
    let raw = x.post_json(&json!({"text": r.text}), &headers).await?;
    let val: Value = serde_json::from_slice(&raw).map_err(|_| GuardrailError::VendorUnavailable)?;
    let summary = val
        .get("summary")
        .and_then(Value::as_object)
        .filter(|m| !m.is_empty())
        .ok_or(GuardrailError::VendorUnavailable)?;
    let mut detected = false;
    for (k, v) in summary {
        if k == "toxicity" {
            let arr = v.as_array().ok_or(GuardrailError::VendorUnavailable)?;
            detected = detected || !arr.is_empty();
        } else {
            let num = v.as_i64().ok_or(GuardrailError::VendorUnavailable)?;
            if num != 0 && num != 1 {
                return Err(GuardrailError::VendorUnavailable);
            }
            detected = detected || num == 1;
        }
    }
    Ok(Decision::flag_if(detected, cat))
}

async fn eval_ibm(
    x: &Exchange,
    c: &VendorConfig,
    r: &VendorRequest,
    cat: &str,
) -> Result<Decision, GuardrailError> {
    let detector_id = c.str_param("detector_id");
    let orchestrator = c.bool_param("orchestrator");
    let params = c
        .params
        .get("detector_params")
        .cloned()
        .unwrap_or_else(|| json!({}));
    let body = if orchestrator {
        json!({"content": r.text, "detectors": {detector_id: params}})
    } else {
        json!({"contents": [r.text], "detector_params": params})
    };
    let key = x.api_key()?;
    let mut headers = vec![("Authorization", format!("Bearer {key}"))];
    if !orchestrator {
        headers.push(("detector-id", detector_id.to_owned()));
    }
    let raw = x.post_json(&body, &headers).await?;
    let val: Value = serde_json::from_slice(&raw).map_err(|_| GuardrailError::VendorUnavailable)?;
    let detections = if orchestrator {
        val.get("detections")
            .and_then(Value::as_array)
            .ok_or(GuardrailError::VendorUnavailable)?
    } else {
        val.as_array()
            .filter(|a| a.len() == 1)
            .and_then(|a| a[0].as_array())
            .ok_or(GuardrailError::VendorUnavailable)?
    };
    let threshold = c.f64_param("score_threshold");
    let mut detected = false;
    for item in detections {
        let score = item
            .get("score")
            .and_then(Value::as_f64)
            .filter(|&s| unit(s))
            .ok_or(GuardrailError::VendorUnavailable)?;
        let kind = item
            .get("detection_type")
            .and_then(Value::as_str)
            .unwrap_or("");
        let name = item.get("detection").and_then(Value::as_str).unwrap_or("");
        if kind.is_empty() || name.is_empty() {
            return Err(GuardrailError::VendorUnavailable);
        }
        detected = detected || threshold.is_none_or(|t| score >= t);
    }
    Ok(Decision::flag_if(detected, cat))
}

async fn eval_qualifire(
    x: &Exchange,
    c: &VendorConfig,
    r: &VendorRequest,
    cat: &str,
) -> Result<Decision, GuardrailError> {
    let mut obj = serde_json::Map::new();
    for (k, v) in &c.params {
        obj.insert(k.clone(), v.clone());
    }
    let has_eval = !c.str_param("evaluation_id").is_empty();
    match (r.output, has_eval) {
        (true, true) => {
            obj.insert("messages".to_owned(), json!([]));
            obj.insert("input".to_owned(), json!(""));
            obj.insert("output".to_owned(), json!(r.text));
        }
        (true, false) => {
            obj.insert("messages".to_owned(), json!([]));
            obj.insert("output".to_owned(), json!(r.text));
        }
        (false, true) => {
            obj.insert("messages".to_owned(), messages_json(r));
            obj.insert("input".to_owned(), json!(r.text));
            obj.insert("output".to_owned(), json!(""));
        }
        (false, false) => {
            obj.insert("messages".to_owned(), messages_json(r));
        }
    }
    let raw = x
        .keyed(&Value::Object(obj), "X-Qualifire-API-Key", "")
        .await?;
    let val: Value = serde_json::from_slice(&raw).map_err(|_| GuardrailError::VendorUnavailable)?;
    let evals = val
        .get("evaluationResults")
        .and_then(Value::as_array)
        .filter(|a| !a.is_empty())
        .ok_or(GuardrailError::VendorUnavailable)?;
    let mut flagged = false;
    for ev in evals {
        let results = ev
            .get("results")
            .and_then(Value::as_array)
            .filter(|a| !a.is_empty())
            .ok_or(GuardrailError::VendorUnavailable)?;
        for res in results {
            let f = res
                .get("flagged")
                .and_then(Value::as_bool)
                .ok_or(GuardrailError::VendorUnavailable)?;
            flagged = flagged || f;
        }
    }
    Ok(Decision::flag_if(flagged, cat))
}

async fn eval_rubrik(
    x: &Exchange,
    r: &VendorRequest,
    cat: &str,
) -> Result<Decision, GuardrailError> {
    let body = if r.output {
        json!({
            "request": {},
            "response": {
                "id": Uuid::new_v4().to_string(),
                "object": "chat.completion",
                "created": Utc::now().timestamp(),
                "model": "",
                "choices": [{"index": 0, "message": message_json(r), "finish_reason": "stop"}]
            }
        })
    } else {
        json!({"model": "", "messages": messages_json(r)})
    };
    let raw = x.bearer(&body).await?;
    let val: Value = serde_json::from_slice(&raw).map_err(|_| GuardrailError::VendorUnavailable)?;
    let Some(obj) = val.as_object() else {
        return Err(GuardrailError::VendorUnavailable);
    };
    if !r.output && !obj.contains_key("choices") {
        return Ok(Decision::pass());
    }
    let content = obj
        .get("choices")
        .and_then(Value::as_array)
        .filter(|a| a.len() == 1)
        .and_then(|a| a[0].get("message"))
        .and_then(|m| m.get("content"))
        .and_then(Value::as_str)
        .ok_or(GuardrailError::VendorUnavailable)?;
    Ok(Decision::flag_if(!r.output || content != r.text, cat))
}

async fn eval_purview(
    x: &Exchange,
    c: &VendorConfig,
    r: &VendorRequest,
    cat: &str,
) -> Result<Decision, GuardrailError> {
    let app_name = c.str_param("application_name");
    let app = json!({
        "name": app_name,
        "version": "1.0",
        "applicationLocation": {
            "@odata.type": "microsoft.graph.policyLocationApplication",
            "value": c.str_param("application_id")
        }
    });
    let entry = json!({
        "@odata.type": "microsoft.graph.processConversationMetadata",
        "identifier": Uuid::new_v4().to_string(),
        "content": {"@odata.type": "microsoft.graph.textContent", "data": r.text},
        "name": format!("{app_name} message"),
        "correlationId": Uuid::new_v4().to_string(),
        "sequenceNumber": 0,
        "isTruncated": false
    });
    let body = json!({
        "contentToProcess": {
            "contentEntries": [entry],
            "activityMetadata": {"activity": pick(r, "uploadText", "downloadText")},
            "deviceMetadata": {},
            "protectedAppMetadata": app,
            "integratedAppMetadata": {"name": app_name, "version": "1.0"}
        }
    });
    let raw = x.bearer(&body).await?;
    let val: Value = serde_json::from_slice(&raw).map_err(|_| GuardrailError::VendorUnavailable)?;
    let actions = val
        .get("policyActions")
        .and_then(Value::as_array)
        .ok_or(GuardrailError::VendorUnavailable)?;
    let mut blocked = false;
    for action in actions {
        let odata = action
            .get("@odata.type")
            .and_then(Value::as_str)
            .unwrap_or("");
        let kind = action.get("action").and_then(Value::as_str).unwrap_or("");
        if odata.is_empty() && kind.is_empty() {
            return Err(GuardrailError::VendorUnavailable);
        }
        if !odata.contains("restrictAccessAction") && kind != "restrictAccess" {
            continue;
        }
        match action.get("restrictionAction").and_then(Value::as_str) {
            Some("block") => blocked = true,
            Some("warn" | "audit") => {}
            _ => return Err(GuardrailError::VendorUnavailable),
        }
    }
    Ok(Decision::flag_if(blocked, cat))
}

async fn eval_prompt_shields(x: &Exchange, r: &VendorRequest) -> Result<Decision, GuardrailError> {
    let body = if r.document {
        json!({"documents": [r.text]})
    } else {
        json!({"userPrompt": r.text, "documents": []})
    };
    let raw = x
        .path("/contentsafety/text:shieldPrompt?api-version=2024-09-01")
        .azure(&body)
        .await?;
    let val: Value = serde_json::from_slice(&raw).map_err(|_| GuardrailError::VendorUnavailable)?;
    let user_attack = val
        .pointer("/userPromptAnalysis/attackDetected")
        .and_then(Value::as_bool);
    let docs = val.get("documentsAnalysis").and_then(Value::as_array);
    if (!r.document && user_attack.is_none()) || (r.document && docs.is_none_or(|d| d.len() != 1)) {
        return Err(GuardrailError::VendorUnavailable);
    }
    let mut categories = Vec::new();
    if user_attack == Some(true) {
        categories.push("vendor.prompt_attack");
    }
    if let Some(doc_list) = docs {
        for doc in doc_list {
            let attacked = doc
                .get("attackDetected")
                .and_then(Value::as_bool)
                .ok_or(GuardrailError::VendorUnavailable)?;
            if attacked && !categories.contains(&"vendor.document_attack") {
                categories.push("vendor.document_attack");
            }
        }
    }
    Ok(Decision::flag(categories))
}

#[derive(Deserialize)]
struct ContentSafetyCategory {
    category: String,
    severity: Option<i32>,
}

async fn eval_content_safety(
    x: &Exchange,
    c: &VendorConfig,
    r: &VendorRequest,
    cat: &str,
) -> Result<Decision, GuardrailError> {
    let raw = x
        .path("/contentsafety/text:analyze?api-version=2024-09-01")
        .azure(&json!({"text": r.text, "outputType": "EightSeverityLevels"}))
        .await?;
    let val: Value = serde_json::from_slice(&raw).map_err(|_| GuardrailError::VendorUnavailable)?;
    let items: Vec<ContentSafetyCategory> = serde_json::from_value(
        val.get("categoriesAnalysis")
            .cloned()
            .ok_or(GuardrailError::VendorUnavailable)?,
    )
    .map_err(|_| GuardrailError::VendorUnavailable)?;
    if items.len() != CONTENT_SAFETY_CATEGORIES.len() {
        return Err(GuardrailError::VendorUnavailable);
    }
    let mut reported = Vec::with_capacity(items.len());
    let mut exceeded = false;
    for item in items {
        let Some(sev) = item.severity else {
            return Err(GuardrailError::VendorUnavailable);
        };
        if reported.contains(&item.category)
            || !CONTENT_SAFETY_CATEGORIES.contains(&item.category.as_str())
            || !(0..=7).contains(&sev)
        {
            return Err(GuardrailError::VendorUnavailable);
        }
        reported.push(item.category);
        exceeded = exceeded || sev > c.threshold;
    }
    Ok(Decision::flag_if(exceeded, cat))
}
