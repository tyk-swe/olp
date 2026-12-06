use std::collections::{BTreeMap, HashSet};
use std::io::{BufReader, Read};

use chrono::Duration;
use olp_domain::oif::{Change, Kind, Limits, OifDocument, Origin, apply, parse_json};
use olp_protocols::wire::{batch_endpoint, batch_line_operation};
use serde::{Deserialize, Serialize};
use serde_json::Value;
use uuid::Uuid;

use crate::batches::jsonl::{read_bounded_line, strip_crlf};
use crate::batches::{BatchAdapter, BatchError, line_operation_str};
use crate::util::Sha256Hasher;

pub const LINE_LIMIT: usize = 1 << 20;
pub const MAX_LINES: usize = 50_000;

#[derive(Debug, Clone, Default, PartialEq, Eq, Serialize, Deserialize)]
pub struct BatchManifest {
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub adapter: Option<BatchAdapter>,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub endpoint: String,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub line_operation: String,
    #[serde(default)]
    pub line_count: usize,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub manifest_digest: String,
}

impl BatchManifest {
    pub fn usable(&self, adapter: BatchAdapter) -> bool {
        self.adapter == Some(adapter)
            && !self.endpoint.is_empty()
            && self.line_count >= 1
            && !self.manifest_digest.is_empty()
    }
}

#[derive(Debug, Clone, Default, Serialize, Deserialize)]
pub struct FileObject {
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub bytes: Option<i64>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub created_at: Option<i64>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub filename: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub purpose: Option<String>,
}

