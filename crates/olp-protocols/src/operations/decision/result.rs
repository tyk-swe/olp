use olp_domain::oif::{Kind, OifResult, Request, Value, pointer};

use crate::operations::value::{
    bounded_decimal, int_val, member, optional, same_value, string_val, violation,
};
use crate::operations::{OperationError, OperationView, Text, Usage};

use super::{DecisionResult, Question, SYSTEM_ONE, known, optional_text, parse_request};

pub(crate) fn probability(v: &Value) -> bool {
    bounded_decimal(v, 0, 1)
}

pub(crate) fn parse_result(
    request: &Request,
    source: &OifResult,
) -> Result<OperationView, OperationError> {
    let rv = parse_request(request)?;
    let root = source.source().root();
    let sys = request.descriptor().dialect.id == SYSTEM_ONE;
    let fail = || violation("answers", "decision_identity_and_probability_contract");
    if known(&root, &["model", "answers", "usage"]).is_err()
        || member(&root, "model").kind() != Kind::String
    {
        return Err(fail());
    }
    let answers = member(&root, "answers");
    if (sys && answers.kind() != Kind::Object) || (!sys && answers.kind() != Kind::Array) {
        return Err(fail());
    }
    if answers.len() != rv.questions.len() {
        return Err(fail());
    }
    for (i, q) in rv.questions.iter().enumerate() {
        if !valid_decision_answer(&answers, i, q, sys) {
            return Err(fail());
        }
    }
    let Some(usage) = parse_decision_usage(&member(&root, "usage")) else {
        return Err(fail());
    };
    Ok(OperationView::DecisionResult(DecisionResult {
        source: source.clone(),
        usage: Some(usage),
    }))
}

fn valid_decision_answer(answers: &Value, i: usize, q: &Question, sys: bool) -> bool {
    let a = if sys {
        member(answers, &q.name)
    } else {
        let Some(elem) = answers.elem(i) else {
            return false;
        };
        let name = member(&elem, "name");
        if !optional_text(&name) {
            return false;
        }
        if q.name.is_empty() {
            if !optional(&name) && !string_val(&name).is_empty() {
                return false;
            }
        } else if string_val(&name) != q.name {
            return false;
        }
        elem
    };
    let kind = string_val(&member(&a, "type"));
    if kind == "refusal" && !sys {
        return known(&a, &["type", "name"]).is_ok();
    }
    if kind != q.kind {
        return false;
    }
    if kind == "predicate" || kind == "noul" {
        let allowed: &[&str] = if sys {
            &["type", "noul"]
        } else {
            &["type", "name", "probability"]
        };
        let key = if sys { "noul" } else { "probability" };
        return known(&a, allowed).is_ok() && probability(&member(&a, key));
    }
    let allowed: &[&str] = match (sys, kind.as_str()) {
        (true, "choice") => &["type", "confidence", "probabilities", "choice"],
        (true, "score") => &["type", "confidence", "probabilities", "score", "legend"],
        (false, "choice") => &["type", "name", "confidence", "probabilities", "choice"],
        (false, "score") => &["type", "name", "confidence", "probabilities", "score"],
        _ => return false,
    };
    if known(&a, allowed).is_err() || !probability(&member(&a, "confidence")) {
        return false;
    }
    if sys {
        valid_system_one_choice_or_score(&a, q, &kind)
    } else {
        valid_openai_choice_or_score(&a, q, &kind)
    }
}

fn valid_system_one_choice_or_score(a: &Value, q: &Question, kind: &str) -> bool {
    let ps = member(a, "probabilities");
    let n = q.labels.len();
    if ps.kind() != Kind::Object || ps.len() != n {
        return false;
    }
    for j in 0..n {
        let key = if kind == "choice" {
            q.labels[j].clone()
        } else {
            j.to_string()
        };
        if !probability(&member(&ps, &key)) {
            return false;
        }
    }
    if kind == "choice" {
        let selected = member(a, "choice");
        if selected.kind() != Kind::String {
            return false;
        }
        let chosen = string_val(&selected);
        return q.labels.iter().any(|v| v == &chosen);
    }
    let legend = member(a, "legend");
    let max_score = i64::try_from(n.saturating_sub(1)).unwrap_or(0);
    if legend.kind() != Kind::Object
        || legend.len() != n
        || !bounded_decimal(&member(a, "score"), 0, max_score)
    {
        return false;
    }
    for (j, label) in q.labels.iter().enumerate() {
        let val = member(&legend, &j.to_string());
        if val.kind() != Kind::String || string_val(&val) != *label {
            return false;
        }
    }
    true
}

