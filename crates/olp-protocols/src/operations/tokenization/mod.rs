use std::collections::BTreeMap;
use std::sync::Arc;

use olp_domain::oif::{Change, Document, Identity, Kind, OifResult, Origin, Request, Value};
use serde_json::json;

use crate::operations::value::{member, object_schema, raw_json, raw_json_string};
use crate::operations::{Address, BindModelFn, Dialect, OperationView, REVISION, TransportShape};

pub mod bpe;
pub mod breakdown;
mod counts;
mod defaults;
pub mod estimate;
pub mod node;
mod policy;
mod policy_shapes;
pub mod prompt;
pub mod scan;
mod tokenize;
pub mod vocab;
pub mod walk;
pub mod walk_dialects;

pub use breakdown::Breakdown;
pub use counts::validate_route;
pub use estimate::{
    CHARS_PER_TOKEN, Counter, DEFAULT_OUTPUT_TOKENS, EXACT_BYTES, Family, Framing, IMAGE_TOKENS,
    MAX_TOKENS, MEDIA_TOKENS, Meter, Provenance, REPLY_PRIMING_TOKENS, TOKENS_PER_MESSAGE,
    TOKENS_PER_NAME, add_bounded, family_of, heuristic_bytes_tokens, heuristic_tokens,
    multiply_bounded, weaker,
};
pub use node::schema_text;
pub use prompt::{Count, Estimate, Prompt, estimate_request, estimate_request_with_breakdown};
pub use scan::{CL100K_BASE, Encoding, O200K_BASE, encoding_by_name, preload};
pub use vocab::TokenizerError;
pub use walk_dialects::output_bounds;

#[derive(Debug, Clone)]
pub struct CountRequest {
    pub source: Request,
    pub dialect: String,
    pub scope: String,
}

#[derive(Debug, Clone)]
pub struct CountResult {
    pub source: OifResult,
}

#[derive(Debug, Clone)]
pub struct TokenizeRequest {
    pub source: Request,
    pub inputs: Value,
    pub count: usize,
}

#[derive(Debug, Clone)]
pub struct TokenizeResult {
    pub source: OifResult,
}

fn identity(id: &str) -> Identity {
    Identity::new(id, REVISION)
}

pub fn definitions() -> Vec<Dialect> {
    let entries = [
        (
            "openai-input-tokens",
            "openai",
            "input_tokens",
            "https://developers.openai.com/api/reference/typescript/resources/responses/subresources/input_tokens/methods/count",
        ),
        (
            "anthropic-count-tokens",
            "anthropic",
            "anthropic_count",
            "https://platform.claude.com/docs/en/api/typescript/messages/count_tokens",
        ),
        (
            "gemini-count-tokens",
            "gemini",
            "gemini_count",
            "https://ai.google.dev/api/tokens",
        ),
        (
            "bedrock-count-tokens",
            "bedrock",
            "bedrock_count",
            "https://docs.aws.amazon.com/bedrock/latest/APIReference/API_runtime_CountTokens.html",
        ),
    ];
    let mut out: Vec<Dialect> = entries
        .into_iter()
        .map(|(id, surface, path, docs)| build_count_dialect(id, surface, path, docs))
        .collect();
    out.push(build_tei_tokenize_dialect());
    out
}

fn build_count_dialect(
    id: &'static str,
    surface: &'static str,
    path: &'static str,
    docs: &'static str,
) -> Dialect {
    let count_key = counts::count_field(id);
    let result_schema = if id == "openai-input-tokens" {
        object_schema(
            &json!({
                "object": {"const": "response.input_tokens"},
                "input_tokens": {"type": "integer", "minimum": 0},
            }),
            &["object", "input_tokens"],
        )
    } else {
        object_schema(
            &json!({count_key: {"type": "integer", "minimum": 0}}),
            &[count_key],
        )
    };
    let bind_model: Option<BindModelFn> = match id {
        "openai-input-tokens" | "anthropic-count-tokens" => {
            Some(Arc::new(|doc, model| Ok(bind_model_changes(doc, model))))
        }
        "gemini-count-tokens" => Some(Arc::new(|doc, model| Ok(bind_gemini_model(doc, model)))),
        _ => None,
    };
    let validate_route_fn = (id == "gemini-count-tokens")
        .then(|| Arc::new(counts::validate_route) as crate::operations::ValidateRouteFn);
    Dialect {
        identity: identity(id),
        operation: identity("token_count"),
        surface: surface.to_owned(),
        label: id.to_owned(),
        documentation: docs.to_owned(),
        address: Address::family(path),
        transport: TransportShape::Json,
        request_schema: defaults::count_request_schema(id),
        result_schema,
        defaults: defaults::count_defaults(id),
        request: Arc::new(move |src| {
            counts::count_request(src, id).map(OperationView::TokenCountRequest)
        }),
        result: Arc::new(move |req, res| counts::count_result(req, res, id)),
        validate_route: validate_route_fn,
        bind_model,
        bind_result_model: None,
        estimate: Some(Arc::new(document_estimate)),
        usage: None,
        required_client: None,
        input_text: Some(Arc::new(move |req| policy::count_text(req, id))),
        output_text: Some(Arc::new(policy::output_text)),
        document_location: None,
        fetched_document: None,
        probe: Arc::new(move |model| defaults::count_probe(id, model)),
        evidence: format!("{id}-native-count-scope/1"),
    }
}

