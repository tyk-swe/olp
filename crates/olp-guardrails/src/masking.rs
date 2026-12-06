use std::collections::HashMap;
use std::sync::Mutex;

use olp_domain::guardrail::{Action, valid_category};
use uuid::Uuid;

use crate::types::{GuardrailError, MAX_CONTENT_BYTES, MAX_FINDINGS, Segment};
use crate::verdict::{Redaction, Verdict};

pub(crate) fn validate_verdict(
    verdict: &Verdict,
    segments: &[Segment],
) -> Result<(), GuardrailError> {
    if verdict.categories.len() > 32 || verdict.redactions.len() > MAX_FINDINGS {
        return Err(GuardrailError::EvaluationFailed);
    }
    if !verdict.categories.iter().all(|c| valid_category(c)) {
        return Err(GuardrailError::EvaluationFailed);
    }
    if verdict.redactions.is_empty() {
        return Ok(());
    }
    let texts: HashMap<&str, &str> = segments
        .iter()
        .map(|s| (s.id.as_str(), s.text.as_str()))
        .collect();
    let mut redactions = verdict.redactions.clone();
    redactions.sort_by(|a, b| {
        a.segment
            .cmp(&b.segment)
            .then_with(|| a.start.cmp(&b.start))
    });
    let mut last: HashMap<&str, usize> = HashMap::new();
    for r in &redactions {
        let Some(&text) = texts.get(r.segment.as_str()) else {
            return Err(GuardrailError::EvaluationFailed);
        };
        let prev = last.get(r.segment.as_str()).copied().unwrap_or(0);
        if r.start < prev
            || r.end <= r.start
            || r.end > text.len()
            || !text.is_char_boundary(r.start)
            || !text.is_char_boundary(r.end)
            || r.replacement.len() > 4096
        {
            return Err(GuardrailError::EvaluationFailed);
        }
        last.insert(r.segment.as_str(), r.end);
    }
    Ok(())
}

pub(crate) fn transform_segments(
    segments: &mut [Segment],
    edits: &[Redaction],
    action: Action,
    masks: Option<&Masking>,
) -> Result<(), GuardrailError> {
    let mut ordered = edits.to_vec();
    ordered.sort_by_key(|edit| std::cmp::Reverse(edit.start));
    for segment in segments {
        let mut text = segment.text.clone();
        for edit in &ordered {
            if edit.segment != segment.id {
                continue;
            }
            let replacement = if action == Action::Mask {
                let m = masks.ok_or(GuardrailError::EvaluationFailed)?;
                m.placeholder(&text[edit.start..edit.end])?
            } else {
                edit.replacement.clone()
            };
            let mut next =
                String::with_capacity(text.len() - (edit.end - edit.start) + replacement.len());
            next.push_str(&text[..edit.start]);
            next.push_str(&replacement);
            next.push_str(&text[edit.end..]);
            if next.len() > MAX_CONTENT_BYTES {
                return Err(GuardrailError::EvaluationFailed);
            }
            text = next;
        }
        segment.text = text;
    }
    Ok(())
}

#[derive(Default)]
struct MaskingState {
    prefix: String,
    values: HashMap<String, String>,
    originals: HashMap<String, String>,
}

#[derive(Default)]
pub struct Masking {
    state: Mutex<MaskingState>,
}

impl Masking {
    pub fn new() -> Self {
        Self::default()
    }

    pub fn placeholder(&self, value: &str) -> Result<String, GuardrailError> {
        let mut state = self
            .state
            .lock()
            .unwrap_or_else(std::sync::PoisonError::into_inner);
        if state.prefix.is_empty() {
            state.prefix = format!("[OLP_{}_", Uuid::new_v4().simple());
        }
        if let Some(existing) = state.originals.get(value) {
            return Ok(existing.clone());
        }
        if state.values.len() >= MAX_FINDINGS {
            return Err(GuardrailError::EvaluationFailed);
        }
        let token = format!("{}{}]", state.prefix, state.values.len());
        state.values.insert(token.clone(), value.to_owned());
        state.originals.insert(value.to_owned(), token.clone());
        Ok(token)
    }

    pub fn restore(&self, text: &str) -> String {
        let state = self
            .state
            .lock()
            .unwrap_or_else(std::sync::PoisonError::into_inner);
        if state.prefix.is_empty() || !text.contains(&state.prefix) {
            return text.to_owned();
        }
        let prefix = state.prefix.as_str();
        let mut out = String::with_capacity(text.len());
        let mut cursor = 0usize;
        while let Some(rel) = text[cursor..].find(prefix) {
            let start = cursor + rel;
            out.push_str(&text[cursor..start]);
            let after_prefix = start + prefix.len();
            if let Some(end_rel) = text[after_prefix..].find(']') {
                let candidate_end = after_prefix + end_rel + 1;
                let token = &text[start..candidate_end];
                if let Some(original) = state.values.get(token) {
                    out.push_str(original);
                    cursor = candidate_end;
                    continue;
                }
            }
            out.push_str(prefix);
            cursor = after_prefix;
        }
        out.push_str(&text[cursor..]);
        out
    }
}
