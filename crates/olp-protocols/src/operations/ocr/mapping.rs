use std::sync::Arc;

use olp_domain::oif::{
    Document, Kind, Limits, OifResult, Provenance, Request, Value, parse_json, pointer,
};
use serde::Serialize;

use crate::operations::value::{
    int_val, member, optional, position_val, raw_json, string_val, valid_std_base64, violation,
};
use crate::operations::{Mapping, OperationError, OperationView, Text, Usage};

use super::azure::{AZURE_DOCUMENT_INTELLIGENCE, AzureResult, utf16_slice};
use super::vertex::{VERTEX, VERTEX_MIME_TYPES, vertex_page_text};
use super::{MISTRAL, identity, invalid};

pub fn mappings() -> Vec<Mapping> {
    vec![
        Mapping {
            source: identity(MISTRAL),
            target: identity(VERTEX),
            lower: Arc::new(lower_vertex),
            validate_effective: None,
            project: Arc::new(project_vertex),
            evidence: "ocr-mistral-vertex-document-processing/1".to_owned(),
        },
        Mapping {
            source: identity(MISTRAL),
            target: identity(AZURE_DOCUMENT_INTELLIGENCE),
            lower: Arc::new(lower_azure),
            validate_effective: None,
            project: Arc::new(project_azure),
            evidence: "ocr-mistral-azure-document-intelligence/1".to_owned(),
        },
    ]
}

pub(crate) fn collect_text(v: &Value, path: &str, skip: &[&str]) -> Vec<Text> {
    let mut out = Vec::new();
    match v.kind() {
        Kind::String => out.push(Text {
            pointer: path.to_owned(),
            value: string_val(v),
        }),
        Kind::Array => {
            for (i, e) in v.elements().iter().enumerate() {
                out.extend(collect_text(e, &format!("{path}/{i}"), skip));
            }
        }
        Kind::Object => {
            for m in v.members() {
                if !skip.contains(&m.name.as_str()) {
                    out.extend(collect_text(&m.value, &pointer(path, &m.name), skip));
                }
            }
        }
        _ => {}
    }
    out
}

fn document_url(v: &Value) -> Result<String, OperationError> {
    match string_val(&member(v, "type")).as_str() {
        "document_url" => Ok(string_val(&member(v, "document_url"))),
        "image_url" => {
            let mut u = member(v, "image_url");
            if u.kind() == Kind::Object {
                u = member(&u, "url");
            }
            Ok(string_val(&u))
        }
        _ => Err(invalid("document.type")),
    }
}

pub(crate) fn mistral_fetched_document(source: &Request) -> bool {
    document_url(&member(&source.document().root(), "document"))
        .is_ok_and(|url| url.starts_with("https://"))
}

pub(crate) fn azure_fetched_document(source: &Request) -> bool {
    source.document().root().lookup("urlSource").is_some()
}

#[derive(Serialize)]
struct MappedPage {
    index: i64,
    markdown: String,
}

#[derive(Serialize)]
struct MappedUsage {
    pages_processed: i64,
}

#[derive(Serialize)]
struct MappedResult<'a> {
    model: &'a str,
    pages: Vec<MappedPage>,
    #[serde(skip_serializing_if = "Option::is_none")]
    usage_info: Option<MappedUsage>,
}

#[derive(Serialize)]
struct MappedVertexRaw {
    content: String,
    #[serde(rename = "mimeType")]
    mime_type: String,
}

#[derive(Serialize)]
struct MappedVertexSelector {
    pages: Vec<i64>,
}

#[derive(Serialize)]
struct MappedVertexOptions {
    #[serde(rename = "individualPageSelector")]
    individual_page_selector: MappedVertexSelector,
}

#[derive(Serialize)]
struct MappedVertexRequest {
    #[serde(rename = "rawDocument")]
    raw_document: MappedVertexRaw,
    #[serde(rename = "processOptions", skip_serializing_if = "Option::is_none")]
    process_options: Option<MappedVertexOptions>,
}

#[derive(Serialize)]
struct MappedAzureRequest {
    model: String,
    #[serde(rename = "urlSource", skip_serializing_if = "String::is_empty")]
    url_source: String,
    #[serde(rename = "base64Source", skip_serializing_if = "String::is_empty")]
    base64_source: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pages: String,
}

