use std::collections::{HashMap, HashSet};
use std::sync::Arc;

use olp_domain::guardrail::{Evidence, Phase, merge_evidence};

use crate::engine::{Engine, Masking};
use crate::types::{Evaluation, GuardrailError, MAX_SEGMENTS, Role, Segment};
use crate::verdict::validate_segments;

pub type SegmentRewriter =
    Box<dyn Fn(&[u8], &HashMap<String, String>) -> Result<Vec<u8>, GuardrailError> + Send + Sync>;

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct Delta {
    pub id: String,
    pub text: String,
    pub group: String,
}

impl Delta {
    pub fn new(id: impl Into<String>, text: impl Into<String>) -> Self {
        Self {
            id: id.into(),
            text: text.into(),
            group: String::new(),
        }
    }

    pub fn with_group(mut self, group: impl Into<String>) -> Self {
        self.group = group.into();
        self
    }
}

struct HeldFrame {
    frame: Vec<u8>,
    text_bytes: HashMap<String, usize>,
}

pub struct Stream {
    engine: Option<Arc<Engine>>,
    request: Evaluation,
    window: usize,
    lookbehind: usize,
    bytes: usize,
    texts: HashMap<String, String>,
    ids: Vec<String>,
    frames: Vec<HeldFrame>,
    decisions: Vec<Evidence>,
    rewrite: Option<SegmentRewriter>,
    masks: Option<Arc<Masking>>,
    active: HashMap<String, String>,
    paused: HashSet<String>,
    sent: HashMap<String, usize>,
    pending_words: HashSet<String>,
}

impl Stream {
    pub fn new(
        engine: Option<Arc<Engine>>,
        mut request: Evaluation,
        window: usize,
    ) -> Result<Self, GuardrailError> {
        if let Some(ref eng) = engine {
            eng.validate_stream(window)?;
        }
        let mut width = 0usize;
        if let Some(ref eng) = engine {
            for r in &eng.entries {
                if r.entry.phase == Phase::OutputStream {
                    width = width.max(r.detector.width() + 4);
                }
            }
        }
        request.phase = Phase::OutputStream;
        request.partial = true;
        request.complete_segments = HashSet::new();
        Ok(Self {
            engine,
            request,
            window,
            lookbehind: width,
            bytes: 0,
            texts: HashMap::new(),
            ids: Vec::new(),
            frames: Vec::new(),
            decisions: Vec::new(),
            rewrite: None,
            masks: None,
            active: HashMap::new(),
            paused: HashSet::new(),
            sent: HashMap::new(),
            pending_words: HashSet::new(),
        })
    }

    pub fn set_segment_rewriter(&mut self, rewrite: SegmentRewriter) {
        self.rewrite = Some(rewrite);
    }

    pub fn set_masking(&mut self, masks: Arc<Masking>) {
        self.masks = Some(masks);
        self.lookbehind = self.lookbehind.max(64);
    }

    pub fn decisions(&self) -> Vec<Evidence> {
        self.decisions.clone()
    }

    pub async fn push_segments(
        &mut self,
        frame: &[u8],
        segments: &[Delta],
        completed: &[&str],
    ) -> Result<Vec<Vec<u8>>, GuardrailError> {
        validate_segments(&assistant_segments(segments))?;
        let has_stream_engine = self
            .engine
            .as_ref()
            .is_some_and(|e| e.has_phase(Phase::OutputStream));
        if !has_stream_engine && self.masks.is_none() {
            return Ok(vec![frame.to_vec()]);
        }
        if frame.len() > self.window || self.bytes.saturating_add(frame.len()) > self.window {
            return Err(GuardrailError::SurfaceUnavailable);
        }
        let mut lengths = HashMap::with_capacity(segments.len());
        for segment in segments {
            if !segment.group.is_empty() && !segment.text.is_empty() {
                self.activate(&segment.group, &segment.id);
            }
            if self.request.complete_segments.contains(&segment.id) && !segment.text.is_empty() {
                return Err(GuardrailError::SurfaceUnavailable);
            }
            if !self.texts.contains_key(&segment.id) {
                if self.ids.len() >= MAX_SEGMENTS {
                    return Err(GuardrailError::SurfaceUnavailable);
                }
                self.ids.push(segment.id.clone());
                self.texts.insert(segment.id.clone(), String::new());
            }
            if let Some(buf) = self.texts.get_mut(&segment.id) {
                buf.push_str(&segment.text);
            }
            lengths.insert(segment.id.clone(), segment.text.len());
        }
        for &prefix in completed {
            self.complete_prefix(prefix);
        }
        self.frames.push(HeldFrame {
            frame: frame.to_vec(),
            text_bytes: lengths,
        });
        self.bytes = self.bytes.saturating_add(frame.len());
        self.inspect().await?;
        if !completed.is_empty() {
            self.drop_permanent_sent();
        }
        Ok(self.release_ready_frames())
    }