#[derive(Debug, Clone, Default, Serialize, Deserialize)]
pub struct FileRecord {
    #[serde(flatten)]
    pub manifest: BatchManifest,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub upstream_model: String,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub role: String,
    #[serde(default)]
    pub provider_file: FileObject,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub gemini_responses_file: String,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub completion_window: String,
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct BatchWindow {
    pub label: String,
    pub length: Duration,
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct CreateBatchRequest {
    pub input_file_id: String,
    pub endpoint: String,
    pub completion_window: String,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub metadata: Option<BTreeMap<String, String>>,
}

pub fn validate_create_batch_request(raw: &[u8]) -> Result<CreateBatchRequest, BatchError> {
    let doc = parse_json(raw, Limits::default()).map_err(|_| {
        BatchError::Invalid("A valid JSON batch request object is required.".to_owned())
    })?;
    if doc.root().kind() != Kind::Object {
        return Err(BatchError::Invalid(
            "A valid JSON batch request object is required.".to_owned(),
        ));
    }
    let req: CreateBatchRequest = serde_json::from_slice(raw)
        .map_err(|_| BatchError::Invalid("Batch request fields are invalid.".to_owned()))?;
    if req.input_file_id.trim().is_empty() {
        return Err(BatchError::Invalid("input_file_id is required.".to_owned()));
    }
    if batch_line_operation(&req.endpoint).is_none() {
        return Err(BatchError::Invalid(
            "The batch endpoint is not supported.".to_owned(),
        ));
    }
    if req.completion_window != "24h" {
        return Err(BatchError::Invalid(
            "The batch completion_window must be 24h.".to_owned(),
        ));
    }
    Ok(req)
}

pub fn translate_batch_lines<R, F>(
    input: R,
    adapter: BatchAdapter,
    route_slug: &str,
    model: &str,
    upstream_model: &str,
    mut digest_fn: F,
) -> Result<(Vec<u8>, BatchManifest), BatchError>
where
    R: Read,
    F: FnMut(&str) -> [u8; 32],
{
    let mut reader = BufReader::with_capacity(64 * 1024, input);
    let mut seen = HashSet::new();
    let mut manifest_hasher = Sha256Hasher::new();
    let mut output = Vec::new();
    let mut endpoint = String::new();
    let mut count = 0_usize;

    loop {
        let Some(raw) = read_bounded_line(&mut reader)? else {
            break;
        };
        let line_no = count + 1;
        if line_no > MAX_LINES {
            return Err(BatchError::Invalid(format!(
                "Batch file line {line_no} exceeds the supported bounds."
            )));
        }
        let trimmed = strip_crlf(&raw);
        let (custom_id, url, encoded) =
            validate_and_bind_line(trimmed, line_no, adapter, route_slug, model, upstream_model)?;
        if !seen.insert(custom_id.clone()) {
            return Err(BatchError::Invalid(format!(
                "Batch file line {line_no} repeats a custom_id."
            )));
        }
        if !endpoint.is_empty() && endpoint != url {
            return Err(BatchError::Invalid(format!(
                "Batch file line {line_no} has an unsupported or mixed endpoint."
            )));
        }
        endpoint = url;
        let line_digest = digest_fn(&custom_id);
        manifest_hasher.update(&line_digest);
        output.extend_from_slice(&encoded);
        output.push(b'\n');
        count += 1;
    }

    if count == 0 {
        return Err(BatchError::Invalid(
            "The batch file must contain at least one request.".to_owned(),
        ));
    }
    let op = batch_line_operation(&endpoint)
        .ok_or_else(|| BatchError::Invalid("Unsupported batch endpoint.".to_owned()))?;
    let manifest = BatchManifest {
        adapter: Some(adapter),
        endpoint,
        line_operation: line_operation_str(op).to_owned(),
        line_count: count,
        manifest_digest: manifest_hasher.finalize_hex(),
    };
    Ok((output, manifest))
}

#[derive(Deserialize)]
struct LineEnvelope {
    custom_id: String,
    method: String,
    url: String,
    body: Value,
}

fn validate_and_bind_line(
    raw: &[u8],
    line_no: usize,
    adapter: BatchAdapter,
    route_slug: &str,
    model: &str,
    upstream_model: &str,
) -> Result<(String, String, Vec<u8>), BatchError> {
    let doc = parse_json(
        raw,
        Limits {
            max_bytes: LINE_LIMIT,
            ..Limits::default()
        },
    )
    .map_err(|_| BatchError::Invalid(format!("Batch file line {line_no} is not a JSON object.")))?;
    if doc.root().kind() != Kind::Object {
        return Err(BatchError::Invalid(format!(
            "Batch file line {line_no} is not a JSON object."
        )));
    }
    for member in doc.root().members() {
        if !matches!(
            member.name.as_str(),
            "custom_id" | "method" | "url" | "body"
        ) {
            return Err(BatchError::Invalid(format!(
                "Batch file line {line_no} has an unsupported field."
            )));
        }
    }
    let line: LineEnvelope = serde_json::from_slice(raw).map_err(|_| {
        BatchError::Invalid(format!(
            "Batch file line {line_no} has an unsupported shape."
        ))
    })?;
    if line.custom_id.is_empty()
        || line.custom_id.len() > adapter.custom_id_limit()
        || line.method != "POST"
        || !line.body.is_object()
    {
        return Err(BatchError::Invalid(format!(
            "Batch file line {line_no} has an unsupported shape."
        )));
    }
    let normalized_url = batch_endpoint(&line.url);
    if !adapter_supports_endpoint(adapter, normalized_url) {
        return Err(BatchError::Invalid(format!(
            "Batch file line {line_no} has an unsupported or mixed endpoint."
        )));
    }
    let body_model = line
        .body
        .get("model")
        .and_then(Value::as_str)
        .unwrap_or_default();
    if body_model != route_slug && body_model != model && body_model != upstream_model {
        return Err(BatchError::Invalid(format!(
            "Batch file line {line_no} has an unsupported model."
        )));
    }
    let model_json = serde_json::to_string(upstream_model)?;
    let bound = apply(
        &doc,
        &[Change::set(
            "/body/model",
            model_json,
            Origin::ResourceBinding,
            "batch model affinity",
        )],
    )
    .map_err(|_| BatchError::Invalid(format!("Batch file line {line_no} cannot be bound.")))?;
    Ok((
        line.custom_id,
        normalized_url.to_owned(),
        bound.raw().as_bytes().to_vec(),
    ))
}

fn adapter_supports_endpoint(adapter: BatchAdapter, endpoint: &str) -> bool {
    match endpoint {
        "/v1/chat/completions" => adapter == BatchAdapter::OpenAi || adapter.is_managed(),
        "/v1/embeddings" => matches!(adapter, BatchAdapter::OpenAi | BatchAdapter::Mistral),
        "/v1/responses" | "/v1/completions" => adapter == BatchAdapter::OpenAi,
        _ => false,
    }
}

#[allow(
    clippy::too_many_arguments,
    reason = "matches Go batch request builder contract"
)]
pub fn build_batch_request_body(
    source: &OifDocument,
    adapter: BatchAdapter,
    endpoint: &str,
    window: &BatchWindow,
    upstream_file_id: &str,
    model: &str,
    manifest: &BatchManifest,
    id: Uuid,
) -> Result<Vec<u8>, BatchError> {
    let metadata = extract_client_metadata(source)?;
    if adapter == BatchAdapter::GeminiManaged {
        let has_window = source.root().lookup("completion_window").is_some();
        if !has_window
            || window.label != "24h"
            || endpoint != manifest.endpoint
            || manifest.line_operation != "generation"
            || manifest.line_count < 1
            || upstream_file_id.is_empty()
        {
            return Err(BatchError::Invalid(
                "Gemini managed batches require a matching generation manifest and completion_window=24h.".to_owned(),
            ));
        }
        return Ok(serde_json::to_vec(&serde_json::json!({
            "batch": {
                "display_name": format!("olp-{}", id.simple()),
                "input_config": { "file_name": upstream_file_id }
            }
        }))?);
    }
    if endpoint != manifest.endpoint {
        return Err(BatchError::Invalid(
            "The batch endpoint must match the uploaded file.".to_owned(),
        ));
    }
    if adapter == BatchAdapter::Together {
        return Ok(serde_json::to_vec(&serde_json::json!({
            "endpoint": endpoint,
            "input_file_id": upstream_file_id,
            "completion_window": "24h"
        }))?);
    }
    let mut payload = serde_json::json!({
        "endpoint": endpoint,
        "input_files": [upstream_file_id],
        "model": model,
        "timeout_hours": window.length.num_hours()
    });
    if let Some(meta) = metadata {
        payload["metadata"] = serde_json::to_value(meta)?;
    }
    Ok(serde_json::to_vec(&payload)?)
}

