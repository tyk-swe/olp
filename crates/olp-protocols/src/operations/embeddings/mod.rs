use std::sync::Arc;

use olp_domain::oif::{Identity, Request, Value};
use serde_json::json;

use crate::operations::value::{model_changes, object_schema, raw_json};
use crate::operations::{
    Address, Dialect, OperationView, RAW_VECTOR_CLIENT, REVISION, TransportShape, Usage,
};

mod cohere;
mod cohere_result;
mod configuration;
mod requests;
mod result;

use cohere::{cohere_defaults, cohere_request_schema, lift_cohere_request};
use cohere_result::{cohere_input_text, lift_cohere_result};
use configuration::{defaults, input_text};
use requests::lift_request;
use result::{google_models, google_route, lift_result, probe};

fn identity(id: &str) -> Identity {
    Identity::new(id, REVISION)
}

#[derive(Debug, Clone, PartialEq, Eq, Default)]
pub struct Format {
    pub layout: String,
    pub dtype: String,
    pub encoding: String,
    pub logical_dimensions: i64,
    pub dimensions_known: bool,
    pub bits_per_dimension: i32,
}

#[derive(Debug, Clone)]
pub struct EmbeddingRequest {
    pub source: Request,
    pub dialect: String,
    pub inputs: usize,
    pub format: Format,
    pub estimate: i64,
}

#[derive(Debug, Clone)]
pub struct Vector {
    pub input_index: usize,
    pub source: Value,
    pub format: Format,
    pub stored_elements: usize,
    pub stored_bytes: usize,
    pub token_vectors: usize,
}

#[derive(Debug, Clone)]
pub struct EmbeddingResult {
    pub source: olp_domain::oif::OifResult,
    pub usage: Option<Usage>,
}

pub fn definitions() -> Vec<Dialect> {
    let specs: [(&str, &str, &str, &str); 10] = [
        ("openai-embeddings", "openai", "embeddings", ""),
        ("voyage-embeddings", "native", "embeddings", ""),
        ("gemini-embeddings", "gemini", "gemini_embeddings", ""),
        (
            "gemini-batch-embeddings",
            "gemini",
            "gemini_embeddings_batch",
            "",
        ),
        ("vertex-embeddings", "native", "vertex_embeddings", ""),
        ("bedrock-embeddings", "bedrock", "bedrock_embeddings", ""),
        ("cohere-embed-v2", "native", "", "embed"),
        ("tei-embeddings", "native", "", "embed"),
        ("tei-sparse-embeddings", "native", "", "embed_sparse"),
        ("tei-multivector-embeddings", "native", "", "embed_all"),
    ];
    specs
        .into_iter()
        .map(|(id, surface, path, relative)| build_dialect(id, surface, path, relative))
        .collect()
}

fn dialect_docs(id: &str) -> &'static str {
    if id == "voyage-embeddings" {
        "https://docs.voyageai.com/reference/embeddings-api"
    } else if id == "cohere-embed-v2" {
        "https://docs.cohere.com/reference/embed"
    } else if id.starts_with("tei-") {
        "https://github.com/huggingface/text-embeddings-inference/blob/29ccc53ba56c9b4f4de8f19a14858d527fab680d/router/src/http/types.rs"
    } else {
        "https://developers.openai.com/api/reference/resources/embeddings/methods/create"
    }
}

fn dialect_bindings(
    id: &str,
) -> (
    Option<crate::operations::BindModelFn>,
    Option<crate::operations::BindModelFn>,
    Option<crate::operations::ValidateRouteFn>,
) {
    match id {
        "openai-embeddings" | "voyage-embeddings" => (
            Some(Arc::new(model_changes)),
            Some(Arc::new(model_changes)),
            None,
        ),
        "cohere-embed-v2" => (Some(Arc::new(model_changes)), None, None),
        "gemini-embeddings" | "gemini-batch-embeddings" => (
            Some(Arc::new(|doc, model| Ok(google_models(doc, model)))),
            None,
            Some(Arc::new(google_route)),
        ),
        _ => (None, None, None),
    }
}

fn build_dialect(
    id: &'static str,
    surface: &'static str,
    path: &'static str,
    relative: &'static str,
) -> Dialect {
    let (bind_model, bind_result_model, validate_route) = dialect_bindings(id);
    let (dialect_defaults, request_schema) = if id == "cohere-embed-v2" {
        (cohere_defaults(), cohere_request_schema())
    } else {
        (
            defaults(id),
            object_schema(&json!({"model": {"type": "string"}}), &[input_field(id)]),
        )
    };
    Dialect {
        identity: identity(id),
        operation: identity("embeddings"),
        surface: surface.to_owned(),
        label: id.to_owned(),
        documentation: dialect_docs(id).to_owned(),
        address: Address {
            family_path: path.to_owned(),
            relative_path: relative.to_owned(),
        },
        transport: TransportShape::Json,
        request_schema,
        result_schema: raw_json(&json!({
            "description": "Native vector records and representation, without conversion.",
        })),
        defaults: dialect_defaults,
        request: Arc::new(move |src| {
            let req = if id == "cohere-embed-v2" {
                lift_cohere_request(src)?
            } else {
                lift_request(src, id)?
            };
            Ok(OperationView::EmbeddingRequest(req))
        }),
        result: Arc::new(move |req, res| {
            let out = if id == "cohere-embed-v2" {
                lift_cohere_result(req, res)?
            } else {
                lift_result(req, res, id)?
            };
            Ok(OperationView::EmbeddingResult(out))
        }),
        validate_route,
        bind_model,
        bind_result_model,
        estimate: Some(Arc::new(|view| match view {
            OperationView::EmbeddingRequest(r) => r.estimate,
            _ => 0,
        })),
        usage: Some(Arc::new(|view| match view {
            OperationView::EmbeddingResult(r) => r.usage.clone(),
            _ => None,
        })),
        required_client: Some(Arc::new(|view| match view {
            OperationView::EmbeddingRequest(r)
                if (r.format.dtype != "float32" && r.format.dtype != "float")
                    || r.format.layout != "dense" =>
            {
                RAW_VECTOR_CLIENT.to_owned()
            }
            _ => String::new(),
        })),
        input_text: Some(Arc::new(move |req| {
            if id == "cohere-embed-v2" {
                cohere_input_text(req)
            } else {
                input_text(req, id)
            }
        })),
        output_text: None,
        document_location: None,
        fetched_document: None,
        probe: Arc::new(move |model| probe(id, model)),
        evidence: "native-embedding-storage/1".to_owned(),
    }
}

pub(crate) fn input_field(id: &str) -> &'static str {
    match id {
        "openai-embeddings" | "voyage-embeddings" => "input",
        "gemini-embeddings" => "content",
        "gemini-batch-embeddings" => "requests",
        "vertex-embeddings" => "instances",
        "bedrock-embeddings" => "inputText",
        _ => "inputs",
    }
}
