use std::io::{BufRead, BufReader, Read};

use olp_domain::oif::{Kind, Limits, parse_json};
use olp_protocols::codec::{decode_response, openai::decode_responses_usage};
use olp_protocols::wire::{Usage, WireFormat, batch_endpoint, batch_line_operation};
use olp_usage::{
    AttemptUsage, ProviderUsage, UsageEvidence, UsageQuantities, observed_attempt_usage,
};
use serde::Deserialize;
use serde_json::Value;

use crate::batches::{
    BatchCursor, BatchError, BatchResult, CursorPhase, MAX_LINE_BYTES, MAX_PAGE_BYTES, PAGE_SIZE,
    ResultKind, line_operation_str,
};
use crate::util::{Sha256Hasher, normalize_json, sha256_hex};

#[derive(Deserialize)]
struct ResponsePart {
    status_code: i32,
    #[serde(default)]
    body: Option<Value>,
}

#[derive(Deserialize)]
struct LineObj {
    custom_id: String,
    #[serde(default)]
    response: Option<ResponsePart>,
    #[serde(default)]
    error: Option<Value>,
}

pub fn parse_result_line(
    line: &[u8],
    endpoint: &str,
    error_file: bool,
) -> Result<BatchResult, BatchError> {
    let evidence = normalize_json(line)
        .map_err(|_| BatchError::Invalid("provider batch result line is malformed".to_owned()))?;
    let obj: LineObj = serde_json::from_slice(&evidence).map_err(|_| {
        BatchError::Invalid("provider batch result line has no custom_id".to_owned())
    })?;
    if obj.custom_id.is_empty() {
        return Err(BatchError::Invalid(
            "provider batch result line has no custom_id".to_owned(),
        ));
    }
    let err_code = extract_error_code(obj.error.as_ref());
    let Some(resp) = obj.response else {
        return Ok(classify_result_line(
            BatchResult {
                custom_id: obj.custom_id,
                kind: ResultKind::Errored,
                status_code: None,
                usage: AttemptUsage {
                    evidence: UsageEvidence::UnobservedUncertain,
                    ..AttemptUsage::default()
                },
                error_class: String::new(),
                evidence,
            },
            &err_code,
        ));
    };
    if !(100..=599).contains(&resp.status_code) {
        return Err(BatchError::Invalid(
            "provider batch response status is invalid".to_owned(),
        ));
    }
    let mut result = BatchResult {
        custom_id: obj.custom_id,
        kind: ResultKind::Errored,
        status_code: Some(resp.status_code),
        usage: AttemptUsage {
            evidence: UsageEvidence::UnobservedUncertain,
            ..AttemptUsage::default()
        },
        error_class: String::new(),
        evidence,
    };
    let Some(body_val) = resp.body.filter(|v| !v.is_null()) else {
        return Ok(classify_result_line(result, &err_code));
    };
    if !body_val.is_object() {
        return Err(BatchError::Invalid(
            "provider batch response body is malformed".to_owned(),
        ));
    }
    let body_err_code = extract_error_code(body_val.get("error"));
    let effective_code = if body_err_code.is_empty() {
        err_code
    } else {
        body_err_code
    };
    let succeeded =
        (200..300).contains(&resp.status_code) && effective_code.is_empty() && !error_file;
    let body_bytes = serde_json::to_vec(&body_val)?;
    match decode_line_usage(&body_bytes, endpoint) {
        Ok((Some(usage), complete)) => {
            let op = batch_line_operation(endpoint).map_or("generation", line_operation_str);
            result.usage = observed_attempt_usage(Some(&to_provider_usage(&usage)), complete, op);
        }
        Err(err) if succeeded => return Err(err),
        Ok((None, _)) | Err(_) => {}
    }
    if succeeded {
        result.kind = ResultKind::Succeeded;
    }
    Ok(classify_result_line(result, &effective_code))
}

fn extract_error_code(raw: Option<&Value>) -> String {
    raw.and_then(|v| v.get("code"))
        .and_then(Value::as_str)
        .unwrap_or_default()
        .to_owned()
}

fn classify_result_line(mut result: BatchResult, code: &str) -> BatchResult {
    match code.to_ascii_lowercase().as_str() {
        "batch_expired" => {
            result.kind = ResultKind::Expired;
            "batch_expired".clone_into(&mut result.error_class);
        }
        "batch_cancelled" | "batch_canceled" => {
            result.kind = ResultKind::Cancelled;
            "batch_cancelled".clone_into(&mut result.error_class);
        }
        _ => {
            if result.kind != ResultKind::Succeeded {
                "batch_line_error".clone_into(&mut result.error_class);
            }
            return result;
        }
    }
    if !result.usage.evidence.observed() {
        result.usage = AttemptUsage {
            quantities: UsageQuantities {
                batch: true,
                ..UsageQuantities::default()
            },
            evidence: UsageEvidence::UnobservedComplete,
            deferred: false,
        };
    }
    result
}

