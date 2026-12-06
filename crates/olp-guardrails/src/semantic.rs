use olp_domain::guardrail::valid_category;
use serde::{Deserialize, Serialize};

use crate::types::{Evaluation, GuardrailError, MAX_CONTENT_BYTES};
use crate::verdict::{Verdict, validate_segments};

pub const MAX_SEMANTIC_REFERENCES: usize = 64;
pub const MAX_SEMANTIC_SEGMENTS: usize = 128;
pub const MAX_SEMANTIC_DIMENSIONS: usize = 4096;

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct ModelRule {
    pub pointer: String,
    pub equals: serde_json::Value,
    pub category: String,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub prompt: String,
}

#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct SemanticRule {
    pub category: String,
    pub similarity_threshold: f64,
    pub utterances: Vec<String>,
}

pub fn validate_semantic(rule: &SemanticRule) -> Result<(), GuardrailError> {
    if !valid_category(&rule.category)
        || rule.similarity_threshold.is_nan()
        || rule.similarity_threshold.is_infinite()
        || rule.similarity_threshold <= 0.0
        || rule.similarity_threshold > 1.0
        || rule.utterances.is_empty()
        || rule.utterances.len() > MAX_SEMANTIC_REFERENCES
    {
        return Err(GuardrailError::EvaluationFailed);
    }
    let mut size = 0usize;
    for utterance in &rule.utterances {
        if utterance.is_empty() || utterance.len() > 8192 {
            return Err(GuardrailError::EvaluationFailed);
        }
        size = size.saturating_add(utterance.len());
    }
    if size > (64 << 10) {
        return Err(GuardrailError::EvaluationFailed);
    }
    Ok(())
}

pub fn semantic_inputs(
    evaluation: &Evaluation,
    rule: &SemanticRule,
) -> Result<Vec<String>, GuardrailError> {
    validate_segments(&evaluation.segments).map_err(|_| GuardrailError::EvaluationFailed)?;
    if evaluation.segments.len() > MAX_SEMANTIC_SEGMENTS {
        return Err(GuardrailError::EvaluationFailed);
    }
    let mut inputs = Vec::with_capacity(evaluation.segments.len() + rule.utterances.len());
    let mut size = 0usize;
    for segment in &evaluation.segments {
        if segment.text.is_empty() {
            continue;
        }
        size = size.saturating_add(segment.text.len());
        inputs.push(segment.text.clone());
    }
    if inputs.is_empty() {
        return Ok(Vec::new());
    }
    for utterance in &rule.utterances {
        size = size.saturating_add(utterance.len());
        inputs.push(utterance.clone());
    }
    if size > MAX_CONTENT_BYTES {
        return Err(GuardrailError::EvaluationFailed);
    }
    Ok(inputs)
}

#[derive(Deserialize)]
struct EmbeddingResponse {
    data: Vec<EmbeddingItem>,
}

#[derive(Deserialize)]
struct EmbeddingItem {
    index: Option<i64>,
    embedding: Vec<Option<f64>>,
}

pub fn semantic_verdict(
    raw: &[u8],
    rule: &SemanticRule,
    segment_count: usize,
) -> Result<Verdict, GuardrailError> {
    if !(1..=MAX_SEMANTIC_SEGMENTS).contains(&segment_count) {
        return Err(GuardrailError::EvaluationFailed);
    }
    let total = segment_count + rule.utterances.len();
    let response: EmbeddingResponse =
        serde_json::from_slice(raw).map_err(|_| GuardrailError::EvaluationFailed)?;
    if response.data.len() != total {
        return Err(GuardrailError::EvaluationFailed);
    }
    let vectors = normalize_embeddings(response.data, total)?;
    for query in &vectors[..segment_count] {
        for reference in &vectors[segment_count..] {
            if query == reference {
                return Ok(Verdict::flag_category(rule.category.clone()));
            }
            let similarity: f64 = query.iter().zip(reference).map(|(a, b)| a * b).sum();
            if similarity >= rule.similarity_threshold {
                return Ok(Verdict::flag_category(rule.category.clone()));
            }
        }
    }
    Ok(Verdict::pass())
}

