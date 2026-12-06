use std::collections::BTreeMap;
use std::sync::{Arc, OnceLock};

use olp_domain::oif::{Kind, OifResult, Request, Value, pointer};
use regex::Regex;
use serde_json::json;

use crate::operations::value::{
    bounded_decimal, error, int_val, invalid as base_invalid, member, object_schema, optional,
    raw_json, same_value, string_val, violation,
};
use crate::operations::{
    Address, Dialect, OperationError, OperationView, Text, TransportShape, Usage,
};

use super::result::{collect_text, probability};
use super::{
    DecisionRequest, DecisionResult, bind_model, identity, known, optional_text, request_estimate,
    result_usage,
};

pub const GEMINI: &str = "gemini-decisions";

fn valid_gemini_question_key(name: &str) -> bool {
    static KEY_RE: OnceLock<Option<Regex>> = OnceLock::new();
    let re = KEY_RE.get_or_init(|| Regex::new(r"^[A-Za-z0-9_-]{1,64}$").ok());
    re.as_ref().is_some_and(|r| r.is_match(name))
}

pub(crate) fn gemini_definition() -> Dialect {
    Dialect {
        identity: identity(GEMINI),
        operation: identity("decision"),
        surface: "gemini".to_owned(),
        label: "Gemini Decisions".to_owned(),
        documentation: "https://aistudio.google.com/api-reference/decisions/create-decision"
            .to_owned(),
        address: Address::family("gemini_decisions"),
        transport: TransportShape::Json,
        request_schema: object_schema(
            &json!({
                "model": {"type": "string"},
                "input": {"type": ["string", "object", "array"]},
                "questions": {"type": "object"},
            }),
            &["model", "input", "questions"],
        ),
        result_schema: object_schema(
            &json!({
                "answers": {"type": "object"},
                "usage": {"type": "object"},
                "prompt_feedback": {"type": "object"},
            }),
            &[],
        ),
        defaults: BTreeMap::new(),
        request: Arc::new(parse_gemini_request),
        result: Arc::new(parse_gemini_result),
        validate_route: None,
        bind_model: Some(Arc::new(|doc, model| Ok(bind_model(doc, model)))),
        bind_result_model: None,
        estimate: Some(Arc::new(request_estimate)),
        usage: Some(Arc::new(result_usage)),
        required_client: None,
        input_text: Some(Arc::new(gemini_input_text)),
        output_text: Some(Arc::new(|res| Ok(gemini_output_text(res)))),
        document_location: None,
        fetched_document: Some(Arc::new(gemini_fetches_input)),
        probe: Arc::new(|model| {
            raw_json(&json!({
                "model": model,
                "input": "A neutral test.",
                "questions": {"check": {"type": "noul", "instructions": "Does this contain text?"}},
            }))
        }),
        evidence: "gemini-decisions-v1beta/1".to_owned(),
    }
}

fn parse_gemini_request(source: &Request) -> Result<OperationView, OperationError> {
    let root = source.document().root();
    if known(&root, &["model", "input", "questions"]).is_err() {
        return Err(base_invalid(
            "/request",
            "Use a Decisions object with model, input, and questions.",
        ));
    }
    if string_val(&member(&root, "model")).is_empty() {
        return Err(base_invalid("/model", "Provide a model."));
    }
    validate_gemini_content(&member(&root, "input"), "/input", true)?;
    let questions = member(&root, "questions").members();
    if questions.is_empty() || questions.len() > 1000 {
        return Err(base_invalid(
            "/questions",
            "Provide 1 to 1000 keyed questions.",
        ));
    }
    for q in &questions {
        if !valid_gemini_question_key(&q.name) {
            return Err(base_invalid(
                "/questions",
                "Use question IDs of up to 64 ASCII letters, digits, underscores, or hyphens.",
            ));
        }
        let at = pointer("/questions", &q.name);
        if known(&q.value, &["type", "instructions", "criteria"]).is_err() {
            return Err(base_invalid(
                at,
                "Use type, instructions, and optional criteria for each question.",
            ));
        }
        validate_gemini_content(
            &member(&q.value, "instructions"),
            &format!("{at}/instructions"),
            false,
        )?;
        if !valid_gemini_criteria(
            &string_val(&member(&q.value, "type")),
            &member(&q.value, "criteria"),
        ) {
            return Err(base_invalid(
                format!("{at}/criteria"),
                "Use optional yes/no descriptions for noul, 2 to 255 keyed option descriptions for choice, or 2 to 255 ordered level descriptions for score.",
            ));
        }
    }
    Ok(OperationView::DecisionRequest(DecisionRequest {
        source: source.clone(),
        questions: Vec::new(),
    }))
}

