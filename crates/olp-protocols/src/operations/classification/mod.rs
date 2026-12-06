use std::collections::BTreeMap;
use std::sync::Arc;

use olp_domain::oif::{Change, Document, Identity, Kind, OifResult, Origin, Request, Value};
use serde_json::json;

use crate::operations::tokenization::heuristic_bytes_tokens;
use crate::operations::value::{
    boolean_field, enum_field, error, field_schema, invalid, member, model_changes,
    nullable_boolean_field, object_schema, raw_json, raw_json_string, string_val, violation,
};
use crate::operations::{
    Address, Dialect, Field, OperationError, OperationView, REVISION, TransportShape,
};

mod policy;
mod predict;

const TEI_DOCS: &str = "https://github.com/huggingface/text-embeddings-inference/blob/29ccc53ba56c9b4f4de8f19a14858d527fab680d/router/src/http/types.rs";
const TRUNCATION_DIRECTIONS: &[&str] = &["Left", "left", "Right", "right"];

fn identity(op: &str) -> Identity {
    Identity::new(op, REVISION)
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct Scope {
    pub kind: String,
    pub count: usize,
}

#[derive(Debug, Clone)]
pub struct ModerationRequest {
    pub source: Request,
    pub scope: Scope,
}

#[derive(Debug, Clone)]
pub struct ModerationResult {
    pub source: OifResult,
}

#[derive(Debug, Clone)]
pub struct PredictRequest {
    pub source: Request,
    pub batch: bool,
    pub count: usize,
}

#[derive(Debug, Clone)]
pub struct PredictResult {
    pub source: OifResult,
}

#[derive(Debug, Clone)]
pub struct ScoringRequest {
    pub source: Request,
    pub sentences: Value,
}

#[derive(Debug, Clone)]
pub struct ScoringResult {
    pub source: OifResult,
}

pub fn definitions() -> Vec<Dialect> {
    vec![moderation_dialect(), predict_dialect(), scoring_dialect()]
}

fn moderation_dialect() -> Dialect {
    Dialect {
        identity: identity("openai-moderation"),
        operation: identity("moderation"),
        surface: "openai".to_owned(),
        label: "OpenAI native moderation".to_owned(),
        documentation: "https://developers.openai.com/api/reference/typescript/resources/moderations/methods/create".to_owned(),
        address: Address::family("moderation"),
        transport: TransportShape::Json,
        request_schema: object_schema(
            &json!({
                "model": {"type": "string"},
                "input": {
                    "oneOf": [
                        {"type": "string"},
                        {"type": "array", "minItems": 1, "items": {"type": ["string", "object"]}},
                    ]
                },
            }),
            &["input"],
        ),
        result_schema: object_schema(
            &json!({
                "id": {"type": "string"},
                "model": {"type": "string"},
                "results": {
                    "type": "array",
                    "minItems": 1,
                    "items": {
                        "type": "object",
                        "required": ["flagged", "categories", "category_scores"],
                    },
                },
            }),
            &["id", "model", "results"],
        ),
        defaults: BTreeMap::new(),
        request: Arc::new(|src| moderation_request(src).map(OperationView::ModerationRequest)),
        result: Arc::new(moderation_result),
        validate_route: None,
        bind_model: Some(Arc::new(bind_model)),
        bind_result_model: Some(Arc::new(model_changes)),
        estimate: Some(Arc::new(document_estimate)),
        usage: None,
        required_client: None,
        input_text: Some(Arc::new(policy::moderation_text)),
        output_text: Some(Arc::new(policy::output_text)),
        document_location: None,
        fetched_document: None,
        probe: Arc::new(|model| {
            raw_json(&json!({"model": model, "input": "A neutral moderation probe."}))
        }),
        evidence: "openai-moderation-native-scope/1".to_owned(),
    }
}

fn predict_dialect() -> Dialect {
    let mut defaults = BTreeMap::new();
    defaults.insert("truncate".to_owned(), nullable_boolean_field());
    defaults.insert(
        "raw_scores".to_owned(),
        boolean_field("Use a native boolean."),
    );
    defaults.insert("truncation_direction".to_owned(), direction_field());
    Dialect {
        identity: identity("tei-classification"),
        operation: identity("classification"),
        surface: "native".to_owned(),
        label: "TEI native classification".to_owned(),
        documentation: TEI_DOCS.to_owned(),
        address: Address::relative("predict"),
        transport: TransportShape::Json,
        request_schema: object_schema(
            &json!({
                "inputs": {
                    "description": "Scalar, one/two-string single sequence, or nonempty nested batch of one/two-string sequences.",
                    "type": ["string", "array"],
                },
                "truncate": {"type": ["boolean", "null"]},
                "raw_scores": {"type": "boolean"},
                "truncation_direction": {"enum": TRUNCATION_DIRECTIONS},
            }),
            &["inputs"],
        ),
        result_schema: raw_json(&json!({
            "type": "array",
            "description": "Prediction records for a single sequence, or one prediction-record array per batch input; exact native scores and ordered labels.",
        })),
        defaults,
        request: Arc::new(|src| predict::predict_request(src).map(OperationView::PredictRequest)),
        result: Arc::new(predict::predict_result),
        validate_route: None,
        bind_model: None,
        bind_result_model: None,
        estimate: Some(Arc::new(document_estimate)),
        usage: None,
        required_client: None,
        input_text: Some(Arc::new(policy::predict_text)),
        output_text: Some(Arc::new(policy::output_text)),
        document_location: None,
        fetched_document: None,
        probe: Arc::new(|_| {
            br#"{"inputs":"A neutral classification probe.","raw_scores":true}"#.to_vec()
        }),
        evidence: "tei-predict-pair-batch-scores/1".to_owned(),
    }
}

fn scoring_dialect() -> Dialect {
    let mut defaults = BTreeMap::new();
    defaults.insert(
        "parameters".to_owned(),
        field_schema(
            &json!({"type": ["object", "null"]}),
            predict::validate_parameters,
        ),
    );
    Dialect {
        identity: identity("tei-scoring"),
        operation: identity("scoring"),
        surface: "native".to_owned(),
        label: "TEI native similarity".to_owned(),
        documentation: TEI_DOCS.to_owned(),
        address: Address::relative("similarity"),
        transport: TransportShape::Json,
        request_schema: object_schema(
            &json!({
                "inputs": {
                    "type": "object",
                    "required": ["source_sentence", "sentences"],
                    "properties": {
                        "source_sentence": {"type": "string"},
                        "sentences": {"type": "array", "minItems": 1, "items": {"type": "string"}},
                    },
                },
                "parameters": {"type": ["object", "null"]},
            }),
            &["inputs"],
        ),
        result_schema: raw_json(&json!({
            "type": "array",
            "items": {"type": "number"},
            "description": "One unchanged similarity score per input sentence, in original order.",
        })),
        defaults,
        request: Arc::new(|src| predict::scoring_request(src).map(OperationView::ScoringRequest)),
        result: Arc::new(predict::scoring_result),
        validate_route: None,
        bind_model: None,
        bind_result_model: None,
        estimate: Some(Arc::new(document_estimate)),
        usage: None,
        required_client: None,
        input_text: Some(Arc::new(policy::scoring_text)),
        output_text: Some(Arc::new(policy::output_text)),
        document_location: None,
        fetched_document: None,
        probe: Arc::new(|_| {
            br#"{"inputs":{"source_sentence":"source","sentences":["first","second"]}}"#.to_vec()
        }),
        evidence: "tei-similarity-set-scores/1".to_owned(),
    }
}

fn bind_model(doc: &Document, model: &str) -> Result<Vec<Change>, OperationError> {
    if doc.root().kind() != Kind::Object {
        return Err(invalid("model", "The native request must be an object."));
    }
    Ok(vec![Change::set(
        "/model",
        raw_json_string(&model),
        Origin::IdentityBinding,
        "published model binding",
    )])
}

fn document_estimate(view: &OperationView) -> i64 {
    let len = match view {
        OperationView::ModerationRequest(r) => r.source.document().len(),
        OperationView::PredictRequest(r) => r.source.document().len(),
        OperationView::ScoringRequest(r) => r.source.document().len(),
        _ => 0,
    };
    heuristic_bytes_tokens(len)
}

pub(crate) fn direction_field() -> Field {
    enum_field(
        "truncation_direction",
        "Use a documented native truncation direction.",
        TRUNCATION_DIRECTIONS,
    )
}

pub(crate) fn validate_fields(
    root: &Value,
    fields: &[(&str, Field)],
) -> Result<(), OperationError> {
    for (name, field) in fields {
        if let Some(value) = root.lookup(name)
            && (field.validate)(&value).is_err()
        {
            return Err(invalid(
                *name,
                "The control does not match its native schema.",
            ));
        }
    }
    Ok(())
}

pub(crate) fn moderation_request(source: &Request) -> Result<ModerationRequest, OperationError> {
    let root = source.document().root();
    if root.kind() != Kind::Object {
        return Err(invalid("request", "Use a native moderation object."));
    }
    if let Some(model) = root.lookup("model")
        && model.kind() != Kind::String
    {
        return Err(invalid("model", "Use a model string or omit it."));
    }
    let input = member(&root, "input");
    if input.kind() == Kind::String {
        return Ok(ModerationRequest {
            source: source.clone(),
            scope: Scope {
                kind: "single-text".to_owned(),
                count: 1,
            },
        });
    }
    if input.kind() != Kind::Array || input.is_empty() {
        return Err(invalid(
            "input",
            "Use native text, a text batch, or a multimodal input array.",
        ));
    }
    let items = input.elements();
    if items[0].kind() == Kind::String {
        for item in &items {
            if item.kind() != Kind::String {
                return Err(invalid(
                    "input",
                    "Text batches cannot contain multimodal blocks.",
                ));
            }
        }
        return Ok(ModerationRequest {
            source: source.clone(),
            scope: Scope {
                kind: "text-batch".to_owned(),
                count: items.len(),
            },
        });
    }
    for item in &items {
        if item.kind() != Kind::Object {
            return Err(invalid(
                "input",
                "Multimodal input entries must be objects.",
            ));
        }
        match string_val(&member(item, "type")).as_str() {
            "text" => {
                if member(item, "text").kind() != Kind::String {
                    return Err(invalid("input.text", "Text blocks require native text."));
                }
            }
            "image_url" => {
                let img = member(item, "image_url");
                if img.kind() != Kind::Object || string_val(&member(&img, "url")).is_empty() {
                    return Err(invalid(
                        "input.image_url",
                        "Image blocks require a native image URL.",
                    ));
                }
            }
            _ => {
                return Err(error(
                    "target_capability",
                    "input.type",
                    "native_moderation_input",
                    "This input kind has no moderation contract.",
                ));
            }
        }
    }
    Ok(ModerationRequest {
        source: source.clone(),
        scope: Scope {
            kind: "joint-multimodal".to_owned(),
            count: 1,
        },
    })
}

fn moderation_result(
    request: &Request,
    source: &OifResult,
) -> Result<OperationView, OperationError> {
    let view = moderation_request(request)?;
    let root = source.source().root();
    if root.kind() != Kind::Object
        || member(&root, "id").kind() != Kind::String
        || member(&root, "model").kind() != Kind::String
    {
        return Err(violation("result", "moderation_identity"));
    }
    let results = member(&root, "results");
    if results.kind() != Kind::Array || results.len() != view.scope.count {
        return Err(violation("results", "moderation_result_scope"));
    }
    for (position, value) in results.elements().iter().enumerate() {
        validate_moderation_entry(value, position)?;
    }
    Ok(OperationView::ModerationResult(ModerationResult {
        source: source.clone(),
    }))
}

fn validate_moderation_entry(value: &Value, position: usize) -> Result<(), OperationError> {
    let categories = member(value, "categories");
    let scores = member(value, "category_scores");
    let applied = member(value, "category_applied_input_types");
    if value.kind() != Kind::Object
        || member(value, "flagged").kind() != Kind::Boolean
        || categories.kind() != Kind::Object
        || scores.kind() != Kind::Object
        || categories.is_empty()
        || categories.len() != scores.len()
    {
        return Err(violation(
            format!("results/{position}"),
            "moderation_categories",
        ));
    }
    for category in categories.members() {
        let Some(score) = scores.lookup(&category.name) else {
            return Err(violation("results", "moderation_category_score"));
        };
        if category.value.kind() != Kind::Boolean || score.kind() != Kind::Number {
            return Err(violation("results", "moderation_category_score"));
        }
    }
    if applied.kind() != Kind::Absent {
        if applied.kind() != Kind::Object {
            return Err(violation(
                "category_applied_input_types",
                "moderation_category_scope",
            ));
        }
        for category in applied.members() {
            if categories.lookup(&category.name).is_none() || category.value.kind() != Kind::Array {
                return Err(violation(
                    "category_applied_input_types",
                    "moderation_category_scope",
                ));
            }
            for kind in category.value.elements() {
                if kind.kind() != Kind::String {
                    return Err(violation(
                        "category_applied_input_types",
                        "moderation_category_scope",
                    ));
                }
            }
        }
    }
    Ok(())
}