fn decode_line_usage(body: &[u8], endpoint: &str) -> Result<(Option<Usage>, bool), BatchError> {
    let normalized = batch_endpoint(endpoint);
    if normalized == "/v1/responses" {
        let doc = parse_json(body, Limits::default()).map_err(|_| {
            BatchError::Invalid("provider batch response usage is malformed".to_owned())
        })?;
        let Some(usage_val) = doc.root().lookup("usage") else {
            return Ok((None, false));
        };
        let usage = decode_responses_usage(&usage_val).map_err(|_| {
            BatchError::Invalid("provider batch response usage is malformed".to_owned())
        })?;
        let complete = usage.is_some();
        return Ok((usage, complete));
    }
    if normalized == "/v1/embeddings" {
        return decode_embeddings_usage(body);
    }
    let format = match normalized {
        "/v1/chat/completions" => WireFormat::Chat,
        "/v1/completions" => WireFormat::Completions,
        _ => {
            return Err(BatchError::Invalid(
                "provider batch endpoint is unsupported".to_owned(),
            ));
        }
    };
    let completion = decode_response(format, body, "batch", format).map_err(|_| {
        BatchError::Invalid("provider batch response usage is malformed".to_owned())
    })?;
    let complete = completion.usage.is_some();
    Ok((completion.usage, complete))
}

fn decode_embeddings_usage(body: &[u8]) -> Result<(Option<Usage>, bool), BatchError> {
    let doc = parse_json(body, Limits::default()).map_err(|_| {
        BatchError::Invalid("provider batch response usage is malformed".to_owned())
    })?;
    let Some(usage_val) = doc.root().lookup("usage") else {
        return Ok((None, false));
    };
    if matches!(usage_val.kind(), Kind::Absent | Kind::Null) {
        return Ok((None, false));
    }
    if usage_val.kind() != Kind::Object {
        return Err(BatchError::Invalid(
            "provider batch response usage is malformed".to_owned(),
        ));
    }
    let Some(prompt) = usage_val.lookup("prompt_tokens").and_then(|v| v.as_i64()) else {
        return Ok((None, false));
    };
    let total = usage_val
        .lookup("total_tokens")
        .and_then(|v| v.as_i64())
        .unwrap_or(prompt);
    Ok((
        Some(Usage {
            input_tokens: prompt,
            output_tokens: 0,
            total_tokens: total,
            ..Usage::default()
        }),
        true,
    ))
}

fn to_provider_usage(u: &Usage) -> ProviderUsage {
    ProviderUsage {
        input_tokens: u.input_tokens,
        output_tokens: u.output_tokens,
        cached_input_tokens: u.cached_input_tokens,
        cache_write_input_tokens: u.cache_write_input_tokens,
        cache_write_5m_input_tokens: u.cache_write_5m_input_tokens,
        cache_write_1h_input_tokens: u.cache_write_1h_input_tokens,
        audio_input_tokens: u.audio_input_tokens,
        cached_audio_input_tokens: u.cached_audio_input_tokens,
        audio_output_tokens: u.audio_output_tokens,
        image_input_tokens: u.image_input_tokens,
        cached_image_input_tokens: u.cached_image_input_tokens,
        image_output_tokens: u.image_output_tokens,
        tool_calls: u.tool_calls.clone(),
        media_units: u.media_units.clone(),
    }
}

fn validate_stream_cursor<'a>(
    cursor: &'a BatchCursor,
    file: &str,
    phase: CursorPhase,
) -> Result<(i64, &'a str), BatchError> {
    if file.is_empty() || !matches!(phase, CursorPhase::Output | CursorPhase::Error) {
        return Err(BatchError::Invalid(
            "invalid batch result stream".to_owned(),
        ));
    }
    let resuming = cursor.phase == Some(phase) && !cursor.file.is_empty();
    if resuming && cursor.file != file {
        return Err(BatchError::CursorConflict);
    }
    let (start_line, expected_prefix) = if resuming {
        (cursor.line, cursor.prefix_sha256.as_str())
    } else {
        (0, "")
    };
    let empty_digest = sha256_hex(&[]);
    if (start_line == 0 && !expected_prefix.is_empty() && expected_prefix != empty_digest)
        || (start_line > 0 && expected_prefix.is_empty())
    {
        return Err(BatchError::CursorConflict);
    }
    Ok((start_line, expected_prefix))
}

