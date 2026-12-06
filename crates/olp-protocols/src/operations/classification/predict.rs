use olp_domain::oif::{Kind, OifResult, Request, Value};

use crate::operations::value::{
    boolean_field, invalid, member, nullable_boolean_field, optional, violation,
};
use crate::operations::{OperationError, OperationView};

use super::{
    PredictRequest, PredictResult, ScoringRequest, ScoringResult, direction_field, validate_fields,
};

pub(crate) fn predict_request(source: &Request) -> Result<PredictRequest, OperationError> {
    let root = source.document().root();
    if root.kind() != Kind::Object {
        return Err(invalid("request", "Use a native prediction object."));
    }
    validate_fields(
        &root,
        &[
            ("raw_scores", boolean_field("Use a native boolean.")),
            ("truncate", nullable_boolean_field()),
            ("truncation_direction", direction_field()),
        ],
    )?;
    let inputs = member(&root, "inputs");
    if inputs.kind() == Kind::String {
        return Ok(PredictRequest {
            source: source.clone(),
            batch: false,
            count: 1,
        });
    }
    if inputs.kind() != Kind::Array || inputs.is_empty() {
        return Err(invalid(
            "inputs",
            "Use a single string, a single pair, or a nested batch.",
        ));
    }
    let items = inputs.elements();
    if items[0].kind() == Kind::String {
        valid_sequence(&inputs)?;
        return Ok(PredictRequest {
            source: source.clone(),
            batch: false,
            count: 1,
        });
    }
    for item in &items {
        valid_sequence(item)?;
    }
    Ok(PredictRequest {
        source: source.clone(),
        batch: true,
        count: items.len(),
    })
}

fn valid_sequence(value: &Value) -> Result<(), OperationError> {
    let items = value.elements();
    if value.kind() != Kind::Array || items.is_empty() || items.len() > 2 {
        return Err(invalid(
            "inputs",
            "Each sequence must contain one or two strings.",
        ));
    }
    for item in &items {
        if item.kind() != Kind::String {
            return Err(invalid("inputs", "Sequence elements must be strings."));
        }
    }
    Ok(())
}

pub(crate) fn predict_result(
    request: &Request,
    source: &OifResult,
) -> Result<OperationView, OperationError> {
    let req = predict_request(request)?;
    let root = source.source().root();
    if root.kind() != Kind::Array {
        return Err(violation("result", "prediction_scope"));
    }
    let sets = if req.batch {
        let elems = root.elements();
        if elems.len() != req.count {
            return Err(violation("result", "prediction_batch_scope"));
        }
        elems
    } else {
        vec![root]
    };
    for set in &sets {
        if set.kind() != Kind::Array || set.is_empty() {
            return Err(violation("result", "prediction_set"));
        }
        for item in set.elements() {
            if item.kind() != Kind::Object
                || member(&item, "label").kind() != Kind::String
                || member(&item, "score").kind() != Kind::Number
            {
                return Err(violation("result", "native_prediction"));
            }
        }
    }
    Ok(OperationView::PredictResult(PredictResult {
        source: source.clone(),
    }))
}

pub(crate) fn validate_parameters(value: &Value) -> Result<(), OperationError> {
    if optional(value) {
        return Ok(());
    }
    if value.kind() != Kind::Object {
        return Err(invalid(
            "parameters",
            "Use a native parameter object or null.",
        ));
    }
    validate_fields(
        value,
        &[
            ("truncate", nullable_boolean_field()),
            ("truncation_direction", direction_field()),
        ],
    )?;
    if let Some(prompt) = value.lookup("prompt_name")
        && !optional(&prompt)
        && prompt.kind() != Kind::String
    {
        return Err(invalid("prompt_name", "Use a native prompt name or null."));
    }
    Ok(())
}

pub(crate) fn scoring_request(source: &Request) -> Result<ScoringRequest, OperationError> {
    let root = source.document().root();
    let input = member(&root, "inputs");
    let source_sentence = member(&input, "source_sentence");
    let sentences = member(&input, "sentences");
    if root.kind() != Kind::Object
        || input.kind() != Kind::Object
        || source_sentence.kind() != Kind::String
        || sentences.kind() != Kind::Array
        || sentences.is_empty()
    {
        return Err(invalid(
            "inputs",
            "Use a source sentence and a non-empty sentence collection.",
        ));
    }
    for sentence in sentences.elements() {
        if sentence.kind() != Kind::String {
            return Err(invalid(
                "inputs.sentences",
                "Every comparison sentence must be a string.",
            ));
        }
    }
    validate_parameters(&member(&root, "parameters"))?;
    Ok(ScoringRequest {
        source: source.clone(),
        sentences,
    })
}

pub(crate) fn scoring_result(
    request: &Request,
    source: &OifResult,
) -> Result<OperationView, OperationError> {
    let view = scoring_request(request)?;
    let scores = source.source().root();
    if scores.kind() != Kind::Array || scores.len() != view.sentences.len() {
        return Err(violation("result", "similarity_set_scope"));
    }
    for score in scores.elements() {
        if score.kind() != Kind::Number {
            return Err(violation("result", "native_similarity_score"));
        }
    }
    Ok(OperationView::ScoringResult(ScoringResult {
        source: source.clone(),
    }))
}