    pub async fn finish(&mut self) -> Result<Vec<Vec<u8>>, GuardrailError> {
        self.request.partial = false;
        self.inspect().await?;
        let out = self
            .frames
            .drain(..)
            .map(|held| held.frame)
            .collect::<Vec<_>>();
        self.texts.clear();
        self.ids.clear();
        self.active.clear();
        self.paused.clear();
        self.sent.clear();
        self.pending_words.clear();
        self.bytes = 0;
        Ok(out)
    }

    fn release_ready_frames(&mut self) -> Vec<Vec<u8>> {
        let mut release = self.release_amounts();
        let mut out = Vec::new();
        let mut released = 0usize;
        while released < self.frames.len() {
            let ready = self.frames[released]
                .text_bytes
                .iter()
                .all(|(id, &n)| n == 0 || release.get(id).copied().unwrap_or(0) >= n);
            if !ready {
                break;
            }
            let frame = std::mem::take(&mut self.frames[released].frame);
            let text_bytes = std::mem::take(&mut self.frames[released].text_bytes);
            self.bytes = self.bytes.saturating_sub(frame.len());
            out.push(frame);
            for (id, n) in text_bytes {
                if let Some(rem) = release.get_mut(&id) {
                    *rem = rem.saturating_sub(n);
                }
                if n > 0 {
                    self.release_text(&id, n);
                }
            }
            released += 1;
        }
        if released > 0 {
            self.frames.drain(..released);
        }
        out
    }

    async fn inspect(&mut self) -> Result<(), GuardrailError> {
        let mut request = self.request.clone();
        request.segments = self
            .ids
            .iter()
            .map(|id| {
                let raw = self.texts.get(id).map_or("", String::as_str);
                let text = self
                    .masks
                    .as_ref()
                    .map_or_else(|| raw.to_owned(), |m| m.restore(raw));
                Segment {
                    id: id.clone(),
                    role: Role::Assistant,
                    text,
                    ..Segment::default()
                }
            })
            .collect();
        let (result, eval_err) = match &self.engine {
            Some(eng) => eng.evaluate(&request, None).await,
            None => (
                crate::verdict::EvaluationResult {
                    segments: request.segments,
                    ..Default::default()
                },
                None,
            ),
        };
        self.pending_words = result.pending_words;
        self.decisions = merge_evidence(&self.decisions, &result.decisions);
        let mut changed = HashMap::new();
        for segment in &result.segments {
            let existing = self.texts.get(&segment.id).map_or("", String::as_str);
            if segment.text == existing {
                continue;
            }
            let sent = self.sent.get(&segment.id).copied().unwrap_or(0);
            let old_prefix = &existing[..sent];
            let Some(mutable) = segment.text.strip_prefix(old_prefix) else {
                return Err(GuardrailError::SurfaceUnavailable);
            };
            changed.insert(segment.id.clone(), mutable.to_owned());
        }
        if !changed.is_empty() {
            self.apply_rewrites(&changed)?;
        }
        match eval_err {
            Some(err) => Err(err),
            None => Ok(()),
        }
    }

