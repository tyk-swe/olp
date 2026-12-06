use std::collections::BTreeMap;

use serde::{Deserialize, Serialize};

use super::scan::{CL100K_BASE, Encoding, O200K_BASE};

pub const CHARS_PER_TOKEN: usize = 4;
pub const IMAGE_TOKENS: i64 = 1000;
pub const MEDIA_TOKENS: i64 = 2000;
pub const DEFAULT_OUTPUT_TOKENS: i64 = 4096;
pub const MAX_TOKENS: i64 = (1i64 << 53) - 1;

pub const TOKENS_PER_MESSAGE: i64 = 3;
pub const TOKENS_PER_NAME: i64 = 1;
pub const REPLY_PRIMING_TOKENS: i64 = 3;

pub const EXACT_BYTES: usize = 32 << 10;
const MIN_SAMPLE: i64 = 4096;
pub(crate) const SCAN_WINDOW: usize = 2 << 10;

#[derive(Debug, Clone, Copy, PartialEq, Eq, PartialOrd, Ord, Hash, Serialize, Deserialize)]
pub enum Family {
    #[serde(rename = "openai-o200k")]
    OpenAiO200k,
    #[serde(rename = "openai-cl100k")]
    OpenAiCl100k,
    #[serde(rename = "anthropic")]
    Anthropic,
    #[serde(rename = "gemini")]
    Gemini,
    #[serde(rename = "other")]
    Other,
}

impl Family {
    pub const fn as_str(self) -> &'static str {
        match self {
            Self::OpenAiO200k => "openai-o200k",
            Self::OpenAiCl100k => "openai-cl100k",
            Self::Anthropic => "anthropic",
            Self::Gemini => "gemini",
            Self::Other => "other",
        }
    }
}

#[derive(Debug, Clone, Copy, PartialEq, Eq, Hash, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum Provenance {
    Tokenizer,
    Calibrated,
    Heuristic,
}

impl Provenance {
    pub const fn as_str(self) -> &'static str {
        match self {
            Self::Tokenizer => "tokenizer",
            Self::Calibrated => "calibrated",
            Self::Heuristic => "heuristic",
        }
    }

    const fn rank(self) -> u8 {
        match self {
            Self::Tokenizer => 0,
            Self::Calibrated => 1,
            Self::Heuristic => 2,
        }
    }
}

pub const fn weaker(a: Provenance, b: Provenance) -> Provenance {
    if b.rank() > a.rank() { b } else { a }
}

pub fn heuristic_tokens(text: &str) -> i64 {
    let chars = text.chars().count();
    i64::try_from(chars.div_ceil(CHARS_PER_TOKEN)).unwrap_or(MAX_TOKENS)
}

pub fn heuristic_bytes_tokens(n: usize) -> i64 {
    i64::try_from(n.div_ceil(CHARS_PER_TOKEN)).unwrap_or(MAX_TOKENS)
}

pub fn add_bounded(a: i64, b: i64) -> i64 {
    if a > MAX_TOKENS - b {
        MAX_TOKENS
    } else {
        a + b
    }
}

pub fn multiply_bounded(a: i64, b: i64) -> i64 {
    if b <= 0 {
        return 0;
    }
    if a > MAX_TOKENS / b {
        MAX_TOKENS
    } else {
        a * b
    }
}

#[derive(Debug, Clone, Copy, PartialEq, Eq, Default)]
pub struct Framing {
    pub per_message: i64,
    pub per_name: i64,
    pub reply: i64,
}

impl Framing {
    pub fn overhead(self, messages: usize, names: usize) -> i64 {
        if messages == 0 {
            return 0;
        }
        let msgs = i64::try_from(messages).unwrap_or(MAX_TOKENS);
        let nms = i64::try_from(names).unwrap_or(MAX_TOKENS);
        msgs.saturating_mul(self.per_message)
            .saturating_add(nms.saturating_mul(self.per_name))
            .saturating_add(self.reply)
    }
}