fn normalize_embeddings(
    items: Vec<EmbeddingItem>,
    total: usize,
) -> Result<Vec<Vec<f64>>, GuardrailError> {
    let mut slots: Vec<Option<Vec<f64>>> = vec![None; total];
    let mut dimension = 0usize;
    for item in items {
        let Some(raw_idx) = item.index else {
            return Err(GuardrailError::EvaluationFailed);
        };
        let Ok(idx) = usize::try_from(raw_idx) else {
            return Err(GuardrailError::EvaluationFailed);
        };
        if idx >= total
            || slots[idx].is_some()
            || item.embedding.is_empty()
            || item.embedding.len() > MAX_SEMANTIC_DIMENSIONS
        {
            return Err(GuardrailError::EvaluationFailed);
        }
        if dimension == 0 {
            dimension = item.embedding.len();
        } else if dimension != item.embedding.len() {
            return Err(GuardrailError::EvaluationFailed);
        }
        let mut vector = Vec::with_capacity(dimension);
        let mut largest = 0.0f64;
        for entry in item.embedding {
            let Some(val) = entry else {
                return Err(GuardrailError::EvaluationFailed);
            };
            if val.is_nan() || val.is_infinite() {
                return Err(GuardrailError::EvaluationFailed);
            }
            largest = largest.max(val.abs());
            vector.push(val);
        }
        if largest == 0.0 {
            return Err(GuardrailError::EvaluationFailed);
        }
        let mut norm_sq = 0.0f64;
        for val in &mut vector {
            *val /= largest;
            norm_sq += *val * *val;
        }
        let norm = norm_sq.sqrt();
        for val in &mut vector {
            *val /= norm;
        }
        slots[idx] = Some(vector);
    }
    slots
        .into_iter()
        .map(|slot| slot.ok_or(GuardrailError::EvaluationFailed))
        .collect()
}

pub fn model_verdict(raw: &[u8], rule: &ModelRule) -> Result<Verdict, GuardrailError> {
    let parsed: serde_json::Value =
        serde_json::from_slice(raw).map_err(|_| GuardrailError::EvaluationFailed)?;
    let target = if rule.pointer.is_empty() {
        &parsed
    } else {
        let Some(rest) = rule.pointer.strip_prefix('/') else {
            return Err(GuardrailError::EvaluationFailed);
        };
        let mut current = &parsed;
        for raw_part in rest.split('/') {
            let part = raw_part.replace("~1", "/").replace("~0", "~");
            current = match current {
                serde_json::Value::Object(map) => {
                    map.get(&part).ok_or(GuardrailError::EvaluationFailed)?
                }
                serde_json::Value::Array(items) => {
                    let idx = part
                        .parse::<usize>()
                        .map_err(|_| GuardrailError::EvaluationFailed)?;
                    items.get(idx).ok_or(GuardrailError::EvaluationFailed)?
                }
                _ => return Err(GuardrailError::EvaluationFailed),
            };
        }
        current
    };
    if json_values_equal(target, &rule.equals) {
        Ok(Verdict::flag_category(rule.category.clone()))
    } else {
        Ok(Verdict::pass())
    }
}

fn json_values_equal(left: &serde_json::Value, right: &serde_json::Value) -> bool {
    match (left, right) {
        (serde_json::Value::Number(a), serde_json::Value::Number(b)) => {
            if a == b {
                return true;
            }
            #[allow(
                clippy::float_cmp,
                reason = "JSON equality matches numeric values exactly as in Go json.Marshal"
            )]
            match (a.as_f64(), b.as_f64()) {
                (Some(x), Some(y)) => x == y,
                _ => false,
            }
        }
        (serde_json::Value::Array(a), serde_json::Value::Array(b)) => {
            a.len() == b.len() && a.iter().zip(b).all(|(x, y)| json_values_equal(x, y))
        }
        (serde_json::Value::Object(a), serde_json::Value::Object(b)) => {
            a.len() == b.len()
                && a.iter()
                    .all(|(k, v)| b.get(k).is_some_and(|bv| json_values_equal(v, bv)))
        }
        _ => left == right,
    }
}
