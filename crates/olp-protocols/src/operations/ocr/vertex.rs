use std::collections::BTreeMap;
use std::sync::Arc;

use olp_domain::oif::{Kind, OifResult, Request, Value};
use serde_json::json;

use crate::operations::value::{
    int_val, invalid as base_invalid, member, object_schema, optional, raw_json, string_val,
    valid_std_base64, violation,
};
use crate::operations::{
    Address, Dialect, OperationError, OperationView, Text, TransportShape, Usage,
};

use super::mapping::collect_text;
use super::{OcrRequest, OcrResult, PROBE_IMAGE, conflict, identity, usage_of};

pub const VERTEX: &str = "vertex-document-processing-ocr";

pub(crate) const VERTEX_MIME_TYPES: &[&str] = &[
    "application/pdf",
    "image/png",
    "image/jpeg",
    "image/tiff",
    "image/gif",
    "image/bmp",
    "image/webp",
];

pub(crate) fn vertex_definition() -> Dialect {
    Dialect {
        identity: identity(VERTEX),
        operation: identity("ocr"),
        surface: "native".to_owned(),
        label: "Google Cloud Document AI document processing".to_owned(),
        documentation:
            "https://docs.cloud.google.com/document-ai/docs/reference/rest/v1/projects.locations.processors/process"
                .to_owned(),
        address: Address::family("documentai_process"),
        transport: TransportShape::Json,
        request_schema: object_schema(
            &json!({
                "rawDocument": {"type": "object"},
                "gcsDocument": {"type": "object"},
                "processOptions": {"type": "object"},
            }),
            &[],
        ),
        result_schema: object_schema(&json!({"document": {"type": "object"}}), &["document"]),
        defaults: BTreeMap::new(),
        request: Arc::new(parse_vertex_request),
        result: Arc::new(parse_vertex_result),
        validate_route: None,
        bind_model: None,
        bind_result_model: None,
        estimate: None,
        usage: Some(Arc::new(usage_of)),
        required_client: None,
        input_text: None,
        output_text: Some(Arc::new(vertex_output_text)),
        document_location: Some(Arc::new(vertex_document_location)),
        fetched_document: None,
        probe: Arc::new(|_| {
            let content = PROBE_IMAGE.split_once(',').map_or("", |(_, tail)| tail);
            raw_json(&json!({"rawDocument": {"content": content, "mimeType": "image/png"}}))
        }),
        evidence: "vertex-document-processing-pages/1".to_owned(),
    }
}

fn vertex_invalid(p: &str) -> OperationError {
    base_invalid(
        p,
        "The field is outside the reviewed Google Cloud Document AI process contract.",
    )
}

fn parse_vertex_request(source: &Request) -> Result<OperationView, OperationError> {
    let root = source.document().root();
    if root.kind() != Kind::Object {
        return Err(vertex_invalid("request"));
    }
    for m in root.members() {
        if !matches!(
            m.name.as_str(),
            "rawDocument" | "gcsDocument" | "processOptions"
        ) {
            return Err(vertex_invalid(&m.name));
        }
    }
    let raw = member(&root, "rawDocument");
    let gcs = member(&root, "gcsDocument");
    if optional(&raw) == optional(&gcs) {
        return Err(vertex_invalid("rawDocument"));
    }
    if !optional(&raw) {
        vertex_document(&raw, "rawDocument", "content", valid_std_base64)?;
    }
    if !optional(&gcs) {
        vertex_document(&gcs, "gcsDocument", "gcsUri", gcs_uri)?;
    }
    let opts = member(&root, "processOptions");
    if !optional(&opts) {
        vertex_process_options(&opts)?;
    }
    Ok(OperationView::OcrRequest(OcrRequest {
        source: source.clone(),
    }))
}

fn vertex_document<F>(
    v: &Value,
    kind: &str,
    location_name: &str,
    valid_location: F,
) -> Result<(), OperationError>
where
    F: Fn(&str) -> bool,
{
    if v.kind() != Kind::Object {
        return Err(vertex_invalid(kind));
    }
    for m in v.members() {
        if m.name != location_name && m.name != "mimeType" {
            return Err(vertex_invalid(&format!("{kind}.{}", m.name)));
        }
    }
    let location = member(v, location_name);
    if location.kind() != Kind::String || !valid_location(&string_val(&location)) {
        return Err(vertex_invalid(&format!("{kind}.{location_name}")));
    }
    if !VERTEX_MIME_TYPES.contains(&string_val(&member(v, "mimeType")).as_str()) {
        return Err(vertex_invalid(&format!("{kind}.mimeType")));
    }
    Ok(())
}

fn gcs_uri(s: &str) -> bool {
    let Some(rest) = s.strip_prefix("gs://") else {
        return false;
    };
    if s.len() > 1024
        || s.chars()
            .any(|c| matches!(c, '\\' | '%' | '?' | '#' | ' ' | '\t' | '\r' | '\n'))
    {
        return false;
    }
    let Some((bucket, object)) = rest.split_once('/') else {
        return false;
    };
    if bucket.is_empty() || object.is_empty() {
        return false;
    }
    rest.split('/')
        .all(|seg| !seg.is_empty() && seg != "." && seg != "..")
}

