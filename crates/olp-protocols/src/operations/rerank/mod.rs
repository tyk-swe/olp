use std::collections::HashSet;
use std::sync::Arc;

use olp_domain::oif::{Identity, Kind, OifResult, Request, Value};
use serde_json::json;

use crate::operations::tokenization::heuristic_bytes_tokens;
use crate::operations::value::{
    int_val, invalid, is_number, member, model_changes, object_schema, optional, position_val,
    raw_json, same_value, string_val, violation,
};
use crate::operations::{
    Address, Dialect, OperationError, OperationView, REVISION, TransportShape, Usage,
};

mod bedrock;
mod policy;
pub use bedrock::{decode_bedrock_rerank, encode_bedrock_rerank};

fn identity(id: &str) -> Identity {
    Identity::new(id, REVISION)
}

#[derive(Debug, Clone)]
pub struct RerankRequest {
    pub source: Request,
    pub dialect: String,
    pub documents: Value,
    pub top: usize,
    pub return_documents: bool,
    pub estimate: i64,
}

#[derive(Debug, Clone)]
pub struct RerankResult {
    pub source: OifResult,
    pub usage: Option<Usage>,
}

pub fn definitions() -> Vec<Dialect> {
    ["rerank", "voyage-rerank", "tei-rerank", "cohere-rerank-v2"]
        .into_iter()
        .map(build_dialect)
        .collect()
}

fn build_dialect(id: &'static str) -> Dialect {
    let surface = if id == "rerank" { "openai" } else { "native" };
    let address = match id {
        "tei-rerank" | "cohere-rerank-v2" => Address::relative("rerank"),
        _ => Address::family("rerank"),
    };
    let documentation = if id == "cohere-rerank-v2" {
        "https://docs.cohere.com/reference/rerank"
    } else {
        ""
    };
    let inputs = if id == "tei-rerank" {
        "texts"
    } else {
        "documents"
    };
    Dialect {
        identity: identity(id),
        operation: identity("rerank"),
        surface: surface.to_owned(),
        label: id.to_owned(),
        documentation: documentation.to_owned(),
        address,
        transport: TransportShape::Json,
        request_schema: object_schema(&json!({"query": {"type": "string"}}), &["query", inputs]),
        result_schema: raw_json(&json!({
            "description": "Native ranked records with unchanged scores, order and document correspondence.",
        })),
        defaults: policy::defaults(id),
        request: Arc::new(move |src| lift_request(src, id).map(OperationView::RerankRequest)),
        result: Arc::new(move |src, res| {
            lift_result(src, res, id).map(OperationView::RerankResult)
        }),
        validate_route: None,
        bind_model: (id != "tei-rerank")
            .then(|| Arc::new(model_changes) as crate::operations::BindModelFn),
        bind_result_model: (id != "tei-rerank" && id != "cohere-rerank-v2")
            .then(|| Arc::new(model_changes) as crate::operations::BindModelFn),
        estimate: Some(Arc::new(|view| match view {
            OperationView::RerankRequest(r) => r.estimate,
            _ => 0,
        })),
        usage: Some(Arc::new(|view| match view {
            OperationView::RerankResult(r) => r.usage.clone(),
            _ => None,
        })),
        required_client: None,
        input_text: Some(Arc::new(move |req| policy::input_text(req, id))),
        output_text: Some(Arc::new(policy::output_text)),
        document_location: None,
        fetched_document: None,
        probe: Arc::new(move |model| {
            if id == "tei-rerank" {
                raw_json(
                    &json!({"query": "rank probe", "texts": ["first", "second"], "raw_scores": true}),
                )
            } else {
                raw_json(
                    &json!({"model": model, "query": "rank probe", "documents": ["first", "second"]}),
                )
            }
        }),
        evidence: "native-rerank-identity-scores/1".to_owned(),
    }
}

fn validate_cohere_controls(root: &Value) -> Result<(), OperationError> {
    for name in [
        "top_k",
        "return_documents",
        "truncation",
        "truncate",
        "raw_scores",
        "return_text",
    ] {
        if root.lookup(name).is_some() {
            return Err(invalid(
                name,
                "This foreign rerank control has no Cohere native v2 meaning.",
            ));
        }
    }
    for name in ["max_tokens_per_doc", "priority"] {
        if let Some(value) = root.lookup(name) {
            let valid = int_val(&value).is_some_and(|n| {
                n >= 0
                    && !(name == "max_tokens_per_doc" && n == 0)
                    && !(name == "priority" && n > 999)
            });
            if !valid {
                return Err(invalid(
                    name,
                    "Use a supported native Cohere rerank v2 integer control.",
                ));
            }
        }
    }
    Ok(())
}