fn valid_gemini_criteria(kind: &str, criteria: &Value) -> bool {
    match kind {
        "noul" => {
            optional(criteria)
                || (known(criteria, &["true_description", "false_description"]).is_ok()
                    && optional_text(&member(criteria, "true_description"))
                    && optional_text(&member(criteria, "false_description")))
        }
        "choice" => {
            let options = criteria.members();
            if options.len() < 2 || options.len() > 255 {
                return false;
            }
            options.iter().all(|opt| {
                !opt.name.is_empty()
                    && opt.name.trim() == opt.name
                    && opt.name.chars().count() <= 128
                    && !opt
                        .name
                        .chars()
                        .any(|r| r.is_control() || (r.is_whitespace() && r != ' '))
                    && opt.value.kind() == Kind::String
            })
        }
        "score" => {
            let levels = criteria.elements();
            (2..=255).contains(&levels.len())
                && levels.iter().all(|lvl| !string_val(lvl).is_empty())
        }
        _ => false,
    }
}

fn parse_gemini_result(
    request: &Request,
    source: &OifResult,
) -> Result<OperationView, OperationError> {
    let root = source.source().root();
    let questions = member(&request.document().root(), "questions").members();
    let answers = member(&root, "answers");
    let feedback = member(&root, "prompt_feedback");
    let fail = || violation("/answers", "decision_identity_and_probability_contract");
    if root.kind() != Kind::Object || (!optional(&feedback) && feedback.kind() != Kind::Object) {
        return Err(fail());
    }
    let reason = member(&feedback, "block_reason");
    let blocked = !optional(&reason);
    if blocked {
        if string_val(&reason).is_empty()
            || !answers.is_empty()
            || !matches!(answers.kind(), Kind::Object | Kind::Absent)
        {
            return Err(fail());
        }
    } else {
        if answers.kind() != Kind::Object || answers.len() != questions.len() {
            return Err(fail());
        }
        for q in &questions {
            if !valid_gemini_answer(&q.value, &member(&answers, &q.name)) {
                return Err(fail());
            }
        }
    }
    let usage = gemini_usage(&member(&root, "usage"), blocked)?;
    Ok(OperationView::DecisionResult(DecisionResult {
        source: source.clone(),
        usage,
    }))
}

fn valid_gemini_answer(question: &Value, answer: &Value) -> bool {
    let kind = string_val(&member(question, "type"));
    if string_val(&member(answer, "type")) != kind || !probability(&member(answer, "confidence")) {
        return false;
    }
    let criteria = member(question, "criteria");
    let probs = member(answer, "probabilities");
    match kind.as_str() {
        "noul" => probability(&member(answer, "noul")),
        "choice" => {
            let options = criteria.members();
            let chosen = string_val(&member(answer, "choice"));
            if probs.len() != options.len() || member(&criteria, &chosen).kind() != Kind::String {
                return false;
            }
            options
                .iter()
                .all(|opt| probability(&member(&probs, &opt.name)))
        }
        "score" => {
            let levels = criteria.elements();
            let legend = member(answer, "legend");
            let max_score = i64::try_from(levels.len().saturating_sub(1)).unwrap_or(0);
            if !bounded_decimal(&member(answer, "score"), 0, max_score)
                || legend.len() != levels.len()
                || probs.len() != levels.len()
            {
                return false;
            }
            levels.iter().enumerate().all(|(i, level)| {
                let key = i.to_string();
                same_value(&member(&legend, &key), level) && probability(&member(&probs, &key))
            })
        }
        _ => false,
    }
}

fn gemini_usage(usage: &Value, allow_missing: bool) -> Result<Option<Usage>, OperationError> {
    if allow_missing && optional(usage) {
        return Ok(None);
    }
    let input = int_val(&member(usage, "total_input_tokens"));
    let output = int_val(&member(usage, "total_output_tokens"));
    let total = int_val(&member(usage, "total_tokens"));
    match (input, output, total) {
        (Some(i), Some(0), Some(t)) if i >= 0 && t == i => Ok(Some(Usage {
            input_tokens: Some(i),
            output_tokens: Some(0),
            total_tokens: Some(t),
            ..Usage::default()
        })),
        _ => Err(violation("/usage", "gemini_decision_usage")),
    }
}

fn gemini_blocks(value: &Value) -> Vec<Value> {
    if value.kind() == Kind::Array {
        value.elements()
    } else {
        vec![value.clone()]
    }
}

