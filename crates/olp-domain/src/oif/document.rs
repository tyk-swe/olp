use std::borrow::Cow;
use std::collections::BTreeMap;
use std::ops::Range;
use std::sync::Arc;

use serde::{Deserialize, Serialize};
use serde_json::value::RawValue;
use thiserror::Error;

use super::parser::parse_str;
use super::value::Value;

#[derive(Debug, Clone, Copy, PartialEq, Eq, Hash, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum Kind {
    Absent,
    Null,
    Boolean,
    Number,
    String,
    Array,
    Object,
}

#[derive(Debug, Clone, Copy, PartialEq, Eq, Hash, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum Presence {
    Missing,
    ExplicitNull,
    Present,
}

#[derive(Debug, Clone, PartialEq, Eq, Hash)]
pub struct Span(pub Range<usize>);

impl Span {
    pub const fn new(start: usize, end: usize) -> Self {
        Self(start..end)
    }

    pub const fn start(&self) -> usize {
        self.0.start
    }

    pub const fn end(&self) -> usize {
        self.0.end
    }

    pub const fn len(&self) -> usize {
        self.0.end.saturating_sub(self.0.start)
    }

    pub const fn is_empty(&self) -> bool {
        self.0.start >= self.0.end
    }

    pub fn as_range(&self) -> Range<usize> {
        self.0.clone()
    }
}

impl From<Range<usize>> for Span {
    fn from(range: Range<usize>) -> Self {
        Self(range)
    }
}

#[derive(Debug, Clone, Copy, PartialEq, Eq, Default)]
pub struct Limits {
    pub max_bytes: usize,
    pub max_depth: usize,
    pub max_nodes: usize,
}

impl Limits {
    pub const DEFAULT_MAX_BYTES: usize = 64 << 20;
    pub const DEFAULT_MAX_DEPTH: usize = 128;
    pub const DEFAULT_MAX_NODES: usize = 1 << 16;

    pub const fn effective(self) -> Self {
        Self {
            max_bytes: if self.max_bytes == 0 {
                Self::DEFAULT_MAX_BYTES
            } else {
                self.max_bytes
            },
            max_depth: if self.max_depth == 0 {
                Self::DEFAULT_MAX_DEPTH
            } else {
                self.max_depth
            },
            max_nodes: if self.max_nodes == 0 {
                Self::DEFAULT_MAX_NODES
            } else {
                self.max_nodes
            },
        }
    }
}

#[derive(Debug, Clone, PartialEq, Eq, Error)]
#[error("invalid source document: {code} at byte {offset}")]
pub struct SourceError {
    pub code: &'static str,
    pub offset: usize,
}

impl SourceError {
    pub const fn new(code: &'static str, offset: usize) -> Self {
        Self { code, offset }
    }
}

#[derive(Debug, Clone)]
pub(crate) struct Node {
    pub(crate) span: Span,
    pub(crate) child_start: u32,
    pub(crate) child_len: u32,
    pub(crate) kind: Kind,
}

#[derive(Debug, Clone)]
pub(crate) struct MemberSlot {
    pub(crate) name: String,
    pub(crate) key_span: Span,
    pub(crate) index: u32,
}

#[derive(Debug)]
pub(crate) struct DocumentInner {
    pub(crate) raw: String,
    pub(crate) nodes: Vec<Node>,
    pub(crate) members: Vec<MemberSlot>,
    pub(crate) elements: Vec<u32>,
    pub(crate) limits: Limits,
}

#[derive(Debug, Clone, Default)]
pub struct OifDocument {
    pub(crate) inner: Option<Arc<DocumentInner>>,
}

pub type Document = OifDocument;

pub fn parse_json(data: &[u8], limits: Limits) -> Result<OifDocument, SourceError> {
    let eff = limits.effective();
    if data.len() > eff.max_bytes {
        return Err(SourceError::new("byte_limit", 0));
    }
    let text = std::str::from_utf8(data)
        .map_err(|err| SourceError::new("invalid_utf8", err.valid_up_to()))?;
    parse_str(text, eff)
}

