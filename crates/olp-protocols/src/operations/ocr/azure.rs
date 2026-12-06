use std::collections::BTreeMap;
use std::sync::Arc;

use olp_domain::oif::{Change, Document, Kind, OifResult, Origin, Request, pointer};
use serde_json::json;

use crate::operations::value::{
    int_val, invalid as base_invalid, member, object_schema, optional, raw_json, raw_json_string,
    string_val, valid_std_base64, violation,
};
use crate::operations::{
    Address, Dialect, OperationError, OperationView, OperationWireRequest, PollState, Text,
    TransportShape, Usage,
};

use super::mapping::{azure_fetched_document, collect_text};
use super::{OcrRequest, OcrResult, conflict, identity, usage_of};

pub const AZURE_DOCUMENT_INTELLIGENCE: &str = "azure-document-intelligence-ocr";
pub const AZURE_API_VERSION: &str = "2024-11-30";

const PROBE_IMAGE_BASE64: &str = "iVBORw0KGgoAAAANSUhEUgAAAEAAAABACAIAAAAlC+aJAAAAXklEQVR4nO3PMQ0AMAzAsPInvYLYYVWKESTzjhsd8KsBrQGtAa0BrQGtAa0BrQGtAa0BrQGtAa0BrQGtAa0BrQGtAa0BrQGtAa0BrQGtAa0BrQGtAa0BrQGtAa0BbQHKU9LC7/CP1AAAAABJRU5ErkJggg==";

const AZURE_METADATA: &[&str] = &[
    "apiVersion",
    "modelId",
    "stringIndexType",
    "contentFormat",
    "unit",
];

#[derive(Debug, Clone)]
pub(crate) struct AzureSpan {
    pub offset: usize,
    pub length: usize,
}

#[derive(Debug, Clone)]
pub(crate) struct AzurePage {
    pub number: i64,
    pub spans: Vec<AzureSpan>,
    pub has_spans: bool,
}

#[derive(Debug, Clone)]
pub(crate) struct AzureResult {
    pub content: String,
    pub content_units: Vec<u16>,
    pub pages: Vec<AzurePage>,
    pub has_pages: bool,
    pub index_type: String,
}

pub(crate) fn azure_definition() -> Dialect {
    Dialect {
        identity: identity(AZURE_DOCUMENT_INTELLIGENCE),
        operation: identity("ocr"),
        surface: "native".to_owned(),
        label: "azure-document-intelligence-ocr document OCR".to_owned(),
        documentation:
            "https://learn.microsoft.com/en-us/rest/api/aiservices/document-models/analyze-document"
                .to_owned(),
        address: Address::relative("documentintelligence/documentModels/{model}:analyze"),
        transport: TransportShape::Poll202 {
            wire: Arc::new(azure_wire),
            poll: Arc::new(azure_poll_state),
            cancel_poll: Some(Arc::new(|poll_url| Some(("DELETE", poll_url.to_owned())))),
        },
        request_schema: object_schema(
            &json!({
                "model": {"type": "string"},
                "urlSource": {"type": "string"},
                "base64Source": {"type": "string"},
                "pages": {"type": "string"},
            }),
            &["model"],
        ),
        result_schema: object_schema(
            &json!({
                "status": {"type": "string"},
                "analyzeResult": {"type": "object"},
            }),
            &["status", "analyzeResult"],
        ),
        defaults: BTreeMap::new(),
        request: Arc::new(parse_azure_request),
        result: Arc::new(parse_azure_result),
        validate_route: None,
        bind_model: Some(Arc::new(crate::operations::value::model_changes)),
        bind_result_model: Some(Arc::new(|doc, model| {
            Ok(azure_bind_result_model(doc, model))
        })),
        estimate: None,
        usage: Some(Arc::new(usage_of)),
        required_client: None,
        input_text: None,
        output_text: Some(Arc::new(azure_output_text)),
        document_location: None,
        fetched_document: Some(Arc::new(azure_fetched_document)),
        probe: Arc::new(|model| {
            raw_json(&json!({"model": model, "base64Source": PROBE_IMAGE_BASE64}))
        }),
        evidence: "azure-document-intelligence-pages/1".to_owned(),
    }
}

fn azure_invalid(p: &str) -> OperationError {
    base_invalid(
        p,
        "The field is outside the reviewed Azure Document Intelligence analyze contract.",
    )
}

