use std::collections::{BTreeMap, VecDeque};
use std::time::Instant;

use serde::Deserialize;

use crate::detectors::merge_redactions;
use crate::entities::word_char;
use crate::types::{Evaluation, GuardrailError, MAX_FINDINGS, Segment};
use crate::verdict::{Redaction, Verdict, decode_config_value};

#[derive(Debug, Clone, Deserialize)]
#[serde(deny_unknown_fields)]
pub(crate) struct KeywordConfig {
    pub(crate) words: Vec<String>,
    #[serde(default)]
    pub(crate) substrings: bool,
    #[serde(default)]
    pub(crate) replacement: String,
}

#[derive(Debug, Clone)]
struct KeywordNode {
    ascii: [u32; 128],
    next: BTreeMap<char, usize>,
    fail: usize,
    lengths: Vec<usize>,
}

impl KeywordNode {
    fn new() -> Self {
        Self {
            ascii: [0; 128],
            next: BTreeMap::new(),
            fail: 0,
            lengths: Vec::new(),
        }
    }
}

#[derive(Debug, Clone)]
pub(crate) struct KeywordDetector {
    nodes: Vec<KeywordNode>,
    substrings: bool,
    replacement: String,
    max_width: usize,
    max_chars: usize,
}

pub(crate) fn compile_keywords(raw: &serde_json::Value) -> Result<KeywordDetector, GuardrailError> {
    let mut config: KeywordConfig = decode_config_value(raw)?;
    if config.words.is_empty() || config.words.len() > 1000 || config.replacement.len() > 512 {
        return Err(GuardrailError::invalid_config(
            "invalid keyword configuration",
        ));
    }
    if config.replacement.is_empty() {
        "[REDACTED]".clone_into(&mut config.replacement);
    }
    let mut nodes = vec![KeywordNode::new()];
    let mut total = 0usize;
    let mut max_width = 0usize;
    let mut max_chars = 0usize;
    let mut folded = Vec::new();
    for word in &config.words {
        total = total.saturating_add(word.len());
        if word.is_empty() || word.len() > 512 || total > (16 << 10) {
            return Err(GuardrailError::invalid_config("invalid keyword list"));
        }
        folded.clear();
        for ch in word.chars() {
            fold_char(ch, &mut folded);
        }
        max_width = max_width.max(folded.len() * 4 + 8);
        max_chars = max_chars.max(folded.len());
        let mut state = 0usize;
        for &ch in &folded {
            let next = if let Some(&existing) = nodes[state].next.get(&ch) {
                existing
            } else {
                let id = nodes.len();
                nodes.push(KeywordNode::new());
                nodes[state].next.insert(ch, id);
                if (ch as u32) < 128 {
                    nodes[state].ascii[ch as usize] = u32::try_from(id).unwrap_or(0);
                }
                id
            };
            state = next;
        }
        nodes[state].lengths.push(folded.len());
    }
    build_failure_links(&mut nodes);
    Ok(KeywordDetector {
        nodes,
        substrings: config.substrings,
        replacement: config.replacement,
        max_width,
        max_chars,
    })
}

fn build_failure_links(nodes: &mut [KeywordNode]) {
    let mut queue: VecDeque<usize> = nodes[0].next.values().copied().collect();
    while let Some(state) = queue.pop_front() {
        let fail_state = nodes[state].fail;
        nodes[state].ascii = nodes[fail_state].ascii;
        let transitions: Vec<(char, usize)> =
            nodes[state].next.iter().map(|(&c, &n)| (c, n)).collect();
        for (ch, next) in transitions {
            if (ch as u32) < 128 {
                nodes[state].ascii[ch as usize] = u32::try_from(next).unwrap_or(0);
            }
            queue.push_back(next);
            let mut f = nodes[state].fail;
            while f != 0 && !nodes[f].next.contains_key(&ch) {
                f = nodes[f].fail;
            }
            let target_fail = nodes[f].next.get(&ch).copied().unwrap_or(0);
            nodes[next].fail = target_fail;
            let inherited = nodes[target_fail].lengths.clone();
            nodes[next].lengths.extend(inherited);
        }
    }
    for node in nodes.iter_mut() {
        for upper in b'A'..=b'Z' {
            let lower = upper + (b'a' - b'A');
            node.ascii[usize::from(upper)] = node.ascii[usize::from(lower)];
        }
    }
}

fn fold_char(ch: char, out: &mut Vec<char>) {
    match ch {
        'ß' | 'ẞ' => {
            out.push('s');
            out.push('s');
        }
        'ſ' => out.push('s'),
        'ς' => out.push('σ'),
        'K' => out.push('k'),
        'Å' => out.push('å'),
        'µ' => out.push('μ'),
        _ => {
            for lower in ch.to_lowercase() {
                out.push(lower);
            }
        }
    }
}

struct KeywordCursor {
    starts: Vec<usize>,
    state: usize,
    position: usize,
    pos: usize,
    redactions: Vec<Redaction>,
    pending: Vec<String>,
}

impl KeywordCursor {
    fn new(ring_size: usize) -> Self {
        Self {
            starts: vec![0; ring_size],
            state: 0,
            position: 0,
            pos: 0,
            redactions: Vec::new(),
            pending: Vec::new(),
        }
    }