fn lift_request(source: &Request, id: &str) -> Result<RerankRequest, OperationError> {
    let root = source.document().root();
    if id == "cohere-rerank-v2" {
        validate_cohere_controls(&root)?;
    }
    if id != "tei-rerank" && member(&root, "model").kind() != Kind::String {
        return Err(invalid("model", "Use the native model identity."));
    }
    if root.kind() != Kind::Object || member(&root, "query").kind() != Kind::String {
        return Err(invalid("query", "Use a native query string."));
    }
    let doc_field = if id == "tei-rerank" {
        "texts"
    } else {
        "documents"
    };
    let documents = member(&root, doc_field);
    if documents.kind() != Kind::Array || documents.is_empty() {
        return Err(invalid(doc_field, "Use a non-empty document collection."));
    }
    let mut estimate = 1i64;
    for doc in documents.elements() {
        if doc.kind() != Kind::String && (id != "rerank" || doc.kind() != Kind::Object) {
            return Err(invalid(
                doc_field,
                "This dialect cannot execute the requested document representation.",
            ));
        }
        estimate += heuristic_bytes_tokens(doc.raw().len());
    }
    estimate += heuristic_bytes_tokens(string_val(&member(&root, "query")).len());
    let (top_name, return_name) = validate_dialect_controls(&root, id)?;
    let mut top = 0usize;
    if let Some(val) = root.lookup(top_name)
        && !optional(&val)
    {
        let Some(n) = position_val(&val) else {
            return Err(invalid(
                top_name,
                "Use a positive bounded native result count.",
            ));
        };
        if n < 1 || n > i32::MAX as usize {
            return Err(invalid(
                top_name,
                "Use a positive bounded native result count.",
            ));
        }
        top = n;
    }
    let mut return_documents = false;
    if let Some(val) = root.lookup(return_name) {
        if val.kind() != Kind::Boolean {
            return Err(invalid(return_name, "Use a native boolean control."));
        }
        return_documents = val.raw() == "true";
    }
    for name in ["raw_scores", "truncation", "truncate"] {
        if let Some(val) = root.lookup(name)
            && !optional(&val)
            && val.kind() != Kind::Boolean
        {
            return Err(invalid(name, "Use a native boolean control."));
        }
    }
    Ok(RerankRequest {
        source: source.clone(),
        dialect: id.to_owned(),
        documents,
        top,
        return_documents,
        estimate,
    })
}

fn validate_dialect_controls(
    root: &Value,
    id: &str,
) -> Result<(&'static str, &'static str), OperationError> {
    let mut top_name = "top_n";
    let mut return_name = "return_documents";
    if id == "voyage-rerank" {
        top_name = "top_k";
        if root.lookup("top_n").is_some() {
            return Err(invalid(
                "top_n",
                "Use the native top_k control, without a colliding alias.",
            ));
        }
    }
    if id == "rerank" && root.lookup("top_k").is_some() {
        return Err(invalid(
            "top_k",
            "Use the declared top_n control or the native Voyage dialect.",
        ));
    }
    if id == "tei-rerank" {
        return_name = "return_text";
        for name in ["top_n", "top_k", "return_documents", "documents"] {
            if root.lookup(name).is_some() {
                return Err(invalid(
                    name,
                    "The native rerank operation has no mapping for this control.",
                ));
            }
        }
    }
    Ok((top_name, return_name))
}

fn lift_result(
    source: &Request,
    native: &OifResult,
    id: &str,
) -> Result<RerankResult, OperationError> {
    let request = lift_request(source, id)?;
    let root = native.source().root();
    let (items, score_name, doc_name) = match id {
        "rerank" | "cohere-rerank-v2" => (member(&root, "results"), "relevance_score", "document"),
        "voyage-rerank" => (member(&root, "data"), "relevance_score", "document"),
        "tei-rerank" => (root.clone(), "score", "text"),
        _ => (root.clone(), "relevance_score", "document"),
    };
    if items.kind() != Kind::Array {
        return Err(violation("/results", "ranked_collection"));
    }
    let docs = request.documents.elements();
    let want = if request.top > 0 {
        request.top.min(docs.len())
    } else {
        docs.len()
    };
    if items.len() != want {
        return Err(violation("/results", "ranked_candidate_count"));
    }
    let mut seen = HashSet::with_capacity(want);
    for item in items.elements() {
        let Some(index) = position_val(&member(&item, "index")) else {
            return Err(violation("/results/index", "document_identity"));
        };
        if index >= docs.len() || !seen.insert(index) {
            return Err(violation("/results/index", "document_identity"));
        }
        if !is_number(&member(&item, score_name)) {
            return Err(violation("/results/score", "native_score"));
        }
        let document = member(&item, doc_name);
        let original = &docs[index];
        if request.return_documents && document.kind() == Kind::Absent {
            return Err(violation(
                "/results/document",
                "required_document_observation",
            ));
        }
        if document.kind() != Kind::Absent {
            validate_echoed_document(&document, original)?;
        }
    }
    let usage = extract_rerank_usage(&root)?;
    Ok(RerankResult {
        source: native.clone(),
        usage,
    })
}

fn validate_echoed_document(document: &Value, original: &Value) -> Result<(), OperationError> {
    if original.kind() == Kind::String {
        let text = if document.kind() == Kind::Object {
            member(document, "text")
        } else {
            document.clone()
        };
        if text.kind() != Kind::String || string_val(&text) != string_val(original) {
            return Err(violation("/results/document", "original_document_bytes"));
        }
    } else if !same_value(document, original) {
        return Err(violation("/results/document", "original_document_identity"));
    }
    Ok(())
}

fn extract_rerank_usage(root: &Value) -> Result<Option<Usage>, OperationError> {
    let mut usage = None;
    if let Some(u) = root.lookup("usage") {
        let Some(tokens) = int_val(&member(&u, "total_tokens")).filter(|&t| t >= 0) else {
            return Err(violation("/usage", "native_usage"));
        };
        usage = Some(Usage {
            input_tokens: Some(tokens),
            total_tokens: Some(tokens),
            ..Usage::default()
        });
    }
    let billed = member(&member(root, "meta"), "billed_units");
    if billed.kind() == Kind::Object {
        let units = member(&billed, "search_units");
        if !optional(&units) {
            if !is_number(&units) || units.raw().starts_with('-') {
                return Err(violation("/meta/billed_units", "native_usage"));
            }
            usage = Some(Usage {
                media_units: Some(units.raw().to_owned()),
                ..Usage::default()
            });
        }
    }
    Ok(usage)
}
