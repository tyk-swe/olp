use std::collections::BTreeMap;
use std::sync::Arc;

use olp_domain::oif::{Identity, Kind, OifResult, Request, Value, pointer};
use serde_json::json;

use crate::operations::value::{
    error, inert, int_val, invalid as base_invalid, member, model_changes, object_schema, optional,
    raw_json, string_val, violation,
};
use crate::operations::{
    Address, Dialect, OperationError, OperationView, REVISION, Text, TransportShape, Usage,
};

mod azure;
mod mapping;
mod vertex;

pub use azure::{AZURE_API_VERSION, AZURE_DOCUMENT_INTELLIGENCE};
pub use mapping::mappings;
pub use vertex::VERTEX;

pub const MISTRAL: &str = "mistral-ocr";
pub(crate) const PROBE_IMAGE: &str = "data:image/png;base64,iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNkYPhfDwAChwGA60e6kgAAAABJRU5ErkJggg==";

pub(crate) fn identity(id: &str) -> Identity {
    Identity::new(id, REVISION)
}

pub(crate) fn invalid(path: &str) -> OperationError {
    base_invalid(
        path,
        "The field is outside the frozen Mistral OCR contract.",
    )
}

pub(crate) fn conflict(path: &str) -> OperationError {
    error(
        "policy_conflict",
        path,
        "output_policy_coverage",
        "The output policy cannot inspect this native OCR result.",
    )
}

#[derive(Debug, Clone)]
pub struct OcrRequest {
    pub source: Request,
}

#[derive(Debug, Clone)]
pub struct OcrResult {
    pub source: OifResult,
    pub usage: Option<Usage>,
    pub(crate) azure: Option<azure::AzureResult>,
}

pub fn definitions() -> Vec<Dialect> {
    vec![
        Dialect {
            identity: identity(MISTRAL),
            operation: identity("ocr"),
            surface: "openai".to_owned(),
            label: "mistral-ocr document OCR".to_owned(),
            documentation: "https://docs.mistral.ai/api/endpoint/ocr".to_owned(),
            address: Address::relative("ocr"),
            transport: TransportShape::Json,
            request_schema: object_schema(
                &json!({
                    "model": {"type": "string"},
                    "document": {"type": "object"},
                    "pages": {"type": "array", "items": {"type": "integer"}},
                }),
                &["model", "document"],
            ),
            result_schema: object_schema(
                &json!({
                    "model": {"type": "string"},
                    "pages": {"type": "array"},
                    "usage_info": {"type": "object"},
                }),
                &["model", "pages", "usage_info"],
            ),
            defaults: BTreeMap::new(),
            request: Arc::new(parse_request),
            result: Arc::new(parse_result),
            validate_route: None,
            bind_model: Some(Arc::new(model_changes)),
            bind_result_model: Some(Arc::new(model_changes)),
            estimate: None,
            usage: Some(Arc::new(usage_of)),
            required_client: None,
            input_text: None,
            output_text: Some(Arc::new(output_text)),
            document_location: None,
            fetched_document: Some(Arc::new(mapping::mistral_fetched_document)),
            probe: Arc::new(|model| {
                raw_json(&json!({
                    "model": model,
                    "document": {"type": "image_url", "image_url": PROBE_IMAGE},
                }))
            }),
            evidence: "mistral-ocr-pages/1".to_owned(),
        },
        vertex::vertex_definition(),
        azure::azure_definition(),
    ]
}

pub(crate) fn usage_of(view: &OperationView) -> Option<Usage> {
    match view {
        OperationView::OcrResult(r) => r.usage.clone(),
        _ => None,
    }
}

fn parse_request(source: &Request) -> Result<OperationView, OperationError> {
    let root = source.document().root();
    if root.kind() != Kind::Object {
        return Err(invalid("request"));
    }
    for m in root.members() {
        if !matches!(
            m.name.as_str(),
            "model"
                | "document"
                | "id"
                | "pages"
                | "include_image_base64"
                | "image_limit"
                | "image_min_size"
                | "table_format"
                | "extract_header"
                | "extract_footer"
        ) {
            return Err(invalid(&m.name));
        }
    }
    if member(&root, "model").kind() != Kind::String {
        return Err(invalid("model"));
    }
    let id_val = member(&root, "id");
    if !optional(&id_val) && id_val.kind() != Kind::String {
        return Err(invalid("id"));
    }
    validate_document(&member(&root, "document"))?;
    let pages = member(&root, "pages");
    if !optional(&pages) {
        if pages.kind() != Kind::Array {
            return Err(invalid("pages"));
        }
        for e in pages.elements() {
            if int_val(&e).is_none_or(|n| n < 0) {
                return Err(invalid("pages"));
            }
        }
    }
    for name in ["image_limit", "image_min_size"] {
        let v = member(&root, name);
        if !optional(&v) && int_val(&v).is_none_or(|n| n < 0) {
            return Err(invalid(name));
        }
    }
    for name in ["include_image_base64", "extract_header", "extract_footer"] {
        let v = member(&root, name);
        if !optional(&v) && v.kind() != Kind::Boolean {
            return Err(invalid(name));
        }
    }
    let tf = member(&root, "table_format");
    if !optional(&tf)
        && (tf.kind() != Kind::String || !matches!(string_val(&tf).as_str(), "markdown" | "html"))
    {
        return Err(invalid("table_format"));
    }
    Ok(OperationView::OcrRequest(OcrRequest {
        source: source.clone(),
    }))
}