fn parse_azure_request(source: &Request) -> Result<OperationView, OperationError> {
    let root = source.document().root();
    if root.kind() != Kind::Object {
        return Err(azure_invalid("request"));
    }
    for m in root.members() {
        if !matches!(
            m.name.as_str(),
            "model" | "urlSource" | "base64Source" | "pages"
        ) {
            return Err(azure_invalid(&m.name));
        }
    }
    let model = member(&root, "model");
    if model.kind() != Kind::String || string_val(&model).is_empty() {
        return Err(azure_invalid("model"));
    }
    let url_value = root.lookup("urlSource");
    let b64_value = root.lookup("base64Source");
    if url_value.is_some() == b64_value.is_some() {
        return Err(azure_invalid("urlSource"));
    }
    if let Some(u) = url_value
        && (u.kind() != Kind::String || !string_val(&u).starts_with("https://"))
    {
        return Err(azure_invalid("urlSource"));
    }
    if let Some(b) = b64_value
        && (b.kind() != Kind::String || !valid_std_base64(&string_val(&b)))
    {
        return Err(azure_invalid("base64Source"));
    }
    let pages = member(&root, "pages");
    if !optional(&pages)
        && (pages.kind() != Kind::String || !valid_azure_pages(&string_val(&pages)))
    {
        return Err(azure_invalid("pages"));
    }
    Ok(OperationView::OcrRequest(OcrRequest {
        source: source.clone(),
    }))
}

fn valid_azure_pages(s: &str) -> bool {
    let parts: Vec<&str> = s.split(',').collect();
    if parts.is_empty() || parts.len() > 512 {
        return false;
    }
    for raw in parts {
        let part = raw.trim();
        if part.is_empty() {
            return false;
        }
        if let Some((lo, hi)) = part.split_once('-') {
            let Ok(lo_n) = lo.parse::<i64>() else {
                return false;
            };
            let Ok(hi_n) = hi.parse::<i64>() else {
                return false;
            };
            if lo_n < 1 || hi_n < lo_n {
                return false;
            }
        } else {
            let Ok(lo_n) = part.parse::<i64>() else {
                return false;
            };
            if lo_n < 1 {
                return false;
            }
        }
    }
    true
}

fn parse_azure_result(
    request: &Request,
    source: &OifResult,
) -> Result<OperationView, OperationError> {
    let _ = parse_azure_request(request)?;
    let root = source.source().root();
    let status = member(&root, "status");
    if status.kind() != Kind::String || string_val(&status) != "succeeded" {
        return Err(violation("/status", "ocr_analysis_status"));
    }
    let analyze = member(&root, "analyzeResult");
    if analyze.kind() != Kind::Object {
        return Err(violation("/analyzeResult", "ocr_analyze_result"));
    }
    if member(&analyze, "modelId").kind() != Kind::String {
        return Err(violation("/analyzeResult/modelId", "ocr_model"));
    }
    let fmt = member(&analyze, "contentFormat");
    if !optional(&fmt)
        && (fmt.kind() != Kind::String || !matches!(string_val(&fmt).as_str(), "markdown" | "text"))
    {
        return Err(violation(
            "/analyzeResult/contentFormat",
            "ocr_content_format",
        ));
    }
    let content = member(&analyze, "content");
    if content.kind() != Kind::String {
        return Err(violation("/analyzeResult/content", "ocr_content"));
    }
    let content_str = string_val(&content);
    let content_units: Vec<u16> = content_str.encode_utf16().collect();
    let units = content_units.len();
    let mut parsed = AzureResult {
        content: content_str,
        content_units,
        pages: Vec::new(),
        has_pages: false,
        index_type: string_val(&member(&analyze, "stringIndexType")),
    };
    let pages = member(&analyze, "pages");
    if pages.kind() != Kind::Absent {
        if pages.kind() != Kind::Array {
            return Err(violation("/analyzeResult/pages", "ocr_pages"));
        }
        parsed.has_pages = true;
        for (i, page) in pages.elements().iter().enumerate() {
            let path = format!("/analyzeResult/pages/{i}");
            let Some(number) = int_val(&member(page, "pageNumber")).filter(|&n| n >= 1) else {
                return Err(violation(format!("{path}/pageNumber"), "ocr_page_number"));
            };
            let mut entry = AzurePage {
                number,
                spans: Vec::new(),
                has_spans: false,
            };
            let spans = member(page, "spans");
            if spans.kind() != Kind::Absent {
                if spans.kind() != Kind::Array {
                    return Err(violation(format!("{path}/spans"), "ocr_page_spans"));
                }
                entry.has_spans = true;
                for span in spans.elements() {
                    let off =
                        int_val(&member(&span, "offset")).and_then(|v| usize::try_from(v).ok());
                    let len =
                        int_val(&member(&span, "length")).and_then(|v| usize::try_from(v).ok());
                    match (off, len) {
                        (Some(o), Some(l)) if o <= units && l <= units - o => {
                            entry.spans.push(AzureSpan {
                                offset: o,
                                length: l,
                            });
                        }
                        _ => return Err(violation(format!("{path}/spans"), "ocr_page_spans")),
                    }
                }
            }
            parsed.pages.push(entry);
        }
    }
    let usage = (parsed.has_pages && !parsed.pages.is_empty()).then(|| Usage {
        media_units: Some(parsed.pages.len().to_string()),
        ..Usage::default()
    });
    Ok(OperationView::OcrResult(OcrResult {
        source: source.clone(),
        usage,
        azure: Some(parsed),
    }))
}