pub fn read_result_pages<R, P, C>(
    input: R,
    cursor: &BatchCursor,
    file: &str,
    phase: CursorPhase,
    mut parse: P,
    mut commit: C,
    max_bytes: usize,
) -> Result<(BatchCursor, usize, String), BatchError>
where
    R: Read,
    P: FnMut(&[u8], i64) -> Result<BatchResult, BatchError>,
    C: FnMut(&[BatchResult], &BatchCursor) -> Result<(), BatchError>,
{
    let (start_line, expected_prefix) = validate_stream_cursor(cursor, file, phase)?;
    let mut reader = BufReader::with_capacity(64 * 1024, input);
    let mut prefix = Sha256Hasher::new();
    let mut full = Sha256Hasher::new();
    let mut bytes_read = 0_usize;
    let mut line_no = 0_i64;
    let mut page: Vec<BatchResult> = Vec::new();
    let mut page_bytes = 0_usize;
    let mut next = BatchCursor {
        phase: Some(phase),
        file: file.to_owned(),
        output_prefix_sha256: cursor.output_prefix_sha256.clone(),
        ..BatchCursor::default()
    };

    loop {
        let raw = match read_bounded_line(&mut reader) {
            Ok(Some(line)) => line,
            Ok(None) => break,
            Err(err) => {
                flush_page(&mut commit, &page, &next)?;
                return Err(err);
            }
        };
        bytes_read = bytes_read.saturating_add(raw.len());
        if bytes_read > max_bytes {
            flush_page(&mut commit, &page, &next)?;
            return Err(BatchError::BatchTooLarge);
        }
        full.update(&raw);
        line_no += 1;
        if line_no <= start_line {
            prefix.update(&raw);
            if line_no == start_line && prefix.finalize_hex() != expected_prefix {
                return Err(BatchError::CursorConflict);
            }
            continue;
        }
        let decoded = strip_crlf(&raw);
        if decoded.is_empty() {
            flush_page(&mut commit, &page, &next)?;
            return Err(BatchError::Invalid("batch result line is empty".to_owned()));
        }
        let parsed = match parse(decoded, line_no) {
            Ok(res) => res,
            Err(err) => {
                flush_page(&mut commit, &page, &next)?;
                return Err(err);
            }
        };
        prefix.update(&raw);
        next.line = line_no;
        next.prefix_sha256 = prefix.finalize_hex();
        page.push(parsed);
        page_bytes += raw.len();
        if page.len() == PAGE_SIZE || page_bytes >= MAX_PAGE_BYTES {
            commit(&page, &next)?;
            page.clear();
            page_bytes = 0;
        }
    }

    if line_no < start_line {
        return Err(BatchError::CursorConflict);
    }
    flush_page(&mut commit, &page, &next)?;
    if line_no == start_line {
        next.line = line_no;
        expected_prefix.clone_into(&mut next.prefix_sha256);
    }
    Ok((next, bytes_read, full.finalize_hex()))
}

fn flush_page<C>(
    commit: &mut C,
    page: &[BatchResult],
    cursor: &BatchCursor,
) -> Result<(), BatchError>
where
    C: FnMut(&[BatchResult], &BatchCursor) -> Result<(), BatchError>,
{
    if !page.is_empty() {
        commit(page, cursor)?;
    }
    Ok(())
}

pub fn hash_jsonl_lines<R: Read>(
    input: R,
    max_bytes: usize,
) -> Result<(String, usize), BatchError> {
    let mut reader = BufReader::with_capacity(64 * 1024, input);
    let mut hasher = Sha256Hasher::new();
    let mut total = 0_usize;
    while let Some(raw) = read_bounded_line(&mut reader)? {
        total = total.saturating_add(raw.len());
        if total > max_bytes {
            return Err(BatchError::BatchTooLarge);
        }
        hasher.update(&raw);
    }
    Ok((hasher.finalize_hex(), total))
}

pub(crate) fn read_bounded_line<R: BufRead>(reader: &mut R) -> Result<Option<Vec<u8>>, BatchError> {
    let mut line = Vec::new();
    let n = reader
        .read_until(b'\n', &mut line)
        .map_err(|e| BatchError::Invalid(format!("failed to read batch line: {e}")))?;
    if n == 0 {
        return Ok(None);
    }
    let body = strip_crlf(&line);
    if body.len() > MAX_LINE_BYTES {
        return Err(BatchError::LineTooLarge);
    }
    Ok(Some(line))
}

pub(crate) fn strip_crlf(raw: &[u8]) -> &[u8] {
    let without_lf = raw.strip_suffix(b"\n").unwrap_or(raw);
    without_lf.strip_suffix(b"\r").unwrap_or(without_lf)
}
