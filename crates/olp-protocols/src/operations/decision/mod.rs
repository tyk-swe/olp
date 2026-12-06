use std::collections::BTreeMap;
use std::sync::Arc;

use olp_domain::oif::{Change, Document, Identity, Kind, Origin, Request, Value};
use serde_json::json;

use crate::operations::tokenization::heuristic_bytes_tokens;
use crate::operations::value::{
    invalid as base_invalid, member, model_changes, object_schema, optional, raw_json,
    raw_json_string, same_value, string_val,
};
use crate::operations::{
    Address, Dialect, OperationError, OperationView, REVISION, TransportShape, Usage,
};

mod gemini;
mod mapping;
mod result;

pub use gemini::GEMINI;
pub use mapping::mappings;

pub const OPENAI: &str = "openai-decisions";
pub const SYSTEM_ONE: &str = "systemone";

pub(crate) fn identity(id: &str) -> Identity {
    Identity::new(id, REVISION)
}

pub(crate) fn invalid(path: &str) -> OperationError {
    base_invalid(
        path,
        "The field is outside the frozen text-only decision contract.",
    )
}

pub(crate) fn known(v: &Value, allowed: &[&str]) -> Result<(), OperationError> {
    if v.kind() != Kind::Object {
        return Err(invalid("request"));
    }
    for m in v.members() {
        if !allowed.contains(&m.name.as_str()) {
            return Err(invalid(&m.name));
        }
    }
    Ok(())
}

pub(crate) fn optional_text(v: &Value) -> bool {
    optional(v) || v.kind() == Kind::String
}

#[derive(Debug, Clone)]
pub struct Question {
    pub name: String,
    pub kind: String,
    pub source: Value,
    pub values: Vec<Value>,
    pub labels: Vec<String>,
}

#[derive(Debug, Clone)]
pub struct DecisionRequest {
    pub source: Request,
    pub questions: Vec<Question>,
}

#[derive(Debug, Clone)]
pub struct DecisionResult {
    pub source: olp_domain::oif::OifResult,
    pub usage: Option<Usage>,
}

pub fn definitions() -> Vec<Dialect> {
    let mut out = Vec::with_capacity(3);
    for name in [OPENAI, SYSTEM_ONE] {
        let is_sys = name == SYSTEM_ONE;
        let path = if is_sys { "systemone" } else { "decisions" };
        let input = if is_sys { "state" } else { "input" };
        let docs = if is_sys {
            "https://api.typesafe.ai/redoc"
        } else {
            "https://github.com/openai/openai-go/blob/v3.78.0/decision.go"
        };
        let questions_type = if is_sys { "object" } else { "array" };
        out.push(Dialect {
            identity: identity(name),
            operation: identity("decision"),
            surface: "openai".to_owned(),
            label: format!("{name} text decisions"),
            documentation: docs.to_owned(),
            address: Address::family(path),
            transport: TransportShape::Json,
            request_schema: object_schema(
                &json!({
                    "model": {"type": "string"},
                    input: {"type": ["string", "array"]},
                    "questions": {"type": questions_type},
                }),
                &["model", input, "questions"],
            ),
            result_schema: object_schema(
                &json!({
                    "model": {"type": "string"},
                    "answers": {},
                    "usage": {"type": "object"},
                }),
                &["model", "answers", "usage"],
            ),
            defaults: BTreeMap::new(),
            request: Arc::new(|src| parse_request(src).map(OperationView::DecisionRequest)),
            result: Arc::new(result::parse_result),
            validate_route: None,
            bind_model: Some(Arc::new(|doc, model| Ok(bind_model(doc, model)))),
            bind_result_model: Some(Arc::new(model_changes)),
            estimate: Some(Arc::new(request_estimate)),
            usage: Some(Arc::new(result_usage)),
            required_client: None,
            input_text: Some(Arc::new(result::input_text)),
            output_text: Some(Arc::new(|r| Ok(result::output_text(r)))),
            document_location: None,
            fetched_document: None,
            probe: Arc::new(move |model| {
                if is_sys {
                    raw_json(&json!({
                        "model": model,
                        "state": "A neutral test.",
                        "questions": {"check": {"type": "noul", "instructions": "Is this text?"}},
                    }))
                } else {
                    raw_json(&json!({
                        "model": model,
                        "input": "A neutral test.",
                        "questions": [{"name": "check", "type": "predicate", "instructions": "Is this text?"}],
                    }))
                }
            }),
            evidence: format!("{name}-text-native/1"),
        });
    }
    out.push(gemini::gemini_definition());
    out
}

pub(crate) fn request_estimate(view: &OperationView) -> i64 {
    match view {
        OperationView::DecisionRequest(r) => heuristic_bytes_tokens(r.source.document().len()),
        _ => 0,
    }
}

pub(crate) fn result_usage(view: &OperationView) -> Option<Usage> {
    match view {
        OperationView::DecisionResult(r) => r.usage.clone(),
        _ => None,
    }
}

pub(crate) fn bind_model(_doc: &Document, model: &str) -> Vec<Change> {
    vec![Change::set(
        "/model",
        raw_json_string(&model),
        Origin::IdentityBinding,
        "published model binding",
    )]
}