fn validate_document(v: &Value) -> Result<(), OperationError> {
    if v.kind() != Kind::Object {
        return Err(invalid("document"));
    }
    for m in v.members() {
        if !matches!(
            m.name.as_str(),
            "type" | "document_url" | "document_name" | "image_url"
        ) {
            return Err(invalid(&format!("document.{}", m.name)));
        }
    }
    match string_val(&member(v, "type")).as_str() {
        "document_url" => {
            let name = member(v, "document_name");
            if !optional(&name) && name.kind() != Kind::String {
                return Err(invalid("document.document_name"));
            }
            if !remote_url(&member(v, "document_url")) {
                return Err(invalid("document.document_url"));
            }
        }
        "image_url" => {
            let mut u = member(v, "image_url");
            if u.kind() == Kind::Object {
                for m in u.members() {
                    if m.name != "url" {
                        return Err(invalid(&format!("document.image_url.{}", m.name)));
                    }
                }
                u = member(&u, "url");
            }
            if !remote_url(&u) {
                return Err(invalid("document.image_url"));
            }
        }
        _ => return Err(invalid("document.type")),
    }
    Ok(())
}

fn remote_url(v: &Value) -> bool {
    if v.kind() != Kind::String {
        return false;
    }
    let s = string_val(v);
    s.starts_with("https://") || s.starts_with("data:")
}

fn parse_result(request: &Request, source: &OifResult) -> Result<OperationView, OperationError> {
    let _ = parse_request(request)?;
    let root = source.source().root();
    if member(&root, "model").kind() != Kind::String {
        return Err(violation("/model", "ocr_model"));
    }
    let pages = member(&root, "pages");
    if pages.kind() != Kind::Array {
        return Err(violation("/pages", "ocr_pages"));
    }
    for (i, page) in pages.elements().iter().enumerate() {
        let path = format!("/pages/{i}");
        if int_val(&member(page, "index")).is_none_or(|n| n < 0) {
            return Err(violation(format!("{path}/index"), "ocr_page_index"));
        }
        if member(page, "markdown").kind() != Kind::String {
            return Err(violation(format!("{path}/markdown"), "ocr_page_markdown"));
        }
    }
    let Some(processed) =
        int_val(&member(&member(&root, "usage_info"), "pages_processed")).filter(|&n| n >= 0)
    else {
        return Err(violation(
            "/usage_info/pages_processed",
            "ocr_pages_processed",
        ));
    };
    Ok(OperationView::OcrResult(OcrResult {
        source: source.clone(),
        usage: Some(Usage {
            media_units: Some(processed.to_string()),
            ..Usage::default()
        }),
        azure: None,
    }))
}

fn output_text(result: &OifResult) -> Result<Vec<Text>, OperationError> {
    let mut out = Vec::new();
    let root = result.source().root();
    for f in root.members() {
        match f.name.as_str() {
            "pages" | "model" | "usage_info" => {}
            "document_annotation" => {
                if !optional(&f.value) {
                    return Err(conflict("/document_annotation"));
                }
            }
            _ => {
                if !inert(&f.value) {
                    return Err(conflict(&pointer("", &f.name)));
                }
            }
        }
    }
    for (i, page) in member(&root, "pages").elements().iter().enumerate() {
        collect_mistral_page_text(page, &format!("/pages/{i}"), &mut out)?;
    }
    Ok(out)
}

fn collect_mistral_page_text(
    page: &Value,
    path: &str,
    out: &mut Vec<Text>,
) -> Result<(), OperationError> {
    for f in page.members() {
        let p = pointer(path, &f.name);
        match f.name.as_str() {
            "markdown" | "header" | "footer" => {
                if f.value.kind() == Kind::String {
                    out.push(Text {
                        pointer: p,
                        value: string_val(&f.value),
                    });
                } else if !inert(&f.value) {
                    return Err(conflict(&p));
                }
            }
            "index" => {}
            "dimensions" => {
                if !inert(&f.value) {
                    if f.value.kind() != Kind::Object {
                        return Err(conflict(&p));
                    }
                    for m in f.value.members() {
                        if !inert(&m.value) {
                            return Err(conflict(&pointer(&p, &m.name)));
                        }
                    }
                }
            }
            "images" => {
                if f.value.kind() != Kind::Array && !inert(&f.value) {
                    return Err(conflict(&p));
                }
                for (j, image) in f.value.elements().iter().enumerate() {
                    let ip = format!("{p}/{j}");
                    for m in image.members() {
                        let mp = pointer(&ip, &m.name);
                        match m.name.as_str() {
                            "id" => {}
                            "image_base64" | "image_annotation" => {
                                if !optional(&m.value) {
                                    return Err(conflict(&mp));
                                }
                            }
                            _ => {
                                if !inert(&m.value) {
                                    return Err(conflict(&mp));
                                }
                            }
                        }
                    }
                }
            }
            "tables" => {
                if f.value.kind() != Kind::Array && !inert(&f.value) {
                    return Err(conflict(&p));
                }
                for (j, table) in f.value.elements().iter().enumerate() {
                    let tp = format!("{p}/{j}");
                    for m in table.members() {
                        let mp = pointer(&tp, &m.name);
                        match m.name.as_str() {
                            "content" => {
                                if m.value.kind() == Kind::String {
                                    out.push(Text {
                                        pointer: mp,
                                        value: string_val(&m.value),
                                    });
                                } else if !inert(&m.value) {
                                    return Err(conflict(&mp));
                                }
                            }
                            "id" | "format" => {}
                            _ => {
                                if !inert(&m.value) {
                                    return Err(conflict(&mp));
                                }
                            }
                        }
                    }
                }
            }
            _ => {
                if !inert(&f.value) {
                    return Err(conflict(&p));
                }
            }
        }
    }
    Ok(())
}