fn validate_gemini_content(
    value: &Value,
    field: &str,
    allow_media: bool,
) -> Result<(), OperationError> {
    if !string_val(value).is_empty() {
        return Ok(());
    }
    let blocks = gemini_blocks(value);
    if blocks.is_empty() {
        return Err(base_invalid(field, "Provide non-empty content."));
    }
    for block in &blocks {
        let kind = string_val(&member(block, "type"));
        if kind == "text"
            && known(block, &["type", "text"]).is_ok()
            && !string_val(&member(block, "text")).is_empty()
        {
            continue;
        }
        if allow_media && valid_gemini_media(block, &kind) {
            continue;
        }
        if allow_media {
            return Err(base_invalid(
                field,
                "Use text or image, audio, video, or PDF blocks with inline data or an HTTPS URI.",
            ));
        }
        return Err(base_invalid(
            field,
            "Use text or text blocks for question instructions.",
        ));
    }
    Ok(())
}

fn valid_gemini_media(block: &Value, kind: &str) -> bool {
    let allowed: &[&str] = match kind {
        "audio" => &[
            "type",
            "mime_type",
            "data",
            "uri",
            "channels",
            "sample_rate",
            "processing",
        ],
        "document" => &[
            "type",
            "mime_type",
            "data",
            "uri",
            "resolution",
            "processing",
        ],
        "image" => &["type", "mime_type", "data", "uri", "resolution"],
        "video" => &[
            "type",
            "mime_type",
            "data",
            "uri",
            "resolution",
            "processing",
            "name",
        ],
        _ => return false,
    };
    if known(block, allowed).is_err() {
        return false;
    }
    let raw_mime = string_val(&member(block, "mime_type"));
    let media_type = raw_mime
        .split(';')
        .next()
        .map_or("", str::trim)
        .to_ascii_lowercase();
    if media_type.is_empty()
        || !media_type.contains('/')
        || (kind == "document" && media_type != "application/pdf")
        || (kind != "document" && !media_type.starts_with(&format!("{kind}/")))
    {
        return false;
    }
    let data = member(block, "data");
    let uri = member(block, "uri");
    if optional(&uri) {
        return !string_val(&data).is_empty();
    }
    if !optional(&data) {
        return false;
    }
    valid_https_uri_without_user(&string_val(&uri))
}

fn valid_https_uri_without_user(raw: &str) -> bool {
    let Some(rest) = raw.strip_prefix("https://") else {
        return false;
    };
    if rest.is_empty() || raw.bytes().any(|b| b.is_ascii_control() || b == b' ') {
        return false;
    }
    let authority = rest.split(['/', '?', '#']).next().unwrap_or("");
    if authority.is_empty() || authority.contains('@') {
        return false;
    }
    let host = if let Some(bracketed) = authority.strip_prefix('[') {
        bracketed.split(']').next().unwrap_or("")
    } else {
        authority.split(':').next().unwrap_or("")
    };
    !host.is_empty()
}

fn gemini_fetches_input(request: &Request) -> bool {
    gemini_blocks(&member(&request.document().root(), "input"))
        .iter()
        .any(|block| !optional(&member(block, "uri")))
}

fn gemini_joined_text(value: &Value) -> String {
    if value.kind() == Kind::String {
        return string_val(value);
    }
    let mut out = String::new();
    for block in gemini_blocks(value) {
        out.push_str(&string_val(&member(&block, "text")));
    }
    out
}

fn gemini_input_text(request: &Request) -> Result<Vec<Text>, OperationError> {
    let root = request.document().root();
    let input = member(&root, "input");
    if validate_gemini_content(&input, "/input", false).is_err() {
        return Err(error(
            "policy_conflict",
            "/input",
            "inspectable_input",
            "Text policies cannot inspect Gemini Decisions media.",
        ));
    }
    let mut out = vec![Text {
        pointer: "/input".to_owned(),
        value: gemini_joined_text(&input),
    }];
    for q in member(&root, "questions").members() {
        let at = pointer("/questions", &q.name);
        out.push(Text {
            pointer: at.clone(),
            value: q.name.clone(),
        });
        out.push(Text {
            pointer: format!("{at}/instructions"),
            value: gemini_joined_text(&member(&q.value, "instructions")),
        });
        out.extend(collect_text(
            &member(&q.value, "criteria"),
            &format!("{at}/criteria"),
            true,
        ));
    }
    Ok(out)
}

fn gemini_output_text(source: &OifResult) -> Vec<Text> {
    let root = source.source().root();
    let mut out = collect_text(&member(&root, "answers"), "/answers", true);
    out.extend(collect_text(
        &member(&root, "prompt_feedback"),
        "/prompt_feedback",
        false,
    ));
    out
}