pub(crate) fn parse_request(source: &Request) -> Result<DecisionRequest, OperationError> {
    let root = source.document().root();
    let sys = source.descriptor().dialect.id == SYSTEM_ONE;
    let (allowed, input_field): (&[&str], &str) = if sys {
        (&["model", "state", "questions"], "state")
    } else {
        (
            &["model", "input", "questions", "safety_identifier"],
            "input",
        )
    };
    known(&root, allowed)?;
    if member(&root, "model").kind() != Kind::String {
        return Err(invalid("model"));
    }
    if !optional_text(&member(&root, "safety_identifier")) {
        return Err(invalid("safety_identifier"));
    }
    validate_input(&member(&root, input_field), sys)?;
    let qs = member(&root, "questions");
    let mut questions = Vec::new();
    if sys {
        if qs.kind() != Kind::Object {
            return Err(invalid("questions"));
        }
        for m in qs.members() {
            questions.push(parse_question(&m.value, m.name, true)?);
        }
    } else {
        if qs.kind() != Kind::Array {
            return Err(invalid("questions"));
        }
        for v in qs.elements() {
            let name = string_val(&member(&v, "name"));
            questions.push(parse_question(&v, name, false)?);
        }
    }
    if questions.is_empty() || questions.len() > 256 {
        return Err(invalid("questions"));
    }
    Ok(DecisionRequest {
        source: source.clone(),
        questions,
    })
}

fn validate_input(v: &Value, sys: bool) -> Result<(), OperationError> {
    if v.kind() == Kind::String {
        return Ok(());
    }
    if v.kind() != Kind::Array || v.is_empty() {
        return Err(invalid("input"));
    }
    for item in v.elements() {
        if sys {
            if item.kind() != Kind::String {
                return Err(invalid("state"));
            }
            continue;
        }
        known(&item, &["type", "role", "content"])?;
        let item_type = member(&item, "type");
        if string_val(&member(&item, "role")) != "user"
            || (!optional(&item_type) && string_val(&item_type) != "message")
        {
            return Err(invalid("input.role"));
        }
        let content = member(&item, "content");
        if content.kind() == Kind::String {
            continue;
        }
        if content.kind() != Kind::Array || content.is_empty() {
            return Err(invalid("input.content"));
        }
        for part in content.elements() {
            known(&part, &["type", "text"])?;
            if string_val(&member(&part, "type")) != "input_text"
                || member(&part, "text").kind() != Kind::String
            {
                return Err(invalid("input.content"));
            }
        }
    }
    Ok(())
}

fn parse_question(v: &Value, name: String, sys: bool) -> Result<Question, OperationError> {
    let kind = string_val(&member(v, "type"));
    let allowed: &[&str] = match (sys, kind.as_str()) {
        (false, "predicate") => &["type", "name", "instructions"],
        (true, "noul" | "choice" | "score") => &["type", "instructions", "criteria"],
        (false, "choice") => &["type", "name", "instructions", "choices"],
        (false, "score") => &["type", "name", "instructions", "levels"],
        _ => return Err(invalid("type")),
    };
    known(v, allowed)?;
    if !optional_text(&member(v, "name")) || member(v, "instructions").kind() != Kind::String {
        return Err(invalid("instructions"));
    }
    if sys && name.is_empty() {
        return Err(invalid("questions"));
    }
    let mut q = Question {
        name,
        kind,
        source: v.clone(),
        values: Vec::new(),
        labels: Vec::new(),
    };
    if q.kind == "predicate" {
        return Ok(q);
    }
    if q.kind == "noul" {
        let c = member(v, "criteria");
        if !optional(&c) {
            known(&c, &["true", "false"])?;
            for m in c.members() {
                if !optional_text(&m.value) {
                    return Err(invalid("criteria"));
                }
            }
        }
        return Ok(q);
    }
    let limit = if q.kind == "score" { 10 } else { 255 };
    if sys {
        parse_system_one_options(v, &mut q, limit)?;
    } else {
        parse_openai_options(v, &mut q, limit)?;
    }
    let n = if !sys && q.kind == "choice" {
        q.values.len()
    } else {
        q.labels.len()
    };
    if n < 2 || n > limit {
        return Err(invalid("criteria"));
    }
    Ok(q)
}

fn parse_system_one_options(
    v: &Value,
    q: &mut Question,
    limit: usize,
) -> Result<(), OperationError> {
    let criteria = member(v, "criteria");
    if q.kind == "choice" {
        if criteria.kind() != Kind::Object || criteria.len() < 2 || criteria.len() > limit {
            return Err(invalid("criteria"));
        }
        for m in criteria.members() {
            if !optional_text(&m.value) {
                return Err(invalid("criteria"));
            }
            q.labels.push(m.name);
        }
        return Ok(());
    }
    if criteria.kind() != Kind::Array || criteria.len() < 2 || criteria.len() > limit {
        return Err(invalid("criteria"));
    }
    for elem in criteria.elements() {
        if elem.kind() != Kind::String {
            return Err(invalid("criteria"));
        }
        q.labels.push(string_val(&elem));
    }
    Ok(())
}

fn parse_openai_options(v: &Value, q: &mut Question, limit: usize) -> Result<(), OperationError> {
    let field = if q.kind == "score" {
        "levels"
    } else {
        "choices"
    };
    let vs = member(v, field);
    if vs.kind() != Kind::Array {
        return Err(invalid(field));
    }
    let values = vs.elements();
    if values.len() < 2 || values.len() > limit {
        return Err(invalid(field));
    }
    for entry in values {
        if q.kind == "choice" {
            known(&entry, &["value", "description"])?;
            let value = member(&entry, "value");
            if !matches!(value.kind(), Kind::String | Kind::Boolean) {
                return Err(invalid("choices.value"));
            }
            if q.values.iter().any(|prior| same_value(prior, &value)) {
                return Err(invalid("choices.value"));
            }
            q.values.push(value);
        } else {
            known(&entry, &["label", "description"])?;
            let label = member(&entry, "label");
            if label.kind() != Kind::String {
                return Err(invalid("levels.label"));
            }
            q.labels.push(string_val(&label));
        }
        if !optional_text(&member(&entry, "description")) {
            return Err(invalid("description"));
        }
    }
    Ok(())
}
