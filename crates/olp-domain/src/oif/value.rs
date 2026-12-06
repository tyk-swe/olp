use std::borrow::Cow;
use std::sync::Arc;

use super::document::{DocumentInner, Kind, Presence, Span, parse_array_index};

#[derive(Debug, Clone, Default)]
pub struct Value {
    pub(crate) inner: Option<Arc<DocumentInner>>,
    pub(crate) index: usize,
}

#[derive(Debug, Clone)]
pub struct Member {
    pub name: String,
    pub value: Value,
}

#[derive(Debug, Clone)]
pub struct MemberEntry {
    pub name: String,
    pub key_span: Span,
    pub value_span: Span,
    pub value: Value,
}

impl Value {
    pub fn kind(&self) -> Kind {
        self.inner
            .as_ref()
            .and_then(|d| d.nodes.get(self.index))
            .map_or(Kind::Absent, |n| n.kind)
    }

    pub fn presence(&self) -> Presence {
        match self.kind() {
            Kind::Absent => Presence::Missing,
            Kind::Null => Presence::ExplicitNull,
            _ => Presence::Present,
        }
    }

    pub fn span(&self) -> Span {
        self.inner
            .as_ref()
            .and_then(|d| d.nodes.get(self.index))
            .map_or_else(|| Span::new(0, 0), |n| n.span.clone())
    }

    pub fn raw(&self) -> &str {
        self.inner
            .as_ref()
            .and_then(|d| {
                d.nodes
                    .get(self.index)
                    .map(|n| &d.raw[n.span.start()..n.span.end()])
            })
            .unwrap_or("")
    }

    pub fn bytes(&self) -> &[u8] {
        self.raw().as_bytes()
    }

    pub fn as_str(&self) -> Option<Cow<'_, str>> {
        if self.kind() != Kind::String {
            return None;
        }
        let raw = self.raw();
        let body = &raw[1..raw.len().saturating_sub(1)];
        if !body.as_bytes().contains(&b'\\') {
            return Some(Cow::Borrowed(body));
        }
        serde_json::from_str::<String>(raw).ok().map(Cow::Owned)
    }

    pub fn text(&self) -> Option<String> {
        self.as_str().map(Cow::into_owned)
    }

    pub fn as_bool(&self) -> Option<bool> {
        if self.kind() != Kind::Boolean {
            return None;
        }
        match self.raw() {
            "true" => Some(true),
            "false" => Some(false),
            _ => None,
        }
    }

    pub fn as_i64(&self) -> Option<i64> {
        if self.kind() != Kind::Number {
            return None;
        }
        self.raw().parse::<i64>().ok()
    }

    pub fn as_f64(&self) -> Option<f64> {
        if self.kind() != Kind::Number {
            return None;
        }
        self.raw().parse::<f64>().ok()
    }

    pub fn len(&self) -> usize {
        self.inner
            .as_ref()
            .and_then(|d| d.nodes.get(self.index))
            .filter(|n| matches!(n.kind, Kind::Array | Kind::Object))
            .map_or(0, |n| n.child_len as usize)
    }

    pub fn is_empty(&self) -> bool {
        self.len() == 0
    }

    pub fn elem(&self, idx: usize) -> Option<Self> {
        let inner = self.inner.as_ref()?;
        let node = inner.nodes.get(self.index)?;
        if node.kind != Kind::Array || idx >= node.child_len as usize {
            return None;
        }
        let child_idx = inner.elements[node.child_start as usize + idx] as usize;
        Some(Self {
            inner: Some(Arc::clone(inner)),
            index: child_idx,
        })
    }

    pub fn elements(&self) -> Vec<Self> {
        let Some(inner) = self.inner.as_ref() else {
            return Vec::new();
        };
        let Some(node) = inner.nodes.get(self.index) else {
            return Vec::new();
        };
        if node.kind != Kind::Array {
            return Vec::new();
        }
        let start = node.child_start as usize;
        let end = start + node.child_len as usize;
        inner.elements[start..end]
            .iter()
            .map(|&idx| Self {
                inner: Some(Arc::clone(inner)),
                index: idx as usize,
            })
            .collect()
    }

    pub fn member_at(&self, idx: usize) -> Option<Member> {
        let inner = self.inner.as_ref()?;
        let node = inner.nodes.get(self.index)?;
        if node.kind != Kind::Object || idx >= node.child_len as usize {
            return None;
        }
        let m = &inner.members[node.child_start as usize + idx];
        Some(Member {
            name: m.name.clone(),
            value: Self {
                inner: Some(Arc::clone(inner)),
                index: m.index as usize,
            },
        })
    }

    pub fn member_entry(&self, idx: usize) -> Option<MemberEntry> {
        let inner = self.inner.as_ref()?;
        let node = inner.nodes.get(self.index)?;
        if node.kind != Kind::Object || idx >= node.child_len as usize {
            return None;
        }
        let m = &inner.members[node.child_start as usize + idx];
        let child = &inner.nodes[m.index as usize];
        Some(MemberEntry {
            name: m.name.clone(),
            key_span: m.key_span.clone(),
            value_span: child.span.clone(),
            value: Self {
                inner: Some(Arc::clone(inner)),
                index: m.index as usize,
            },
        })
    }

    pub fn members(&self) -> Vec<Member> {
        let Some(inner) = self.inner.as_ref() else {
            return Vec::new();
        };
        let Some(node) = inner.nodes.get(self.index) else {
            return Vec::new();
        };
        if node.kind != Kind::Object {
            return Vec::new();
        }
        let start = node.child_start as usize;
        let end = start + node.child_len as usize;
        inner.members[start..end]
            .iter()
            .map(|m| Member {
                name: m.name.clone(),
                value: Self {
                    inner: Some(Arc::clone(inner)),
                    index: m.index as usize,
                },
            })
            .collect()
    }

    pub fn lookup(&self, name: &str) -> Option<Self> {
        let inner = self.inner.as_ref()?;
        let node = inner.nodes.get(self.index)?;
        if node.kind != Kind::Object {
            return None;
        }
        let start = node.child_start as usize;
        let end = start + node.child_len as usize;
        inner.members[start..end]
            .iter()
            .find(|m| m.name == name)
            .map(|m| Self {
                inner: Some(Arc::clone(inner)),
                index: m.index as usize,
            })
    }

    pub(crate) fn lookup_array_index(&self, segment: &str) -> Option<Self> {
        let idx = parse_array_index(segment)?;
        self.elem(idx)
    }
}