fn vertex_process_options(v: &Value) -> Result<(), OperationError> {
    if v.kind() != Kind::Object {
        return Err(vertex_invalid("processOptions"));
    }
    for m in v.members() {
        if m.name != "individualPageSelector" {
            return Err(vertex_invalid(&format!("processOptions.{}", m.name)));
        }
    }
    let selector = member(v, "individualPageSelector");
    if selector.kind() != Kind::Object {
        return Err(vertex_invalid("processOptions.individualPageSelector"));
    }
    for m in selector.members() {
        if m.name != "pages" {
            return Err(vertex_invalid(&format!(
                "processOptions.individualPageSelector.{}",
                m.name
            )));
        }
    }
    let pages = member(&selector, "pages");
    if pages.kind() != Kind::Array || pages.is_empty() {
        return Err(vertex_invalid(
            "processOptions.individualPageSelector.pages",
        ));
    }
    for e in pages.elements() {
        if int_val(&e).is_none_or(|n| n < 1) {
            return Err(vertex_invalid(
                "processOptions.individualPageSelector.pages",
            ));
        }
    }
    Ok(())
}

fn vertex_document_location(request: &Request) -> Option<String> {
    let uri = member(&member(&request.document().root(), "gcsDocument"), "gcsUri");
    if uri.kind() != Kind::String {
        return None;
    }
    Some(string_val(&uri))
}

fn parse_vertex_result(
    request: &Request,
    source: &OifResult,
) -> Result<OperationView, OperationError> {
    let _ = parse_vertex_request(request)?;
    let root = source.source().root();
    let doc = member(&root, "document");
    if doc.kind() != Kind::Object {
        return Err(violation("/document", "ocr_document"));
    }
    let text = member(&doc, "text");
    if !optional(&text) && text.kind() != Kind::String {
        return Err(violation("/document/text", "ocr_document_text"));
    }
    let pages = member(&doc, "pages");
    if optional(&pages) {
        return Ok(OperationView::OcrResult(OcrResult {
            source: source.clone(),
            usage: None,
            azure: None,
        }));
    }
    if pages.kind() != Kind::Array {
        return Err(violation("/document/pages", "ocr_pages"));
    }
    let elems = pages.elements();
    for (i, page) in elems.iter().enumerate() {
        if page.kind() != Kind::Object {
            return Err(violation(format!("/document/pages/{i}"), "ocr_page"));
        }
        let number = member(page, "pageNumber");
        if !optional(&number) && int_val(&number).is_none_or(|n| n < 1) {
            return Err(violation(
                format!("/document/pages/{i}/pageNumber"),
                "ocr_page_number",
            ));
        }
    }
    let usage = (!elems.is_empty()).then(|| Usage {
        media_units: Some(elems.len().to_string()),
        ..Usage::default()
    });
    Ok(OperationView::OcrResult(OcrResult {
        source: source.clone(),
        usage,
        azure: None,
    }))
}

fn vertex_output_text(result: &OifResult) -> Result<Vec<Text>, OperationError> {
    let root = result.source().root();
    let doc = member(&root, "document");
    let content = member(&doc, "content");
    if content.kind() == Kind::String && !string_val(&content).is_empty() {
        return Err(conflict("/document/content"));
    }
    for (i, page) in member(&doc, "pages").elements().iter().enumerate() {
        let img_content = member(&member(page, "image"), "content");
        if img_content.kind() == Kind::String && !string_val(&img_content).is_empty() {
            return Err(conflict(&format!("/document/pages/{i}/image/content")));
        }
    }
    Ok(collect_text(&root, "", &[]))
}

pub(crate) fn vertex_page_text(text: &str, page: &Value) -> String {
    let anchor = member(&member(page, "layout"), "textAnchor");
    let segments = member(&anchor, "textSegments");
    if segments.kind() != Kind::Array || segments.is_empty() {
        let mut parts = Vec::new();
        for paragraph in member(page, "paragraphs").elements() {
            let part = anchor_text(text, &member(&member(&paragraph, "layout"), "textAnchor"));
            if !part.is_empty() {
                parts.push(part);
            }
        }
        return parts.join("\n\n");
    }
    anchor_text(text, &anchor)
}

fn anchor_text(text: &str, anchor: &Value) -> String {
    let chars: Vec<char> = text.chars().collect();
    let len = i64::try_from(chars.len()).unwrap_or(i64::MAX);
    let mut parts = Vec::new();
    for segment in member(anchor, "textSegments").elements() {
        let start = segment_index(&member(&segment, "startIndex"));
        let mut end = segment_index(&member(&segment, "endIndex"));
        if start < 0 || end < start || start >= len {
            continue;
        }
        if end > len {
            end = len;
        }
        if let (Ok(s), Ok(e)) = (usize::try_from(start), usize::try_from(end)) {
            parts.push(chars[s..e].iter().collect::<String>());
        }
    }
    parts.join("")
}

fn segment_index(v: &Value) -> i64 {
    match v.kind() {
        Kind::String => string_val(v).parse::<i64>().unwrap_or(-1),
        Kind::Number => int_val(v).unwrap_or(-1),
        Kind::Absent | Kind::Null => 0,
        _ => -1,
    }
}
