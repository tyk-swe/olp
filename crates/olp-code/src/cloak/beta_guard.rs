use std::collections::{BTreeMap, BTreeSet};
use std::sync::RwLock;

#[derive(Default)]
pub struct BetaSuppressionCache {
    refused: RwLock<BTreeMap<String, BTreeSet<String>>>,
}

impl BetaSuppressionCache {
    pub fn new() -> Self {
        Self::default()
    }

    pub fn record_refusal(&self, upstream_key: &str, status: u16, err_body: &[u8]) -> Vec<String> {
        if status != 400 || err_body.is_empty() {
            return Vec::new();
        }
        let key = upstream_key.trim();
        if key.is_empty() {
            return Vec::new();
        }
        let named = extract_refused_betas(err_body);
        if named.is_empty() {
            return Vec::new();
        }
        let mut guard = self
            .refused
            .write()
            .unwrap_or_else(std::sync::PoisonError::into_inner);
        let set = guard.entry(key.to_owned()).or_default();
        let mut fresh = Vec::new();
        for beta in named {
            if set.insert(beta.clone()) {
                fresh.push(beta);
            }
        }
        fresh
    }

    pub fn suppressed(&self, upstream_key: &str) -> Vec<String> {
        let key = upstream_key.trim();
        if key.is_empty() {
            return Vec::new();
        }
        let guard = self
            .refused
            .read()
            .unwrap_or_else(std::sync::PoisonError::into_inner);
        guard
            .get(key)
            .map(|set| set.iter().cloned().collect())
            .unwrap_or_default()
    }

    pub fn filter(&self, upstream_key: &str, betas: &[String]) -> Vec<String> {
        let key = upstream_key.trim();
        if key.is_empty() || betas.is_empty() {
            return betas.to_vec();
        }
        let guard = self
            .refused
            .read()
            .unwrap_or_else(std::sync::PoisonError::into_inner);
        let Some(set) = guard.get(key) else {
            return betas.to_vec();
        };
        if set.is_empty() {
            return betas.to_vec();
        }
        betas
            .iter()
            .map(|b| b.trim())
            .filter(|b| !b.is_empty() && !set.contains(*b))
            .map(str::to_owned)
            .collect()
    }
}

pub fn extract_refused_betas(err_body: &[u8]) -> Vec<String> {
    let text = String::from_utf8_lossy(err_body);
    let raw = extract_unexpected_values(&text)
        .or_else(|| extract_unsupported_beta_headers(&text))
        .unwrap_or_default();
    let mut out = Vec::new();
    for item in raw {
        let trimmed = item.trim();
        if !trimmed.is_empty() && !out.iter().any(|existing| existing == trimmed) {
            out.push(trimmed.to_owned());
        }
    }
    out
}

fn extract_unexpected_values(text: &str) -> Option<Vec<String>> {
    let lower = text.to_ascii_lowercase();
    let start_marker = lower.find("unexpected value")?;
    let rest_lower = &lower[start_marker..];
    let header_pos = rest_lower
        .find("for the `anthropic-beta`")
        .or_else(|| rest_lower.find("for the `anthropic_beta`"))?;
    let segment = &text[start_marker..start_marker + header_pos];
    let mut out = Vec::new();
    let mut slice = segment;
    while let Some(open) = slice.find('`') {
        let after = &slice[open + 1..];
        let Some(close) = after.find('`') else {
            break;
        };
        let token = &after[..close];
        if !token.is_empty() {
            out.push(token.to_owned());
        }
        slice = &after[close + 1..];
    }
    (!out.is_empty()).then_some(out)
}

fn extract_unsupported_beta_headers(text: &str) -> Option<Vec<String>> {
    let lower = text.to_ascii_lowercase();
    let idx = lower.find("unsupported beta header")?;
    let after = &text[idx..];
    let colon = after.find(':')?;
    let tail = after[colon + 1..].trim_start();
    let mut out = Vec::new();
    let mut cursor = tail;
    loop {
        let end = cursor
            .find(|c: char| !(c.is_ascii_alphanumeric() || matches!(c, '.' | '_' | '-')))
            .unwrap_or(cursor.len());
        let token = &cursor[..end];
        if token.is_empty() || !token.as_bytes()[0].is_ascii_alphanumeric() {
            break;
        }
        out.push(token.to_owned());
        let rem = cursor[end..].trim_start();
        if let Some(next) = rem.strip_prefix(',') {
            cursor = next.trim_start();
        } else {
            break;
        }
    }
    (!out.is_empty()).then_some(out)
}