fn extract_client_metadata(
    source: &OifDocument,
) -> Result<Option<BTreeMap<String, String>>, BatchError> {
    let Some(raw) = source.root().lookup("metadata") else {
        return Ok(None);
    };
    if raw.kind() == Kind::Null {
        return Err(BatchError::Invalid("batch metadata is null".to_owned()));
    }
    let parsed: BTreeMap<String, String> = serde_json::from_str(raw.raw())
        .map_err(|_| BatchError::Invalid("Batch metadata must be a string map.".to_owned()))?;
    Ok(Some(parsed))
}

pub fn file_metadata(
    prior: &Value,
    response: &[u8],
    adapter: BatchAdapter,
    manifest: Option<&BatchManifest>,
    role: &str,
) -> Result<Value, BatchError> {
    let prior_record: FileRecord = serde_json::from_value(prior.clone()).unwrap_or_default();
    let provider_file = if response.is_empty() {
        FileObject::default()
    } else if adapter == BatchAdapter::GeminiManaged {
        decode_gemini_file_object(response)?
    } else {
        decode_openai_file_object(adapter, response)?
    };
    let mut next_manifest = manifest
        .cloned()
        .unwrap_or_else(|| prior_record.manifest.clone());
    next_manifest.adapter = Some(adapter);
    let record = FileRecord {
        manifest: next_manifest,
        upstream_model: prior_record.upstream_model,
        role: role.to_owned(),
        provider_file,
        gemini_responses_file: if manifest.is_some() {
            String::new()
        } else {
            prior_record.gemini_responses_file
        },
        completion_window: prior_record.completion_window,
    };
    Ok(serde_json::to_value(record)?)
}

fn decode_openai_file_object(adapter: BatchAdapter, raw: &[u8]) -> Result<FileObject, BatchError> {
    let val: Value = serde_json::from_slice(raw)?;
    let purpose = val.get("purpose").and_then(Value::as_str).map(|p| {
        if adapter == BatchAdapter::Together && p.starts_with("batch") {
            "batch".to_owned()
        } else {
            p.to_owned()
        }
    });
    Ok(FileObject {
        bytes: val.get("bytes").and_then(Value::as_i64),
        created_at: val.get("created_at").and_then(Value::as_i64),
        filename: val
            .get("filename")
            .and_then(Value::as_str)
            .map(str::to_owned),
        purpose,
    })
}

fn decode_gemini_file_object(raw: &[u8]) -> Result<FileObject, BatchError> {
    let val: Value = serde_json::from_slice(raw)?;
    let node = val.get("file").unwrap_or(&val);
    let name = node
        .get("displayName")
        .and_then(Value::as_str)
        .filter(|s| !s.is_empty())
        .or_else(|| {
            node.get("name")
                .and_then(Value::as_str)
                .map(|n| n.trim_start_matches("files/"))
        })
        .map(str::to_owned);
    let size = node.get("sizeBytes").and_then(|v| {
        v.as_i64()
            .or_else(|| v.as_str().and_then(|s| s.parse().ok()))
    });
    let created = node
        .get("createTime")
        .and_then(Value::as_str)
        .and_then(|s| chrono::DateTime::parse_from_rfc3339(s).ok())
        .map(|dt| dt.timestamp());
    Ok(FileObject {
        bytes: size,
        created_at: created,
        filename: name,
        purpose: Some("batch".to_owned()),
    })
}