pub fn parse_json_str(data: &str, limits: Limits) -> Result<OifDocument, SourceError> {
    let eff = limits.effective();
    if data.len() > eff.max_bytes {
        return Err(SourceError::new("byte_limit", 0));
    }
    parse_str(data, eff)
}

impl OifDocument {
    pub(crate) fn from_inner(inner: DocumentInner) -> Self {
        Self {
            inner: Some(Arc::new(inner)),
        }
    }

    pub fn is_valid(&self) -> bool {
        self.inner.is_some()
    }

    pub fn len(&self) -> usize {
        self.inner.as_ref().map_or(0, |d| d.raw.len())
    }

    pub fn is_empty(&self) -> bool {
        self.len() == 0
    }

    pub fn bytes(&self) -> &[u8] {
        self.raw().as_bytes()
    }

    pub fn raw(&self) -> &str {
        self.inner.as_ref().map_or("", |d| d.raw.as_str())
    }

    pub fn root(&self) -> Value {
        Value {
            inner: self.inner.clone(),
            index: 0,
        }
    }

    pub fn limits(&self) -> Limits {
        self.inner
            .as_ref()
            .map_or_else(|| Limits::default().effective(), |d| d.limits)
    }

    pub fn node_count(&self) -> usize {
        self.inner.as_ref().map_or(0, |d| d.nodes.len())
    }

    pub fn fields(&self) -> BTreeMap<String, Box<RawValue>> {
        self.fields_without(&[])
    }

    pub fn fields_without(&self, excluded: &[&str]) -> BTreeMap<String, Box<RawValue>> {
        let Some(inner) = self.inner.as_ref() else {
            return BTreeMap::new();
        };
        let Some(root) = inner.nodes.first() else {
            return BTreeMap::new();
        };
        if root.kind != Kind::Object {
            return BTreeMap::new();
        }
        let start = root.child_start as usize;
        let end = start + root.child_len as usize;
        let mut out = BTreeMap::new();
        for m in &inner.members[start..end] {
            if excluded.contains(&m.name.as_str()) {
                continue;
            }
            let raw = inner.raw[inner.nodes[m.index as usize].span.as_range()].to_owned();
            if let Ok(val) = RawValue::from_string(raw) {
                out.insert(m.name.clone(), val);
            }
        }
        out
    }

    pub fn lookup(&self, ptr: &str) -> Option<Value> {
        if !self.is_valid() {
            return None;
        }
        if ptr.is_empty() {
            return Some(self.root());
        }
        let rest = ptr.strip_prefix('/')?;
        let mut current = self.root();
        for part in rest.split('/') {
            let segment = unescape_segment(part)?;
            current = if current.kind() == Kind::Array {
                current.lookup_array_index(segment.as_ref())?
            } else {
                current.lookup(segment.as_ref())?
            };
        }
        Some(current)
    }

    pub fn presence(&self, ptr: &str) -> Presence {
        self.lookup(ptr)
            .map_or(Presence::Missing, |val| val.presence())
    }
}

pub fn pointer(parent: &str, name: &str) -> String {
    if !name.contains('~') && !name.contains('/') {
        return format!("{parent}/{name}");
    }
    let escaped = name.replace('~', "~0").replace('/', "~1");
    format!("{parent}/{escaped}")
}

pub(crate) fn unescape_segment(part: &str) -> Option<Cow<'_, str>> {
    if !part.contains('~') {
        return Some(Cow::Borrowed(part));
    }
    let mut out = String::with_capacity(part.len());
    let mut chars = part.bytes();
    while let Some(b) = chars.next() {
        if b != b'~' {
            out.push(b as char);
            continue;
        }
        match chars.next() {
            Some(b'0') => out.push('~'),
            Some(b'1') => out.push('/'),
            _ => return None,
        }
    }
    Some(Cow::Owned(out))
}

pub(crate) fn parse_array_index(segment: &str) -> Option<usize> {
    if segment.is_empty() || (segment.len() > 1 && segment.starts_with('0')) {
        return None;
    }
    if !segment.bytes().all(|b| b.is_ascii_digit()) {
        return None;
    }
    segment.parse::<usize>().ok()
}