fn valid_openai_choice_or_score(a: &Value, q: &Question, kind: &str) -> bool {
    let ps = member(a, "probabilities");
    let n = if kind == "choice" {
        q.values.len()
    } else {
        q.labels.len()
    };
    if ps.kind() != Kind::Array || ps.len() != n {
        return false;
    }
    for (j, p) in ps.elements().iter().enumerate() {
        if !probability(&member(p, "probability")) {
            return false;
        }
        if kind == "choice" {
            if known(p, &["value", "probability"]).is_err()
                || !same_value(&member(p, "value"), &q.values[j])
            {
                return false;
            }
        } else {
            if known(p, &["label", "value", "probability"]).is_err()
                || member(p, "label").kind() != Kind::String
                || string_val(&member(p, "label")) != q.labels[j]
            {
                return false;
            }
            let expected = i64::try_from(j).ok();
            if int_val(&member(p, "value")) != expected {
                return false;
            }
        }
    }
    if kind == "choice" {
        let chosen = member(a, "choice");
        return q.values.iter().any(|v| same_value(&chosen, v));
    }
    let max_score = i64::try_from(n.saturating_sub(1)).unwrap_or(0);
    bounded_decimal(&member(a, "score"), 0, max_score)
}

fn parse_decision_usage(usage: &Value) -> Option<Usage> {
    let input = int_val(&member(usage, "input_tokens"))?;
    if input < 0 {
        return None;
    }
    let output = int_val(&member(usage, "output_tokens"))?;
    if output < 0 || output > i64::MAX - input {
        return None;
    }
    let total = input + output;
    if let Some(v) = usage.lookup("total_tokens")
        && int_val(&v) != Some(total)
    {
        return None;
    }
    known(
        usage,
        &[
            "input_tokens",
            "output_tokens",
            "total_tokens",
            "input_tokens_details",
            "output_tokens_details",
        ],
    )
    .ok()?;
    let mut u = Usage {
        input_tokens: Some(input),
        output_tokens: Some(output),
        total_tokens: Some(total),
        ..Usage::default()
    };
    let in_details = member(usage, "input_tokens_details");
    if !optional(&in_details) {
        known(&in_details, &["cached_tokens", "cache_write_tokens"]).ok()?;
        for field in ["cached_tokens", "cache_write_tokens"] {
            if let Some(v) = in_details.lookup(field) {
                let n = int_val(&v)?;
                if n < 0 || n > input {
                    return None;
                }
                if field == "cached_tokens" {
                    u.cached_input_tokens = Some(n);
                } else {
                    u.cache_write_input_tokens = Some(n);
                }
            }
        }
    }
    let out_details = member(usage, "output_tokens_details");
    if !optional(&out_details) {
        known(&out_details, &["reasoning_tokens"]).ok()?;
        if let Some(v) = out_details.lookup("reasoning_tokens") {
            let n = int_val(&v)?;
            if n < 0 || n > output {
                return None;
            }
            u.reasoning_tokens = Some(n);
        }
    }
    if let (Some(cached), Some(write)) = (u.cached_input_tokens, u.cache_write_input_tokens)
        && write > input - cached
    {
        return None;
    }
    Some(u)
}

pub(crate) fn input_text(r: &Request) -> Result<Vec<Text>, OperationError> {
    let _ = parse_request(r)?;
    let input = if r.descriptor().dialect.id == SYSTEM_ONE {
        "state"
    } else {
        "input"
    };
    let root = r.document().root();
    let mut texts = collect_text(&member(&root, input), &format!("/{input}"), false);
    texts.extend(collect_text(
        &member(&root, "questions"),
        "/questions",
        true,
    ));
    Ok(texts)
}

pub(crate) fn output_text(r: &OifResult) -> Vec<Text> {
    collect_text(&member(&r.source().root(), "answers"), "/answers", true)
}

pub(crate) fn collect_text(v: &Value, path: &str, keys: bool) -> Vec<Text> {
    let mut out = Vec::new();
    match v.kind() {
        Kind::String => out.push(Text {
            pointer: path.to_owned(),
            value: string_val(v),
        }),
        Kind::Array => {
            for (i, item) in v.elements().iter().enumerate() {
                out.extend(collect_text(item, &format!("{path}/{i}"), keys));
            }
        }
        Kind::Object => {
            for m in v.members() {
                let p = pointer(path, &m.name);
                if keys {
                    out.push(Text {
                        pointer: p.clone(),
                        value: m.name.clone(),
                    });
                }
                out.extend(collect_text(&m.value, &p, keys));
            }
        }
        _ => {}
    }
    out
}