#[derive(Clone, Copy)]
pub struct Counter {
    family: Family,
    encoding: Option<&'static Encoding>,
    factor: f64,
}

impl Counter {
    pub fn for_model(model: &str, factors: &BTreeMap<Family, f64>) -> Self {
        let family = family_of(model);
        match family {
            Family::OpenAiO200k => Self {
                family,
                encoding: Some(&O200K_BASE),
                factor: 0.0,
            },
            Family::OpenAiCl100k => Self {
                family,
                encoding: Some(&CL100K_BASE),
                factor: 0.0,
            },
            Family::Anthropic | Family::Gemini => Self {
                family,
                encoding: None,
                factor: factors.get(&family).copied().unwrap_or(0.0),
            },
            Family::Other => Self {
                family: Family::Other,
                encoding: None,
                factor: factors.get(&Family::Other).copied().unwrap_or(0.0),
            },
        }
    }

    pub const fn family(self) -> Family {
        self.family
    }

    pub const fn framing(self) -> Framing {
        match self.family {
            Family::OpenAiO200k | Family::OpenAiCl100k => Framing {
                per_message: TOKENS_PER_MESSAGE,
                per_name: TOKENS_PER_NAME,
                reply: REPLY_PRIMING_TOKENS,
            },
            _ => Framing {
                per_message: 0,
                per_name: 0,
                reply: 0,
            },
        }
    }

    // Heuristic token scaling mirrors Go's math.Ceil(float64(heuristic)*factor) contract.
    #[allow(clippy::cast_possible_truncation, clippy::cast_precision_loss)]
    pub(crate) fn scale(self, heuristic: i64) -> (i64, Provenance) {
        if self.factor <= 0.0 || (self.factor - 1.0).abs() < f64::EPSILON {
            return (heuristic, Provenance::Heuristic);
        }
        (
            ((heuristic as f64) * self.factor).ceil() as i64,
            Provenance::Calibrated,
        )
    }

    pub fn meter(self) -> Meter {
        let encoding = self.encoding.filter(|e| e.load().is_ok());
        Meter {
            counter: self,
            encoding,
            budget: if encoding.is_some() { EXACT_BYTES } else { 0 },
            tokens: 0,
            exact_bytes: 0,
            tail_bytes: 0,
            heuristic: 0,
        }
    }

    pub fn count(self, text: &str) -> (i64, Provenance) {
        let mut m = self.meter();
        m.add(text);
        m.total()
    }
}

pub fn family_of(model: &str) -> Family {
    let trimmed = model.trim().to_ascii_lowercase();
    let after_slash = trimmed
        .rsplit_once('/')
        .map_or(trimmed.as_str(), |(_, tail)| tail);
    let after_ft = after_slash.strip_prefix("ft:").unwrap_or(after_slash);
    let name = after_ft.split_once(':').map_or(after_ft, |(head, _)| head);
    if let Some(family) = openai_family(name) {
        return family;
    }
    if has_part(name, "claude") {
        return Family::Anthropic;
    }
    if has_part(name, "gemini") {
        return Family::Gemini;
    }
    Family::Other
}

fn openai_family(name: &str) -> Option<Family> {
    match name {
        "o1" | "o3" | "o4-mini" | "gpt-5" | "gpt-4.1" | "gpt-4o" => Some(Family::OpenAiO200k),
        "gpt-4"
        | "gpt-3.5-turbo"
        | "gpt-3.5"
        | "gpt-35-turbo"
        | "davinci-002"
        | "babbage-002"
        | "text-embedding-ada-002"
        | "text-embedding-3-small"
        | "text-embedding-3-large" => Some(Family::OpenAiCl100k),
        _ => {
            const PREFIXES: &[(&str, Family)] = &[
                ("o1-", Family::OpenAiO200k),
                ("o3-", Family::OpenAiO200k),
                ("o4-mini-", Family::OpenAiO200k),
                ("gpt-5", Family::OpenAiO200k),
                ("gpt-4.5-", Family::OpenAiO200k),
                ("gpt-4.1-", Family::OpenAiO200k),
                ("chatgpt-4o-", Family::OpenAiO200k),
                ("gpt-4o-", Family::OpenAiO200k),
                ("gpt-oss-", Family::OpenAiO200k),
                ("gpt-4-", Family::OpenAiCl100k),
                ("gpt-3.5-turbo-", Family::OpenAiCl100k),
                ("gpt-35-turbo-", Family::OpenAiCl100k),
            ];
            PREFIXES
                .iter()
                .find(|(prefix, _)| name.starts_with(prefix))
                .map(|(_, family)| *family)
        }
    }
}