fn azure_poll_state(doc: &Document) -> Result<PollState, OperationError> {
    match string_val(&member(&doc.root(), "status")).as_str() {
        "notStarted" | "running" => Ok(PollState::Pending),
        "succeeded" => Ok(PollState::Succeeded),
        "failed" => Ok(PollState::Failed),
        _ => Err(violation("/status", "ocr_poll_status")),
    }
}

fn azure_wire(view: &OperationView) -> Result<OperationWireRequest, OperationError> {
    let OperationView::OcrRequest(request) = view else {
        return Err(azure_invalid("request"));
    };
    let root = request.source.document().root();
    let format = if string_val(&member(&root, "model")) == "prebuilt-layout" {
        "markdown"
    } else {
        "text"
    };
    let mut query = BTreeMap::new();
    query.insert("api-version".to_owned(), AZURE_API_VERSION.to_owned());
    query.insert("outputContentFormat".to_owned(), format.to_owned());
    query.insert("stringIndexType".to_owned(), "utf16CodeUnit".to_owned());
    let pages = member(&root, "pages");
    if pages.kind() == Kind::String {
        query.insert("pages".to_owned(), string_val(&pages));
    }
    let body = if let Some(v) = root.lookup("urlSource") {
        raw_json(&json!({"urlSource": string_val(&v)}))
    } else if let Some(v) = root.lookup("base64Source") {
        raw_json(&json!({"base64Source": string_val(&v)}))
    } else {
        return Err(azure_invalid("urlSource"));
    };
    Ok(OperationWireRequest { query, body })
}

fn azure_bind_result_model(doc: &Document, model: &str) -> Vec<Change> {
    let analyze = member(&doc.root(), "analyzeResult");
    if analyze.lookup("modelId").is_none() {
        return Vec::new();
    }
    vec![Change::set(
        pointer("/analyzeResult", "modelId"),
        raw_json_string(&model),
        Origin::IdentityBinding,
        "published model binding",
    )]
}

fn azure_output_text(result: &OifResult) -> Result<Vec<Text>, OperationError> {
    let analyze = member(&result.source().root(), "analyzeResult");
    if analyze.kind() != Kind::Object {
        return Err(conflict("/analyzeResult"));
    }
    Ok(collect_text(&analyze, "/analyzeResult", AZURE_METADATA))
}

pub(crate) fn utf16_slice(units: &[u16], spans: &[AzureSpan]) -> Option<String> {
    let mut out = String::new();
    for span in spans {
        if span.offset > units.len() || span.length > units.len() - span.offset {
            return None;
        }
        if span.length == 0 {
            continue;
        }
        let end = span.offset + span.length;
        if (0xdc00..=0xdfff).contains(&units[span.offset])
            || (0xd800..=0xdbff).contains(&units[end - 1])
        {
            return None;
        }
        let decoded = String::from_utf16_lossy(&units[span.offset..end]);
        out.push_str(&decoded);
    }
    Some(out)
}