fn page_numbers(root: &Value) -> Result<(Vec<i64>, bool), OperationError> {
    let pages = member(root, "pages");
    if optional(&pages) {
        return Ok((Vec::new(), false));
    }
    if pages.kind() != Kind::Array {
        return Err(invalid("pages"));
    }
    let elems = pages.elements();
    let mut numbers = Vec::with_capacity(elems.len());
    for e in elems {
        let Some(n) = int_val(&e).filter(|n| (0..i64::MAX).contains(n)) else {
            return Err(invalid("pages"));
        };
        numbers.push(n + 1);
    }
    Ok((numbers, true))
}

fn mapped_usage_info(
    usage: Option<&Usage>,
    ptr: &'static str,
) -> Result<Option<MappedUsage>, OperationError> {
    let Some(units) = usage.and_then(|u| u.media_units.as_deref()) else {
        return Ok(None);
    };
    let processed = units
        .parse::<i64>()
        .map_err(|_| violation(ptr, "ocr_pages_processed"))?;
    Ok(Some(MappedUsage {
        pages_processed: processed,
    }))
}

fn lower_vertex(
    source: &Request,
    _view: &OperationView,
) -> Result<(Document, Vec<Provenance>), OperationError> {
    let root = source.document().root();
    for m in root.members() {
        if !matches!(m.name.as_str(), "model" | "document" | "pages") {
            return Err(invalid(&m.name));
        }
    }
    let doc_val = member(&root, "document");
    if !optional(&member(&doc_val, "document_name")) {
        return Err(invalid("document.document_name"));
    }
    let url = document_url(&doc_val)?;
    let (content, mime_type) = data_url(&url)?;
    let (numbers, present) = page_numbers(&root)?;
    if present && numbers.is_empty() {
        return Err(invalid("pages"));
    }
    let options = present.then_some(MappedVertexOptions {
        individual_page_selector: MappedVertexSelector { pages: numbers },
    });
    let payload = MappedVertexRequest {
        raw_document: MappedVertexRaw { content, mime_type },
        process_options: options,
    };
    let doc = parse_json(&raw_json(&payload), Limits::default())
        .map_err(|e| OperationError::Oif(e.into()))?;
    Ok((doc, Vec::new()))
}

fn data_url(s: &str) -> Result<(String, String), OperationError> {
    let Some((meta, content)) = s.split_once(',') else {
        return Err(invalid("document"));
    };
    let Some(mime_type) = meta
        .strip_prefix("data:")
        .and_then(|rest| rest.strip_suffix(";base64"))
    else {
        return Err(invalid("document"));
    };
    if !VERTEX_MIME_TYPES.contains(&mime_type) || !valid_std_base64(content) {
        return Err(invalid("document"));
    }
    Ok((content.to_owned(), mime_type.to_owned()))
}

fn project_vertex(
    _source: &Request,
    result: &OifResult,
    view: &OperationView,
    route: &str,
) -> Result<Document, OperationError> {
    let OperationView::OcrResult(parsed) = view else {
        return Err(violation("/view", "operation_view"));
    };
    let document = member(&result.source().root(), "document");
    let text = string_val(&member(&document, "text"));
    let elements = member(&document, "pages").elements();
    let mut pages = Vec::with_capacity(elements.len());
    for (i, page) in elements.iter().enumerate() {
        let idx = position_val(&member(page, "pageNumber"))
            .filter(|&n| n >= 1)
            .map_or(i, |n| n - 1);
        pages.push(MappedPage {
            index: i64::try_from(idx).unwrap_or(0),
            markdown: vertex_page_text(&text, page),
        });
    }
    let usage = mapped_usage_info(parsed.usage.as_ref(), "/document/pages")?;
    let out = MappedResult {
        model: route,
        pages,
        usage_info: usage,
    };
    parse_json(&raw_json(&out), Limits::default()).map_err(|e| OperationError::Oif(e.into()))
}

fn azure_source(raw_url: &str) -> Result<(String, String), OperationError> {
    if raw_url.starts_with("https://") {
        return Ok((raw_url.to_owned(), String::new()));
    }
    if let Some((_, payload)) = raw_url
        .strip_prefix("data:")
        .and_then(|rest| rest.split_once(";base64,"))
    {
        if !valid_std_base64(payload) {
            return Err(invalid("document"));
        }
        return Ok((String::new(), payload.to_owned()));
    }
    Err(invalid("document"))
}