fn has_part(name: &str, part: &str) -> bool {
    let bytes = name.as_bytes();
    let mut from = 0usize;
    while from < bytes.len() {
        let Some(rel) = name[from..].find(part) else {
            return false;
        };
        let start = from + rel;
        let end = start + part.len();
        let left_ok = start == 0 || !bytes[start - 1].is_ascii_alphanumeric();
        let right_ok = end == bytes.len() || !bytes[end].is_ascii_alphanumeric();
        if left_ok && right_ok {
            return true;
        }
        from = start + 1;
    }
    false
}

pub struct Meter {
    pub(crate) counter: Counter,
    pub(crate) encoding: Option<&'static Encoding>,
    pub(crate) budget: usize,
    pub(crate) tokens: i64,
    pub(crate) exact_bytes: i64,
    pub(crate) tail_bytes: i64,
    pub(crate) heuristic: i64,
}

impl Meter {
    pub fn add(&mut self, text: &str) {
        self.add_segment(text, 0, -1);
    }

    pub(crate) fn add_segment(&mut self, text: &str, rest: i64, heuristic: i64) {
        if text.is_empty() && rest == 0 {
            return;
        }
        let Some(encoding) = self.encoding else {
            self.heuristic += measured(text, heuristic);
            return;
        };
        let mut covered = 0usize;
        if self.tail_bytes == 0 && self.budget > 0 {
            let slice = prefix_of(text, self.budget.saturating_add(SCAN_WINDOW));
            if let Ok((n, cov)) = encoding.count_prefix(slice, self.budget) {
                self.tokens += i64::try_from(n).unwrap_or(MAX_TOKENS);
                self.exact_bytes += i64::try_from(cov).unwrap_or(MAX_TOKENS);
                self.budget = self.budget.saturating_sub(cov);
                covered = cov;
            }
        }
        if covered < text.len() || rest > 0 {
            if self.exact_bytes == 0 {
                self.encoding = None;
                self.heuristic += measured(text, heuristic);
                return;
            }
            let remaining = i64::try_from(text.len() - covered).unwrap_or(MAX_TOKENS);
            self.tail_bytes += remaining + rest;
        }
    }

    pub fn total(&self) -> (i64, Provenance) {
        if self.encoding.is_none() {
            return self.counter.scale(self.heuristic);
        }
        if self.tail_bytes == 0 {
            return (self.tokens, Provenance::Tokenizer);
        }
        if self.exact_bytes < MIN_SAMPLE {
            let tail = usize::try_from(self.tail_bytes).unwrap_or(usize::MAX);
            return (
                add_bounded(self.tokens, heuristic_bytes_tokens(tail)),
                Provenance::Heuristic,
            );
        }
        let num = i128::from(self.tail_bytes) * i128::from(self.tokens)
            + i128::from(self.exact_bytes)
            - 1;
        let tail = i64::try_from(num / i128::from(self.exact_bytes)).unwrap_or(MAX_TOKENS);
        (self.tokens + tail, Provenance::Calibrated)
    }
}

fn measured(text: &str, known: i64) -> i64 {
    if known >= 0 {
        known
    } else {
        heuristic_tokens(text)
    }
}

pub(crate) fn prefix_of(text: &str, n: usize) -> &str {
    if n >= text.len() {
        return text;
    }
    let mut end = n;
    while end > 0 && !text.is_char_boundary(end) {
        end -= 1;
    }
    &text[..end]
}