    fn apply_rewrites(&mut self, changed: &HashMap<String, String>) -> Result<(), GuardrailError> {
        let Some(ref rewrite) = self.rewrite else {
            return Err(GuardrailError::SurfaceUnavailable);
        };
        let mut remaining = changed.clone();
        let mut total = 0usize;
        for held in &mut self.frames {
            let mut fields = HashMap::new();
            for (id, text) in &mut remaining {
                if held.text_bytes.get(id).copied().unwrap_or(0) > 0 {
                    let replacement = std::mem::take(text);
                    held.text_bytes.insert(id.clone(), replacement.len());
                    fields.insert(id.clone(), replacement);
                }
            }
            if !fields.is_empty() {
                held.frame = rewrite(&held.frame, &fields)?;
            }
            total = total.saturating_add(held.frame.len());
        }
        for &sent in self.sent.values() {
            total = total.saturating_add(sent);
        }
        if total > self.window {
            return Err(GuardrailError::SurfaceUnavailable);
        }
        self.bytes = total;
        for (id, text) in changed {
            let sent = self.sent.get(id).copied().unwrap_or(0);
            if let Some(buf) = self.texts.get_mut(id) {
                buf.truncate(sent);
                buf.push_str(text);
            }
        }
        Ok(())
    }

    fn activate(&mut self, group: &str, id: &str) {
        if let Some(old) = self.active.get(group) {
            if old == id {
                return;
            }
            if !old.is_empty() && !self.request.complete_segments.contains(old) {
                self.paused.insert(old.clone());
            }
        }
        self.paused.remove(id);
        self.active.insert(group.to_owned(), id.to_owned());
    }

    fn complete_prefix(&mut self, prefix: &str) {
        for id in &self.ids {
            if id.starts_with(prefix) {
                self.paused.remove(id);
                self.request.complete_segments.insert(id.clone());
            }
        }
    }

    fn release_amounts(&self) -> HashMap<String, usize> {
        let mut release = HashMap::with_capacity(self.texts.len());
        for (id, text) in &self.texts {
            let sent = self.sent.get(id).copied().unwrap_or(0);
            let available = text.len().saturating_sub(sent);
            let amount = if self.request.complete_segments.contains(id)
                || (self.paused.contains(id) && !self.pending_words.contains(id))
            {
                available
            } else {
                available.saturating_sub(self.lookbehind)
            };
            release.insert(id.clone(), amount);
        }
        release
    }

    fn release_text(&mut self, id: &str, n: usize) {
        let Some(text) = self.texts.get(id) else {
            return;
        };
        let sent = self.sent.get(id).copied().unwrap_or(0);
        let cut = sent.saturating_add(n);
        if !self.paused.contains(id) {
            let next = text[cut..].to_owned();
            self.texts.insert(id.to_owned(), next);
            self.bytes = self.bytes.saturating_sub(sent);
            self.sent.remove(id);
            return;
        }
        let mut start = cut.saturating_sub(self.lookbehind);
        while start < cut && !text.is_char_boundary(start) {
            start += 1;
        }
        let retained = text[start..].to_owned();
        let next_sent = cut.saturating_sub(start);
        self.texts.insert(id.to_owned(), retained);
        self.sent.insert(id.to_owned(), next_sent);
        if next_sent >= sent {
            self.bytes = self.bytes.saturating_add(next_sent - sent);
        } else {
            self.bytes = self.bytes.saturating_sub(sent - next_sent);
        }
    }

    fn drop_permanent_sent(&mut self) {
        let to_drop: Vec<(String, usize)> = self
            .sent
            .iter()
            .filter(|&(id, n)| {
                *n > 0 && self.request.complete_segments.contains(id) && !self.paused.contains(id)
            })
            .map(|(id, n)| (id.clone(), *n))
            .collect();
        for (id, n) in to_drop {
            if let Some(text) = self.texts.get(&id) {
                let remaining = text[n..].to_owned();
                self.texts.insert(id.clone(), remaining);
            }
            self.bytes = self.bytes.saturating_sub(n);
            self.sent.remove(&id);
        }
    }
}

fn assistant_segments(deltas: &[Delta]) -> Vec<Segment> {
    deltas
        .iter()
        .map(|d| Segment {
            id: d.id.clone(),
            role: Role::Assistant,
            text: d.text.clone(),
            ..Segment::default()
        })
        .collect()
}