fn build_tei_tokenize_dialect() -> Dialect {
    let mut tei_defaults = BTreeMap::new();
    tei_defaults.insert(
        "add_special_tokens".to_owned(),
        defaults::field(&json!({"type": "boolean"}), |v| v.kind() == Kind::Boolean),
    );
    tei_defaults.insert(
        "prompt_name".to_owned(),
        defaults::field(
            &json!({"type": ["string", "null"]}),
            defaults::nullable_string,
        ),
    );
    Dialect {
        identity: identity("tei-tokenize"),
        operation: identity("token_count"),
        surface: "native".to_owned(),
        label: "TEI native tokenizer".to_owned(),
        documentation: "https://github.com/huggingface/text-embeddings-inference/blob/29ccc53ba56c9b4f4de8f19a14858d527fab680d/router/src/http/types.rs".to_owned(),
        address: Address::relative("tokenize"),
        transport: TransportShape::Json,
        request_schema: object_schema(
            &json!({
                "inputs": {
                    "oneOf": [
                        {"type": "string"},
                        {"type": "array", "minItems": 1, "items": {"type": "string"}},
                    ]
                },
                "add_special_tokens": {"type": "boolean"},
                "prompt_name": {"type": ["string", "null"]},
            }),
            &["inputs"],
        ),
        result_schema: raw_json(&json!({
            "type": "array",
            "items": {
                "type": "array",
                "items": {
                    "type": "object",
                    "required": ["id", "text", "special", "start", "stop"],
                }
            },
            "description": "One ordered token array per input, retaining native IDs, text, special flags and nullable offsets.",
        })),
        defaults: tei_defaults,
        request: Arc::new(|src| tokenize::tokenize_request(src).map(OperationView::TokenizeRequest)),
        result: Arc::new(tokenize::tokenize_result),
        validate_route: None,
        bind_model: None,
        bind_result_model: None,
        estimate: Some(Arc::new(document_estimate)),
        usage: None,
        required_client: None,
        input_text: Some(Arc::new(policy::tokenize_text)),
        output_text: Some(Arc::new(policy::output_text)),
        document_location: None,
        fetched_document: None,
        probe: Arc::new(|_| {
            br#"{"inputs":"A neutral tokenizer probe.","add_special_tokens":true}"#.to_vec()
        }),
        evidence: "tei-tokenize-native-offsets/1".to_owned(),
    }
}

fn document_estimate(view: &OperationView) -> i64 {
    let raw_len = match view {
        OperationView::TokenCountRequest(r) => r.source.document().len(),
        OperationView::TokenizeRequest(r) => r.source.document().len(),
        _ => 0,
    };
    heuristic_bytes_tokens(raw_len).max(1)
}

fn bind_model_changes(_doc: &Document, model: &str) -> Vec<Change> {
    vec![Change::set(
        "/model",
        raw_json_string(&model),
        Origin::IdentityBinding,
        "published model binding",
    )]
}

fn bind_gemini_model(doc: &Document, model: &str) -> Vec<Change> {
    let nested = member(&doc.root(), "generateContentRequest");
    if nested.kind() != Kind::Object {
        return Vec::new();
    }
    let Some(model_val) = nested.lookup("model") else {
        return Vec::new();
    };
    if model_val.kind() != Kind::String {
        return Vec::new();
    }
    let bound = format!("models/{}", strip_model_prefix(model));
    vec![Change::set(
        "/generateContentRequest/model",
        raw_json_string(&bound),
        Origin::IdentityBinding,
        "published model binding",
    )]
}

pub(crate) fn strip_model_prefix(model: &str) -> &str {
    model.strip_prefix("models/").unwrap_or(model)
}