fn lower_azure(
    source: &Request,
    _view: &OperationView,
) -> Result<(Document, Vec<Provenance>), OperationError> {
    let root = source.document().root();
    for m in root.members() {
        if !matches!(
            m.name.as_str(),
            "model"
                | "document"
                | "pages"
                | "table_format"
                | "include_image_base64"
                | "extract_header"
                | "extract_footer"
        ) {
            return Err(invalid(&m.name));
        }
    }
    if !optional(&member(&root, "table_format")) {
        return Err(invalid("table_format"));
    }
    for name in ["include_image_base64", "extract_header", "extract_footer"] {
        let v = member(&root, name);
        if !optional(&v) && v.raw() != "false" {
            return Err(invalid(name));
        }
    }
    let doc = member(&root, "document");
    if doc.lookup("document_name").is_some() {
        return Err(invalid("document.document_name"));
    }
    let raw_url = document_url(&doc)?;
    let (url_source, base64_source) = azure_source(&raw_url)?;
    let (numbers, present) = page_numbers(&root)?;
    if present && numbers.is_empty() {
        return Err(invalid("pages"));
    }
    let payload = MappedAzureRequest {
        model: string_val(&member(&root, "model")),
        url_source,
        base64_source,
        pages: azure_page_ranges(&numbers),
    };
    let parsed = parse_json(&raw_json(&payload), Limits::default())
        .map_err(|e| OperationError::Oif(e.into()))?;
    Ok((parsed, Vec::new()))
}

fn azure_page_ranges(numbers: &[i64]) -> String {
    let mut sorted = numbers.to_vec();
    sorted.sort_unstable();
    sorted.dedup();
    let mut parts = Vec::new();
    let mut start = 0usize;
    while start < sorted.len() {
        let mut end = start;
        while end + 1 < sorted.len() && sorted[end + 1] == sorted[end] + 1 {
            end += 1;
        }
        if end > start {
            parts.push(format!("{}-{}", sorted[start], sorted[end]));
        } else {
            parts.push(sorted[start].to_string());
        }
        start = end + 1;
    }
    parts.join(",")
}

fn azure_pages(parsed: &AzureResult) -> Result<Vec<MappedPage>, OperationError> {
    if parsed.pages.is_empty() {
        return Ok(vec![MappedPage {
            index: 0,
            markdown: parsed.content.clone(),
        }]);
    }
    let mut pages = Vec::with_capacity(parsed.pages.len());
    for page in &parsed.pages {
        let markdown = if parsed.pages.len() > 1 || page.has_spans {
            if !page.has_spans {
                return Err(violation("/analyzeResult/pages", "ocr_page_spans"));
            }
            if page.spans.is_empty() {
                String::new()
            } else {
                utf16_slice(&parsed.content_units, &page.spans)
                    .ok_or_else(|| violation("/analyzeResult/pages", "ocr_page_spans"))?
            }
        } else {
            parsed.content.clone()
        };
        pages.push(MappedPage {
            index: page.number - 1,
            markdown,
        });
    }
    Ok(pages)
}

fn project_azure(
    _source: &Request,
    _result: &OifResult,
    view: &OperationView,
    route: &str,
) -> Result<Document, OperationError> {
    let OperationView::OcrResult(parsed_view) = view else {
        return Err(violation("/view", "operation_view"));
    };
    let Some(parsed) = parsed_view.azure.as_ref() else {
        return Err(violation("/analyzeResult", "ocr_analyze_result"));
    };
    if !parsed.index_type.is_empty() && parsed.index_type != "utf16CodeUnit" {
        return Err(violation(
            "/analyzeResult/stringIndexType",
            "ocr_string_index_type",
        ));
    }
    let pages = azure_pages(parsed)?;
    let usage = mapped_usage_info(parsed_view.usage.as_ref(), "/analyzeResult/pages")?;
    let out = MappedResult {
        model: route,
        pages,
        usage_info: usage,
    };
    parse_json(&raw_json(&out), Limits::default()).map_err(|e| OperationError::Oif(e.into()))
}
