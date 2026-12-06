use std::sync::Arc;

use olp_domain::oif::{Document, Kind, Limits, OifResult, Provenance, Request, Value, parse_json};
use serde_json::{Map, json};

use crate::operations::value::{member, optional, raw_json, string_val, violation};
use crate::operations::{Mapping, OperationError, OperationView};

use super::{OPENAI, SYSTEM_ONE, identity, invalid, parse_request};

pub fn mappings() -> Vec<Mapping> {
    vec![Mapping {
        source: identity(OPENAI),
        target: identity(SYSTEM_ONE),
        lower: Arc::new(lower_system_one),
        validate_effective: None,
        project: Arc::new(project_system_one),
        evidence: "decisions-systemone-text/1".to_owned(),
    }]
}

fn choice_key(v: &Value) -> String {
    if v.kind() == Kind::String {
        string_val(v)
    } else {
        v.raw().to_owned()
    }
}

fn raw_to_json(raw: &str) -> serde_json::Value {
    serde_json::from_str(raw).unwrap_or(serde_json::Value::Null)
}

fn parse_document(v: &serde_json::Value) -> Result<Document, OperationError> {
    parse_json(&raw_json(v), Limits::default()).map_err(|e| OperationError::Oif(e.into()))
}

fn lower_system_one(
    source: &Request,
    view: &OperationView,
) -> Result<(Document, Vec<Provenance>), OperationError> {
    let OperationView::DecisionRequest(r) = view else {
        return Err(violation("/view", "operation_view"));
    };
    let root = source.document().root();
    if member(&root, "input").kind() != Kind::String {
        return Err(invalid("input"));
    }
    if !optional(&member(&root, "safety_identifier")) {
        return Err(invalid("safety_identifier"));
    }
    let mut questions = Map::new();
    for (i, q) in r.questions.iter().enumerate() {
        let mut native = Map::new();
        native.insert(
            "instructions".to_owned(),
            raw_to_json(member(&q.source, "instructions").raw()),
        );
        match q.kind.as_str() {
            "predicate" => {
                native.insert("type".to_owned(), json!("noul"));
            }
            "choice" => {
                native.insert("type".to_owned(), json!("choice"));
                let mut criteria = Map::new();
                let entries = member(&q.source, "choices").elements();
                for (j, v) in q.values.iter().enumerate() {
                    let key = choice_key(v);
                    if key.is_empty() || criteria.contains_key(&key) {
                        return Err(invalid("choices.value"));
                    }
                    let desc = member(&entries[j], "description");
                    let desc_val = if optional(&desc) {
                        serde_json::Value::Null
                    } else {
                        raw_to_json(desc.raw())
                    };
                    criteria.insert(key, desc_val);
                }
                native.insert("criteria".to_owned(), serde_json::Value::Object(criteria));
            }
            "score" => {
                native.insert("type".to_owned(), json!("score"));
                for v in member(&q.source, "levels").elements() {
                    if !optional(&member(&v, "description")) {
                        return Err(invalid("levels.description"));
                    }
                }
                native.insert("criteria".to_owned(), json!(q.labels));
            }
            other => {
                native.insert("type".to_owned(), json!(other));
            }
        }
        questions.insert(format!("q{i}"), serde_json::Value::Object(native));
    }
    let doc = parse_document(&json!({
        "model": string_val(&member(&root, "model")),
        "state": raw_to_json(member(&root, "input").raw()),
        "questions": questions,
    }))?;
    Ok((doc, Vec::new()))
}

fn project_system_one(
    source: &Request,
    result: &OifResult,
    view: &OperationView,
    route: &str,
) -> Result<Document, OperationError> {
    let OperationView::DecisionResult(projected) = view else {
        return Err(violation("/view", "operation_view"));
    };
    let r = parse_request(source)?;
    let root = result.source().root();
    let answers_obj = member(&root, "answers");
    let mut answers = Vec::with_capacity(r.questions.len());
    for (i, q) in r.questions.iter().enumerate() {
        let a = member(&answers_obj, &format!("q{i}"));
        let name_val = member(&q.source, "name");
        let name = if name_val.kind() == Kind::String {
            raw_to_json(name_val.raw())
        } else {
            serde_json::Value::Null
        };
        let mut answer = Map::new();
        answer.insert("type".to_owned(), json!(q.kind));
        answer.insert("name".to_owned(), name);
        match q.kind.as_str() {
            "predicate" => {
                answer.insert(
                    "probability".to_owned(),
                    raw_to_json(member(&a, "noul").raw()),
                );
            }
            "choice" => {
                let probs_obj = member(&a, "probabilities");
                let selected = string_val(&member(&a, "choice"));
                let mut probs = Vec::with_capacity(q.values.len());
                let mut found = false;
                for v in &q.values {
                    let key = choice_key(v);
                    probs.push(json!({
                        "value": raw_to_json(v.raw()),
                        "probability": raw_to_json(member(&probs_obj, &key).raw()),
                    }));
                    if selected == key {
                        answer.insert("choice".to_owned(), raw_to_json(v.raw()));
                        found = true;
                    }
                }
                if !found {
                    return Err(violation("choice", "original_choice_identity"));
                }
                answer.insert("probabilities".to_owned(), serde_json::Value::Array(probs));
                answer.insert(
                    "confidence".to_owned(),
                    raw_to_json(member(&a, "confidence").raw()),
                );
            }
            "score" => {
                let probs_obj = member(&a, "probabilities");
                let probs: Vec<serde_json::Value> = q
                    .labels
                    .iter()
                    .enumerate()
                    .map(|(j, label)| {
                        json!({
                            "value": j,
                            "label": label,
                            "probability": raw_to_json(member(&probs_obj, &j.to_string()).raw()),
                        })
                    })
                    .collect();
                answer.insert("probabilities".to_owned(), serde_json::Value::Array(probs));
                answer.insert("score".to_owned(), raw_to_json(member(&a, "score").raw()));
                answer.insert(
                    "confidence".to_owned(),
                    raw_to_json(member(&a, "confidence").raw()),
                );
            }
            _ => {}
        }
        answers.push(serde_json::Value::Object(answer));
    }
    let mut usage = Map::new();
    for m in member(&root, "usage").members() {
        usage.insert(m.name, raw_to_json(m.value.raw()));
    }
    if let Some(total) = projected.usage.as_ref().and_then(|u| u.total_tokens) {
        usage.insert("total_tokens".to_owned(), json!(total));
    }
    parse_document(&json!({
        "model": route,
        "answers": answers,
        "usage": usage,
    }))
}