    fn advance_pos(&mut self) {
        self.position += 1;
        self.pos += 1;
        if self.pos == self.starts.len() {
            self.pos = 0;
        }
    }
}

impl KeywordDetector {
    pub(crate) const fn width(&self) -> usize {
        self.max_width
    }

    pub(crate) fn detect(
        &self,
        deadline: Option<Instant>,
        evaluation: &Evaluation,
    ) -> Result<Verdict, GuardrailError> {
        let mut cursor = KeywordCursor::new(self.max_chars + 1);
        for segment in &evaluation.segments {
            self.detect_segment(deadline, evaluation, segment, &mut cursor)?;
        }
        let mut verdict =
            Verdict::redacting(merge_redactions(cursor.redactions), ["keyword.match"]);
        verdict.pending_words = cursor.pending;
        Ok(verdict)
    }

    fn detect_segment(
        &self,
        deadline: Option<Instant>,
        evaluation: &Evaluation,
        segment: &Segment,
        cursor: &mut KeywordCursor,
    ) -> Result<(), GuardrailError> {
        cursor.state = 0;
        cursor.position = 0;
        cursor.pos = 0;
        let bytes = segment.text.as_bytes();
        let mut last_check = 0usize;
        let mut offset = 0usize;
        let mut folded = Vec::with_capacity(4);
        while offset < bytes.len() {
            if offset >= last_check {
                last_check = offset + 1024;
                if deadline.is_some_and(|limit| Instant::now() >= limit) {
                    return Err(GuardrailError::EvaluationFailed);
                }
            }
            let b = bytes[offset];
            if b < 128 {
                self.step_ascii(evaluation, segment, cursor, offset, b)?;
                offset += 1;
            } else {
                let Some(ch) = segment.text[offset..].chars().next() else {
                    break;
                };
                let width = ch.len_utf8();
                self.step_unicode(evaluation, segment, cursor, offset, ch, &mut folded)?;
                offset += width;
            }
        }
        Ok(())
    }

    fn step_ascii(
        &self,
        evaluation: &Evaluation,
        segment: &Segment,
        cursor: &mut KeywordCursor,
        offset: usize,
        byte: u8,
    ) -> Result<(), GuardrailError> {
        cursor.starts[cursor.pos] = offset;
        cursor.state = self.nodes[cursor.state].ascii[usize::from(byte)] as usize;
        if !self.nodes[cursor.state].lengths.is_empty() {
            self.emit_matches(evaluation, segment, cursor, offset + 1, true)?;
        }
        cursor.advance_pos();
        Ok(())
    }

    fn step_unicode(
        &self,
        evaluation: &Evaluation,
        segment: &Segment,
        cursor: &mut KeywordCursor,
        offset: usize,
        ch: char,
        folded: &mut Vec<char>,
    ) -> Result<(), GuardrailError> {
        let width = ch.len_utf8();
        folded.clear();
        fold_char(ch, folded);
        let total_folded = folded.len();
        for (idx, &folded_ch) in folded.iter().enumerate() {
            cursor.starts[cursor.pos] = offset;
            if (folded_ch as u32) < 128 {
                cursor.state = self.nodes[cursor.state].ascii[folded_ch as usize] as usize;
            } else {
                while cursor.state != 0 && !self.nodes[cursor.state].next.contains_key(&folded_ch) {
                    cursor.state = self.nodes[cursor.state].fail;
                }
                cursor.state = self.nodes[cursor.state]
                    .next
                    .get(&folded_ch)
                    .copied()
                    .unwrap_or(0);
            }
            if !self.nodes[cursor.state].lengths.is_empty() {
                self.emit_matches(
                    evaluation,
                    segment,
                    cursor,
                    offset + width,
                    idx + 1 == total_folded,
                )?;
            }
            cursor.advance_pos();
        }
        Ok(())
    }

    fn emit_matches(
        &self,
        evaluation: &Evaluation,
        segment: &Segment,
        cursor: &mut KeywordCursor,
        end: usize,
        whole_end: bool,
    ) -> Result<(), GuardrailError> {
        let ring = cursor.starts.len();
        let mut ambiguous = false;
        for &length in &self.nodes[cursor.state].lengths {
            let start = cursor.starts[(cursor.position + 1 - length) % ring];
            if !self.substrings {
                if !whole_end
                    || (cursor.position >= length
                        && cursor.starts[(cursor.position - length) % ring] == start)
                {
                    continue;
                }
                let before = segment.text[..start].chars().next_back();
                let after = segment.text[end..].chars().next();
                if before.is_some_and(word_char) || after.is_some_and(word_char) {
                    continue;
                }
                if evaluation.partial
                    && !evaluation.complete_segments.contains(&segment.id)
                    && end == segment.text.len()
                {
                    ambiguous = true;
                    continue;
                }
            }
            cursor.redactions.push(Redaction {
                segment: segment.id.clone(),
                start,
                end,
                replacement: self.replacement.clone(),
            });
            if cursor.redactions.len() > MAX_FINDINGS {
                return Err(GuardrailError::EvaluationFailed);
            }
        }
        if ambiguous {
            cursor.pending.push(segment.id.clone());
        }
        Ok(())
    }
}
